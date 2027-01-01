package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dolfly/runvm/internal/reaper"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSession builds a Session whose child side is replaced by two pipes: the
// returned command reader carries what the session writes to its stdin, and
// the returned response writer is where a fake child writes its stdout. The
// real readLoop consumes the response writer's end, so correlation and
// framing are exercised exactly as they are in production.
func fakeSession(t *testing.T) (*Session, io.ReadCloser, io.WriteCloser) {
	t.Helper()
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		t.Fatalf("command pipe: %v", err)
	}
	respR, respW, err := os.Pipe()
	if err != nil {
		t.Fatalf("response pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = cmdR.Close()
		_ = cmdW.Close()
		_ = respR.Close()
		_ = respW.Close()
	})
	s := &Session{
		stdin:    cmdW,
		pending:  map[string]*waiter{},
		settleCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	go s.readLoop(respR)
	return s, cmdR, respW
}

// echoChild is a minimal pi child: it answers every command with a response
// whose data names the child (prefix) and echoes the request's message. It
// lets a test tell, from the reply, which child answered.
func echoChild(prefix string, cmdR io.Reader, respW io.Writer) {
	sc := bufio.NewScanner(cmdR)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		data, _ := json.Marshal(map[string]string{"echo": prefix, "message": req.Message})
		_, _ = fmt.Fprintf(respW, `{"id":%q,"type":"response","command":%q,"success":true,"data":%s}`+"\n",
			req.ID, req.Type, data)
	}
}

func TestErrorCodesAreStable(t *testing.T) {
	codes := []Code{
		CodeOK, CodeSpawnFailed, CodeNotReady, CodeClosed,
		CodeWriteFailed, CodeCommandFailed, CodeParseFailed, CodeTimeout,
	}
	seen := map[Code]bool{}
	for _, c := range codes {
		if c == "" {
			t.Fatal("an error code must never be the empty string")
		}
		if seen[c] {
			t.Fatalf("duplicate code %q", c)
		}
		seen[c] = true
	}
}

func TestErrFCarriesCodeAndUnwraps(t *testing.T) {
	base := errors.New("underlying")
	e := errf(CodeWriteFailed, "prompt", "pipe: %w", base)
	var pe *Error
	if !errors.As(e, &pe) {
		t.Fatalf("errf must build a *Error, got %T", e)
	}
	if pe.Code != CodeWriteFailed {
		t.Errorf("Code = %q, want %q", pe.Code, CodeWriteFailed)
	}
	if pe.Op != "prompt" {
		t.Errorf("Op = %q, want prompt", pe.Op)
	}
	if !errors.Is(e, base) {
		t.Error("Unwrap must surface the underlying error")
	}
	if !strings.Contains(e.Error(), string(CodeWriteFailed)) {
		t.Errorf("the code must appear in the message: %q", e.Error())
	}
}

// Two sessions in one process, each on its own pipe, must never cross: a reply
// to session A's command lands in A, and session B's in B, no matter how the
// commands interleave.
func TestConcurrentSessionsDoNotCrossTalk(t *testing.T) {
	a, aCmd, aResp := fakeSession(t)
	b, bCmd, bResp := fakeSession(t)
	go echoChild("A", aCmd, aResp)
	go echoChild("B", bCmd, bResp)

	const n = 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			r, err := a.send("prompt", request{Message: fmt.Sprintf("m-%d", i)}, time.Second)
			if err != nil {
				errs <- fmt.Errorf("A: %w", err)
				return
			}
			if !strings.Contains(string(r.data), `"A"`) || !strings.Contains(string(r.data), fmt.Sprintf("m-%d", i)) {
				errs <- fmt.Errorf("A got a foreign reply: %s", r.data)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			r, err := b.send("prompt", request{Message: fmt.Sprintf("m-%d", i)}, time.Second)
			if err != nil {
				errs <- fmt.Errorf("B: %w", err)
				return
			}
			if !strings.Contains(string(r.data), `"B"`) || !strings.Contains(string(r.data), fmt.Sprintf("m-%d", i)) {
				errs <- fmt.Errorf("B got a foreign reply: %s", r.data)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// A child that answers success:false must surface as CodeCommandFailed, with
// the child's own message intact.
func TestCommandFailureIsCoded(t *testing.T) {
	s, aCmd, aResp := fakeSession(t)
	go func() {
		sc := bufio.NewScanner(aCmd)
		for sc.Scan() {
			var req request
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			_, _ = fmt.Fprintf(aResp, `{"id":%q,"type":"response","command":%q,"success":false,"error":"Model not found: nope"}`+"\n",
				req.ID, req.Type)
		}
	}()

	_, err := s.send("set_model", request{}, time.Second)
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("want a *Error, got %T (%v)", err, err)
	}
	if pe.Code != CodeCommandFailed {
		t.Errorf("Code = %q, want %q", pe.Code, CodeCommandFailed)
	}
	if !strings.Contains(err.Error(), "Model not found: nope") {
		t.Errorf("the child's message must survive: %v", err)
	}
}

// A line that is not JSON must be skipped, and a valid line after it must
// still be delivered: one bad byte must not wedge the session.
func TestMalformedLineIsSkipped(t *testing.T) {
	s, aCmd, aResp := fakeSession(t)
	go func() {
		sc := bufio.NewScanner(aCmd)
		for sc.Scan() {
			var req request
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			_, _ = aResp.Write([]byte("not json at all\n"))
			data, _ := json.Marshal(map[string]string{"ok": "yes"})
			_, _ = fmt.Fprintf(aResp, `{"id":%q,"type":"response","command":%q,"success":true,"data":%s}`+"\n",
				req.ID, req.Type, data)
		}
	}()

	r, err := s.send("get_state", request{}, time.Second)
	if err != nil {
		t.Fatalf("send after a malformed line: %v", err)
	}
	if !strings.Contains(string(r.data), "yes") {
		t.Errorf("reply = %s, want the valid record after the bad line", r.data)
	}
}

func TestBufferableFiltersDeltas(t *testing.T) {
	cases := []struct {
		typ     string
		msgType string
		want    bool
	}{
		{"agent_start", "", true},
		{"agent_settled", "", true},
		{"agent_end", "", true},
		{"turn_end", "", true},
		{"message_end", "", true},
		{"tool_execution_end", "", true},
		{"bash_execution_update", "", true},
		{"compaction_end", "", true},
		{"extension_error", "", true},
		{"message_update", "text_delta", false},
		{"message_update", "thinking_delta", false},
		{"message_update", "toolcall_delta", false},
		{"message_update", "text_start", false},
		{"message_update", "text_end", true},
		{"message_update", "toolcall_end", true},
		{"message_update", "done", true},
		{"message_update", "error", true},
		{"extension_ui_request", "", false},
		{"extension_ui_response", "", false},
		{"unknown_event", "", false},
	}
	for _, c := range cases {
		r := record{Type: c.typ}
		r.AssistantMessageEvent.Type = c.msgType
		if got := bufferable(r); got != c.want {
			t.Errorf("%s/%s bufferable = %v, want %v", c.typ, c.msgType, got, c.want)
		}
	}
}

func TestEventsBoundedAndClearable(t *testing.T) {
	s, _, _ := fakeSession(t)
	for i := 0; i < maxBufferedEvents+10; i++ {
		s.bufferEvent(record{Type: "agent_settled"}, []byte(`{"type":"agent_settled"}`))
	}
	got := s.Events(false)
	if len(got) != maxBufferedEvents {
		t.Fatalf("buffer len = %d, want the cap %d", len(got), maxBufferedEvents)
	}
	if got[0].Type != "agent_settled" {
		t.Errorf("event type = %q", got[0].Type)
	}
	if len(s.Events(true)) != maxBufferedEvents {
		t.Error("Events(true) must return the buffered events")
	}
	if len(s.Events(false)) != 0 {
		t.Error("Events(true) must clear the buffer")
	}
}

func TestWaitForSettleWakesOnSettle(t *testing.T) {
	s, _, _ := fakeSession(t)
	done := make(chan error, 1)
	go func() { done <- s.WaitForSettle(context.Background()) }()
	time.Sleep(20 * time.Millisecond) // let the waiter park first
	s.notifySettle()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("WaitForSettle: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitForSettle did not wake on agent_settled")
	}
}

func TestWaitForSettleWaitsForNextSettle(t *testing.T) {
	s, _, _ := fakeSession(t)
	s.notifySettle() // an earlier run already settled
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := s.WaitForSettle(ctx)
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeTimeout {
		t.Fatalf("want CodeTimeout (no new settle), got %v", err)
	}
}

func TestWaitForSettleClosedSession(t *testing.T) {
	s := NewDetached("", false) // already-exited child
	err := s.WaitForSettle(context.Background())
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeClosed {
		t.Fatalf("want CodeClosed, got %v", err)
	}
}

func TestNewDetachedAliveAndDead(t *testing.T) {
	alive := NewDetached("/work/one", true)
	if !alive.Alive() {
		t.Error("a detached-alive session must report Alive")
	}
	if alive.Target() != "/work/one" {
		t.Errorf("Target = %q", alive.Target())
	}

	dead := NewDetached("/work/two", false)
	if dead.Alive() {
		t.Error("a detached-dead session must not report Alive")
	}
	select {
	case <-dead.Done():
	default:
		t.Error("a detached-dead session's Done channel must be closed")
	}

	if err := dead.Close(); err != nil {
		t.Errorf("Close on detached dead: %v", err)
	}
	if err := alive.Close(); err != nil {
		t.Errorf("Close on detached alive: %v", err)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	s, _, _ := fakeSession(t)
	if err := s.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	// A closed session refuses further commands with a stable code.
	_, err := s.send("get_state", request{}, time.Millisecond)
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeClosed {
		t.Fatalf("send on closed session = %v, want CodeClosed", err)
	}
}

func TestOpenSpawnFailureIsCoded(t *testing.T) {
	_, err := Open(Options{Bin: "/nonexistent/does-not-exist-pi"})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeSpawnFailed {
		t.Fatalf("Open with a missing binary = %v, want CodeSpawnFailed", err)
	}
}

// TestOpenRealPi is an integration test: it spawns the actual pi binary and
// checks the readiness probe, so the adapter is exercised against the real
// protocol. It skips when pi is not installed.
func TestOpenRealPi(t *testing.T) {
	if _, err := exec.LookPath("pi"); err != nil {
		t.Skip("pi binary not installed")
	}
	// Open reaps its child through the reaper loop, which the production
	// main starts at process boot. Tests must start it too.
	reaper.Start()
	s, err := Open(Options{NoSession: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if !s.Alive() {
		t.Fatal("a freshly opened session must be alive")
	}
	state, err := s.State()
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if state == nil {
		t.Fatal("get_state returned no state")
	}
}
