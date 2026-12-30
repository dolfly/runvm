// Command runvm starts throwaway test environments for Android native
// libraries and web pages, and exposes them to a model over the Model Context
// Protocol.
//
// Two subcommands matter:
//
//	runvm          MCP server on stdin/stdout
//	runvm doctor   probe what this machine can actually run
//
// "runvm web-host" is internal: it is the child process that owns one page,
// because webframe's API requires the webview to own the main goroutine.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dolfly/runvm/internal/console"
	"github.com/dolfly/runvm/internal/doctor"
	"github.com/dolfly/runvm/internal/h5"
	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/persist"
	"github.com/dolfly/runvm/internal/policy"
	"github.com/dolfly/runvm/internal/reaper"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/stream"
	"github.com/dolfly/runvm/internal/tools"
)

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "web-host":
			// webframe requires the webview on the main OS thread; this is
			// that thread, so nothing else may be scheduled onto it.
			runtime.LockOSThread()
			target := "about:blank"
			if len(os.Args) > 2 {
				target = os.Args[2]
			}
			env, ephemeral := h5.EnvFromHost()
			os.Exit(h5.RunHost(target, env, ephemeral))
		case "selftest":
			selftest()
			return
		case "doctor":
			reaper.Start()
			report := doctor.Run(version)
			report.Print(os.Stdout)
			if !report.OK() {
				os.Exit(1)
			}
			return
		case "version", "-v", "--version":
			fmt.Printf("runvm %s (go %s, %s/%s)\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
			return
		case "http":
			serveHTTP(os.Args[2:])
			return
		case "help", "-h", "--help":
			usage()
			return
		case "mcp", "serve":
			// fall through to the default server below
		default:
			fmt.Fprintf(os.Stderr, "runvm: unknown command %q\n\n", os.Args[1])
			usage()
			os.Exit(2)
		}
	}
	serve()
}

func serve() {
	reaper.Start()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server, set := tools.New(version, limitsFromEnv())
	attachPolicy(server, set, stdioAgentID())
	res, max, err := resourcesFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "runvm:", err)
		os.Exit(1)
	}
	set.Resources = res
	openPersistence(set, max)
	set.StartReaper(ctx)
	// Sessions hold emulators and child processes; a clean shutdown must not
	// leave either behind. It keeps the ledger, so the next process can report
	// what was open when this one stopped.
	defer set.Shutdown()

	if err := server.Serve(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "runvm:", err)
		os.Exit(1)
	}
}

// serveHTTP exposes the tool surface over MCP's Streamable HTTP transport, for
// clients that cannot spawn a process. It refuses to listen on a non-loopback
// address without a token: an unauthenticated port on this server would let
// anyone on the network run code in a native emulator.
func serveHTTP(args []string) {
	reaper.Start()
	fs := flag.NewFlagSet("http", flag.ExitOnError)
	addr := fs.String("addr", envOr("RUNVM_HTTP_ADDR", "127.0.0.1:8765"), "listen address")
	token := fs.String("token", os.Getenv("RUNVM_TOKEN"), "require Authorization: Bearer <token> (env RUNVM_TOKEN)")
	allowedHosts := fs.String("allowed-hosts", os.Getenv("RUNVM_HTTP_ALLOWED_HOSTS"), "comma-separated Host values the MCP endpoint accepts (env RUNVM_HTTP_ALLOWED_HOSTS); default loopback")
	authMaxFailures := fs.Int("auth-max-failures", envInt("RUNVM_HTTP_AUTH_MAX_FAILURES", 0), "consecutive bearer failures before 429 (env RUNVM_HTTP_AUTH_MAX_FAILURES); 0 = default")
	authWindow := fs.Duration("auth-window", envDuration("RUNVM_HTTP_AUTH_WINDOW", 0), "sliding window for counting bearer failures (env RUNVM_HTTP_AUTH_WINDOW); 0 = default")
	_ = fs.Parse(args)

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "runvm: bad -addr %q: %v\n", *addr, err)
		os.Exit(2)
	}
	loopback := host == "" || host == "127.0.0.1" || host == "::1" || host == "localhost"
	if !loopback && *token == "" {
		fmt.Fprintf(os.Stderr, "runvm: refusing to listen on %q without a token; \n"+
			"       set -token or RUNVM_TOKEN, or bind 127.0.0.1 and use a tunnel\n", *addr)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server, set := tools.New(version, limitsFromEnv())
	attachPolicy(server, set, httpAgentID(*token))
	res, max, err := resourcesFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "runvm:", err)
		os.Exit(2)
	}
	set.Resources = res
	openPersistence(set, max)
	set.StartReaper(ctx)
	defer set.Shutdown()

	mcpHandler := server.Handler(mcp.HTTPOptions{
		Token:           *token,
		AllowedHosts:    splitHosts(*allowedHosts),
		MaxAuthFailures: *authMaxFailures,
		AuthWindow:      *authWindow,
	})

	// Console credentials come from the environment. A missing password is
	// generated and printed to stderr; there is deliberately no baked-in
	// default password, so an out-of-the-box run is never guessable.
	consoleUser := envOr("RUNVM_CONSOLE_USER", "admin")
	consolePassword := os.Getenv("RUNVM_CONSOLE_PASSWORD")
	if consolePassword == "" {
		consolePassword = randomHex(16)
		fmt.Fprintf(os.Stderr, "runvm: console login user %q generated password %q\n"+
			"       (set RUNVM_CONSOLE_USER / RUNVM_CONSOLE_PASSWORD to choose)\n",
			consoleUser, consolePassword)
	}

	// Surface the console identity and the token in the flags catalog so the
	// credential boundary is visible (never their values).
	set.ConsoleUser = consoleUser
	set.ConsolePasswordSet = true
	set.TokenSet = *token != ""

	// The live-view hub mints one-time tokens and streams an h5 session's
	// WebView over WebRTC. The source factory resolves a session id back to its
	// live session; the audit log (optional JSONL) records every token and
	// stream event so a rejected link is always explainable.
	liveAudit, aerr := stream.NewAudit(os.Getenv("RUNVM_LIVE_AUDIT_FILE"))
	if aerr != nil {
		fmt.Fprintf(os.Stderr, "runvm: live audit disabled: %v\n", aerr)
	}
	liveHub := stream.NewHub(stream.Config{}, liveAudit, func(target string) (stream.Source, error) {
		sess, ok := set.H5.Get(target)
		if !ok {
			return nil, stream.ErrNoFrameSource
		}
		return stream.NewH5Source(sess)
	})
	defer liveHub.Close()

	handler := console.New(console.Options{
		MCP:          mcpHandler,
		Server:       server,
		Store:        res,
		Status:       func() (map[string]any, error) { return set.Status() },
		Flags:        func() (map[string]any, error) { return set.Flags() },
		SetFlag:      set.UpdateFlag,
		CloseSession: set.CloseSession,
		Live:         liveHub,
		Username:     consoleUser,
		Password:     consolePassword,
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	auth := "off"
	if *token != "" {
		auth = "bearer token"
	}
	fmt.Fprintf(os.Stderr, "runvm: MCP over HTTP on http://%s/mcp (auth: %s)\n", *addr, auth)
	fmt.Fprintf(os.Stderr, "runvm: console on http://%s/ (login: %s)\n", *addr, consoleUser)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "runvm:", err)
		os.Exit(1)
	}
}

// limitsFromEnv reads the session guardrails. Idle reaping is on by default:
// a forgotten page or emulator should cost a timer, not a leak.
func limitsFromEnv() tools.Limits {
	return tools.Limits{
		MaxSessions: envInt("RUNVM_MAX_SESSIONS", 8),
		IdleTimeout: envDuration("RUNVM_IDLE_TIMEOUT", 30*time.Minute),
	}
}

// resourcesFromEnv builds the writable resource store behind runvm://files/
// and returns the configured per-file cap so the artifact store can share it.
func resourcesFromEnv() (*resources.Store, int64, error) {
	max, err := resources.ParseSize(envOr("RUNVM_RESOURCES_MAX_SIZE", "64MiB"))
	if err != nil {
		return nil, 0, fmt.Errorf("bad RUNVM_RESOURCES_MAX_SIZE: %w", err)
	}
	st, err := resources.New(envOr("RUNVM_RESOURCES_DIR", resources.DefaultDir), max)
	return st, max, err
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil {
			return time.Duration(n) * time.Second
		}
	}
	return def
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// splitHosts parses a comma-separated host allow-list, dropping blank entries.
func splitHosts(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// randomHex returns n random bytes as hex (2n characters). It is the console
// password generator when RUNVM_CONSOLE_PASSWORD is unset.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand is not expected to fail
	}
	return hex.EncodeToString(b)
}

// attachPolicy installs the approval/capability gate on a freshly built server
// and set. agent is the connection-level minimal identity: a stdio process
// instance, or an HTTP token-derived id. A policy file that is set but invalid
// is fatal, because a misconfigured policy must not silently run the server on
// the wrong posture.
func attachPolicy(server *mcp.Server, set *tools.Set, agent string) {
	e := policyFromEnv()
	set.Policy = e
	set.PolicyAgent = agent
	set.PolicyEnv = envOr("RUNVM_POLICY_ENV", policy.DefaultEnv)
	server.SetPolicy(e, agent, set.PolicyEnv)
}

// policyFromEnv builds the gate: the policy file when RUNVM_POLICY_FILE is set,
// otherwise the environment defaults (dangerous actions ask, shell/upload on,
// credentials off).
func policyFromEnv() *policy.Engine {
	path := os.Getenv("RUNVM_POLICY_FILE")
	if path == "" {
		return policy.NewDefaultEngine()
	}
	e, err := policy.NewEngine(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "runvm: policy: %v\n", err)
		os.Exit(1)
	}
	return e
}

// stdioAgentID is the connection-level identity of a stdio server: one process
// instance is one connection, so the process is the agent.
func stdioAgentID() string { return "stdio:" + randomHex(8) }

// httpAgentID derives the connection-level identity of an HTTP server from its
// bearer token, so distinct tokens map to distinct agents without ever storing
// the token itself. A tokenless loopback-only server shares one anonymous id.
func httpAgentID(token string) string {
	if token == "" {
		return "http:anonymous"
	}
	sum := sha256.Sum256([]byte(token))
	return "http:" + hex.EncodeToString(sum[:6])
}

// openPersistence attaches the on-disk state (session ledger + browser
// profiles) to the set, and the business-output artifact store that lives
// under <data_dir>/artifacts. A failure is not fatal — the server still
// serves, and runvm_status reports why persistence is off — because a
// read-only data directory must not stop the MCP endpoint from working.
func openPersistence(set *tools.Set, maxSize int64) {
	store, err := persist.FromEnv()
	set.Persist, set.PersistErr = store, err
	if err != nil {
		fmt.Fprintln(os.Stderr, "runvm: persistence disabled:", err)
		return
	}
	// Move the id counters past the recorded ids, so a session opened after a
	// restart cannot collide with one the ledger still names. Nothing is
	// reopened: runvm_status shows what could come back.
	set.Restore()
	// Business outputs (screenshots/PDFs) land under <data_dir>/artifacts and
	// are exposed as runvm://files/artifact/. A landing failure is best-effort.
	artifacts, aerr := resources.New(filepath.Join(store.Dir(), "artifacts"), maxSize)
	if aerr != nil {
		fmt.Fprintln(os.Stderr, "runvm: artifacts disabled:", aerr)
		return
	}
	set.Artifacts = artifacts
}

func usage() {
	fmt.Fprint(os.Stderr, `runvm — test environments as MCP tools

usage:
  runvm [mcp]           serve the MCP server on stdin/stdout
  runvm http [flags]    serve the same tools over MCP Streamable HTTP
  runvm doctor          probe this machine's backends
  runvm selftest        open a page, screenshot it, and check it painted
  runvm version         print the version
  runvm web-host <url>  internal: host one page (spawned by h5_open)

environment:
  RUNVM_HTTP_ADDR   default listen address for runvm http (127.0.0.1:8765)
  RUNVM_MAX_SESSIONS cap on live sessions together (default 8, 0 = unlimited)
  RUNVM_IDLE_TIMEOUT close sessions unused this long, e.g. 30m (default 30m, 0 = off)
  RUNVM_TOKEN      bearer token required by runvm http
  RUNVM_HTTP_ALLOWED_HOSTS  comma-separated Host values the MCP endpoint accepts (default loopback)
  RUNVM_HTTP_AUTH_MAX_FAILURES  consecutive bearer failures before 429 (default 5)
  RUNVM_HTTP_AUTH_WINDOW  sliding window for counting bearer failures, e.g. 1m (default 1m)
  RUNVM_CONSOLE_USER      console login username (default admin)
  RUNVM_CONSOLE_PASSWORD  console login password (generated and printed if unset)
  RUNVM_LIVE_AUDIT_FILE   append live-view audit events here as JSONL (optional; in-memory ring only if unset)
  RUNVM_ASSETS     path to golem's bionic sysroot (assets/android/sdk23)
  RUNVM_ENGINE   default CPU backend, e.g. unicorn
  RUNVM_RESOURCES_DIR   writable resource root (default ./runvm-resources)
  RUNVM_RESOURCES_MAX_SIZE  per-file upload/write cap, e.g. 64MiB (default 64MiB)
  RUNVM_DATA_DIR   session ledger + browser profiles (default /work/runvm, else <config>/runvm)
  RUNVM_H5_PERSIST turn on a default browser profile for ephemeral:false opens (default off)
  RUNVM_POLICY_FILE   approval/capability policy file (JSON/YAML); hot-reloaded
  RUNVM_POLICY_ENV    environment identity for grants (default "default")
  RUNVM_POLICY_DEFAULT  default decision for dangerous actions: allow|ask|deny (default ask)
  RUNVM_POLICY_ALLOW_SHELL       allow the shell axis (default on)
  RUNVM_POLICY_ALLOW_UPLOAD      allow the upload axis (default on)
  RUNVM_POLICY_ALLOW_CREDENTIALS allow the credentials axis (default off)

The server speaks JSON-RPC 2.0 over stdio. Point an MCP client at the binary:

  {"mcpServers": {"runvm": {"command": "runvm", "args": []}}}
`)
}
