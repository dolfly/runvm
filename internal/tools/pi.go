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

// registerPITools adds the pi_* tool family. Pi here is pigo, the Go
// reimplementation of the Pi coding agent, compiled into the runvm binary and
// hosted in-process: no Node, Pi CLI, or child process is needed at runtime.
// One pi_open call is one agent session rooted at a working directory
// (typically a git worktree). MCP stays the single entry point; pigo is one
// more backend, not a second protocol.
func (s *Set) registerPITools(srv *mcp.Server) {
	srv.Add(mcp.Tool{
		Name: "pi_open",
		Description: "Open a Pi coding-agent session in-process (pigo, the Go Pi reimplementation; no child process). " +
			"Returns a session id. The agent is rooted at \"cwd\" (default: the server's working directory) — point it at a " +
			"git worktree to have it operate on that checkout. One session is one agent instance, so two sessions can run " +
			"in parallel without cross-talk. Set \"model\" (and \"provider\" when the model needs a specific one) to pick a " +
			"model, or omit them to use the default (openrouter/free). To use a custom endpoint, set \"base_url\" and " +
			"\"protocol\" (\"openai\" or \"anthropic\"); optionally pass \"api_key\" to override the provider's env var.",
		InputSchema: object(map[string]any{
			"cwd":      str("Working directory the agent runs in, typically a git worktree (default: server cwd)"),
			"model":    str("Model id for the agent; omit to use the default (openrouter/free)"),
			"provider": str("Provider to use with --model (only needed with an ambiguous model)"),
			"base_url": str("Custom API endpoint base URL (pair with \"protocol\")"),
			"protocol": str("Wire protocol for base_url: \"openai\" or \"anthropic\""),
			"api_key":  str("API key override for the provider (default: the provider's env var)"),
			"name":     str("Session display name"),
		}),
		Handler: s.piOpen,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "pi_prompt",
		Description: "Send a message to a pi session. Without \"wait\", the prompt is queued and returns immediately with " +
			"a disposition (\"started\" if no other turn was in flight, \"queued\" if one was); observe the run with " +
			"pi_wait / pi_state / pi_events. With \"wait\": true, the call blocks until the agent settles and returns its " +
			"final text (disposition \"handled\").",
		InputSchema: object(map[string]any{
			"session": str("Session id from pi_open"),
			"message": str("The prompt to send to the agent"),
			"wait":    boolean("Wait for the agent to settle and return its final text (default false)"),
		}, "session", "message"),
		Handler: s.piPrompt,
		Policy:  policy.Meta{Axes: policy.AxisShell},
	})

	srv.Add(mcp.Tool{
		Name: "pi_bash",
		Description: "Run a shell command in the session's working directory and return its output and exit code. " +
			"The command sees the worktree's files. The result is a stable struct: output, exit_code, cancelled, " +
			"truncated — a non-zero exit is data, not an exception.",
		InputSchema: object(map[string]any{
			"session": str("Session id from pi_open"),
			"command": str("The shell command to run"),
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
		Description: "Return the session's current state: model, provider, working directory, tool set, and whether a prompt is queued or running. Read-only; does not touch the agent.",
		InputSchema: object(map[string]any{"session": str("Session id from pi_open")}, "session"),
		Handler:     s.piState,
	})

	srv.Add(mcp.Tool{
		Name: "pi_events",
		Description: "Return buffered session events (message_end, tool runs, usage, settle, errors) since the last read, and clear the buffer. " +
			"High-frequency message deltas are consumed, not buffered; the authoritative text comes from pi_prompt(wait:true).",
		InputSchema: object(map[string]any{
			"session": str("Session id from pi_open"),
			"clear":   boolean("Clear the buffer after returning it (default true)"),
		}, "session"),
		Handler: s.piEvents,
	})

	srv.Add(mcp.Tool{
		Name:        "pi_close",
		Description: "Close a pi session and release its resources. Idempotent: closing a missing or already-closed session is reported, not fatal.",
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
		Cwd      string `json:"cwd"`
		Model    string `json:"model"`
		Provider string `json:"provider"`
		BaseURL  string `json:"base_url"`
		Protocol string `json:"protocol"`
		APIKey   string `json:"api_key"`
		Name     string `json:"name"`
	}
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := s.reserved(); err != nil {
		return nil, fmt.Errorf("pi_open: %w", err)
	}
	sess, err := pi.Open(pi.Options{
		Cwd:      a.Cwd,
		Model:    a.Model,
		Provider: a.Provider,
		BaseURL:  a.BaseURL,
		Protocol: a.Protocol,
		APIKey:   a.APIKey,
		Name:     a.Name,
	})
	if err != nil {
		return nil, fmt.Errorf("pi_open: %w", err)
	}
	id := s.Pi.Add(sess)
	s.recordSession()
	return map[string]any{
		"session": id,
		"cwd":     sess.Target(),
	}, nil
}

func (s *Set) piPrompt(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Message string `json:"message"`
		Wait    *bool  `json:"wait"`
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
	if a.Wait != nil && *a.Wait {
		// Synchronous: run the turn to completion and return its text. This is
		// one atomic operation, so there is no window in which a settle can be
		// missed between "send" and "wait".
		text, err := sess.PromptWait(ctx, a.Message)
		if err != nil {
			return nil, fmt.Errorf("pi_prompt: %w", err)
		}
		return map[string]any{
			"disposition": "handled",
			"settled":     true,
			"last_text":   text,
		}, nil
	}
	disposition, err := sess.Prompt(a.Message)
	if err != nil {
		return nil, fmt.Errorf("pi_prompt: %w", err)
	}
	return map[string]any{"disposition": disposition}, nil
}

func (s *Set) piBash(ctx context.Context, raw json.RawMessage) (any, error) {
	var a struct {
		Session string `json:"session"`
		Command string `json:"command"`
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
	res, err := sess.Bash(ctx, a.Command)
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
	return sess.State(), nil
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
