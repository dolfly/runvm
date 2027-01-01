package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/pi"
	"github.com/dolfly/runvm/internal/policy"
)

// registerPITools adds the pi_* tool family. Pi is a coding agent hosted as a
// long-lived child process; the tools expose one session per process, prompt
// it, run shell commands through its own bash tool, and wait for it to settle.
func (s *Set) registerPITools(srv *mcp.Server) {
	srv.Add(mcp.Tool{
		Name: "pi_open",
		Description: "Open a Pi coding-agent session in a child process (pi --mode rpc --no-session). " +
			"Returns a session id. The agent runs in \"cwd\" (default: the server's working directory) — point it at a " +
			"git worktree to have it operate on that checkout. One session is one process, so two sessions can run in " +
			"parallel without cross-talk. Set \"model\" (and \"provider\" when the model needs a specific one) to pick a " +
			"model, or omit them to use Pi's configured default. \"no_session\": true (the default) is ephemeral; set it to " +
			"false and give \"session_dir\" to persist the conversation.",
		InputSchema: object(map[string]any{
			"cwd":         str("Working directory the agent runs in, typically a git worktree (default: server cwd)"),
			"model":       str("Model pattern or id for the agent; omit to use Pi's default"),
			"provider":    str("Provider to search for --model (only needed with an ambiguous model)"),
			"name":        str("Session display name (--name)"),
			"session_dir": str("Directory for session storage (--session-dir; requires no_session:false)"),
			"no_session":  boolean("Don't save the session (ephemeral). Default true."),
			"env":         objectFields(map[string]any{"type": "string"}, "Extra environment variables for the child"),
		}),
		Handler: s.piOpen,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "pi_prompt",
		Description: "Send a message to a pi session and return how Pi queued it (\"started\", \"queued\" or \"handled\"). " +
			"The prompt is accepted immediately while the agent works asynchronously: set \"wait\": true to block until the " +
			"agent settles and return its last text, or poll pi_wait / pi_state. \"streaming_behavior\" is \"steer\" or " +
			"\"followUp\" when this message continues a turn already in flight.",
		InputSchema: object(map[string]any{
			"session":            str("Session id from pi_open"),
			"message":            str("The prompt to send to the agent"),
			"streaming_behavior": str("steer | followUp — only when steering a turn already in flight"),
			"wait":               boolean("Wait for the agent to settle and return its last text (default false)"),
		}, "session", "message"),
		Handler: s.piPrompt,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "pi_bash",
		Description: "Run a shell command through Pi's own bash tool and return its output and exit code. " +
			"The command runs in the session's working directory, so it sees the worktree's files. Set " +
			"\"exclude_from_context\": true to keep the output out of the agent's context. Unlike a raw shell, the result " +
			"is a stable struct: output, exit_code, cancelled, truncated — a non-zero exit is data, not an exception.",
		InputSchema: object(map[string]any{
			"session":              str("Session id from pi_open"),
			"command":              str("The shell command to run"),
			"exclude_from_context": boolean("Keep the output out of the agent's context (default false)"),
		}, "session", "command"),
		Handler: s.piBash,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name:        "pi_wait",
		Description: "Block until the session's agent settles (it has no further work to do on its own). Poll pi_state to distinguish a queued turn from an idle one.",
		InputSchema: object(map[string]any{
			"session":    str("Session id from pi_open"),
			"timeout_ms": num("Max wait in milliseconds; unset waits until the call's own deadline"),
		}, "session"),
		Handler: s.piWait,
	})

	srv.Add(mcp.Tool{
		Name:        "pi_state",
		Description: "Return the session's current state from Pi's get_state (queue, current turn, idle state). Read-only; does not touch the agent.",
		InputSchema: object(map[string]any{"session": str("Session id from pi_open")}, "session"),
		Handler:     s.piState,
	})

	srv.Add(mcp.Tool{
		Name: "pi_events",
		Description: "Return buffered session events (agent lifecycle, turns, tool runs, settle) since the last read, and clear the buffer. " +
			"High-frequency message deltas are consumed, not buffered; the authoritative text comes from pi_prompt(wait) or Pi's own get_messages.",
		InputSchema: object(map[string]any{
			"session": str("Session id from pi_open"),
			"clear":   boolean("Clear the buffer after returning it (default true)"),
		}, "session"),
		Handler: s.piEvents,
	})

	srv.Add(mcp.Tool{
		Name:        "pi_close",
		Description: "Close a pi session and stop its child process. Idempotent: closing a missing or already-closed session is reported, not fatal.",
		InputSchema: object(map[string]any{"session": str("Session id from pi_open")}, "session"),
		Handler:     s.piClose,
		Policy:      policy.Meta{Action: policy.ActionCommit, Axes: policy.AxisShell},
	})
}

// piSession resolves a pi session id from the store, with the open tool named
// in the error so the model knows how to recover.
func (s *Set) piSession(id string) (*pi.Session, error) {
	sess, ok := s.Pi.Get(id)
	if !ok {
		return nil, fmt.Errorf("unknown pi session %q (open one with pi_open)", id)
	}
	return sess, nil
}

func (s *Set) piOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Cwd        string            `json:"cwd"`
		Model      string            `json:"model"`
		Provider   string            `json:"provider"`
		Name       string            `json:"name"`
		SessionDir string            `json:"session_dir"`
		NoSession  *bool             `json:"no_session"`
		Env        map[string]string `json:"env"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := s.reserved(); err != nil {
		return nil, fmt.Errorf("pi_open: %w", err)
	}
	noSession := true
	if a.NoSession != nil {
		noSession = *a.NoSession
	}
	if !noSession && strings.TrimSpace(a.SessionDir) == "" {
		// A persistent session needs somewhere to persist; refuse rather than
		// silently write into Pi's default and surprise the caller.
		return nil, fmt.Errorf("pi_open: no_session:false requires session_dir")
	}
	sess, err := pi.Open(pi.Options{
		Cwd:        a.Cwd,
		Model:      a.Model,
		Provider:   a.Provider,
		Name:       a.Name,
		SessionDir: a.SessionDir,
		NoSession:  noSession,
		Env:        a.Env,
	})
	if err != nil {
		return nil, fmt.Errorf("pi_open: %w", err)
	}
	id := s.Pi.Add(sess)
	s.recordSession()
	s.watchPi(id, sess)
	return map[string]any{
		"session":    id,
		"cwd":        sess.Target(),
		"no_session": noSession,
	}, nil
}

func (s *Set) piPrompt(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session           string `json:"session"`
		Message           string `json:"message"`
		StreamingBehavior string `json:"streaming_behavior"`
		Wait              *bool  `json:"wait"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.piSession(a.Session)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, fmt.Errorf("pi_prompt: message is required")
	}
	if sb := a.StreamingBehavior; sb != "" && sb != "steer" && sb != "followUp" {
		return nil, fmt.Errorf("pi_prompt: streaming_behavior must be \"steer\", \"followUp\" or empty, got %q", sb)
	}
	disposition, err := sess.Prompt(a.Message, a.StreamingBehavior)
	if err != nil {
		return nil, fmt.Errorf("pi_prompt: %w", err)
	}
	out := map[string]any{"disposition": disposition}
	if a.Wait != nil && *a.Wait {
		if err := sess.WaitForSettle(ctx); err != nil {
			return nil, fmt.Errorf("pi_prompt: %w", err)
		}
		out["settled"] = true
		text, err := sess.LastText()
		if err != nil {
			return nil, fmt.Errorf("pi_prompt: %w", err)
		}
		out["last_text"] = text
	}
	return out, nil
}

func (s *Set) piBash(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session            string `json:"session"`
		Command            string `json:"command"`
		ExcludeFromContext *bool  `json:"exclude_from_context"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.piSession(a.Session)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Command) == "" {
		return nil, fmt.Errorf("pi_bash: command is required")
	}
	exclude := a.ExcludeFromContext != nil && *a.ExcludeFromContext
	res, err := sess.Bash(a.Command, exclude)
	if err != nil {
		return nil, fmt.Errorf("pi_bash: %w", err)
	}
	return map[string]any{
		"output":    res.Output,
		"exit_code": res.ExitCode,
		"cancelled": res.Cancelled,
		"truncated": res.Truncated,
	}, nil
}

func (s *Set) piWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session   string `json:"session"`
		TimeoutMS int    `json:"timeout_ms"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.piSession(a.Session)
	if err != nil {
		return nil, err
	}
	cctx := ctx
	cancel := func() {}
	if a.TimeoutMS > 0 {
		cctx, cancel = context.WithTimeout(ctx, time.Duration(a.TimeoutMS)*time.Millisecond)
	}
	defer cancel()
	if err := sess.WaitForSettle(cctx); err != nil {
		return nil, fmt.Errorf("pi_wait: %w", err)
	}
	return map[string]any{"settled": true}, nil
}

func (s *Set) piState(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.piSession(a.Session)
	if err != nil {
		return nil, err
	}
	state, err := sess.State()
	if err != nil {
		return nil, fmt.Errorf("pi_state: %w", err)
	}
	return state, nil
}

func (s *Set) piEvents(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Clear   *bool  `json:"clear"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	sess, err := s.piSession(a.Session)
	if err != nil {
		return nil, err
	}
	clear := true
	if a.Clear != nil {
		clear = *a.Clear
	}
	events := sess.Events(clear)
	return map[string]any{"count": len(events), "events": events}, nil
}

func (s *Set) piClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	gone, err := s.closePi(a.Session)
	if err != nil {
		return nil, fmt.Errorf("pi_close: %w", err)
	}
	if !gone {
		return nil, fmt.Errorf("pi_close: unknown session %q", a.Session)
	}
	return map[string]any{"closed": a.Session}, nil
}
