package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dolfly/runvm/internal/reaper"
)

// defaultReadyTimeout covers a cold pi start: spawning the node process and
// answering one get_state round-trip.
var defaultReadyTimeout = 15 * time.Second

// defaultCommandTimeout bounds a single command round-trip. Most commands
// answer immediately; the MCP tool layer also bounds every call at 120s.
var defaultCommandTimeout = 120 * time.Second

// closeGrace bounds the orderly shutdown window: close stdin, wait for the
// child to finish pending work and exit, then escalate to SIGKILL.
const closeGrace = 3 * time.Second

// maxBufferedEvents bounds the event tail so a chatty agent cannot grow the
// server's memory without bound.
const maxBufferedEvents = 500

// Options configures one pi child process.
type Options struct {
	// Bin is the pi binary; empty means $RUNVM_PI_BIN, then "pi".
	Bin string
	// Cwd is the working directory the child runs in — typically a git
	// worktree, so the agent operates on that checkout.
	Cwd string
	// Env is merged over the parent environment.
	Env map[string]string
	// Model and Provider select the agent's model (--model / --provider).
	Model    string
	Provider string
	// Name sets the session display name (--name).
	Name string
	// SessionDir points --session-dir at a directory; empty means Pi's default.
	SessionDir string
	// NoSession starts the child with --no-session (ephemeral). runvm defaults
	// this to true: sessions are throwaway by default, matching the rest of the
	// backend family.
	NoSession bool
	// ReadyTimeout bounds the readiness probe; zero means defaultReadyTimeout.
	ReadyTimeout time.Duration
}

// Session is one pi agent in a child process.
type Session struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser

	cwd   string
	model string
	name  string

	lastUsed atomic.Int64
	created  time.Time

	mu      sync.Mutex
	wmu     sync.Mutex // serializes stdin writes: one JSON record per line
	seq     int64
	pending map[string]*waiter
	events  []Event
	closed  bool

	settleMu  sync.Mutex
	settleGen int64
	settleCh  chan struct{}

	doneOnce sync.Once
	done     chan struct{}
}

// waiter is one outstanding command: the channel its reply lands on, and which
// command it was, so the error message names it.
type waiter struct {
	op string
	ch chan reply
}

// reply is the result of one command round-trip.
type reply struct {
	data json.RawMessage
	err  error
}

// BashResult is the decoded data of a successful bash command.
type BashResult struct {
	Output    string `json:"output"`
	ExitCode  int    `json:"exitCode"`
	Cancelled bool   `json:"cancelled"`
	Truncated bool   `json:"truncated"`
}

// Open spawns a pi child and waits until it answers a get_state probe, so a
// missing binary or a child that fails before speaking JSONL is reported here
// rather than on the first prompt.
func Open(opts Options) (*Session, error) {
	bin := opts.Bin
	if bin == "" {
		bin = os.Getenv("RUNVM_PI_BIN")
	}
	if bin == "" {
		bin = "pi"
	}

	args := []string{"--mode", "rpc"}
	if opts.NoSession {
		args = append(args, "--no-session")
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Provider != "" {
		args = append(args, "--provider", opts.Provider)
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.SessionDir != "" {
		args = append(args, "--session-dir", opts.SessionDir)
	}

	cmd := exec.Command(bin, args...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = os.Environ()
	for k, v := range opts.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errf(CodeSpawnFailed, "pi_open", "stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errf(CodeSpawnFailed, "pi_open", "stdout pipe: %v", err)
	}
	// The child's stderr is diagnostics (extensions, provider logs), not
	// protocol, so it goes straight to ours.
	cmd.Stderr = os.Stderr

	if _, err := reaper.StartCmd(cmd); err != nil {
		return nil, errf(CodeSpawnFailed, "pi_open", "start pi: %v", err)
	}

	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}

	s := &Session{
		cmd:      cmd,
		stdin:    stdin,
		cwd:      opts.Cwd,
		model:    opts.Model,
		name:     opts.Name,
		created:  time.Now(),
		pending:  map[string]*waiter{},
		settleCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	// Create-time touch matters: an untouched session reads as "idle since
	// 1970" and the reaper would close it before its first call.
	s.touch()
	go s.readLoop(stdout)

	// Readiness: one get_state round-trip proves the child is up and speaks
	// JSONL. If it fails, tear down and report why the session never lived.
	if _, err := s.getState(readyTimeout); err != nil {
		_ = s.Close()
		return nil, &Error{Code: CodeNotReady, Op: "pi_open", Err: err}
	}
	return s, nil
}

func (s *Session) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var rec record
		if err := json.Unmarshal(line, &rec); err != nil {
			// A line that is not JSON cannot be correlated; skip it rather
			// than kill the session. Pi never emits malformed lines itself, so
			// this only guards against a broken or replaced child.
			continue
		}
		s.handleRecord(rec, line)
	}
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *Session) handleRecord(rec record, raw []byte) {
	if rec.Type == "response" {
		s.deliverResponse(rec)
		return
	}
	if rec.Type == "agent_settled" {
		s.notifySettle()
	}
	s.bufferEvent(rec, raw)
}

// deliverResponse wakes the waiter for the command this response answers.
// Responses without an id (a parse error on our own malformed input) and
// responses for commands nobody is waiting on any more are dropped.
func (s *Session) deliverResponse(rec record) {
	s.mu.Lock()
	w, ok := s.pending[rec.ID]
	if ok {
		delete(s.pending, rec.ID)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	if rec.Success {
		w.ch <- reply{data: rec.Data}
		return
	}
	msg := rec.Error
	if msg == "" {
		msg = "command failed"
	}
	w.ch <- reply{err: errf(CodeCommandFailed, w.op, "%s", msg)}
}

// bufferEvent appends a milestone event to the bounded tail.
func (s *Session) bufferEvent(rec record, raw []byte) {
	if !bufferable(rec) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, Event{Type: rec.Type, Raw: append([]byte(nil), raw...)})
	if len(s.events) > maxBufferedEvents {
		s.events = s.events[len(s.events)-maxBufferedEvents:]
	}
}

// notifySettle advances the settle generation and wakes every waiter blocking
// on WaitForSettle. The channel is closed and replaced under the lock, so a
// waiter that missed this settle cannot deadlock on a stale channel: it either
// wakes on the closed channel and re-checks the generation, or it re-reads the
// fresh channel and waits for the next settle.
func (s *Session) notifySettle() {
	s.settleMu.Lock()
	s.settleGen++
	close(s.settleCh)
	s.settleCh = make(chan struct{})
	s.settleMu.Unlock()
}

// send writes one command and waits for its correlated response.
func (s *Session) send(op string, req request, timeout time.Duration) (reply, error) {
	if timeout <= 0 {
		timeout = defaultCommandTimeout
	}
	s.touch()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return reply{}, errf(CodeClosed, op, "session is closed")
	}
	s.seq++
	id := fmt.Sprintf("%s-%d", op, s.seq)
	req.ID = id
	req.Type = op
	ch := make(chan reply, 1)
	s.pending[id] = &waiter{op: op, ch: ch}
	s.mu.Unlock()

	payload, err := json.Marshal(req)
	if err != nil {
		s.dropPending(id)
		return reply{}, errf(CodeCommandFailed, op, "encode command: %v", err)
	}
	s.wmu.Lock()
	_, werr := s.stdin.Write(append(payload, '\n'))
	s.wmu.Unlock()
	if werr != nil {
		s.dropPending(id)
		return reply{}, errf(CodeWriteFailed, op, "write to pi: %v", werr)
	}

	select {
	case r := <-ch:
		return r, r.err
	case <-s.done:
		s.dropPending(id)
		return reply{}, errf(CodeClosed, op, "pi exited before responding")
	case <-time.After(timeout):
		s.dropPending(id)
		return reply{}, errf(CodeTimeout, op, "timed out after %s", timeout)
	}
}

func (s *Session) dropPending(id string) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

// getState sends get_state and returns the decoded state. It is also the
// readiness probe: a child that answers it speaks JSONL and is usable.
func (s *Session) getState(timeout time.Duration) (map[string]any, error) {
	r, err := s.send("get_state", request{}, timeout)
	if err != nil {
		return nil, err
	}
	var state map[string]any
	if len(r.data) == 0 || string(r.data) == "null" {
		return nil, nil
	}
	if err := json.Unmarshal(r.data, &state); err != nil {
		return nil, errf(CodeParseFailed, "get_state", "decode state: %v", err)
	}
	return state, nil
}

// State sends get_state and returns the decoded state.
func (s *Session) State() (map[string]any, error) {
	s.touch()
	return s.getState(defaultCommandTimeout)
}

// Prompt sends a prompt and returns its disposition ("started", "queued" or
// "handled"). A non-empty streamingBehavior must be "steer" or "followUp".
func (s *Session) Prompt(message, streamingBehavior string) (string, error) {
	r, err := s.send("prompt", request{Message: message, StreamingBehavior: streamingBehavior}, 0)
	if err != nil {
		return "", err
	}
	var d struct {
		Disposition string `json:"disposition"`
	}
	if len(r.data) > 0 {
		_ = json.Unmarshal(r.data, &d)
	}
	return d.Disposition, nil
}

// Bash runs a shell command through Pi's own bash tool and returns the decoded
// result.
func (s *Session) Bash(command string, excludeFromContext bool) (BashResult, error) {
	r, err := s.send("bash", request{Command: command, ExcludeFromContext: excludeFromContext}, 0)
	if err != nil {
		return BashResult{}, err
	}
	var out BashResult
	if err := json.Unmarshal(r.data, &out); err != nil {
		return BashResult{}, errf(CodeParseFailed, "bash", "decode result: %v", err)
	}
	return out, nil
}

// LastText returns the last assistant message's text, or "" when there is none
// yet (an aborted turn, or a run that only called tools).
func (s *Session) LastText() (string, error) {
	r, err := s.send("get_last_assistant_text", request{}, 0)
	if err != nil {
		return "", err
	}
	var d struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(r.data, &d); err != nil {
		return "", errf(CodeParseFailed, "get_last_assistant_text", "decode text: %v", err)
	}
	if d.Text == nil {
		return "", nil
	}
	return *d.Text, nil
}

// WaitForSettle blocks until the child reports agent_settled at least once
// more than it had when this call started, the context ends, or the session
// closes. It is the caller's way to know Pi will not continue on its own.
func (s *Session) WaitForSettle(ctx context.Context) error {
	for {
		s.settleMu.Lock()
		start := s.settleGen
		ch := s.settleCh
		s.settleMu.Unlock()

		select {
		case <-ch:
			s.settleMu.Lock()
			advanced := s.settleGen != start
			s.settleMu.Unlock()
			if advanced {
				return nil
			}
		case <-s.done:
			return errf(CodeClosed, "pi_wait", "session closed before the agent settled")
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return errf(CodeTimeout, "pi_wait", "timed out waiting for the agent to settle")
			}
			return errf(CodeClosed, "pi_wait", "canceled: %v", ctx.Err())
		}
	}
}

// Events returns buffered milestone events, optionally clearing the buffer.
func (s *Session) Events(clear bool) []Event {
	s.touch()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, len(s.events))
	copy(out, s.events)
	if clear {
		s.events = nil
	}
	return out
}

// Done returns a channel closed when the child process exits, however it ends.
// The watcher that removes dead sessions from the store waits on this channel.
func (s *Session) Done() <-chan struct{} { return s.done }

// Alive reports whether the child process is still running.
func (s *Session) Alive() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *Session) touch() { s.lastUsed.Store(time.Now().UnixNano()) }

// LastUsed reports the last time this session did work.
func (s *Session) LastUsed() time.Time { return time.Unix(0, s.lastUsed.Load()) }

// CreatedAt is when this session was opened.
func (s *Session) CreatedAt() time.Time { return s.created }

// Target is the working directory the agent runs in (its worktree).
func (s *Session) Target() string { return s.cwd }

// Model is the agent's model, or "" when Pi's default is used.
func (s *Session) Model() string { return s.model }

// Name is the session display name, or "" when not set.
func (s *Session) Name() string { return s.name }

// NewDetached returns a Session that is not connected to any child process,
// for callers — notably tests — that exercise session bookkeeping (touch,
// alive/dead state, store sweeps) without booting a real agent. It has no
// process, so Close is a no-op. alive selects whether the session models a
// live child (open done channel) or one that has already exited (closed done
// channel).
func NewDetached(cwd string, alive bool) *Session {
	s := &Session{
		cwd:      cwd,
		created:  time.Now(),
		pending:  map[string]*waiter{},
		settleCh: make(chan struct{}),
		done:     make(chan struct{}),
	}
	if !alive {
		s.doneOnce.Do(func() { close(s.done) })
	}
	return s
}

// Close stops the child process. Safe to call twice.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	// A detached session (NewDetached) has no child to signal or reap.
	if s.cmd == nil || s.cmd.Process == nil {
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		return nil
	}

	select {
	case <-s.done:
	default:
		// Closing stdin asks pi for an orderly shutdown; it disposes the
		// runtime and waits for pending work before exiting. Escalate to
		// SIGKILL if it lingers.
		_ = s.stdin.Close()
		select {
		case <-s.done:
		case <-time.After(closeGrace):
			_ = s.cmd.Process.Kill()
		}
	}
	_ = s.stdin.Close()
	return reaper.Wait(s.cmd)
}
