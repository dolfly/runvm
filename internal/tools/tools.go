// Package tools wires the MCP surface to the two backends.
//
// Every tool is thin on purpose: validate arguments, call one backend method,
// return JSON. Policy that matters for correctness (locking, lifetime,
// parsing) lives in the backends, so a second transport could reuse it.
package tools

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dolfly/runvm/internal/android"
	"github.com/dolfly/runvm/internal/h5"
	"github.com/dolfly/runvm/internal/ios"
	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/namespace"
	"github.com/dolfly/runvm/internal/persist"
	"github.com/dolfly/runvm/internal/pi"
	"github.com/dolfly/runvm/internal/policy"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/session"
)

// Limits keeps one forgotten session from becoming a leaked emulator.
type Limits struct {
	// MaxSessions caps android+ios+h5 sessions together; 0 means unlimited.
	MaxSessions int
	// IdleTimeout closes sessions unused for this long; 0 disables reaping.
	IdleTimeout time.Duration
}

// Set holds the live sessions behind the tools.
type Set struct {
	Version string
	Limits  Limits
	Android *session.Store[*android.Session]
	IOS     *session.Store[*ios.Session]
	H5      *session.Store[*h5.Session]
	Pi      *session.Store[*pi.Session]

	// flagsMu guards Limits and startupLimits, so a runtime flag change cannot
	// race a reaper tick, an h5_open quota check or a runvm_status read.
	flagsMu       sync.Mutex
	startupLimits Limits

	// Console identity, surfaced in the runvm://system/flags catalog. Only the
	// HTTP server populates these; the stdio server has no console or token, so
	// they stay zero and the credential flags report "unset".
	ConsoleUser        string
	ConsolePasswordSet bool
	TokenSet           bool

	reclaimMu sync.Mutex
	reclaimed []Reclaimed

	metricsMu sync.Mutex
	metrics   Metrics

	// profileSizeMu guards profileSizes, the short-TTL cache of each profile
	// directory's byte count behind runvm://system/profiles (DO-724). A full
	// profile tree is too large to walk on every read; the cache holds only
	// the byte count, never any profile content.
	profileSizeMu sync.Mutex
	profileSizes  map[string]profileSizeCacheEntry

	// Resources is the writable resource store behind runvm://files/ URIs and
	// the runvm_upload / runvm_write tools. It may be nil, in which case the
	// upload/write tools answer with a clear error instead of pretending to
	// succeed.
	Resources *resources.Store

	// Artifacts is the business-output store behind runvm://files/artifact/:
	// screenshots and PDFs the server lands under <data_dir>/artifacts. It may
	// be nil (no data directory), in which case the functional entries
	// (runvm://screenshot/<session>, runvm://pdf/<session>) still read the
	// latest output from memory.
	Artifacts *resources.Store

	// Persist is the state that outlives the process: the session ledger and the
	// browser profiles. Nil means persistence is unavailable (no data directory),
	// and runvm_status says why instead of the tools pretending otherwise.
	Persist *persist.Store
	// PersistErr is why Persist is nil, when it is.
	PersistErr error

	// Policy is the approval/capability gate, when installed. runvm_status
	// reports its current state so a deployment can confirm the conservative
	// default is live.
	Policy *policy.Engine
	// PolicyAgent / PolicyEnv are the connection identity the gate evaluates
	// calls against, surfaced in runvm_status so an operator knows what to put
	// in a grant's agent/env fields.
	PolicyAgent string
	PolicyEnv   string

	// persistMu serializes ledger snapshots: the ledger is a full snapshot, so
	// the last write has to be the newest state. It also guards shuttingDown.
	persistMu    sync.Mutex
	persistErr   error
	shuttingDown bool
}

// Reclaimed records one session the server closed on its own — idle reaping,
// dead-page sweep, or runvm_close_all — so runvm_status can explain why a
// session the model still names is gone.
type Reclaimed struct {
	Session string `json:"session"`
	Backend string `json:"backend"`
	Reason  string `json:"reason"`
	At      string `json:"at"`
}

// Metrics holds the lightweight in-memory counters behind runvm://system/monitor
// and the overview KPI cards (DO-717): sessions opened through the open tools and
// successful tools/call round-trips in this process's lifetime. They are reset on
// restart — they describe this run, not the durable ledger.
type Metrics struct {
	TotalSessions  int64 `json:"total_sessions"`
	TotalCalls     int64 `json:"total_calls"`
	TotalReclaimed int64 `json:"total_reclaimed"`
}

// New builds the MCP server and the session set it operates on.
func New(version string, limits Limits) (*mcp.Server, *Set) {
	s := &Set{
		Version:       version,
		Limits:        limits,
		startupLimits: limits,
		Android:       session.New[*android.Session]("android"),
		IOS:           session.New[*ios.Session]("ios"),
		H5:            session.New[*h5.Session]("h5"),
		Pi:            session.New[*pi.Session]("pi"),
	}
	// The stores call back after every add and remove; the ledger follows the
	// live set without either side knowing about the other's internals.
	s.wirePersistence()
	srv := mcp.NewServer("runvm", version)
	// The overview's "累计调用" counter counts successful tools/call round-trips,
	// whatever transport they arrive on: the observer fires in callTool after the
	// handler returns, so the stdio transport, the HTTP console debug page and the
	// tests all feed the same counter.
	srv.SetCallObserver(func(_ string, err error) {
		if err == nil {
			s.recordCall()
		}
	})

	srv.Add(mcp.Tool{
		Name: "runvm_status",
		Description: "Report which backends are live, how many sessions are open, and enough per-session detail " +
			"(target, last_used, alive/dead state) to decide which session to close when the quota is full. " +
			"The \"reclaimed\" list records sessions the server closed on its own — idle reaping, a page host " +
			"that died, or runvm_close_all — with the reason and time. The \"persistence\" section reports the " +
			"on-disk state: which recorded sessions are restored (live again under the same id) and which are " +
			"stale, with the reason and the arguments that would bring one back. A graceful shutdown keeps the " +
			"last snapshot, so sessions that were open when the process stopped come back as stale entries " +
			"instead of vanishing. The \"policy\" section reports the approval/capability gate: whether it is " +
			"enabled, the connection agent/env identity (what to put in a grant), the default decision, the three " +
			"axis switches (shell/upload/credentials) and any config load error. The \"monitor\" section " +
			"carries the cumulative session/call/reclaim counters as a snapshot taken before this call " +
			"finishes, so its total_calls does not yet include the status call itself. Cheap: does not boot anything.",
		InputSchema: object(nil),
		Handler:     s.status,
	})

	srv.Add(mcp.Tool{
		Name: "runvm_close_all",
		Description: "Close every live session in one call, or only one backend, to release the session quota " +
			"(RUNVM_MAX_SESSIONS) in bulk instead of closing sessions one by one. Pass no argument to close " +
			"android, ios and h5 together. runvm_status reflects the release immediately, and the closed sessions " +
			"appear under its \"reclaimed\" history.",
		InputSchema: object(map[string]any{
			"backends": array("Backends to close: \"android\", \"ios\" and/or \"h5\". Empty or omitted closes all three.",
				map[string]any{"type": "string"}),
		}),
		Handler: s.closeAll,
		Policy:  policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "runvm_upload",
		Description: "Copy a local file into the writable resource store (runvm://files/<path>). " +
			"Returns the runvm:// URI, byte count and sha256. Fails with a clear error if the " +
			"path escapes the resources root, is a symlink, or the file exceeds the size limit " +
			"(RUNVM_RESOURCES_MAX_SIZE, default 64 MiB) — it never silently truncates.",
		InputSchema: object(map[string]any{
			"path":   str("Path to the local file on this machine to upload"),
			"target": str("Optional relative path/name under runvm://files/ (default: the source file's base name)"),
		}, "path"),
		Handler: s.upload,
		Policy:  policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisUpload},
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a struct {
				Path   string `json:"path"`
				Target string `json:"target"`
			}
			_ = json.Unmarshal(args, &a)
			if a.Target != "" {
				return policy.CallContext{Site: a.Target}
			}
			return policy.CallContext{Site: a.Path}
		},
	})

	srv.Add(mcp.Tool{
		Name: "runvm_write",
		Description: "Write or overwrite a resource under runvm://files/<path> from text (content) or " +
			"base64-encoded binary (base64). Exactly one of content or base64 must be given. Returns the " +
			"runvm:// URI, byte count and sha256. Same path/size safety as runvm_upload.",
		InputSchema: object(map[string]any{
			"target":  str("Relative path/name under runvm://files/ to write"),
			"content": str("Text content to store (mutually exclusive with base64)"),
			"base64":  str("Base64-encoded binary content to store (mutually exclusive with content)"),
		}, "target"),
		Handler: s.write,
		Policy:  policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisUpload},
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a struct {
				Target string `json:"target"`
			}
			_ = json.Unmarshal(args, &a)
			return policy.CallContext{Site: a.Target}
		},
	})

	srv.Add(mcp.Tool{
		Name: "android_open",
		Description: "Load an Android native library (.so) into a golem emulator and return a session id. " +
			"Runs the library's DT_INIT/init_array and JNI_OnLoad, exactly as a device would on load. " +
			"Use android_symbols afterwards to see what is callable. A Mach-O dylib is routed to the " +
			"iOS path automatically (ios_open/ios_call), because it is a different container format.",
		InputSchema: object(map[string]any{
			"so":     str("Path to the .so on this machine (AArch64, ARMv7 or x86_64). A Mach-O dylib also works and yields an ios-N session"),
			"engine": str(`CPU backend: "unicorn" or empty for the default`),
			"dex":    str("Optional classes.dex for real class/method metadata in JNI lookups"),
			"pool": num("Engines to warm, 1-16 (default 1). Above 1, calls to this session run in parallel " +
				"on separate engines that share the library's read-only pages"),
			"max_uses": num("Recycle an engine after this many calls (default 0: never)"),
		}, "so"),
		Handler: s.androidOpen,
		Policy:  policy.Meta{Action: policy.ActionInstallApp, Axes: policy.AxisShell},
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a AndroidOpenArgs
			_ = json.Unmarshal(args, &a)
			return policy.CallContext{Site: a.SO}
		},
	})

	srv.Add(mcp.Tool{
		Name: "ios_open",
		Description: "Load an iOS/Darwin dylib (Mach-O, arm64) into a golem emulator and return a session id. " +
			"No Java runtime, no JNI, no bionic sysroot: the Darwin personality is chosen from the file's " +
			"magic. Only symbols the dylib defines itself resolve. An imported name (libSystem, Foundation, " +
			"Objective-C) has no implementation here: calling it directly fails with 'imported but has no " +
			"implementation', while a call the dylib makes to it internally gets golem's optimistic stub, " +
			"which answers 0. ios_symbols and ios_imports list both sides before you call.",
		InputSchema: object(map[string]any{
			"dylib": str("Path to the Mach-O arm64 dylib on this machine. It must use non-lazy binds " +
				"(clang -Wl,-bind_at_load): the default lazy-bind form is refused, because runvm does not " +
				"emulate dyld's stub binder"),
			"engine":   str(`CPU backend: "unicorn" or empty for the default`),
			"pool":     num("Engines to warm, 1-16 (default 1). Above 1, calls run in parallel on separate engines"),
			"max_uses": num("Recycle an engine after this many calls (default 0: never)"),
		}, "dylib"),
		Handler: s.iosOpen,
		Policy:  policy.Meta{Action: policy.ActionInstallApp, Axes: policy.AxisShell},
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a iosOpenArgs
			_ = json.Unmarshal(args, &a)
			return policy.CallContext{Site: a.path()}
		},
	})

	srv.Add(mcp.Tool{
		Name: "ios_symbols",
		Description: "List the symbols an iOS dylib exports and imports. Exports are callable with ios_call. " +
			"Imports are the names libSystem/ObjC would have to provide: calling one directly reports " +
			"'imported but has no implementation', while a call the dylib makes to one internally gets " +
			"golem's optimistic stub (0). The file is read from disk rather than through the running " +
			"emulator, but the session is still what names it — after ios_close there is no path to read.",
		InputSchema: object(map[string]any{
			"session": str("Session id from ios_open"),
			"filter":  str("Case-insensitive substring filter on the symbol name"),
			"limit":   num("Maximum symbols to return per section (default 200)"),
		}, "session"),
		Handler: s.iosSymbols,
	})

	srv.Add(mcp.Tool{
		Name: "ios_imports",
		Description: "List the symbols an iOS dylib imports — what libSystem, Foundation or Objective-C would " +
			"have to provide for the library to be fully functional. runvm supplies none of them: calling one " +
			"of these names directly returns an error, and a call the dylib makes to one internally gets " +
			"golem's optimistic stub (0). Use this to explain a result that looks wrong.",
		InputSchema: object(map[string]any{
			"session": str("Session id from ios_open"),
		}, "session"),
		Handler: s.iosImports,
	})

	srv.Add(mcp.Tool{
		Name: "ios_call",
		Description: "Call an exported symbol of an iOS dylib and return its value. Arguments are integers, " +
			"strings (char*) or {\"buffer\": n} for an out-parameter read back after the call. Up to 8. " +
			"Calling an imported name reports that explicitly instead of returning a number. If the function " +
			"is defined in the dylib but calls an unimplemented import itself, that import answers 0 — " +
			"golem's optimistic stub, not an error; ios_imports lists what is missing.",
		InputSchema: object(map[string]any{
			"session": str("Session id from ios_open"),
			"symbol":  str("Exported function name, without the leading underscore"),
			"args": array("Arguments in ABI order", map[string]any{
				"type": []string{"number", "string", "object"},
			}),
		}, "session", "symbol"),
		Handler: s.iosCall,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "ios_close",
		Description: "Tear down an iOS session and free its engines.",
		InputSchema: object(map[string]any{"session": str("Session id from ios_open")}, "session"),
		Handler:     s.iosClose,
		Policy:      policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "android_symbols",
		Description: "List the exported functions of a loaded library. Reads the ELF directly, so it also works before any call.",
		InputSchema: object(map[string]any{
			"session": str("Session id from android_open"),
			"filter":  str("Case-insensitive substring filter on the symbol name"),
			"limit":   num("Maximum symbols to return (default 200)"),
		}, "session"),
		Handler: s.androidSymbols,
	})

	srv.Add(mcp.Tool{
		Name: "android_hook",
		Description: "Replace an exported function with one that returns a constant, so a dependency can be " +
			"stubbed out while the rest of the library still runs for real. Re-hooking a symbol with a " +
			"different value is refused: open a new session instead.",
		InputSchema: object(map[string]any{
			"session": str("Session id from android_open"),
			"symbol":  str("Exported function to replace"),
			"returns": num("Constant the stub returns"),
		}, "session", "symbol", "returns"),
		Handler: s.androidHook,
		Policy:  policy.Meta{Action: policy.ActionChangeSetting, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "android_java_stub",
		Description: "Answer a Java callback the library makes through JNI, instead of needing a real Android " +
			"runtime. Give the Java class and method and the value to return: a string answers object calls, " +
			"a number answers int/long/boolean calls, null answers 'no such object'.",
		InputSchema: object(map[string]any{
			"session": str("Session id from android_open"),
			"class":   str(`Java class, e.g. "java/lang/System" or "android.content.Context"`),
			"method":  str(`Method name, e.g. "currentTimeMillis" (a full signature works too)`),
			"returns": map[string]any{"description": "Value the method returns: string, number, boolean or null",
				"type": []string{"string", "number", "boolean", "null"}},
		}, "session", "class", "method"),
		Handler: s.androidJavaStub,
		Policy:  policy.Meta{Action: policy.ActionChangeSetting, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "android_java_stubs",
		Description: "List the Java callbacks this session answers.",
		InputSchema: object(map[string]any{"session": str("Session id from android_open")}, "session"),
		Handler:     s.androidJavaStubs,
	})

	srv.Add(mcp.Tool{
		Name: "android_call",
		Description: "Call an exported function and return its value. Arguments are integers, strings (char*), " +
			`or {"buffer": n} for an out-parameter of n bytes that is read back after the call. Up to 8 arguments.`,
		InputSchema: object(map[string]any{
			"session": str("Session id from android_open"),
			"symbol":  str("Exported function name"),
			"args": array("Arguments in ABI order", map[string]any{
				"type": []string{"number", "string", "object"},
			}),
		}, "session", "symbol"),
		Handler: s.androidCall,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "android_close",
		Description: "Tear down an android session and free its emulator.",
		InputSchema: object(map[string]any{"session": str("Session id from android_open")}, "session"),
		Handler:     s.androidClose,
		Policy:      policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "h5_open",
		Description: "Open a page in a real WebKit view (headless, unthrottled) and return a session id. " +
			"The target may be a URL, a local file path, or about:blank. Uses webframe underneath. " +
			"Pass a profile (and ephemeral:false) to keep cookies and local storage in " +
			"<data dir>/profiles/<profile>, so a later process opens the same target still logged in; " +
			"reopening that profile after a restart reuses the recorded session id and reports restored.",
		InputSchema: object(map[string]any{
			"target": str(`URL, file path, or "about:blank"`),
			"env": objectFields(map[string]any{"type": "string"},
				"Strings exposed to the page as webframe.env (before any page script)"),
			"ephemeral": boolean("Keep cookies, storage and cache in memory only (default true; it wins over profile)"),
			"profile":   str("Name of a persistent browser profile (cookies/local storage under <data dir>/profiles/<name>). Requires ephemeral:false; ignored, and reported as profile_ignored, when ephemeral is true"),
			"visible":   boolean("Draw the page in a window instead of offscreen; required for h5_screenshot on Linux/Windows"),
			"webbrain":  boolean("Inject WebBrain's page-control scripts (accessibility tree + DOM actions) after load, so the webbrain tool can drive the page"),
			"width":     num("View width in points (default 1280 when visible). Also the page width of an h5_pdf print, so a hidden 1280x720 view prints a 16:9 document"),
			"height":    num("View height in points (default 800 when visible)"),
		}, "target"),
		Handler: s.h5Open,
		Policy:  policy.Meta{Axes: policy.AxisShell},
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a struct {
				Target    string `json:"target"`
				Ephemeral *bool  `json:"ephemeral"`
			}
			_ = json.Unmarshal(args, &a)
			cc := policy.CallContext{Site: policySite(a.Target)}
			// Credentials apply only to a persistent page (ephemeral:false): a
			// profile named with ephemeral true is ignored by h5_open.
			if a.Ephemeral != nil && !*a.Ephemeral {
				cc.Axes |= policy.AxisCredentials
			}
			return cc
		},
	})

	srv.Add(mcp.Tool{
		Name: "h5_eval",
		Description: "Evaluate JavaScript in the page and return the value. Promises are awaited; " +
			"strings print quoted, objects print as JSON. Use it to drive the page and assert on the result.",
		InputSchema: object(map[string]any{
			"session":    str("Session id from h5_open"),
			"js":         str("JavaScript to evaluate (an expression or a statement block)"),
			"timeout_ms": num("How long to wait for the result (default 30000)"),
		}, "session", "js"),
		Handler: s.h5Eval,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "h5_console",
		Description: "Return buffered console output and page exceptions from the running page, oldest first.",
		InputSchema: object(map[string]any{
			"session": str("Session id from h5_open"),
			"clear":   boolean("Clear the buffer after reading (default true)"),
		}, "session"),
		Handler: s.h5Console,
	})

	srv.Add(mcp.Tool{
		Name: "h5_wait_for",
		Description: "Poll the page until a JavaScript expression is truthy (or a selector matches), then " +
			"return the value. This is the tool for asynchronous UI: wait for the result to appear instead " +
			"of sleeping and hoping.",
		InputSchema: object(map[string]any{
			"session":    str("Session id from h5_open"),
			"expression": str("JavaScript expression polled until truthy, e.g. document.querySelector('#done')"),
			"selector":   str("CSS selector; shorthand for expression=document.querySelector(<selector>)"),
			"timeout_ms": num("How long to wait (default 10000)"),
		}, "session"),
		Handler: s.h5WaitFor,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "h5_screenshot",
		Description: "Capture the page as a PNG and return it as an image. The session must have been opened " +
			"with visible=true on Linux, where the host draws in a private Xvfb it started itself. " +
			"The image caption states the screenshot's pixel size, the page viewport (CSS) size, and the " +
			"pixel-to-viewport conversion to apply when clicking coordinates.",
		InputSchema: object(map[string]any{
			"session": str("Session id from h5_open (opened with visible: true)"),
			"path":    str("Optional file path to also write the PNG to"),
		}, "session"),
		Handler: s.h5Screenshot,
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(args, &a)
			if a.Path == "" {
				return policy.CallContext{}
			}
			return policy.CallContext{Axes: policy.AxisUpload, Site: a.Path}
		},
	})

	srv.Add(mcp.Tool{
		Name: "h5_pdf",
		Description: "Render the page into a single-page PDF and return its path. On macOS this is a real " +
			"printed PDF (vector: text stays text, the whole scrollable page is included, nothing is cut " +
			"off at the fold, and the page does not have to be visible). On Linux and Windows it is a " +
			"raster PDF, because those WebView backends expose no print API yet; the result says which. " +
			"The raster path needs visible=true on Linux.",
		InputSchema: object(map[string]any{
			"session": str("Session id from h5_open (opened with visible: true)"),
			"path":    str("Where to write the PDF (default: <target-slug>.pdf in the working directory)"),
		}, "session"),
		Handler: s.h5PDF,
		PolicyContext: func(args json.RawMessage) policy.CallContext {
			var a struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(args, &a)
			if a.Path == "" {
				return policy.CallContext{}
			}
			return policy.CallContext{Axes: policy.AxisUpload, Site: a.Path}
		},
	})

	srv.Add(mcp.Tool{
		Name:        "h5_close",
		Description: "Close a page session and stop its host process.",
		InputSchema: object(map[string]any{"session": str("Session id from h5_open")}, "session"),
		Handler:     s.h5Close,
		Policy:      policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "webbrain",
		Description: "Drive a page with WebBrain's own page-control scripts (accessibility tree + DOM actions), " +
			"loaded from assets/h5/webbrain when the session was opened with \"webbrain\": true. " +
			"This is the same perception/action stack the WebBrain browser-extension agent uses: " +
			"the page is read as a flat accessibility tree whose ref_ids are valid only against the " +
			"page snapshot that produced them — the most recent tree/interactive/snapshot read — and " +
			"you must re-read after navigation or re-injection. Actions: " +
			"page (title/url/meta), tree (accessibility tree text), interactive (clickable/typeable elements), " +
			"snapshot (page + compact tree in one call), click, type, press, scroll, check, and " +
			"batch (run up to 20 steps — click/type/press/scroll/check/snapshot, or delay — in one page-side " +
			"round trip, with stop_on_error and an optional snapshot_at_end). " +
			"Ref-addressed control actions (click/type/scroll/check with ref_id) are gated by an explicit " +
			"actionability contract before dispatch: click is refused with occluded (covered by an " +
			"overlay/bottom bar/keyboard), not_actionable (display:none, visibility:hidden, zero size, or " +
			"opacity 0), or out_of_viewport (scroll into view first, then fail only if scrolling cannot " +
			"help) instead of hard-clicking; every ref-addressed action is refused with stale_epoch when its " +
			"ref comes from an older snapshot (each snapshot bumps the epoch). Text matching normalizes " +
			"full/half-width and whitespace before comparing. " +
			"Prefer ref_id from the most recent read for precision; coordinates and text matching are fallbacks. " +
			"x/y are viewport (CSS) coordinates, not screenshot pixels（`x/y` 为视口坐标，不是截图像素）— " +
			"see h5_screenshot's caption for the pixel-to-viewport conversion. " +
			"batch is only for several steps on the same screen: after a navigation ref_ids go stale, so " +
			"re-read the tree and split across separate calls.",
		InputSchema: object(map[string]any{
			"session":    str("Session id from h5_open (opened with webbrain: true)"),
			"action":     str("page | tree | interactive | snapshot | click | type | press | scroll | check | batch"),
			"ref_id":     str("ref_id from the most recent tree/interactive/snapshot read — valid only against that page snapshot (each snapshot bumps the ref epoch); re-read after navigation, re-injection, or any newer read (click/type/scroll/check)"),
			"text":       str("Text to type (type) or to click by visible text (click with text_match)"),
			"clear":      boolean("Clear the field before typing (type)"),
			"filter":     str("Tree filter: all | visible | interactive (tree, default all)"),
			"max_depth":  num("Tree depth cap (tree, default 15)"),
			"max_chars":  num("Tree output cap in chars (tree/snapshot, default 30000)"),
			"x":          num("Viewport x (click/scroll)"),
			"y":          num("Viewport y (click/scroll)"),
			"selector":   str("CSS selector to click (click; no :contains()/:has-text())"),
			"text_match": str("exact | contains — how text matches a click target (click, default exact)"),
			"key":        str("Key to press: Escape, Tab, Enter, ArrowUp, ArrowDown, ArrowLeft, ArrowRight, ; (press)"),
			"repeat":     num("Key repeat, 1-3 (press, default 1)"),
			"checked":    boolean("Target checked state (check)"),
			"timeout_ms": num("Action/batch timeout (default 60000)"),
			"steps": array(
				"For action \"batch\": 1-20 ordered steps, run in one page-side round trip. Each step carries the same optional fields as a single action (ref_id/text/clear/filter/max_depth/max_chars/x/y/selector/text_match/key/repeat/checked/timeout_ms) plus its own \"action\"; a delay step is {\"action\":\"delay\",\"milliseconds\":N}.",
				object(map[string]any{
					"action":       str("page|tree|interactive|snapshot|click|type|press|scroll|check|delay"),
					"ref_id":       str("ref_id from the most recent tree/interactive/snapshot read — valid only against that page snapshot; re-read after navigation or re-injection (click/type/scroll/check)"),
					"text":         str("Text to type (type) or to click by visible text (click with text_match)"),
					"clear":        boolean("Clear the field before typing (type)"),
					"filter":       str("Tree filter: all | visible | interactive (tree, default all)"),
					"max_depth":    num("Tree depth cap (tree, default 15)"),
					"max_chars":    num("Tree output cap in chars (tree/snapshot, default 30000)"),
					"x":            num("Viewport x (click/scroll)"),
					"y":            num("Viewport y (click/scroll)"),
					"selector":     str("CSS selector to click (click; no :contains()/:has-text())"),
					"text_match":   str("exact | contains — how text matches a click target (click, default exact)"),
					"key":          str("Key to press: Escape, Tab, Enter, ArrowUp, ArrowDown, ArrowLeft, ArrowRight, ; (press)"),
					"repeat":       num("Key repeat, 1-3 (press, default 1)"),
					"checked":      boolean("Target checked state (check)"),
					"timeout_ms":   num("Step timeout (default 60000)"),
					"milliseconds": num("delay step: in-page wait, 1-10000"),
				}, "action")),
			"stop_on_error":   boolean("For batch: stop at the first failing step and report it (default true)"),
			"snapshot_at_end": boolean("For batch: append a snapshot (page + compact tree) after the steps (default false)"),
		}, "session", "action"),
		Handler: s.webbrainTool,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	s.registerPITools(srv)

	s.registerCatalog(srv)
	return srv, s
}

// registerCatalog adds the read-only surface: live state as resources, and the
// two workflows people actually run (test a page, poke a native library) as
// prompts. Both are optional in MCP, so they are registered after the tools
// and advertised only because they exist.
func (s *Set) registerCatalog(srv *mcp.Server) {
	s.registerNamespaceResources(srv)

	srv.AddResource(mcp.Resource{
		URI:         "runvm://agent/tools",
		Name:        "Tool catalog",
		Description: "Every tool this server exposes, with its input schema, as JSON.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			tools := make([]map[string]any, 0)
			for _, t := range srv.Tools() {
				tools = append(tools, map[string]any{
					"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
				})
			}
			return map[string]any{"tools": tools}, nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/status",
		Name:        "Server status",
		Description: "Backends, limits and live sessions.",
		MimeType:    "application/json",
		Read: func(ctx context.Context) (any, error) {
			return s.status(ctx, nil)
		},
	})

	// Writable resources appear only when the store is configured and a file
	// has been uploaded or written. Each entry reads from disk on demand, so
	// resources/read always reflects the latest overwrite. The URI is the
	// canonical runvm://user/<path>; the legacy runvm://files/<path> form
	// still resolves to the same file in resources/read.
	srv.AddResourceLister(func() []mcp.Resource {
		if s.Resources == nil {
			return nil
		}
		metas, err := s.Resources.List()
		if err != nil {
			return nil
		}
		out := make([]mcp.Resource, 0, len(metas))
		for _, m := range metas {
			if m.Dir {
				// Directories are a file-browser concern, not a readable MCP
				// resource.
				continue
			}
			name := m.Name
			out = append(out, mcp.Resource{
				URI:         namespace.CanonicalURI(namespace.HeadUser, name),
				Name:        "Resource " + name,
				Description: fmt.Sprintf("%d bytes, modified %s", m.Size, m.ModTime.Format(time.RFC3339)),
				MimeType:    m.MimeType,
				Size:        m.Size,
				Read: func(context.Context) (any, error) {
					data, err := s.Resources.Read(name)
					if err != nil {
						return nil, err
					}
					if resources.IsText(data) {
						return string(data), nil
					}
					return data, nil
				},
			})
		}
		return out
	})

	// Business outputs (screenshots and PDFs the server has landed) appear
	// under runvm://resources/, browsable but read-only to the console and the
	// client.
	srv.AddResourceLister(func() []mcp.Resource {
		if s.Artifacts == nil {
			return nil
		}
		metas, err := s.Artifacts.List()
		if err != nil {
			return nil
		}
		out := make([]mcp.Resource, 0, len(metas))
		for _, m := range metas {
			if m.Dir {
				continue
			}
			name := m.Name
			out = append(out, mcp.Resource{
				URI:         namespace.CanonicalURI(namespace.HeadResources, name),
				Name:        "Artifact " + name,
				Description: fmt.Sprintf("%d bytes, modified %s", m.Size, m.ModTime.Format(time.RFC3339)),
				MimeType:    m.MimeType,
				Size:        m.Size,
				Read: func(context.Context) (any, error) {
					data, err := s.Artifacts.Read(name)
					if err != nil {
						return nil, err
					}
					if resources.IsText(data) {
						return string(data), nil
					}
					return data, nil
				},
			})
		}
		return out
	})

	// Screenshots appear in the catalog only after one has been taken.
	srv.AddResourceLister(func() []mcp.Resource {
		out := make([]mcp.Resource, 0)
		for _, id := range s.H5.IDs() {
			sess, ok := s.H5.Get(id)
			if !ok {
				continue
			}
			if _, _, has := sess.LastScreenshot(); !has {
				continue
			}
			sessionID := id
			out = append(out, mcp.Resource{
				URI:         namespace.CanonicalURI(namespace.HeadResources, namespace.SourceScreenshot+"/"+sessionID),
				Name:        "Screenshot " + sessionID,
				Description: "Most recent capture of " + sess.Target(),
				MimeType:    "image/png",
				Read: func(context.Context) (any, error) {
					s, ok := s.H5.Get(sessionID)
					if !ok {
						return nil, fmt.Errorf("screenshot: session %s is gone", sessionID)
					}
					png, _, has := s.LastScreenshot()
					if !has {
						return nil, fmt.Errorf("screenshot: session %s has none", sessionID)
					}
					return png, nil
				},
			})
		}
		return out
	})

	srv.AddResourceLister(func() []mcp.Resource {
		out := make([]mcp.Resource, 0)
		for _, id := range s.H5.IDs() {
			sess, ok := s.H5.Get(id)
			if !ok {
				continue
			}
			if _, has := sess.LastPDF(); !has {
				continue
			}
			sessionID := id
			out = append(out, mcp.Resource{
				URI:         namespace.CanonicalURI(namespace.HeadResources, namespace.SourcePDF+"/"+sessionID),
				Name:        "PDF export " + sessionID,
				Description: "Most recent PDF export of " + sess.Target(),
				MimeType:    "application/pdf",
				Read: func(context.Context) (any, error) {
					s, ok := s.H5.Get(sessionID)
					if !ok {
						return nil, fmt.Errorf("pdf: session %s is gone", sessionID)
					}
					doc, has := s.LastPDF()
					if !has {
						return nil, fmt.Errorf("pdf: session %s has none", sessionID)
					}
					return doc, nil
				},
			})
		}
		return out
	})

	srv.AddPrompt(mcp.Prompt{
		Name:        "smoke-test-page",
		Description: "Drive a real WebKit page: load it, assert on the DOM, capture a screenshot, close.",
		Arguments: []mcp.PromptArgument{
			{Name: "url", Description: "URL or local file path to test", Required: true},
			{Name: "expectation", Description: "What must be true once the page settles"},
		},
		Build: func(args map[string]string) (string, error) {
			url, err := mcp.RequireArg(args, "url")
			if err != nil {
				return "", err
			}
			want := args["expectation"]
			if want == "" {
				want = "the page's main heading or a key element is present"
			}
			return fmt.Sprintf(`Test %s in a real browser with runvm.

1. h5_open with {"target": %q, "visible": true}
2. h5_wait_for until %q is true (use a selector if it is an element)
3. h5_eval to read the state you care about and assert on it
4. h5_screenshot with a path so the run leaves an artifact
5. h5_console to collect any page errors; report them even if the assertions pass
6. h5_close

Report: what loaded, what the assertions saw, any console errors, the screenshot path.`, url, url, want), nil
		},
	})

	srv.AddPrompt(mcp.Prompt{
		Name:        "inspect-native-lib",
		Description: "Load an Android .so in the emulator, list its exports, and call one.",
		Arguments: []mcp.PromptArgument{
			{Name: "so", Description: "Path to the .so", Required: true},
			{Name: "symbol", Description: "Function to call (default: pick a simple one)"},
		},
		Build: func(args map[string]string) (string, error) {
			so, err := mcp.RequireArg(args, "so")
			if err != nil {
				return "", err
			}
			symbol := args["symbol"]
			if symbol == "" {
				symbol = "(pick a small function from the export list)"
			}
			return fmt.Sprintf(`Inspect the native library %s with runvm.

1. android_open with {"so": %q}
2. android_symbols to see what is callable; say how many exports there are
3. android_call %s with plausible arguments; pass {"buffer": n} for out-parameters
4. If a result is surprising, android_hook the symbol to a constant and call it again to
   confirm the call path rather than the implementation
5. android_close

Report: engine, export count, the call you made, the value, and anything that looked wrong.`, so, so, symbol), nil
		},
	})

	srv.AddPrompt(mcp.Prompt{
		Name:        "webbrain-automate",
		Description: "Plan and run a multi-step browser automation task with the webbrain tool (perceive, act, verify).",
		Arguments: []mcp.PromptArgument{
			{Name: "task", Description: "What to accomplish on the page, in plain language", Required: true},
			{Name: "url", Description: "Target URL to open first (optional: use the current h5 session)"},
			{Name: "max_steps", Description: "Act/verify loop cap before reporting; pass a string like \"6\" (default \"6\")"},
		},
		Build: func(args map[string]string) (string, error) {
			task, err := mcp.RequireArg(args, "task")
			if err != nil {
				return "", err
			}
			url := args["url"]
			steps := args["max_steps"]
			if steps == "" {
				steps = "6"
			}
			open := ""
			if url != "" {
				open = fmt.Sprintf("1. Open the page: h5_open with {\"target\": %q, \"webbrain\": true, \"visible\": false}. Keep the returned session id for every later call.\n", url)
			} else {
				open = "1. If no h5 session exists yet, h5_open with {\"webbrain\": true} first; otherwise reuse the open session.\n"
			}
			return fmt.Sprintf(`Complete this browser automation task with runvm's webbrain tool.

Task: %s

%s2. Perceive: webbrain snapshot (or tree with filter "interactive") to learn the page's
   structure and get ref_ids. Each ref_id is valid only against the snapshot that
   produced it. If the page is still loading, h5_wait_for a selector first.
3. Plan in your head: list the concrete actions needed, in order, each addressed by a
   ref_id from the last read (fall back to text/coordinates only when no ref_id fits).
4. Act: webbrain click / type / press / scroll / check. For several steps on the same screen
   (filling a form, consecutive clicks/typing) use action "batch" with its steps so they run in
   one page-side round trip — include a delay step when the page needs a beat between actions.
   After an action that changes the page — and always after navigation or re-injection —
   re-snapshot or re-read the tree before the next action; old ref_ids are invalid, so do not
   reuse them.
5. Verify: check the outcome (page info, a fresh tree read, or h5_eval) before declaring
   success. A failed or missing ref_id means the page changed under you: re-read the tree
   and retry with a fresh id — never guess a ref number.
6. Loop steps 3-5 up to %s times, then report.
7. Close: h5_close the session when done.

Report: what you did at each step (action + ref_id + result), what you verified, and
whether the task is complete. Keep every intermediate read small (max_chars) so the
conversation stays light.`, task, open, steps), nil
		},
	})
}

// recordSession counts one session opened through the open tools. A restored
// session (an h5_open resuming a recorded id) is not counted: it is the same
// session coming back, not a new one.
func (s *Set) recordSession() {
	s.metricsMu.Lock()
	s.metrics.TotalSessions++
	s.metricsMu.Unlock()
}

// recordCall counts one successful tools/call (a handler that returned nil).
func (s *Set) recordCall() {
	s.metricsMu.Lock()
	s.metrics.TotalCalls++
	s.metricsMu.Unlock()
}

// metricsSnapshot returns a copy of the in-memory counters.
func (s *Set) metricsSnapshot() Metrics {
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	return s.metrics
}

// reserved reports whether another session would exceed the configured cap.
// It first sweeps dead h5 sessions, so a page that died quietly does not keep
// holding a slot against the next h5_open.
func (s *Set) reserved() error {
	s.sweepDead()
	lim := s.limits()
	if lim.MaxSessions <= 0 {
		return nil
	}
	if n := s.Android.Len() + s.IOS.Len() + s.H5.Len() + s.Pi.Len(); n >= lim.MaxSessions {
		return fmt.Errorf("session limit reached (%d); close one with android_close/ios_close/h5_close/pi_close or runvm_close_all, "+
			"or raise RUNVM_MAX_SESSIONS — live sessions: %s", lim.MaxSessions, s.sessionSummary())
	}
	return nil
}

// sweepDead removes h5 and pi sessions whose host process has already exited.
// Each removal is guarded by Store.Delete, so a session is released exactly
// once no matter how many sweeps race. It also reaps the zombie process.
func (s *Set) sweepDead() int {
	removed := 0
	for _, id := range s.H5.IDs() {
		sess, ok := s.H5.Get(id)
		if !ok || sess.Alive() {
			continue
		}
		if gone, _ := s.closeH5(id); gone {
			s.recordReclaim("h5", id, "dead")
			removed++
		}
	}
	for _, id := range s.Pi.IDs() {
		sess, ok := s.Pi.Get(id)
		if !ok || sess.Alive() {
			continue
		}
		if gone, _ := s.closePi(id); gone {
			s.recordReclaim("pi", id, "dead")
			removed++
		}
	}
	return removed
}

// closeH5 removes id from the h5 store and stops its host process, exactly
// once. It returns true if this call performed the removal. h5_close, the
// host-exit watcher, the dead-session sweep and runvm_close_all all converge
// here; Store.Delete and Session.Close are each idempotent, so concurrent
// callers cannot double-close.
func (s *Set) closeH5(id string) (bool, error) {
	sess, gone := s.H5.Delete(id)
	if !gone {
		return false, nil
	}
	return true, sess.Close()
}

// watchH5 removes an h5 session as soon as its page host exits, without
// waiting for the next h5_open or the idle reaper to notice.
func (s *Set) watchH5(id string, sess *h5.Session) {
	go func() {
		<-sess.Done()
		if gone, _ := s.closeH5(id); gone {
			s.recordReclaim("h5", id, "dead")
		}
	}()
}

// closePi removes id from the pi store and stops its child process, exactly
// once. pi_close, the exit watcher, the dead-session sweep and
// runvm_close_all all converge here; Store.Delete and Session.Close are each
// idempotent, so concurrent callers cannot double-close.
func (s *Set) closePi(id string) (bool, error) {
	sess, gone := s.Pi.Delete(id)
	if !gone {
		return false, nil
	}
	return true, sess.Close()
}

// watchPi removes a pi session as soon as its child process exits, without
// waiting for the next pi_open or the idle reaper to notice.
func (s *Set) watchPi(id string, sess *pi.Session) {
	go func() {
		<-sess.Done()
		if gone, _ := s.closePi(id); gone {
			s.recordReclaim("pi", id, "dead")
		}
	}()
}

// sessionSummary lists live sessions in a form the model can act on: which
// session IDs exist, and for h5 which target each one holds.
func (s *Set) sessionSummary() string {
	parts := make([]string, 0, s.Android.Len()+s.IOS.Len()+s.H5.Len()+s.Pi.Len())
	parts = append(parts, s.Android.IDs()...)
	parts = append(parts, s.IOS.IDs()...)
	for _, id := range s.H5.IDs() {
		if sess, ok := s.H5.Get(id); ok {
			parts = append(parts, fmt.Sprintf("%s (%s)", id, sess.Target()))
		} else {
			parts = append(parts, id)
		}
	}
	for _, id := range s.Pi.IDs() {
		if sess, ok := s.Pi.Get(id); ok {
			parts = append(parts, fmt.Sprintf("%s (%s)", id, sess.Target()))
		} else {
			parts = append(parts, id)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// maxReclaimed bounds the reclaim history so a long-running server never grows
// it without bound.
const maxReclaimed = 200

// recordReclaim appends one entry to the bounded reclaim history and bumps the
// cumulative reclaim counter (DO-717). The history list is bounded so a
// long-running server never grows it without bound; the counter is monotonic,
// so the "累计回收" KPI keeps counting past the 200-entry cap.
func (s *Set) recordReclaim(backend, id, reason string) {
	s.metricsMu.Lock()
	s.metrics.TotalReclaimed++
	s.metricsMu.Unlock()

	s.reclaimMu.Lock()
	defer s.reclaimMu.Unlock()
	s.reclaimed = append(s.reclaimed, Reclaimed{
		Session: id,
		Backend: backend,
		Reason:  reason,
		At:      time.Now().UTC().Format(time.RFC3339),
	})
	if len(s.reclaimed) > maxReclaimed {
		s.reclaimed = s.reclaimed[len(s.reclaimed)-maxReclaimed:]
	}
}

// reclaimedSnapshot returns a copy of the reclaim history, oldest first.
func (s *Set) reclaimedSnapshot() []Reclaimed {
	s.reclaimMu.Lock()
	defer s.reclaimMu.Unlock()
	out := make([]Reclaimed, len(s.reclaimed))
	copy(out, s.reclaimed)
	return out
}

// h5Details renders each h5 session with enough to decide whether to close it:
// target, last_used, and whether the host process is still alive.
func (s *Set) h5Details() []map[string]any {
	ids := s.H5.IDs()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		sess, ok := s.H5.Get(id)
		if !ok {
			continue
		}
		state := "alive"
		if !sess.Alive() {
			state = "dead"
		}
		out = append(out, map[string]any{
			"session":   id,
			"target":    sess.Target(),
			"last_used": sess.LastUsed().UTC().Format(time.RFC3339),
			"state":     state,
			"profile":   sess.Profile(),
			"ephemeral": sess.Ephemeral(),
		})
	}
	return out
}

// piDetails renders each pi session with enough to decide whether to close it:
// its worktree target, model, last_used, and whether the child is still alive.
func (s *Set) piDetails() []map[string]any {
	ids := s.Pi.IDs()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		sess, ok := s.Pi.Get(id)
		if !ok {
			continue
		}
		state := "alive"
		if !sess.Alive() {
			state = "dead"
		}
		out = append(out, map[string]any{
			"session":   id,
			"target":    sess.Target(),
			"model":     sess.Model(),
			"name":      sess.Name(),
			"last_used": sess.LastUsed().UTC().Format(time.RFC3339),
			"state":     state,
		})
	}
	return out
}

// StartReaper closes sessions left idle for longer than the configured
// timeout. A model that forgets to close a page or an emulator should cost a
// timer, not a leak, in a server that stays up for days.
func (s *Set) StartReaper(ctx context.Context) {
	idle := s.limits().IdleTimeout
	if idle <= 0 {
		return
	}
	interval := idle / 2
	if interval < time.Second {
		interval = time.Second
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.reap(now)
			}
		}
	}()
}

// reap closes sessions idle past the cutoff and reports how many it closed.
func (s *Set) reap(now time.Time) int {
	idle := s.limits().IdleTimeout
	if idle <= 0 {
		return 0
	}
	cutoff := now.Add(-idle)
	closed := 0
	for _, id := range s.Android.IDs() {
		sess, ok := s.Android.Get(id)
		if !ok || !sess.LastUsed().Before(cutoff) {
			continue
		}
		if _, gone := s.Android.Delete(id); gone {
			_ = sess.Close()
			s.recordReclaim("android", id, "idle")
			closed++
		}
	}
	for _, id := range s.IOS.IDs() {
		sess, ok := s.IOS.Get(id)
		if !ok || !sess.LastUsed().Before(cutoff) {
			continue
		}
		if _, gone := s.IOS.Delete(id); gone {
			_ = sess.Close()
			s.recordReclaim("ios", id, "idle")
			closed++
		}
	}
	for _, id := range s.H5.IDs() {
		sess, ok := s.H5.Get(id)
		if !ok || !sess.LastUsed().Before(cutoff) {
			continue
		}
		if gone, _ := s.closeH5(id); gone {
			s.recordReclaim("h5", id, "idle")
			closed++
		}
	}
	for _, id := range s.Pi.IDs() {
		sess, ok := s.Pi.Get(id)
		if !ok || !sess.LastUsed().Before(cutoff) {
			continue
		}
		if gone, _ := s.closePi(id); gone {
			s.recordReclaim("pi", id, "idle")
			closed++
		}
	}
	return closed
}

// CloseAll releases every live session; call it when the whole set is being
// torn down for good, ledger included (a full close is a full release).
func (s *Set) CloseAll() {
	for _, a := range s.Android.CloseAll() {
		_ = a.Close()
	}
	for _, i := range s.IOS.CloseAll() {
		_ = i.Close()
	}
	for _, w := range s.H5.CloseAll() {
		_ = w.Close()
	}
	for _, p := range s.Pi.CloseAll() {
		_ = p.Close()
	}
}

// Shutdown releases every live session because this process is going away.
//
// It is deliberately not CloseAll. Closing a session must not erase its record:
// the ledger keeps the last snapshot of what was live, so the next process can
// report those sessions as stale — with the reason and the arguments that would
// bring one back — and seed its id counters past them. Saving an empty ledger
// here (the old behaviour) made every record vanish on a graceful restart and
// handed the same ids out again, so a `docker restart` looked like the sessions
// had never existed while a `kill -9` preserved them.
func (s *Set) Shutdown() {
	s.persistMu.Lock()
	s.shuttingDown = true
	s.persistMu.Unlock()
	s.CloseAll()
}

// Status reports the live backend and session snapshot, the same data the
// runvm_status tool returns. The HTTP console calls this for its status pane,
// so the console view and the MCP tool can never drift apart.
func (s *Set) Status() (map[string]any, error) {
	v, err := s.status(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

// closeAll is the runvm_close_all handler: it closes every session in the
// selected backends and reports the released IDs.
func (s *Set) closeAll(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Backends []string `json:"backends"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	doAndroid, doIOS, doH5, doPi := false, false, false, false
	if len(a.Backends) == 0 {
		doAndroid, doIOS, doH5, doPi = true, true, true, true
	}
	for _, b := range a.Backends {
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "android":
			doAndroid = true
		case "ios":
			doIOS = true
		case "h5":
			doH5 = true
		case "pi":
			doPi = true
		default:
			return nil, fmt.Errorf("runvm_close_all: unknown backend %q (android|ios|h5|pi)", b)
		}
	}

	closed := make([]string, 0)
	if doAndroid {
		for _, id := range s.Android.IDs() {
			if sess, gone := s.Android.Delete(id); gone {
				_ = sess.Close()
				s.recordReclaim("android", id, "close_all")
				closed = append(closed, id)
			}
		}
	}
	if doIOS {
		for _, id := range s.IOS.IDs() {
			if sess, gone := s.IOS.Delete(id); gone {
				_ = sess.Close()
				s.recordReclaim("ios", id, "close_all")
				closed = append(closed, id)
			}
		}
	}
	if doH5 {
		for _, id := range s.H5.IDs() {
			if gone, _ := s.closeH5(id); gone {
				s.recordReclaim("h5", id, "close_all")
				closed = append(closed, id)
			}
		}
	}
	if doPi {
		for _, id := range s.Pi.IDs() {
			if gone, _ := s.closePi(id); gone {
				s.recordReclaim("pi", id, "close_all")
				closed = append(closed, id)
			}
		}
	}
	return map[string]any{"closed": closed, "count": len(closed)}, nil
}

// CloseSession closes one live session identified by backend + id, exactly
// once, and records it in the reclaim history with the given reason. It reuses
// the same teardown the close tools and runvm_close_all converge on, so a
// concurrent close (idle reaper, dead sweep, watcher, or another console
// click) cannot double-close: Store.Delete is idempotent and the loser simply
// reports the session as gone. Backend is matched case-insensitively.
func (s *Set) CloseSession(backend, id, reason string) error {
	if reason == "" {
		reason = "console"
	}
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "android":
		sess, gone := s.Android.Delete(id)
		if !gone {
			return fmt.Errorf("android_close: unknown session %q", id)
		}
		if err := sess.Close(); err != nil {
			return fmt.Errorf("android_close: %w", err)
		}
		s.recordReclaim("android", id, reason)
		return nil
	case "ios":
		sess, gone := s.IOS.Delete(id)
		if !gone {
			return fmt.Errorf("ios_close: unknown session %q", id)
		}
		if err := sess.Close(); err != nil {
			return fmt.Errorf("ios_close: %w", err)
		}
		s.recordReclaim("ios", id, reason)
		return nil
	case "h5":
		gone, err := s.closeH5(id)
		if err != nil {
			return fmt.Errorf("h5_close: %w", err)
		}
		if !gone {
			return fmt.Errorf("h5_close: unknown session %q", id)
		}
		s.recordReclaim("h5", id, reason)
		return nil
	case "pi":
		gone, err := s.closePi(id)
		if err != nil {
			return fmt.Errorf("pi_close: %w", err)
		}
		if !gone {
			return fmt.Errorf("pi_close: unknown session %q", id)
		}
		s.recordReclaim("pi", id, reason)
		return nil
	default:
		return fmt.Errorf("unknown backend %q (android|ios|h5|pi)", backend)
	}
}

func (s *Set) status(context.Context, json.RawMessage) (any, error) {
	assets := android.AssetsDir()
	lim := s.limits()
	return map[string]any{
		"version": s.Version,
		"go":      runtime.Version(),
		"os":      runtime.GOOS,
		"arch":    runtime.GOARCH,
		"android": map[string]any{
			"sessions":  s.Android.Len(),
			"assets":    assets,
			"assets_ok": android.AssetsPresent(assets),
		},
		"ios": map[string]any{
			"sessions": s.IOS.Len(),
			"scope":    "macho arm64 dylibs; no JNI, no bionic, no libSystem",
		},
		"h5": map[string]any{
			"sessions": s.H5.Len(),
		},
		"pi": map[string]any{
			"sessions": s.Pi.Len(),
		},
		"limits": map[string]any{
			"max_sessions": lim.MaxSessions,
			"idle_timeout": lim.IdleTimeout.String(),
		},
		"sessions": map[string]any{
			"android": s.androidDetails(),
			"ios":     s.iosDetails(),
			"h5":      s.h5Details(),
			"pi":      s.piDetails(),
		},
		"reclaimed":   s.reclaimedSnapshot(),
		"monitor":     s.monitorData(),
		"persistence": s.persistenceStatus(),
		"policy":      s.policyStatus(),
	}, nil
}

// policyStatus reports the approval/capability gate's current state, so a
// deployment can confirm the conservative default is live and see the switches
// a call is judged against. It is omitted (null) when no gate is installed.
func (s *Set) policyStatus() map[string]any {
	if s.Policy == nil {
		return nil
	}
	cfg := s.Policy.Config()
	out := map[string]any{
		"enabled": true,
		"file":    s.Policy.Path(),
		"default": cfg.Default,
		"agent":   s.PolicyAgent,
		"env":     s.PolicyEnv,
		"axes": map[string]any{
			"shell":       cfg.AllowShell,
			"upload":      cfg.AllowUpload,
			"credentials": cfg.AllowCredentials,
		},
		"rules_count":  len(cfg.Rules),
		"grants_count": len(cfg.Grants),
	}
	if s.Policy.Path() == "" {
		out["file"] = "env defaults only"
	}
	if err := s.Policy.LoadError(); err != nil {
		out["load_error"] = err.Error()
	}
	return out
}

// upload implements the runvm_upload tool: copy a local file into the writable
// resource store.
func (s *Set) upload(_ context.Context, args json.RawMessage) (any, error) {
	if s.Resources == nil {
		return nil, fmt.Errorf("resource store is not configured; set RUNVM_RESOURCES_DIR and restart")
	}
	var p struct {
		Path   string `json:"path"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("runvm_upload: %v", err)
	}
	if p.Path == "" {
		return nil, fmt.Errorf("runvm_upload: missing required argument %q", "path")
	}
	m, err := s.Resources.Upload(p.Path, p.Target)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"uri":    m.URI,
		"bytes":  m.Size,
		"sha256": m.Sha256,
		"name":   m.Name,
	}, nil
}

// write implements the runvm_write tool: store text or base64 binary content
// under a writable resource URI.
func (s *Set) write(_ context.Context, args json.RawMessage) (any, error) {
	if s.Resources == nil {
		return nil, fmt.Errorf("resource store is not configured; set RUNVM_RESOURCES_DIR and restart")
	}
	var p struct {
		Target  string  `json:"target"`
		Content *string `json:"content"`
		Base64  *string `json:"base64"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("runvm_write: %v", err)
	}
	if p.Target == "" {
		return nil, fmt.Errorf("runvm_write: missing required argument %q", "target")
	}
	if p.Content != nil && p.Base64 != nil {
		return nil, fmt.Errorf("runvm_write: content and base64 are mutually exclusive")
	}
	var data []byte
	if p.Content != nil {
		data = []byte(*p.Content)
	} else if p.Base64 != nil {
		dec, err := base64.StdEncoding.DecodeString(*p.Base64)
		if err != nil {
			return nil, fmt.Errorf("runvm_write: bad base64: %v", err)
		}
		data = dec
	} else {
		return nil, fmt.Errorf("runvm_write: provide exactly one of %q or %q", "content", "base64")
	}
	m, err := s.Resources.Write(p.Target, data)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"uri":    m.URI,
		"bytes":  m.Size,
		"sha256": m.Sha256,
		"name":   m.Name,
	}, nil
}

// AndroidOpenArgs is the argument shape of android_open.
type AndroidOpenArgs struct {
	SO      string `json:"so"`
	Engine  string `json:"engine"`
	DEX     string `json:"dex"`
	Pool    int    `json:"pool"`
	MaxUses int64  `json:"max_uses"`
}

func (s *Set) androidDetails() []map[string]any {
	ids := s.Android.IDs()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		sess, ok := s.Android.Get(id)
		if !ok {
			continue
		}
		st := sess.Stats()
		entry := map[string]any{
			"session":   id,
			"target":    sess.Path(),
			"engine":    sess.Engine(),
			"pool":      sess.PoolSize(),
			"last_used": sess.LastUsed().UTC().Format(time.RFC3339),
			"engines": map[string]any{
				"in_use":  st.InUse,
				"idle":    st.Idle,
				"created": sess.EnginesCreated(),
			},
		}
		if hooks := sess.Hooks(); len(hooks) > 0 {
			entry["hooks"] = hooks
		}
		out = append(out, entry)
	}
	return out
}

// iosDetails renders each ios session with the fields the sessions page detail
// panel needs: the dylib path (target), the engine backend, and the engine
// pool counters, mirroring androidDetails so the two native backends stay
// symmetric in the console.
func (s *Set) iosDetails() []map[string]any {
	ids := s.IOS.IDs()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		sess, ok := s.IOS.Get(id)
		if !ok {
			continue
		}
		st := sess.Stats()
		out = append(out, map[string]any{
			"session":   id,
			"target":    sess.Path(),
			"engine":    sess.Engine(),
			"pool":      sess.PoolSize(),
			"last_used": sess.LastUsed().UTC().Format(time.RFC3339),
			"engines": map[string]any{
				"in_use":  st.InUse,
				"idle":    st.Idle,
				"created": sess.EnginesCreated(),
			},
		})
	}
	return out
}

func (s *Set) androidOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var a AndroidOpenArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	// The container format decides the personality, not the extension or the
	// caller's intent: a Mach-O dylib handed to android_open would otherwise
	// be fed the bionic sysroot and a JNI table it cannot use.
	if ios.IsMachO(a.SO) {
		return s.iosOpen(ctx, raw)
	}
	if a.Engine == "" {
		a.Engine = os.Getenv("RUNVM_ENGINE")
	}
	if err := s.reserved(); err != nil {
		return nil, fmt.Errorf("android_open: %w", err)
	}
	info, infoErr := android.Describe(a.SO)
	exports, exportsErr := android.Exports(a.SO)

	mcp.Notify(ctx, 0.1, "android_open: reading library")
	sess, err := android.Open(a.SO, android.OpenOptions{
		Engine:  a.Engine,
		DEX:     a.DEX,
		Pool:    a.Pool,
		MaxUses: a.MaxUses,
	})
	if err != nil {
		return nil, err
	}
	mcp.Notify(ctx, 0.9, fmt.Sprintf("android_open: %d engine(s) ready", sess.PoolSize()))
	id := s.Android.Add(sess)
	s.recordSession()

	out := map[string]any{
		"session": id,
		"path":    a.SO,
		"engine":  sess.Engine(),
		"pool":    sess.PoolSize(),
	}
	if infoErr == nil {
		out["arch"] = info.Arch
		out["kind"] = info.Kind
		out["bytes"] = info.Bytes
	}
	if exportsErr == nil {
		out["export_count"] = len(exports)
		out["exports_preview"] = preview(exports, 10)
	}
	return out, nil
}

func (s *Set) androidSymbols(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Filter  string `json:"filter"`
		Limit   int    `json:"limit"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.androidSession(a.Session)
	if err != nil {
		return nil, err
	}
	sess.Touch()
	all, err := android.Exports(sess.Path())
	if err != nil {
		return nil, fmt.Errorf("android_symbols: %w", err)
	}
	matched := android.SymbolFilter(all, a.Filter)
	limit := a.Limit
	if limit <= 0 {
		limit = 200
	}
	out := map[string]any{"total": len(matched), "symbols": preview(matched, limit)}
	if len(matched) > limit {
		out["truncated"] = true
	}
	return out, nil
}

func (s *Set) androidCall(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Symbol  string `json:"symbol"`
		Args    []any  `json:"args"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.androidSession(a.Session)
	if err != nil {
		return nil, err
	}
	args, err := android.ParseArgs(a.Args)
	if err != nil {
		return nil, fmt.Errorf("android_call: %w", err)
	}
	res, err := sess.Call(ctx, a.Symbol, args)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"symbol": a.Symbol,
		"value":  res.Value,
		"hex":    android.Hex(res.Value),
		"i32":    int32(uint32(res.Value)),
	}
	if len(res.Buffers) > 0 {
		out["buffers"] = res.Buffers
	}
	return out, nil
}

type iosOpenArgs struct {
	Dylib   string `json:"dylib"`
	SO      string `json:"so"` // android_open forwards its "so" here on a Mach-O input
	Engine  string `json:"engine"`
	Pool    int    `json:"pool"`
	MaxUses int64  `json:"max_uses"`
}

func (a *iosOpenArgs) path() string {
	if a.Dylib != "" {
		return a.Dylib
	}
	return a.SO
}

// iosOpen is also the iOS branch of android_open: the container format decides
// the personality, so a Mach-O input never reaches the bionic path.
func (s *Set) iosOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var a iosOpenArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.path() == "" {
		return nil, errors.New("dylib: required")
	}
	if !ios.IsMachO(a.path()) {
		return nil, fmt.Errorf("ios_open: %s is not a Mach-O dylib (ELF .so files go to android_open)", a.path())
	}
	if err := s.reserved(); err != nil {
		return nil, err
	}

	mcp.Notify(ctx, 50, "booting the Darwin personality: no bionic sysroot, no JNI")
	sess, err := ios.Open(a.path(), ios.OpenOptions{Engine: a.Engine, Pool: a.Pool, MaxUses: a.MaxUses})
	if err != nil {
		// golem refuses lazy/weak bind streams outright. The build flag that
		// avoids them is not obvious from the error alone, so say it here.
		if strings.Contains(err.Error(), "lazy/weak bind") {
			return nil, fmt.Errorf("%w (build the dylib with -Wl,-bind_at_load)", err)
		}
		return nil, err
	}
	sessID := s.IOS.Add(sess)
	s.recordSession()
	// A parse failure must not be indistinguishable from "this dylib has none".
	// The session booted either way, so the errors are reported as fields and
	// the rest of the result is still usable.
	exports, exportsErr := ios.Exports(a.path())
	imports, importsErr := ios.Imports(a.path())
	libs, libsErr := ios.Libraries(a.path())
	mcp.Notify(ctx, 90, "ready: call ios_call")

	// The shape is the iOS one whatever door was used; android_open's caller
	// only needs the session id to know which tool family to use next.
	out := map[string]any{
		"session":         sessID,
		"arch":            "arm64",
		"kind":            "macho-dylib",
		"assets_present":  false,
		"symbols":         len(exports),
		"imports":         imports,
		"jni_on_load":     nil,
		"init_array":      nil,
		"system_libs":     libs,
		"engine":          sess.Engine(),
		"pool_size":       sess.PoolSize(),
		"engines_created": sess.EnginesCreated(),
	}
	if len(exports) > 50 {
		out["exports"] = exports[:50]
		out["exports_truncated"] = true
	} else {
		out["exports"] = exports
		out["exports_truncated"] = false
	}
	if a.SO != "" {
		// android_open reached here: say which door it took, because the caller
		// asked for an Android library and got an iOS session.
		out["routed_to"] = "ios"
		out["note"] = "Mach-O input: opened with ios_open semantics (no JNI, no bionic); use ios_* tools"
	}
	addErrors(out, map[string]error{
		"exports_error":     exportsErr,
		"imports_error":     importsErr,
		"system_libs_error": libsErr,
	})
	// A failed read must not render as null: the lists stay empty and the
	// matching *_error field says which one could not be read.
	out["exports"] = emptyIfNil(exports)
	out["imports"] = emptyIfNil(imports)
	out["system_libs"] = emptyIfNil(libs)
	return out, nil
}

// addErrors puts the non-nil ones into out. Fields are omitted rather than set
// to null so a reader can tell "read, and there were none" from "not read".
func addErrors(out map[string]any, errs map[string]error) {
	for field, err := range errs {
		if err != nil {
			out[field] = err.Error()
		}
	}
}

// emptyIfNil renders an unread list as [] rather than null, so the field keeps
// its type whether or not the read succeeded.
func emptyIfNil(names []string) []string {
	if names == nil {
		return []string{}
	}
	return names
}

func (s *Set) iosSymbols(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Filter  string `json:"filter"`
		Limit   int    `json:"limit"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 200
	}
	sess, err := s.iosSession(a.Session)
	if err != nil {
		return nil, err
	}
	sess.Touch()
	path := sess.Path()
	all, err := ios.Exports(path)
	if err != nil {
		return nil, err
	}
	names := ios.SymbolFilter(all, a.Filter)
	shown := names
	truncated := false
	if len(shown) > a.Limit {
		shown = shown[:a.Limit]
		truncated = true
	}
	imports, impErr := ios.Imports(path)
	out := map[string]any{
		"session":   a.Session,
		"exports":   shown,
		"matched":   len(names),
		"total":     len(all),
		"truncated": truncated,
		"imports":   emptyIfNil(imports),
	}
	addErrors(out, map[string]error{"imports_error": impErr})
	return out, nil
}

func (s *Set) iosImports(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.iosSession(a.Session)
	if err != nil {
		return nil, err
	}
	sess.Touch()
	imports, err := ios.Imports(sess.Path())
	if err != nil {
		return nil, err
	}
	libs, libsErr := ios.Libraries(sess.Path())
	out := map[string]any{
		"session":     a.Session,
		"imports":     imports,
		"count":       len(imports),
		"system_libs": libs,
		"note": "none of these have an implementation: calling one directly errors, and a call " +
			"the dylib makes to one internally gets golem's stub value 0",
	}
	addErrors(out, map[string]error{"system_libs_error": libsErr})
	return out, nil
}

func (s *Set) iosCall(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Symbol  string `json:"symbol"`
		Args    []any  `json:"args"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.iosSession(a.Session)
	if err != nil {
		return nil, err
	}
	args, err := ios.ParseArgs(a.Args)
	if err != nil {
		return nil, fmt.Errorf("ios_call: %w", err)
	}
	res, err := sess.Call(ctx, a.Symbol, args)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"symbol": a.Symbol,
		"value":  res.Value,
		"signed": int64(res.Value),
		"i32":    int32(uint32(res.Value)),
		"hex":    ios.Hex(res.Value),
	}
	if res.Buffers != nil {
		out["buffers"] = res.Buffers
	}
	return out, nil
}

func (s *Set) iosClose(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.iosSession(a.Session)
	if err != nil {
		return nil, err
	}
	if _, gone := s.IOS.Delete(a.Session); gone {
		_ = sess.Close()
	}
	return map[string]any{"closed": a.Session, "was": sess.Path()}, nil
}

// iosSession resolves an ios session id.
func (s *Set) iosSession(id string) (*ios.Session, error) {
	sess, ok := s.IOS.Get(id)
	if !ok {
		return nil, fmt.Errorf("ios session %q not found (open one with ios_open, or check android_open routed a Mach-O file here)", id)
	}
	return sess, nil
}

func (s *Set) androidHook(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string  `json:"session"`
		Symbol  string  `json:"symbol"`
		Returns float64 `json:"returns"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.androidSession(a.Session)
	if err != nil {
		return nil, err
	}
	if a.Returns < 0 || a.Returns != float64(uint64(a.Returns)) {
		return nil, fmt.Errorf("android_hook: returns must be a non-negative integer")
	}
	if err := sess.Hook(a.Symbol, uint64(a.Returns)); err != nil {
		return nil, err
	}
	return map[string]any{"hooked": a.Symbol, "returns": uint64(a.Returns), "hooks": sess.Hooks()}, nil
}

func (s *Set) androidJavaStub(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Class   string `json:"class"`
		Method  string `json:"method"`
		Returns any    `json:"returns"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.androidSession(a.Session)
	if err != nil {
		return nil, err
	}
	st, err := sess.JavaStub(a.Class, a.Method, a.Returns)
	if err != nil {
		return nil, fmt.Errorf("android_java_stub: %w", err)
	}
	return map[string]any{"stub": st.Class + "->" + st.Method, "returns": st.String()}, nil
}

func (s *Set) androidJavaStubs(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.androidSession(a.Session)
	if err != nil {
		return nil, err
	}
	sess.Touch()
	return map[string]any{"stubs": sess.JavaStubs()}, nil
}

func (s *Set) androidClose(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, ok := s.Android.Delete(a.Session)
	if !ok {
		return nil, fmt.Errorf("android_close: unknown session %q", a.Session)
	}
	if err := sess.Close(); err != nil {
		return nil, fmt.Errorf("android_close: %w", err)
	}
	return map[string]any{"closed": a.Session}, nil
}

func (s *Set) androidSession(id string) (*android.Session, error) {
	sess, ok := s.Android.Get(id)
	if !ok {
		return nil, fmt.Errorf("unknown android session %q (open one with android_open)", id)
	}
	return sess, nil
}

func (s *Set) h5Open(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Target    string            `json:"target"`
		Env       map[string]string `json:"env"`
		Ephemeral *bool             `json:"ephemeral"`
		Profile   string            `json:"profile"`
		Visible   *bool             `json:"visible"`
		Webbrain  *bool             `json:"webbrain"`
		Width     int               `json:"width"`
		Height    int               `json:"height"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := s.reserved(); err != nil {
		return nil, fmt.Errorf("h5_open: %w", err)
	}
	ephemeral := true
	if a.Ephemeral != nil {
		ephemeral = *a.Ephemeral
	}
	profile := strings.TrimSpace(a.Profile)
	profileIgnored := false
	if profile != "" && ephemeral {
		// The caller named a profile and also asked for an in-memory page. The
		// explicit ephemeral wins — a profile must never be written behind the
		// caller's back — and the result says the name was dropped instead of
		// pretending the page is persistent.
		profile, profileIgnored = "", true
	}
	if profile == "" && !ephemeral {
		profile = s.defaultProfile()
	}
	if profile != "" && s.Persist == nil {
		return nil, fmt.Errorf("h5_open: profile %q needs persistent storage, which is unavailable: %s", profile, s.persistReason())
	}
	if profile != "" {
		// Validate before booting a browser: a bad name must not cost a process.
		if _, err := persist.ProfileDir(s.Persist.Dir(), profile); err != nil {
			return nil, fmt.Errorf("h5_open: %w", err)
		}
	}
	resume := ""
	if profile != "" {
		resume = s.Persist.ResumeID(profile)
	}
	sess, err := h5.Open(a.Target, h5.OpenOptions{
		Env:       a.Env,
		Ephemeral: ephemeral,
		Visible:   a.Visible != nil && *a.Visible,
		Width:     a.Width,
		Height:    a.Height,
		Profile:   profile,
		DataDir:   s.persistDataDir(),
		OnProgress: func(p float64, msg string) {
			mcp.Notify(ctx, p, "h5_open: "+msg)
		},
	})
	if err != nil {
		return nil, err
	}
	// Reusing the recorded id lets a model that still holds "h5-2" keep using
	// it after a restart. If the id is somehow live already, AddID refuses and
	// the session gets a fresh one instead of overwriting a running page.
	id := ""
	if resume != "" && s.H5.AddID(resume, sess) {
		id = resume
	}
	if id == "" {
		id = s.H5.Add(sess)
		s.recordSession()
	}
	s.watchH5(id, sess)
	if a.Webbrain != nil && *a.Webbrain {
		mcp.Notify(ctx, 0.8, "h5_open: injecting webbrain page scripts")
		if err := h5.InjectWebbrain(ctx, sess); err != nil {
			_ = sess.Close()
			s.H5.Delete(id)
			return nil, fmt.Errorf("h5_open: webbrain: %w", err)
		}
		mcp.Notify(ctx, 0.95, "h5_open: webbrain ready")
	}
	out := map[string]any{
		"session":   id,
		"target":    sess.Target(),
		"webbrain":  a.Webbrain != nil && *a.Webbrain,
		"ephemeral": ephemeral,
		"profile":   profile,
		"restored":  resume != "" && id == resume,
	}
	if profileIgnored {
		out["profile_ignored"] = "ephemeral" // the profile name was dropped on purpose
	}
	if profile != "" {
		out["data_dir"] = s.persistDataDir()
	}
	return out, nil
}

// persistDataDir is the data directory the page host writes its profile to, or
// "" when persistence is off (the caller has already rejected a profile then).
func (s *Set) persistDataDir() string {
	if s.Persist == nil {
		return ""
	}
	return s.Persist.Dir()
}

func (s *Set) h5Eval(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session   string `json:"session"`
		JS        string `json:"js"`
		TimeoutMS int    `json:"timeout_ms"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	result, err := sess.Eval(ctx, a.JS, time.Duration(a.TimeoutMS)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	return map[string]any{"result": result}, nil
}

func (s *Set) h5Console(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Clear   *bool  `json:"clear"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	clear := true
	if a.Clear != nil {
		clear = *a.Clear
	}
	lines := sess.Console(clear)
	return map[string]any{"count": len(lines), "lines": lines}, nil
}

// pollEnvelope evaluates the predicate inside try/catch and returns a stable
// JSON string, so a throw mid-poll is reported instead of surfacing as a
// transport error.
const pollEnvelope = `(function () {
  try {
    var v = (%s);
    return JSON.stringify({ok: !!v, v: v === undefined ? null : v});
  } catch (e) {
    return JSON.stringify({ok: false, error: String(e)});
  }
})()`

// unwrapJSONString undoes webframe's formatting: a string result comes back
// JSON-quoted (e.g. "\"{\\\"ok\\\":true}\"").
func unwrapJSONString(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if unq, err := strconv.Unquote(s); err == nil {
			return unq
		}
	}
	return s
}

func (s *Set) h5WaitFor(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session    string `json:"session"`
		Expression string `json:"expression"`
		Selector   string `json:"selector"`
		TimeoutMS  int    `json:"timeout_ms"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	expr := a.Expression
	if expr == "" && a.Selector != "" {
		sel, _ := json.Marshal(a.Selector)
		expr = "document.querySelector(" + string(sel) + ")"
	}
	if expr == "" {
		return nil, fmt.Errorf("h5_wait_for: give an expression or a selector")
	}

	timeout := time.Duration(a.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	deadline := time.Now().Add(timeout)
	script := fmt.Sprintf(pollEnvelope, expr)

	last := "undefined"
	start := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, evalErr := sess.Eval(ctx, script, 10*time.Second)
		if evalErr != nil {
			return nil, fmt.Errorf("h5_wait_for: %w", evalErr)
		}
		var envelope struct {
			OK    bool            `json:"ok"`
			V     json.RawMessage `json:"v"`
			Error string          `json:"error"`
		}
		if err := json.Unmarshal([]byte(unwrapJSONString(raw)), &envelope); err != nil {
			return nil, fmt.Errorf("h5_wait_for: unreadable poll result %q", raw)
		}
		if envelope.OK {
			return map[string]any{
				"matched":   true,
				"value":     json.RawMessage(envelope.V),
				"waited_ms": time.Since(start).Milliseconds(),
			}, nil
		}
		if envelope.Error != "" {
			last = envelope.Error
		} else if len(envelope.V) > 0 {
			last = string(envelope.V)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("h5_wait_for: timed out after %s waiting for %s (last value: %s)",
				timeout, expr, last)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Set) h5PDF(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Path    string `json:"path"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	doc, vector, err := sess.PDF()
	if err != nil {
		return nil, err
	}
	path := a.Path
	if path == "" {
		path = fmt.Sprintf("%s.pdf", slug(sess.Target()))
	}
	if err := os.WriteFile(path, doc, 0o644); err != nil {
		return nil, fmt.Errorf("h5_pdf: write %q: %w", path, err)
	}
	s.landArtifact(namespace.SourcePDF, a.Session, "pdf", doc)
	note := "raster PDF: the page was captured and embedded, not printed (no print API on this platform yet)"
	if vector {
		note = "vector PDF: printed by the WebView; text is selectable and the whole page is included"
	}
	return map[string]any{
		"pdf":    path,
		"bytes":  len(doc),
		"vector": vector,
		"note":   note,
	}, nil
}

// slug turns a URL or path into something safe to use as a file name.
func slug(target string) string {
	if i := strings.LastIndexAny(target, "/\\"); i >= 0 && i+1 < len(target) {
		target = target[i+1:]
	}
	target = strings.TrimSuffix(target, ".html")
	var b strings.Builder
	for _, r := range target {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "page"
	}
	return out
}

func (s *Set) h5Screenshot(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Path    string `json:"path"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	png, err := sess.Screenshot()
	if err != nil {
		return nil, err
	}
	sess.SetLastScreenshot(png)
	s.landArtifact(namespace.SourceScreenshot, a.Session, "png", png)
	caption := fmt.Sprintf("%s — %d bytes PNG", sess.Target(), len(png))
	if a.Path != "" {
		if err := os.WriteFile(a.Path, png, 0o644); err != nil {
			return nil, fmt.Errorf("h5_screenshot: write %q: %w", a.Path, err)
		}
		caption = fmt.Sprintf("%s — saved to %s (%d bytes)", sess.Target(), a.Path, len(png))
	}
	// The caption's job is to make the returned pixels self-explaining: how big
	// they are and how they map back to the viewport coordinates webbrain uses.
	// Neither read is a capture step, so a failure here never hides the image;
	// it only leaves the old byte-size caption (or says the viewport was
	// unreadable) instead of inventing a ratio.
	if imgW, imgH, err := pngSize(png); err == nil {
		if vm, err := s.h5Viewport(ctx, sess); err == nil {
			caption += "；" + screenshotMapping(imgW, imgH, vm.CSSW, vm.CSSH, vm.DPR, 0, 0)
		} else {
			caption += "；" + fmt.Sprintf("截图 %dx%d 像素，视口尺寸读取失败，无法给出坐标换算", imgW, imgH)
		}
	}
	return mcp.Image{MimeType: "image/png", Data: png, Caption: caption}, nil
}

// viewportMetrics is what the page reports about its own size, read once so the
// screenshot caption can state the pixel-to-viewport mapping.
type viewportMetrics struct {
	CSSW, CSSH int
	DPR        float64
}

// h5Viewport asks the page for its viewport size and device pixel ratio. The
// read goes through the same eval channel every other h5 tool uses, so it adds
// no new capture path.
func (s *Set) h5Viewport(ctx context.Context, sess *h5.Session) (viewportMetrics, error) {
	const js = `JSON.stringify({w: window.innerWidth, h: window.innerHeight, dpr: window.devicePixelRatio})`
	raw, err := sess.Eval(ctx, js, 2*time.Second)
	if err != nil {
		return viewportMetrics{}, fmt.Errorf("h5_screenshot: read viewport: %w", err)
	}
	var vm struct {
		W   int     `json:"w"`
		H   int     `json:"h"`
		DPR float64 `json:"dpr"`
	}
	if err := json.Unmarshal([]byte(unwrapJSONString(raw)), &vm); err != nil {
		return viewportMetrics{}, fmt.Errorf("h5_screenshot: unreadable viewport %q", raw)
	}
	if vm.W <= 0 || vm.H <= 0 {
		return viewportMetrics{}, fmt.Errorf("h5_screenshot: page reported zero viewport %dx%d", vm.W, vm.H)
	}
	return viewportMetrics{CSSW: vm.W, CSSH: vm.H, DPR: vm.DPR}, nil
}

// pngSize reads the width and height straight from the PNG IHDR chunk, without
// decoding any pixels.
func pngSize(png []byte) (w, h int, err error) {
	const sig = "\x89PNG\r\n\x1a\n"
	// signature(8) + length(4) + "IHDR"(4) + width(4) + height(4)
	if len(png) < 24 || string(png[:8]) != sig {
		return 0, 0, fmt.Errorf("h5_screenshot: not a PNG (or too short for an IHDR)")
	}
	w = int(binary.BigEndian.Uint32(png[16:20]))
	h = int(binary.BigEndian.Uint32(png[20:24]))
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("h5_screenshot: PNG reports invalid size %dx%d", w, h)
	}
	return w, h, nil
}

// screenshotMapping states, in one actionable sentence, how a screenshot's
// pixel coordinates map back to page viewport (CSS) coordinates — the space
// webbrain's x/y use. imgW/imgH is the PNG's pixel size; cssW/cssH is the page
// viewport size; dpr is window.devicePixelRatio; cropX/cropY is a capture
// offset added to a pixel coordinate before scaling (0 when the whole viewport
// is captured).
//
// When the two grids are the same it says so and gives no formula, because a
// "/1" would read as a conversion that still needs applying. When they differ
// it gives the one piece of arithmetic the model needs:
// x_视口 = (x_像素 + crop) / dpr.
func screenshotMapping(imgW, imgH, cssW, cssH int, dpr float64, cropX, cropY int) string {
	if imgW <= 0 || imgH <= 0 || cssW <= 0 || cssH <= 0 {
		return "截图或视口尺寸缺失，无法给出坐标换算"
	}
	scale := dpr
	if scale <= 0 || scale != scale { // NaN or zero: fall back to the measured ratio
		scale = float64(imgW) / float64(cssW)
	}

	if imgW == cssW && imgH == cssH && cropX == 0 && cropY == 0 && scale == 1 {
		return fmt.Sprintf("截图 %dx%d 像素，视口 %dx%d CSS；坐标一致：截图像素即视口坐标，直接使用",
			imgW, imgH, cssW, cssH)
	}

	scaleStr := strconv.FormatFloat(scale, 'f', -1, 64)
	note := ""
	if dpr > 0 && dpr == dpr {
		note = "（DPR " + strconv.FormatFloat(dpr, 'f', -1, 64) + "）"
	}
	return fmt.Sprintf("截图 %dx%d 像素，视口 %dx%d CSS%s；点页面元素请用视口坐标，换算：%s，%s",
		imgW, imgH, cssW, cssH, note, coordExpr("x", cropX, scaleStr), coordExpr("y", cropY, scaleStr))
}

// coordExpr renders one axis of the pixel-to-viewport conversion, keeping the
// clean no-crop case free of a spurious "+ 0".
func coordExpr(axis string, offset int, scale string) string {
	if offset == 0 {
		return fmt.Sprintf("%s_视口 = %s_像素 / %s", axis, axis, scale)
	}
	return fmt.Sprintf("%s_视口 = (%s_像素 + %d) / %s", axis, axis, offset, scale)
}

func (s *Set) h5Close(_ context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	gone, err := s.closeH5(a.Session)
	if err != nil {
		return nil, fmt.Errorf("h5_close: %w", err)
	}
	if !gone {
		return nil, fmt.Errorf("h5_close: unknown session %q", a.Session)
	}
	return map[string]any{"closed": a.Session}, nil
}

// webbrainAction is the union of fields a single webbrain action or one batch
// step can carry. Pointers keep "absent" distinct from a zero value, matching
// the optional numbers/booleans in the input schema. Batch-only fields sit at
// the tail, so the same struct decodes both the top-level call and each step.
type webbrainAction struct {
	Session   string `json:"session"`
	Action    string `json:"action"`
	RefID     string `json:"ref_id"`
	Text      string `json:"text"`
	Clear     *bool  `json:"clear"`
	Filter    string `json:"filter"`
	MaxDepth  *int   `json:"max_depth"`
	MaxChars  *int   `json:"max_chars"`
	X         *int   `json:"x"`
	Y         *int   `json:"y"`
	Selector  string `json:"selector"`
	TextMatch string `json:"text_match"`
	Key       string `json:"key"`
	Repeat    *int   `json:"repeat"`
	Checked   *bool  `json:"checked"`
	TimeoutMS *int   `json:"timeout_ms"`

	// batch-only
	Milliseconds  *int             `json:"milliseconds"`
	Steps         []webbrainAction `json:"steps"`
	StopOnError   *bool            `json:"stop_on_error"`
	SnapshotAtEnd *bool            `json:"snapshot_at_end"`
}

// webbrainOp is one content-script invocation behind a webbrain action.
type webbrainOp struct {
	content string
	params  map[string]any
}

// webbrainOps maps a webbrain action to the content-script operations that
// implement it. snapshot is the only action with two ops (page + compact
// tree). delay and batch are handled by the caller, never here.
func webbrainOps(a webbrainAction) ([]webbrainOp, error) {
	switch a.Action {
	case "page":
		return []webbrainOp{{content: "get_page_info"}}, nil
	case "tree":
		op := webbrainOp{content: "get_accessibility_tree", params: map[string]any{}}
		if a.Filter != "" {
			op.params["filter"] = a.Filter
		}
		if a.MaxDepth != nil {
			op.params["maxDepth"] = *a.MaxDepth
		}
		if a.MaxChars != nil {
			op.params["maxChars"] = *a.MaxChars
		}
		if a.RefID != "" {
			op.params["ref_id"] = a.RefID
		}
		return []webbrainOp{op}, nil
	case "interactive":
		return []webbrainOp{{content: "get_interactive_elements"}}, nil
	case "snapshot":
		page := webbrainOp{content: "get_page_info"}
		tree := webbrainOp{content: "get_accessibility_tree", params: map[string]any{"filter": "interactive", "maxDepth": 12}}
		if a.MaxChars != nil {
			tree.params["maxChars"] = *a.MaxChars
		}
		return []webbrainOp{page, tree}, nil
	case "click":
		op := webbrainOp{params: map[string]any{}}
		if a.RefID != "" {
			op.content = "click_ax"
			op.params["ref_id"] = a.RefID
		} else {
			op.content = "click"
			if a.Selector != "" {
				op.params["selector"] = a.Selector
			}
			if a.Text != "" {
				op.params["text"] = a.Text
			}
			if a.TextMatch != "" {
				op.params["textMatch"] = a.TextMatch
			}
			if a.X != nil && a.Y != nil {
				op.params["x"] = *a.X
				op.params["y"] = *a.Y
			}
		}
		return []webbrainOp{op}, nil
	case "type":
		op := webbrainOp{content: "type", params: map[string]any{"text": a.Text}}
		if a.RefID != "" {
			op.params["ref_id"] = a.RefID
		}
		if a.Clear != nil {
			op.params["clear"] = *a.Clear
		}
		return []webbrainOp{op}, nil
	case "press":
		if a.Key == "" {
			return nil, fmt.Errorf("webbrain: press requires key (Escape, Tab, Enter, ArrowUp, ArrowDown, ArrowLeft, ArrowRight, ;)")
		}
		op := webbrainOp{content: "press_keys", params: map[string]any{"key": a.Key}}
		if a.Repeat != nil {
			op.params["repeat"] = *a.Repeat
		}
		return []webbrainOp{op}, nil
	case "scroll":
		op := webbrainOp{content: "scroll", params: map[string]any{}}
		if a.RefID != "" {
			op.params["ref_id"] = a.RefID
		}
		if a.X != nil {
			op.params["x"] = *a.X
		}
		if a.Y != nil {
			op.params["y"] = *a.Y
		}
		return []webbrainOp{op}, nil
	case "check":
		if a.RefID == "" {
			return nil, fmt.Errorf("webbrain: check requires ref_id")
		}
		op := webbrainOp{content: "set_checked", params: map[string]any{"ref_id": a.RefID}}
		if a.Checked != nil {
			op.params["checked"] = *a.Checked
		}
		return []webbrainOp{op}, nil
	default:
		return nil, fmt.Errorf("webbrain: unknown action %q (page|tree|interactive|snapshot|click|type|press|scroll|check)", a.Action)
	}
}

// webbrainActionKind classifies a single action for the structural guard:
// perceive reads the page and refreshes the baseline, act mutates it and must
// be gated, and everything else (page, batch, delay) is neither.
func webbrainActionKind(action string) string {
	switch action {
	case "tree", "interactive", "snapshot":
		return "perceive"
	case "click", "type", "press", "scroll", "check":
		return "act"
	default:
		return "other"
	}
}

// webbrainBatchHasAct reports whether a compiled batch carries at least one
// control step, which is what the pre-batch structural guard protects.
func webbrainBatchHasAct(steps []h5.WebbrainBatchStep) bool {
	for _, st := range steps {
		if st.Kind == "act" {
			return true
		}
	}
	return false
}

// webbrainGuardOp returns the actionability pre-check for a ref-addressed
// control action, or nil when the action needs no guard: perception actions
// (page/tree/interactive/snapshot) mint or read refs instead of acting, and a
// click by text/selector/coordinates is resolved by content.js's own matching
// (which already performs its own checks). The guard is dispatched as the
// content-script action "check_actionability", answered by runvm's MIT
// actionability.js module, and fails with a contract error code — occluded /
// not_actionable / out_of_viewport / stale_epoch — instead of hard-clicking.
func webbrainGuardOp(a webbrainAction) *webbrainOp {
	if a.RefID == "" {
		return nil
	}
	switch a.Action {
	case "click", "type", "scroll", "check":
		return &webbrainOp{content: "check_actionability", params: map[string]any{"ref_id": a.RefID, "action": a.Action}}
	}
	return nil
}

// webbrainGuardPassed reports whether a check_actionability response lets the
// action proceed. The module answers {success:bool, actionable:bool, code};
// success is authoritative. A malformed or missing response is treated as a
// pass so a broken guard can never silently block a page action — the failure
// would surface from the action itself instead.
func webbrainGuardPassed(res any) bool {
	m, ok := res.(map[string]any)
	if !ok {
		return true
	}
	if v, ok := m["success"].(bool); ok {
		return v
	}
	return true
}

// webbrainTool drives a page through WebBrain's content scripts. One tool,
// many actions: perception (page/tree/interactive/snapshot), control
// (click/type/press/scroll/check), and batch (several steps in one page-side
// round trip) over ref_ids from the tree.
func (s *Set) webbrainTool(ctx context.Context, raw json.RawMessage) (any, error) {
	var a webbrainAction
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Action == "" {
		return nil, fmt.Errorf("webbrain: action is required")
	}
	if a.Action == "batch" {
		return s.webbrainBatch(ctx, a)
	}
	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	if a.TimeoutMS == nil || *a.TimeoutMS <= 0 {
		def := 60000
		a.TimeoutMS = &def
	}
	ops, err := webbrainOps(a)
	if err != nil {
		return nil, err
	}

	// Structural guard (DO-493/DO-498): before a control action, re-inject the
	// webbrain scripts if a navigation dropped them, then verify the page still
	// matches the last observed snapshot; after a perception read, record the
	// new baseline. Injection must precede sampling, or a full page navigation
	// leaves the fingerprint nil and the guard passes the first action.
	kind := webbrainActionKind(a.Action)
	if kind == "act" {
		if err := h5.EnsureWebbrainThenGuard(ctx, sess); err != nil {
			return nil, err
		}
	}

	timeout := time.Duration(*a.TimeoutMS) * time.Millisecond

	// Gate ref-addressed control actions on the actionability contract first.
	// The guard result is a page-side response object (success/code/error), not
	// a transport error; when it refuses, surface it verbatim as the tool's
	// result so the model reads which rule refused it.
	if guard := webbrainGuardOp(a); guard != nil {
		guardRes, err := h5.WebbrainAct(ctx, sess, guard.content, guard.params, timeout)
		if err != nil {
			return nil, err
		}
		if !webbrainGuardPassed(guardRes) {
			return guardRes, nil
		}
	}

	var results []any
	for _, op := range ops {
		res, err := h5.WebbrainAct(ctx, sess, op.content, op.params, timeout)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}

	if kind == "perceive" {
		// Best-effort baseline update: the read already succeeded, and a failed
		// sample only leaves the previous baseline in place (fail-safe).
		_ = h5.RecordWebbrainFingerprint(ctx, sess)
	}

	if len(results) == 1 {
		return results[0], nil
	}
	// snapshot: page + tree, assembled the same way batch assembles its steps.
	return map[string]any{"page": results[0], "tree": results[1]}, nil
}

// webbrainBatch validates and compiles a batch request, then runs it in one
// page-side eval. Every step is validated before the page is touched, so a
// malformed batch never costs an eval round trip; step-level failures are
// reported inside the result, never as a JSON-RPC error.
func (s *Set) webbrainBatch(ctx context.Context, a webbrainAction) (any, error) {
	if len(a.Steps) == 0 {
		return nil, fmt.Errorf("webbrain: batch requires at least one step")
	}
	if len(a.Steps) > h5.WebbrainMaxBatchSteps {
		return nil, fmt.Errorf("webbrain: batch supports at most %d steps, got %d", h5.WebbrainMaxBatchSteps, len(a.Steps))
	}
	compiled := make([]h5.WebbrainBatchStep, 0, len(a.Steps))
	for i, st := range a.Steps {
		stepNo := i + 1
		if st.Action == "" {
			return nil, fmt.Errorf("webbrain: batch step %d: action is required", stepNo)
		}
		if st.Action == "batch" {
			return nil, fmt.Errorf("webbrain: batch cannot be nested")
		}
		stepTimeout := 60000
		if st.TimeoutMS != nil && *st.TimeoutMS > 0 {
			stepTimeout = *st.TimeoutMS
		}
		switch st.Action {
		case "delay":
			ms := 0
			if st.Milliseconds != nil {
				ms = *st.Milliseconds
			}
			if ms <= 0 {
				return nil, fmt.Errorf("webbrain: batch step %d: delay requires milliseconds > 0", stepNo)
			}
			if ms > h5.WebbrainMaxDelayMS {
				return nil, fmt.Errorf("webbrain: batch step %d: delay exceeds %dms", stepNo, h5.WebbrainMaxDelayMS)
			}
			compiled = append(compiled, h5.WebbrainBatchStep{
				Action:    "delay",
				Kind:      "delay",
				Params:    map[string]any{"milliseconds": ms},
				TimeoutMS: stepTimeout,
			})
			continue
		}
		ops, err := webbrainOps(st)
		if err != nil {
			return nil, fmt.Errorf("webbrain: batch step %d: %w", stepNo, err)
		}
		if len(ops) == 2 {
			// snapshot: page + tree inside the one batch eval.
			compiled = append(compiled, h5.WebbrainBatchStep{
				Action:    st.Action,
				Kind:      "snapshot",
				Params:    ops[1].params,
				TimeoutMS: stepTimeout,
			})
			continue
		}
		compiled = append(compiled, h5.WebbrainBatchStep{
			Action:    st.Action,
			Kind:      "act",
			Content:   ops[0].content,
			Params:    ops[0].params,
			TimeoutMS: stepTimeout,
		})
	}

	sess, err := s.h5Session(a.Session)
	if err != nil {
		return nil, err
	}
	// Structural guard: a batch carrying control steps runs them against the
	// last observed snapshot, so a stale ref that still resolves to a changed
	// screen is refused before the whole batch eval is spent.
	if webbrainBatchHasAct(compiled) {
		if err := h5.EnsureWebbrainThenGuard(ctx, sess); err != nil {
			return nil, err
		}
	}
	stopOnError := true
	if a.StopOnError != nil {
		stopOnError = *a.StopOnError
	}
	snapshotAtEnd := false
	if a.SnapshotAtEnd != nil {
		snapshotAtEnd = *a.SnapshotAtEnd
	}
	topTimeout := 60000
	if a.TimeoutMS != nil && *a.TimeoutMS > 0 {
		topTimeout = *a.TimeoutMS
	}
	out, err := h5.WebbrainBatch(ctx, sess, compiled, stopOnError, snapshotAtEnd, time.Duration(topTimeout)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if snapshotAtEnd {
		// The trailing snapshot re-reads the page, so it refreshes the guard
		// baseline for the actions that follow. Best-effort, as above.
		_ = h5.RecordWebbrainFingerprint(ctx, sess)
	}
	return out, nil
}

func (s *Set) h5Session(id string) (*h5.Session, error) {
	sess, ok := s.H5.Get(id)
	if !ok {
		return nil, fmt.Errorf("unknown h5 session %q (open one with h5_open)", id)
	}
	return sess, nil
}

func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func preview[T any](in []T, n int) []T {
	if len(in) < n {
		return in
	}
	return in[:n]
}

// policySite maps an h5_open target to the site a policy rule or grant matches
// on: the host of a URL, or the raw target for a file path / opaque target.
// about:blank and empty targets have no site.
func policySite(target string) string {
	target = strings.TrimSpace(target)
	if target == "" || target == "about:blank" {
		return ""
	}
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return target
}

// JSON Schema helpers. Hand-written so the schemas stay readable and the
// server carries no schema-library dependency.
func object(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func objectFields(value map[string]any, desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc, "additionalProperties": value}
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func array(desc string, items map[string]any) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": items}
}
