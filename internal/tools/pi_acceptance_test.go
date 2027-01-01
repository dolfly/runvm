package tools

// DO-904 acceptance tests (TO, independent of the rd_dev unit tests).
//
// Where the developer's internal/pi tests exercise the Session against fake
// pipes, these tests drive the real tool handlers (pi_open .. pi_close)
// against a fake pi child process — the test binary re-executed as the child
// via RUNVM_PI_BIN — so the whole path (tool validation -> session store ->
// JSONL framing -> id correlation -> coded errors) is covered end to end.
//
// The fake child's behavior is selected with TO_FAKE_PI_BEHAVIOR:
//
//	"" / "echo"   answer every command; bash output carries the child's cwd
//	              marker so a test can tell which child answered; prompt is
//	              followed by an agent_settled event; "errmodel" prompts and
//	              unknown command types answer success:false.
//	"die"         exit immediately (pi_open must fail fast with not_ready).
//	"ready-only"  answer the get_state readiness probe, then stay silent
//	              (pi_wait must time out instead of hanging).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/persist"
	"github.com/dolfly/runvm/internal/reaper"
)

// TestMain doubles as the fake pi child: when the test binary is re-executed
// as a child process (RUNVM_PI_BIN pointing at it and TO_FAKE_PI=1 in the
// inherited environment), it speaks Pi's JSONL RPC protocol on stdin/stdout
// instead of running tests. This branch runs before m.Run() parses flags, so
// the child's "--mode rpc --no-session" argv never reaches the test flag set.
func TestMain(m *testing.M) {
	if os.Getenv("TO_FAKE_PI") == "1" {
		runFakePiChild()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakePiEnv points RUNVM_PI_BIN at the test binary itself, so pi.Open spawns
// the fake child below, and selects its behavior.
func fakePiEnv(t *testing.T, behavior string) {
	t.Helper()
	t.Setenv("RUNVM_PI_BIN", os.Args[0])
	t.Setenv("TO_FAKE_PI", "1")
	t.Setenv("TO_FAKE_PI_BEHAVIOR", behavior)
	reaper.Start() // pi sessions reap their children through the reaper loop
}

// newAcceptanceSet builds a tool Set whose sessions are all torn down at test
// cleanup. Besides hygiene this matters on Windows, where a live child
// process locks its working directory and t.TempDir cleanup would fail.
func newAcceptanceSet(t *testing.T, limits Limits) *Set {
	t.Helper()
	_, set := New("test", limits)
	t.Cleanup(set.CloseAll)
	return set
}

// mustArgs JSON-encodes tool arguments. Building payloads with Sprintf and
// raw paths breaks on Windows, where a backslash is a JSON escape introducer.
func mustArgs(t *testing.T, v map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return raw
}

// tempCwd makes a working directory for a fake child. It deliberately does
// NOT use t.TempDir: on Windows a live (or just-exited) child process locks
// its working directory, and t.TempDir's cleanup runs before the session
// teardown registered by newAcceptanceSet, failing the test for a reason that
// has nothing to do with behavior. The OS reaps the temp dir instead.
func tempCwd(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pi-acc-")
	if err != nil {
		t.Fatalf("mktemp: %v", err)
	}
	return dir
}

// fakeRecord mirrors the wire shape the child must parse/emit.
type fakeRecord struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command,omitempty"`
	Message string          `json:"message,omitempty"`
	Success bool            `json:"success"`
	Error   string          `json:"error,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func runFakePiChild() {
	behavior := os.Getenv("TO_FAKE_PI_BEHAVIOR")
	if behavior == "die" {
		os.Exit(2)
	}
	cwd, _ := os.Getwd()
	dec := json.NewDecoder(os.Stdin)
	var wmu sync.Mutex // the settle timer writes concurrently with the loop
	out := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		wmu.Unlock()
	}
	for {
		var req fakeRecord
		if err := dec.Decode(&req); err != nil {
			return // stdin closed: orderly shutdown
		}
		if behavior == "ready-only" && req.Type != "get_state" {
			continue // probe answered; everything else met with silence
		}
		resp := fakeRecord{ID: req.ID, Type: "response", Command: req.Type, Success: true}
		switch req.Type {
		case "get_state":
			resp.Data, _ = json.Marshal(map[string]any{"model": "fake-model", "cwd": cwd})
		case "bash":
			code := 0
			output := "FAKE[" + cwd + "] " + req.Command
			if req.Command == "fail42" {
				code, output = 42, "boom"
			}
			resp.Data, _ = json.Marshal(map[string]any{
				"output": output, "exitCode": code, "cancelled": false, "truncated": false,
			})
		case "prompt":
			if req.Message == "errmodel" {
				resp.Success = false
				resp.Error = "Model not found: fake"
				out(resp)
				continue
			}
			resp.Data, _ = json.Marshal(map[string]string{"disposition": "started"})
			out(resp)
			// A real agent settles some time after accepting the prompt, never
			// in the same instant as the response; model that delay so the
			// prompt(wait) path is exercised the way production timing looks.
			time.AfterFunc(50*time.Millisecond, func() {
				out(map[string]string{"type": "agent_settled"})
			})
			continue
		case "get_last_assistant_text":
			text := "FAKE-REPLY " + cwd
			resp.Data, _ = json.Marshal(map[string]*string{"text": &text})
		default:
			resp.Success = false
			resp.Error = "unsupported command type: " + req.Type
		}
		out(resp)
	}
}

func openFakePi(t *testing.T, set *Set, cwd string) string {
	t.Helper()
	res, err := set.piOpen(context.Background(), mustArgs(t, map[string]any{"cwd": cwd}))
	if err != nil {
		t.Fatalf("pi_open(%s): %v", cwd, err)
	}
	return res.(map[string]any)["session"].(string)
}

// AC1: two sessions in one server process, commands interleaved across them;
// every reply must come back through its own session (the child's cwd marker
// identifies which child answered).
func TestTOPiConcurrentSessionsDoNotCrossTalk(t *testing.T) {
	fakePiEnv(t, "echo")
	set := newAcceptanceSet(t, Limits{})

	dirA := tempCwd(t)
	dirB := tempCwd(t)
	sessA := openFakePi(t, set, dirA)
	sessB := openFakePi(t, set, dirB)
	if sessA == sessB {
		t.Fatalf("sessions must be distinct, both are %q", sessA)
	}

	const n = 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	blast := func(sess, marker string, i int) {
		defer wg.Done()
		token := fmt.Sprintf("%s-token-%d", marker, i)
		res, err := set.piBash(context.Background(), mustArgs(t, map[string]any{
			"session": sess, "command": "echo " + token,
		}))
		if err != nil {
			errs <- fmt.Errorf("%s: %w", marker, err)
			return
		}
		out := res.(map[string]any)["output"].(string)
		if !strings.Contains(out, marker) || !strings.Contains(out, token) ||
			strings.Contains(out, "token-") && !strings.Contains(out, token) {
			errs <- fmt.Errorf("%s call %d got a foreign reply: %q", marker, i, out)
		}
	}
	for i := 0; i < n; i++ {
		wg.Add(2)
		go blast(sessA, dirA, i)
		go blast(sessB, dirB, i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// AC2: every failure a pi_* tool can produce surfaces with a stable code (or,
// for bash, as structured data) — nothing swallowed, nothing panics.
func TestTOPiErrorCodesSurfaceAtToolLayer(t *testing.T) {
	t.Run("spawn_failed", func(t *testing.T) {
		fakePiEnv(t, "echo")
		t.Setenv("RUNVM_PI_BIN", "/nonexistent/no-such-pi")
		set := newAcceptanceSet(t, Limits{})
		_, err := set.piOpen(context.Background(), mustArgs(t, map[string]any{"cwd": tempCwd(t)}))
		if err == nil || !strings.Contains(err.Error(), "spawn_failed") {
			t.Fatalf("pi_open with a missing binary = %v, want spawn_failed", err)
		}
	})

	t.Run("not_ready", func(t *testing.T) {
		fakePiEnv(t, "die") // child exits before answering the probe
		set := newAcceptanceSet(t, Limits{})
		_, err := set.piOpen(context.Background(), mustArgs(t, map[string]any{"cwd": tempCwd(t)}))
		if err == nil || !strings.Contains(err.Error(), "not_ready") {
			t.Fatalf("pi_open with a dying child = %v, want not_ready", err)
		}
		if n := set.Pi.Len(); n != 0 {
			t.Fatalf("a session that never became ready must not be stored, got %d", n)
		}
	})

	t.Run("command_failed keeps the child message", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		_, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{
			"session": sess, "message": "errmodel",
		}))
		if err == nil || !strings.Contains(err.Error(), "command_failed") ||
			!strings.Contains(err.Error(), "Model not found: fake") {
			t.Fatalf("pi_prompt(errmodel) = %v, want command_failed with the child message", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		fakePiEnv(t, "ready-only") // probe answers, then silence
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		_, err := set.piWait(context.Background(), mustArgs(t, map[string]any{
			"session": sess, "timeout_ms": 100,
		}))
		if err == nil || !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("pi_wait with a silent child = %v, want timeout", err)
		}
	})

	t.Run("bash non-zero exit is data", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		res, err := set.piBash(context.Background(), mustArgs(t, map[string]any{
			"session": sess, "command": "fail42",
		}))
		if err != nil {
			t.Fatalf("a non-zero bash exit must not be an exception: %v", err)
		}
		m := res.(map[string]any)
		if m["exit_code"].(int) != 42 || m["output"].(string) != "boom" {
			t.Fatalf("bash result = %v, want exit_code 42 as data", m)
		}
	})
}

// AC2 companion: argument validation and unknown sessions error out before any
// child interaction, and name the remedy (pi_open) for unknown sessions.
func TestTOPiToolValidationAndUnknownSession(t *testing.T) {
	fakePiEnv(t, "echo")
	set := newAcceptanceSet(t, Limits{})
	sess := openFakePi(t, set, tempCwd(t))

	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"prompt unknown session", func() error {
			_, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{"session": "pi-404", "message": "hi"}))
			return err
		}, "unknown pi session"},
		{"bash unknown session", func() error {
			_, err := set.piBash(context.Background(), mustArgs(t, map[string]any{"session": "pi-404", "command": "x"}))
			return err
		}, "unknown pi session"},
		{"state unknown session", func() error {
			_, err := set.piState(context.Background(), mustArgs(t, map[string]any{"session": "pi-404"}))
			return err
		}, "unknown pi session"},
		{"wait unknown session", func() error {
			_, err := set.piWait(context.Background(), mustArgs(t, map[string]any{"session": "pi-404"}))
			return err
		}, "unknown pi session"},
		{"events unknown session", func() error {
			_, err := set.piEvents(context.Background(), mustArgs(t, map[string]any{"session": "pi-404"}))
			return err
		}, "unknown pi session"},
		{"close unknown session", func() error {
			_, err := set.piClose(context.Background(), mustArgs(t, map[string]any{"session": "pi-404"}))
			return err
		}, "unknown session"},
		{"prompt empty message", func() error {
			_, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{"session": sess, "message": " "}))
			return err
		}, "message is required"},
		{"prompt bad streaming_behavior", func() error {
			_, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{"session": sess, "message": "x", "streaming_behavior": "nope"}))
			return err
		}, "streaming_behavior"},
		{"bash empty command", func() error {
			_, err := set.piBash(context.Background(), mustArgs(t, map[string]any{"session": sess, "command": ""}))
			return err
		}, "command is required"},
		{"open no_session without session_dir", func() error {
			_, err := set.piOpen(context.Background(), mustArgs(t, map[string]any{"no_session": false}))
			return err
		}, "session_dir"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.call()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
}

// The prompt -> settle -> last-text flow at tool level: wait:true blocks until
// the child reports agent_settled and returns the assistant text.
func TestTOPiPromptWaitReturnsSettledText(t *testing.T) {
	fakePiEnv(t, "echo")
	set := newAcceptanceSet(t, Limits{})
	dir := tempCwd(t)
	sess := openFakePi(t, set, dir)

	res, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{
		"session": sess, "message": "do a thing", "wait": true,
	}))
	if err != nil {
		t.Fatalf("pi_prompt(wait): %v", err)
	}
	m := res.(map[string]any)
	if m["disposition"] != "started" || m["settled"] != true {
		t.Fatalf("prompt result = %v, want disposition started + settled", m)
	}
	if !strings.Contains(m["last_text"].(string), dir) {
		t.Fatalf("last_text = %q, want the session's own child reply", m["last_text"])
	}
}

// Session lifecycle at the store level: quota counts pi sessions, a dead child
// is swept without any tool call, close is exactly-once, close_all covers pi.
func TestTOPiSessionLifecycle(t *testing.T) {
	t.Run("quota counts pi sessions", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{MaxSessions: 1})
		openFakePi(t, set, tempCwd(t))
		_, err := set.piOpen(context.Background(), mustArgs(t, map[string]any{"cwd": tempCwd(t)}))
		if err == nil || !strings.Contains(err.Error(), "session limit") ||
			!strings.Contains(err.Error(), "pi_close") {
			t.Fatalf("second pi_open at MaxSessions=1 = %v, want a session-limit error naming pi_close", err)
		}
	})

	t.Run("dead child is swept by the watcher", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		// Kill the child out from under the session: close its stdin so the
		// fake child sees EOF and exits, the way an orderly pi shutdown ends.
		s, _ := set.Pi.Get(sess)
		_ = s.Close()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if set.Pi.Len() == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("session %q with a dead child was never swept (store still has %d)", sess, set.Pi.Len())
	})

	t.Run("close is exactly-once", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		raw := mustArgs(t, map[string]any{"session": sess})
		if _, err := set.piClose(context.Background(), raw); err != nil {
			t.Fatalf("first pi_close: %v", err)
		}
		if _, err := set.piClose(context.Background(), raw); err == nil {
			t.Fatal("second pi_close must be reported (unknown session), not silently succeed")
		}
		if n := set.Pi.Len(); n != 0 {
			t.Fatalf("store leaked the closed session: %d left", n)
		}
	})

	t.Run("close_all covers the pi backend", func(t *testing.T) {
		fakePiEnv(t, "echo")
		set := newAcceptanceSet(t, Limits{})
		sess := openFakePi(t, set, tempCwd(t))
		res, err := set.closeAll(context.Background(), mustArgs(t, map[string]any{"backends": []string{"pi"}}))
		if err != nil {
			t.Fatalf("runvm_close_all(pi): %v", err)
		}
		closed := res.(map[string]any)["closed"].([]string)
		if len(closed) != 1 || closed[0] != sess {
			t.Fatalf("closed = %v, want exactly [%s]", closed, sess)
		}
	})
}

// The ledger records pi sessions as ephemeral records carrying their worktree
// target, so a restart leaves a reopen hint instead of a ghost.
func TestTOPiLedgerEntries(t *testing.T) {
	fakePiEnv(t, "echo")
	set := newAcceptanceSet(t, Limits{})
	dir := tempCwd(t)
	sess := openFakePi(t, set, dir)

	var found *struct {
		Target    string
		Ephemeral bool
	}
	for _, e := range set.ledgerEntries() {
		if e.ID == sess {
			if e.Backend != "pi" {
				t.Fatalf("ledger backend = %q, want pi", e.Backend)
			}
			found = &struct {
				Target    string
				Ephemeral bool
			}{e.Target, e.Ephemeral}
		}
	}
	if found == nil {
		t.Fatalf("ledger has no entry for %q", sess)
	}
	if found.Target != dir || !found.Ephemeral {
		t.Fatalf("ledger entry = target %q ephemeral %v, want %q + ephemeral", found.Target, found.Ephemeral, dir)
	}
	reason := staleReason(persist.Entry{ID: sess, Backend: "pi", Target: dir}, "")
	if !strings.Contains(reason, "pi_open") {
		t.Fatalf("stale reason for a pi entry must point at pi_open: %q", reason)
	}
}

// Events read semantics: default clears, clear:false retains.
func TestTOPiEventsClearSemantics(t *testing.T) {
	fakePiEnv(t, "echo")
	set := newAcceptanceSet(t, Limits{})
	sess := openFakePi(t, set, tempCwd(t))

	// One prompt emits an agent_settled milestone, which must be buffered.
	if _, err := set.piPrompt(context.Background(), mustArgs(t, map[string]any{
		"session": sess, "message": "hi",
	})); err != nil {
		t.Fatalf("pi_prompt: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		res, _ := set.piEvents(context.Background(), mustArgs(t, map[string]any{
			"session": sess, "clear": false,
		}))
		if res.(map[string]any)["count"].(int) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no milestone events were buffered after a prompt")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Default read clears; the next read is empty.
	first, _ := set.piEvents(context.Background(), mustArgs(t, map[string]any{"session": sess}))
	if first.(map[string]any)["count"].(int) == 0 {
		t.Fatal("default pi_events read returned nothing after a prompt")
	}
	second, _ := set.piEvents(context.Background(), mustArgs(t, map[string]any{"session": sess}))
	if second.(map[string]any)["count"].(int) != 0 {
		t.Fatal("pi_events must clear the buffer by default")
	}
}
