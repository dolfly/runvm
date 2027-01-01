package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smallnest/pigo/agent"
)

// testOptions builds hermetic Options: the session is pointed at a
// never-contacted endpoint with protocol "openai" and a dummy key, so
// agent.New resolves without any environment variables or network. Bash and
// state/event tests never call Prompt, so the endpoint is never hit.
func testOptions(dir string) Options {
	return Options{
		Cwd:      dir,
		Model:    "test-model",
		BaseURL:  "http://127.0.0.1:0",
		Protocol: "openai",
		APIKey:   "test-key",
	}
}

// openTest opens a session rooted at dir, failing the test on error.
func openTest(t *testing.T, dir string) *Session {
	t.Helper()
	sess, err := Open(testOptions(dir))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return sess
}

// openEcho opens a session pointed at an echo server rooted at dir.
func openEcho(t *testing.T, dir, baseURL string) *Session {
	t.Helper()
	opts := testOptions(dir)
	opts.BaseURL = baseURL
	sess, err := Open(opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return sess
}

func TestErrorCodesAreStable(t *testing.T) {
	// These strings are the public failure vocabulary; changing one breaks every
	// caller (and test) that branches on it.
	codes := map[Code]string{
		CodeOK:            "ok",
		CodeSpawnFailed:   "spawn_failed",
		CodeClosed:        "closed",
		CodeCommandFailed: "command_failed",
		CodeTimeout:       "timeout",
	}
	for code, want := range codes {
		if string(code) != want {
			t.Errorf("Code %q = %q, want %q", code, code, want)
		}
	}
}

func TestErrFCarriesCodeAndUnwraps(t *testing.T) {
	base := errors.New("boom")
	err := errf(CodeCommandFailed, "pi_prompt", "wrap: %w", base)
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("err does not wrap *Error: %v", err)
	}
	if perr.Code != CodeCommandFailed {
		t.Errorf("Code = %q, want %q", perr.Code, CodeCommandFailed)
	}
	if !errors.Is(err, base) {
		t.Errorf("errors.Is(err, base) = false; Unwrap chain broken")
	}
	if perr.Op != "pi_prompt" {
		t.Errorf("Op = %q, want %q", perr.Op, "pi_prompt")
	}
}

func TestOpenSpawnFailureIsCoded(t *testing.T) {
	// A working directory that does not exist must fail at open time with a
	// stable code, not on the first prompt.
	_, err := Open(Options{Cwd: filepath.Join(t.TempDir(), "does-not-exist")})
	if err == nil {
		t.Fatal("Open with a missing cwd succeeded, want spawn_failed")
	}
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("err is not *Error: %v", err)
	}
	if perr.Code != CodeSpawnFailed {
		t.Errorf("Code = %q, want %q", perr.Code, CodeSpawnFailed)
	}
}

func TestOpenResolvesTargetAndModel(t *testing.T) {
	dir := t.TempDir()
	sess := openTest(t, dir)
	defer sess.Close()

	// Target is the canonical physical path of the working directory.
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		want = dir
	}
	if sess.Target() != want {
		t.Errorf("Target() = %q, want %q", sess.Target(), want)
	}
	if sess.Model() != "test-model" {
		t.Errorf("Model() = %q, want %q", sess.Model(), "test-model")
	}
	if !sess.Alive() {
		t.Errorf("Alive() = false on a fresh session")
	}
	state := sess.State()
	if state["working_dir"] != want {
		t.Errorf("state.working_dir = %q, want %q", state["working_dir"], want)
	}
	if state["model"] != "test-model" {
		t.Errorf("state.model = %q, want %q", state["model"], "test-model")
	}
	if state["provider"] != "openai" {
		t.Errorf("state.provider = %q, want %q", state["provider"], "openai")
	}
	tools, _ := state["tools"].([]string)
	if len(tools) == 0 {
		t.Errorf("state.tools is empty; want the builtin tool set")
	}
}

func TestBashRunsInWorkingDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pwd requires a POSIX shell; cmd /C cd has flaky output formatting")
	}
	dir := t.TempDir()
	sess := openTest(t, dir)
	defer sess.Close()

	res, err := sess.Bash(context.Background(), "pwd")
	if err != nil {
		t.Fatalf("Bash(pwd): %v", err)
	}
	if got := strings.TrimSpace(res.Output); got != sess.Target() {
		t.Errorf("pwd = %q, want %q", got, sess.Target())
	}
	if res.ExitCode != 0 {
		t.Errorf("pwd exit_code = %d, want 0", res.ExitCode)
	}
}

func TestBashNonZeroExitIsData(t *testing.T) {
	sess := openTest(t, t.TempDir())
	defer sess.Close()

	// A non-zero exit is data, not an error: the command ran and answered.
	res, err := sess.Bash(context.Background(), "exit 3")
	if err != nil {
		t.Fatalf("Bash(exit 3) returned an error, want data: %v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("exit_code = %d, want 3", res.ExitCode)
	}

	// An unknown command also exits non-zero; again it is data.
	res, err = sess.Bash(context.Background(), "__runvm_no_such_cmd_xyz__")
	if err != nil {
		t.Fatalf("Bash(unknown) returned an error, want data: %v", err)
	}
	if res.ExitCode == 0 {
		t.Errorf("unknown command exit_code = 0, want non-zero")
	}
}

func TestBashEmptyCommandIsRejectedByTool(t *testing.T) {
	// The pi package runs whatever it is given; empty-command rejection lives in
	// the tool layer (see internal/tools/pi.go). Here we only assert that a
	// closed session is refused, the one case the package itself guards.
	sess := openTest(t, t.TempDir())
	sess.Close()
	if _, err := sess.Bash(context.Background(), "echo hi"); err == nil {
		t.Fatal("Bash on a closed session succeeded, want closed error")
	} else {
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != CodeClosed {
			t.Errorf("err = %v, want code %q", err, CodeClosed)
		}
	}
}

// TestConcurrentSessionsDoNotCrossTalk is acceptance criterion 1: two sessions
// in one process, driven interleaved, each sees only its own state.
func TestConcurrentSessionsDoNotCrossTalk(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	sa := openTest(t, dirA)
	sb := openTest(t, dirB)
	defer sa.Close()
	defer sb.Close()

	const n = 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			res, err := sa.Bash(context.Background(), fmt.Sprintf("echo A-%d", i))
			if err != nil {
				errs <- fmt.Errorf("session A: %w", err)
				return
			}
			if got := strings.TrimSpace(res.Output); got != fmt.Sprintf("A-%d", i) {
				errs <- fmt.Errorf("session A cross-talk: got %q", got)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			res, err := sb.Bash(context.Background(), fmt.Sprintf("echo B-%d", i))
			if err != nil {
				errs <- fmt.Errorf("session B: %w", err)
				return
			}
			if got := strings.TrimSpace(res.Output); got != fmt.Sprintf("B-%d", i) {
				errs <- fmt.Errorf("session B cross-talk: got %q", got)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestConcurrentBashNoReaperRace is the regression test for the DO-904 TO
// report: Bash used a bare cmd.Run(), which raced the reaper's wait4(-1) loop
// and intermittently returned "waitid: no child processes" under concurrency
// (only in the real binary, on Unix, where the reaper runs). Many quick-exiting
// commands fired at once hammer exactly that window; each must come back clean
// with its own output.
func TestConcurrentBashNoReaperRace(t *testing.T) {
	sess := openTest(t, t.TempDir())
	defer sess.Close()

	const n = 100
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := fmt.Sprintf("echo t-%d", i)
			res, err := sess.Bash(context.Background(), cmd)
			if err != nil {
				errs <- fmt.Errorf("bash %q: %w", cmd, err)
				return
			}
			if res.ExitCode != 0 {
				errs <- fmt.Errorf("bash %q exit_code = %d, want 0", cmd, res.ExitCode)
				return
			}
			if got := strings.TrimSpace(res.Output); got != fmt.Sprintf("t-%d", i) {
				errs <- fmt.Errorf("bash %q output = %q", cmd, got)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	sess := openTest(t, t.TempDir())
	if err := sess.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if sess.Alive() {
		t.Errorf("Alive() = true after Close")
	}
}

func TestPromptOnClosedSessionIsCoded(t *testing.T) {
	sess := openTest(t, t.TempDir())
	sess.Close()

	if _, err := sess.Prompt("hi"); err == nil {
		t.Fatal("Prompt on closed session succeeded")
	} else {
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != CodeClosed {
			t.Errorf("Prompt err = %v, want code %q", err, CodeClosed)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := sess.PromptWait(ctx, "hi"); err == nil {
		t.Fatal("PromptWait on closed session succeeded")
	} else {
		var perr *Error
		if !errors.As(err, &perr) || perr.Code != CodeClosed {
			t.Errorf("PromptWait err = %v, want code %q", err, CodeClosed)
		}
	}
}

func TestMapRunErrCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Code
	}{
		{"nil", nil, CodeOK},
		{"canceled", context.Canceled, CodeClosed},
		{"deadline", context.DeadlineExceeded, CodeTimeout},
		{"other", errors.New("provider exploded"), CodeCommandFailed},
	}
	for _, tc := range cases {
		_, err := mapRunErr("", tc.err)
		if tc.want == CodeOK {
			if err != nil {
				t.Errorf("%s: mapRunErr returned %v, want nil", tc.name, err)
			}
			continue
		}
		var perr *Error
		if !errors.As(err, &perr) {
			t.Errorf("%s: err is not *Error: %v", tc.name, err)
			continue
		}
		if perr.Code != tc.want {
			t.Errorf("%s: code = %q, want %q", tc.name, perr.Code, tc.want)
		}
	}
}

func TestToEventMapping(t *testing.T) {
	if toEvent(agent.MessageDeltaEvent{Text: "partial"}) != nil {
		t.Errorf("message delta should be dropped")
	}
	if toEvent(agent.ThinkingDeltaEvent{Text: "hmm"}) != nil {
		t.Errorf("thinking delta should be dropped")
	}

	if e := toEvent(agent.MessageEndEvent{Text: "hi"}); e == nil || e.Type != "message_end" || e.Text != "hi" {
		t.Errorf("message_end = %+v, want type message_end text hi", e)
	}
	if e := toEvent(agent.ToolExecutionStartEvent{ToolName: "bash", Arguments: json.RawMessage(`{"cmd":"x"}`)}); e == nil || e.Type != "tool_execution_start" || e.Tool != "bash" {
		t.Errorf("tool_execution_start = %+v", e)
	}
	end := agent.ToolExecutionEndEvent{
		ToolName: "bash",
		IsError:  false,
		Result: agent.ToolResult{Content: []agent.ToolResultContent{
			{Type: agent.ToolResultContentText, Text: "ok"},
		}},
	}
	if e := toEvent(end); e == nil || e.Type != "tool_execution_end" || e.Result != "ok" || e.IsError {
		t.Errorf("tool_execution_end = %+v", e)
	}
	if e := toEvent(agent.UsageEvent{Usage: agent.Usage{InputTokens: 10, OutputTokens: 4}}); e == nil || e.Type != "usage" || e.InputTokens != 10 || e.OutputTokens != 4 {
		t.Errorf("usage = %+v", e)
	}
}

func TestEventsBoundedAndClearable(t *testing.T) {
	sess := openTest(t, t.TempDir())
	defer sess.Close()

	for i := 0; i < maxBufferedEvents+100; i++ {
		sess.bufferEvent(Event{Type: "message_end", Text: fmt.Sprintf("m%d", i)})
	}
	evs := sess.Events(false)
	if len(evs) != maxBufferedEvents {
		t.Errorf("len(events) = %d, want %d", len(evs), maxBufferedEvents)
	}
	if evs[0].Text != "m100" {
		t.Errorf("first buffered text = %q, want m100 (oldest dropped)", evs[0].Text)
	}
	if evs[len(evs)-1].Text != fmt.Sprintf("m%d", maxBufferedEvents+99) {
		t.Errorf("last buffered text = %q, want newest", evs[len(evs)-1].Text)
	}

	cleared := sess.Events(true)
	if len(cleared) != maxBufferedEvents {
		t.Errorf("cleared len = %d, want %d", len(cleared), maxBufferedEvents)
	}
	if again := sess.Events(false); len(again) != 0 {
		t.Errorf("events after clear = %d, want 0", len(again))
	}
}

func TestWaitForSettleTimeout(t *testing.T) {
	sess := openTest(t, t.TempDir())
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := sess.WaitForSettle(ctx)
	if err == nil {
		t.Fatal("WaitForSettle returned nil, want timeout")
	}
	var perr *Error
	if !errors.As(err, &perr) || perr.Code != CodeTimeout {
		t.Errorf("err = %v, want code %q", err, CodeTimeout)
	}
}

func TestWaitForSettleClosed(t *testing.T) {
	sess := openTest(t, t.TempDir())
	sess.Close()

	err := sess.WaitForSettle(context.Background())
	if err == nil {
		t.Fatal("WaitForSettle on closed session returned nil")
	}
	var perr *Error
	if !errors.As(err, &perr) || perr.Code != CodeClosed {
		t.Errorf("err = %v, want code %q", err, CodeClosed)
	}
}

// --- Prompt integration against a hermetic OpenAI-compatible echo server ---

// echoServer replays one OpenAI chat.completion.chunk that echoes the last
// user message, so a Prompt round-trip exercises the real provider transport,
// the agent loop, the event buffer, and the settle channel — all offline.
func echoServer(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := "?"
		for _, m := range body.Messages {
			if m.Role != "user" {
				continue
			}
			// Take the last user message that is not the ephemeral date
			// reminder: pigo appends a <system-reminder> user entry to each
			// request, after the real prompt.
			var s string
			if json.Unmarshal(m.Content, &s) == nil {
				if !strings.Contains(s, "<system-reminder") {
					text = s
				}
				continue
			}
			var parts []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Content, &parts) == nil && len(parts) > 0 && !strings.Contains(parts[0].Text, "<system-reminder") {
				text = parts[0].Text
			}
		}
		chunk, _ := json.Marshal(map[string]any{
			"id":    "chatcmpl-test",
			"model": "test-model",
			"choices": []map[string]any{{
				"delta":         map[string]any{"content": "echo:" + text},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func hasEvent(evs []Event, typ, text string) bool {
	for _, e := range evs {
		if e.Type == typ && e.Text == text {
			return true
		}
	}
	return false
}

func TestPromptWaitEndToEnd(t *testing.T) {
	srv := echoServer(t, 0)
	sess := openEcho(t, t.TempDir(), srv.URL)
	defer sess.Close()

	text, err := sess.PromptWait(context.Background(), "hello")
	if err != nil {
		t.Fatalf("PromptWait: %v", err)
	}
	if text != "echo:hello" {
		t.Errorf("text = %q, want %q", text, "echo:hello")
	}

	evs := sess.Events(false)
	if !hasEvent(evs, "message_end", "echo:hello") {
		t.Errorf("events missing message_end echo:hello: %+v", evs)
	}
	if !hasEvent(evs, "agent_settled", "") {
		t.Errorf("events missing agent_settled: %+v", evs)
	}
	if hasEvent(evs, "agent_error", "") {
		t.Errorf("unexpected agent_error: %+v", evs)
	}
}

func TestPromptAsyncSettlesAndRecordsEvents(t *testing.T) {
	srv := echoServer(t, 0)
	sess := openEcho(t, t.TempDir(), srv.URL)
	defer sess.Close()

	disp, err := sess.Prompt("async-hello")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if disp != "started" {
		t.Errorf("disposition = %q, want %q", disp, "started")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sess.WaitForSettle(ctx); err != nil {
		t.Fatalf("WaitForSettle: %v", err)
	}
	if !hasEvent(sess.Events(false), "message_end", "echo:async-hello") {
		t.Errorf("events missing message_end echo:async-hello")
	}
}

func TestPromptQueuedWhenTurnInFlight(t *testing.T) {
	srv := echoServer(t, 300*time.Millisecond)
	sess := openEcho(t, t.TempDir(), srv.URL)
	defer sess.Close()

	d1, err := sess.Prompt("one")
	if err != nil {
		t.Fatalf("Prompt one: %v", err)
	}
	d2, err := sess.Prompt("two")
	if err != nil {
		t.Fatalf("Prompt two: %v", err)
	}
	if d1 != "started" {
		t.Errorf("first disposition = %q, want %q", d1, "started")
	}
	if d2 != "queued" {
		t.Errorf("second disposition = %q, want %q", d2, "queued")
	}

	// Both turns run in order, but goroutine scheduling does not guarantee
	// which acquires the agent first; wait until both message_end events are
	// buffered, then assert the queue drained in full.
	deadline := time.Now().Add(5 * time.Second)
	var evs []Event
	for {
		evs = sess.Events(false)
		if hasEvent(evs, "message_end", "echo:one") && hasEvent(evs, "message_end", "echo:two") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("both turns did not settle; events = %+v", evs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestConcurrentPromptNoCrossTalk drives two sessions against the same echo
// server concurrently and asserts each gets its own echoed text back — the
// end-to-end form of acceptance criterion 1.
func TestConcurrentPromptNoCrossTalk(t *testing.T) {
	srv := echoServer(t, 0)
	sa := openEcho(t, t.TempDir(), srv.URL)
	sb := openEcho(t, t.TempDir(), srv.URL)
	defer sa.Close()
	defer sb.Close()

	var wg sync.WaitGroup
	var aText, bText string
	var aErr, bErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		aText, aErr = sa.PromptWait(context.Background(), "session-A")
	}()
	go func() {
		defer wg.Done()
		bText, bErr = sb.PromptWait(context.Background(), "session-B")
	}()
	wg.Wait()

	if aErr != nil {
		t.Errorf("session A: %v", aErr)
	}
	if bErr != nil {
		t.Errorf("session B: %v", bErr)
	}
	if aText != "echo:session-A" {
		t.Errorf("session A text = %q, want %q", aText, "echo:session-A")
	}
	if bText != "echo:session-B" {
		t.Errorf("session B text = %q, want %q", bText, "echo:session-B")
	}
}
