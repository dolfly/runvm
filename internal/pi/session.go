package pi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dolfly/runvm/internal/reaper"
	"github.com/smallnest/pigo/agent"
)

// maxBufferedEvents bounds the event tail so a chatty agent cannot grow the
// server's memory without bound.
const maxBufferedEvents = 500

// maxBashOutput caps a single bash result so a command that dumps a huge file
// cannot blow the server's memory; the tail is dropped and Truncated set.
const maxBashOutput = 256 * 1024

// Options configures one pigo agent session.
type Options struct {
	// Cwd is the working directory the agent is rooted at — typically a git
	// worktree, so the agent operates on that checkout. It must exist.
	Cwd string
	// Model and Provider select the agent's model. Empty Model uses pigo's
	// default ("openrouter/free"); Provider disambiguates an ambiguous model.
	Model    string
	Provider string
	// BaseURL + Protocol point the session at a custom OpenAI- or
	// Anthropic-compatible endpoint (Protocol is "openai" or "anthropic").
	BaseURL  string
	Protocol string
	// APIKey overrides the provider's usual environment variable. Empty means
	// "read the provider's env var" (e.g. ANTHROPIC_API_KEY). Keys are held by
	// pigo's credential store and never logged.
	APIKey string
	// Name is a display-only label; pigo's embedded SDK has no session naming.
	Name string
}

// Session is one pigo agent rooted at a working directory. A pigo agent.Session
// is not safe for concurrent use, so all Prompt, Bash and Close operations
// serialize through an internal mutex; prompts run on a background goroutine
// while the MCP call returns immediately.
type Session struct {
	mu    sync.Mutex // serializes agent.StreamEvents and agent.Close
	agent *agent.Session

	// Immutable after Open: snapshots taken so reads never touch the agent
	// concurrently with a run.
	cwd      string
	model    string
	provider string
	tools    []string
	name     string

	lastUsed atomic.Int64
	created  time.Time

	// launchMu guards closed and prompt registration against Close's
	// cancel-and-wait, so no prompt can start after Close begins.
	launchMu sync.Mutex
	closed   atomic.Bool
	done     chan struct{}

	// runCtx is canceled by Close to interrupt an in-flight agent run.
	runCtx context.Context
	cancel context.CancelFunc

	// pending counts queued-or-running prompts; it drives the busy flag and the
	// started/queued disposition.
	pending atomic.Int64

	// dispatch hands prompts FIFO tickets so a "queued" prompt runs after every
	// prompt submitted before it — goroutine scheduling alone does not guarantee
	// submission order. StreamEvents itself still runs under mu.
	dispMu   sync.Mutex
	dispCond *sync.Cond
	dispNext int64 // next ticket to hand out
	dispNow  int64 // ticket whose turn it is

	lastMu   sync.Mutex
	lastText string
	lastErr  error

	eventsMu sync.Mutex
	events   []Event

	settleMu  sync.Mutex
	settleGen int64
	settleCh  chan struct{}
}

// Open builds a pigo session and validates its configuration up front, so a
// missing working directory, an unknown model/provider, or an invalid option
// is reported here rather than on the first prompt. No network call is made:
// the provider is contacted only by Prompt / PromptWait.
func Open(opts Options) (*Session, error) {
	var aos []agent.Option
	if opts.Cwd != "" {
		aos = append(aos, agent.WithWorkingDir(opts.Cwd))
	}
	if opts.Model != "" {
		aos = append(aos, agent.WithModel(opts.Model))
	}
	if opts.Provider != "" {
		aos = append(aos, agent.WithProvider(opts.Provider))
	}
	if opts.BaseURL != "" {
		aos = append(aos, agent.WithBaseURL(opts.BaseURL))
		if opts.Protocol != "" {
			aos = append(aos, agent.WithProtocol(opts.Protocol))
		}
	}
	if opts.APIKey != "" {
		aos = append(aos, agent.WithAPIKey(opts.APIKey))
	}
	ag, err := agent.New(aos...)
	if err != nil {
		return nil, errf(CodeSpawnFailed, "pi_open", "%v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s := &Session{
		agent:    ag,
		cwd:      ag.WorkingDir(),
		model:    ag.Model(),
		provider: ag.Provider(),
		tools:    ag.ToolNames(),
		name:     opts.Name,
		created:  time.Now(),
		done:     make(chan struct{}),
		runCtx:   runCtx,
		cancel:   cancel,
		settleCh: make(chan struct{}),
	}
	s.dispCond = sync.NewCond(&s.dispMu)
	// Create-time touch matters: an untouched session reads as "idle since
	// 1970" and the idle reaper would close it before its first call.
	s.touch()
	return s, nil
}

// Prompt launches a prompt in the background and returns its disposition:
// "started" (no other turn was in flight) or "queued" (a turn is already
// running; this one runs after it). Observe the run through pi_wait, pi_state
// and pi_events; read its final text with PromptWait.
func (s *Session) Prompt(message string) (string, error) {
	s.launchMu.Lock()
	if s.closed.Load() {
		s.launchMu.Unlock()
		return "", errf(CodeClosed, "pi_prompt", "session is closed")
	}
	ticket := s.takeTicket()
	n := s.pending.Add(1)
	s.launchMu.Unlock()

	s.touch()
	go func() {
		text, err := s.runTurn(ticket, s.runCtx, message)
		// Decrement before finishRun so notifySettle fires only after pending
		// reflects the finished turn; WaitForSettle's "already settled" check
		// reads both under settleMu.
		s.pending.Add(-1)
		s.finishRun(text, err)
	}()
	if n == 1 {
		return "started", nil
	}
	return "queued", nil
}

// PromptWait runs a prompt to completion and returns the agent's final text.
// It serializes with any in-flight prompt on the same session, and honors both
// ctx (the caller's deadline) and Close (which interrupts the run).
func (s *Session) PromptWait(ctx context.Context, message string) (string, error) {
	s.launchMu.Lock()
	if s.closed.Load() {
		s.launchMu.Unlock()
		return "", errf(CodeClosed, "pi_prompt", "session is closed")
	}
	ticket := s.takeTicket()
	s.pending.Add(1)
	s.launchMu.Unlock()

	s.touch()
	rctx, cancel := mergeContext(s.runCtx, ctx)
	defer cancel()
	text, err := s.runTurn(ticket, rctx, message)
	// Decrement before finishRun; see Prompt.
	s.pending.Add(-1)
	s.finishRun(text, err)
	return text, err
}

// takeTicket reserves the next FIFO dispatch slot for a prompt.
func (s *Session) takeTicket() int64 {
	s.dispMu.Lock()
	t := s.dispNext
	s.dispNext++
	s.dispMu.Unlock()
	return t
}

// runTurn waits for its FIFO ticket, runs one agent turn under mu, then
// advances the ticket so the next prompt in submission order can start.
func (s *Session) runTurn(ticket int64, ctx context.Context, message string) (string, error) {
	s.dispMu.Lock()
	for ticket != s.dispNow {
		s.dispCond.Wait()
	}
	s.dispMu.Unlock()

	defer func() {
		s.dispMu.Lock()
		s.dispNow++
		s.dispCond.Broadcast()
		s.dispMu.Unlock()
	}()

	return s.runSafe(ctx, message)
}

// runSafe runs one agent turn, converting a panic in pigo's internals into a
// coded error so a bug in one session's run cannot take down the whole server.
func (s *Session) runSafe(ctx context.Context, message string) (text string, err error) {
	defer func() {
		if r := recover(); r != nil {
			text, err = "", errf(CodeCommandFailed, "pi_prompt", "agent panic: %v", r)
		}
	}()
	return s.run(ctx, message)
}

// run executes one StreamEvents turn under s.mu. The closed re-check after
// acquiring the mutex closes the race where Close marks the session closed
// while a prompt is still waiting for its turn.
func (s *Session) run(ctx context.Context, message string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return "", errf(CodeClosed, "pi_prompt", "session is closed")
	}
	text, err := s.agent.StreamEvents(ctx, message, s.onEvent)
	return mapRunErr(text, err)
}

// mapRunErr turns pigo's run error into a stable code. Canceled means the
// session closed mid-turn; deadline means the caller's timeout fired; anything
// else is a model/provider failure whose text is preserved.
func mapRunErr(text string, err error) (string, error) {
	if err == nil {
		return text, nil
	}
	switch {
	case errors.Is(err, context.Canceled):
		return text, errf(CodeClosed, "pi_prompt", "session closed")
	case errors.Is(err, context.DeadlineExceeded):
		return text, errf(CodeTimeout, "pi_prompt", "timed out")
	default:
		return text, errf(CodeCommandFailed, "pi_prompt", "%v", err)
	}
}

// finishRun records a run's outcome: the last text and error, a settle
// milestone (and an error milestone on failure), and wakes pi_wait waiters.
func (s *Session) finishRun(text string, err error) {
	s.lastMu.Lock()
	s.lastText = text
	s.lastErr = err
	s.lastMu.Unlock()
	if err != nil {
		s.bufferEvent(Event{Type: "agent_error", Error: err.Error()})
	}
	s.bufferEvent(Event{Type: "agent_settled"})
	s.notifySettle()
}

// onEvent buffers a pigo milestone event; deltas are dropped.
func (s *Session) onEvent(ev agent.Event) {
	e := toEvent(ev)
	if e == nil {
		return
	}
	s.bufferEvent(*e)
}

// toEvent maps a pigo SDK event onto the pi Event vocabulary. Streaming deltas
// (message/thinking text, partial tool output) map to nil and are dropped.
func toEvent(ev agent.Event) *Event {
	switch v := ev.(type) {
	case agent.MessageEndEvent:
		return &Event{Type: "message_end", Text: v.Text}
	case agent.ToolExecutionStartEvent:
		return &Event{Type: "tool_execution_start", Tool: v.ToolName, Args: v.Arguments}
	case agent.ToolExecutionEndEvent:
		return &Event{Type: "tool_execution_end", Tool: v.ToolName, IsError: v.IsError, Result: toolResultSummary(v.Result)}
	case agent.UsageEvent:
		return &Event{Type: "usage", InputTokens: v.Usage.InputTokens, OutputTokens: v.Usage.OutputTokens}
	}
	return nil
}

// toolResultSummary condenses a tool result to one short text block for the
// event buffer.
func toolResultSummary(r agent.ToolResult) string {
	for _, c := range r.Content {
		if c.Type == agent.ToolResultContentText && c.Text != "" {
			const cap = 500
			if len(c.Text) > cap {
				return c.Text[:cap] + "…"
			}
			return c.Text
		}
	}
	return ""
}

// Bash runs a shell command in the session's working directory and returns its
// output and exit code. A non-zero exit code is data, not an error.
func (s *Session) Bash(ctx context.Context, command string) (BashResult, error) {
	if s.closed.Load() {
		return BashResult{}, errf(CodeClosed, "pi_bash", "session is closed")
	}
	s.touch()

	// Route the child through the reaper. In the real binary main installs a
	// SIGCHLD loop that reaps every child with wait4(-1); a bare cmd.Run() or
	// cmd.Wait() would race it for the same child and intermittently report
	// "waitid: no child processes" under concurrency. Start is idempotent, so
	// calling it here is a no-op when main already started it, and makes Bash
	// correct in a test process (which never calls Start).
	reaper.Start()

	cmd := shellCmd(command)
	cmd.Dir = s.cwd
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return BashResult{}, errf(CodeCommandFailed, "pi_bash", "stdout pipe: %v", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return BashResult{}, errf(CodeCommandFailed, "pi_bash", "stderr pipe: %v", err)
	}

	if _, err := reaper.StartCmd(cmd); err != nil {
		return BashResult{}, errf(CodeCommandFailed, "pi_bash", "%v", err)
	}

	// Drain stdout and stderr concurrently into one capped buffer. Both must
	// be read, otherwise a chatty stderr fills its pipe and the child blocks
	// while stdout is still being read.
	var out cappedBuffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(&out, stdout) }()
	go func() { defer wg.Done(); _, _ = io.Copy(&out, stderr) }()
	wg.Wait()

	err = reaper.Wait(cmd)
	res := BashResult{Output: out.String(), Truncated: out.Truncated()}
	if err == nil {
		return res, nil
	}
	var ee *reaper.ExitError
	if errors.As(err, &ee) {
		if ee.Signal != nil {
			// Killed by a signal, not a normal exit: report as a failure
			// rather than fabricating an exit code.
			return BashResult{}, errf(CodeCommandFailed, "pi_bash", "%v", err)
		}
		res.ExitCode = ee.Code
		return res, nil
	}
	// Not an exit error: the shell was killed by the caller's deadline, or it
	// could not start at all.
	if ctx.Err() != nil {
		return BashResult{}, errf(CodeTimeout, "pi_bash", "timed out or canceled")
	}
	return BashResult{}, errf(CodeCommandFailed, "pi_bash", "%v", err)
}

// WaitForSettle blocks until the agent settles, ctx ends, or the session
// closes. If a prompt has already settled and none is in flight, it returns
// immediately rather than waiting for a settle that has already happened.
func (s *Session) WaitForSettle(ctx context.Context) error {
	for {
		select {
		case <-s.done:
			return errf(CodeClosed, "pi_wait", "session closed before the agent settled")
		default:
		}

		s.settleMu.Lock()
		if s.settleGen > 0 && s.pending.Load() == 0 {
			s.settleMu.Unlock()
			return nil
		}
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

// State returns a read-only snapshot of the session: its model, provider,
// working directory, tool set, and whether a prompt is queued or running.
func (s *Session) State() map[string]any {
	tools := make([]string, len(s.tools))
	copy(tools, s.tools)
	return map[string]any{
		"model":       s.model,
		"provider":    s.provider,
		"working_dir": s.cwd,
		"busy":        s.pending.Load() > 0,
		"tools":       tools,
	}
}

// Events returns buffered milestone events, optionally clearing the buffer.
func (s *Session) Events(clear bool) []Event {
	s.touch()
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	out := make([]Event, len(s.events))
	copy(out, s.events)
	if clear {
		s.events = nil
	}
	return out
}

// Alive reports whether the session is still open. A pigo session lives until
// Close; there is no child process that can die on its own.
func (s *Session) Alive() bool { return !s.closed.Load() }

func (s *Session) bufferEvent(e Event) {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	s.events = append(s.events, e)
	if len(s.events) > maxBufferedEvents {
		s.events = s.events[len(s.events)-maxBufferedEvents:]
	}
}

// notifySettle advances the settle generation and wakes every waiter blocking
// on WaitForSettle. The channel is closed and replaced under the lock, so a
// waiter that missed this settle cannot deadlock on a stale channel.
func (s *Session) notifySettle() {
	s.settleMu.Lock()
	s.settleGen++
	close(s.settleCh)
	s.settleCh = make(chan struct{})
	s.settleMu.Unlock()
}

func (s *Session) touch() { s.lastUsed.Store(time.Now().UnixNano()) }

// LastUsed reports the last time this session did work.
func (s *Session) LastUsed() time.Time { return time.Unix(0, s.lastUsed.Load()) }

// CreatedAt is when this session was opened.
func (s *Session) CreatedAt() time.Time { return s.created }

// Target is the working directory the agent is rooted at (its worktree).
func (s *Session) Target() string { return s.cwd }

// Model is the agent's model id.
func (s *Session) Model() string { return s.model }

// Name is the session display label, or "" when not set.
func (s *Session) Name() string { return s.name }

// Close stops the session. It interrupts any in-flight run, waits for it to
// release the agent, then releases the agent's resources. Safe to call twice.
func (s *Session) Close() error {
	s.launchMu.Lock()
	if s.closed.Load() {
		s.launchMu.Unlock()
		return nil
	}
	s.closed.Store(true)
	close(s.done)
	s.cancel()
	s.launchMu.Unlock()

	s.mu.Lock()
	err := s.agent.Close()
	s.mu.Unlock()
	return err
}

// mergeContext returns a context canceled when either base or other is done.
func mergeContext(base, other context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(base)
	stop := context.AfterFunc(other, cancel)
	return ctx, func() { stop(); cancel() }
}

// shellCmd builds a command that runs command through the platform shell.
func shellCmd(command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/C", command)
	}
	return exec.Command("sh", "-c", command)
}

// cappedBuffer caps total output at maxBashOutput and flags the truncation.
// Writes come from two drainers (stdout and stderr), so it is mutex-guarded.
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() >= maxBashOutput {
		c.truncated = true
		return len(p), nil
	}
	room := maxBashOutput - c.buf.Len()
	if len(p) > room {
		_, _ = c.buf.Write(p[:room])
		c.truncated = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *cappedBuffer) Truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}
