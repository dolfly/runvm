// Package pi hosts a pigo coding agent — the Go reimplementation of Pi — inside
// the runvm process, and exposes it through the pi_* tool family.
//
// One pi_open call is one pigo agent.Session rooted at a working directory
// (typically a git worktree). The agent runs in-process, so the Docker image
// needs no Node or Pi CLI: pigo is compiled into the runvm binary. A Session is
// not safe for concurrent use, so every Session serializes its own Prompt,
// Bash and Close calls, and prompts run on a background goroutine while the MCP
// call returns immediately. MCP stays the single entry point: pigo is one more
// backend, not a second protocol.
package pi

import (
	"encoding/json"
	"fmt"
)

// BashResult is the outcome of a shell command run in a session's working
// directory. A non-zero ExitCode is data, not an error: the command ran and
// answered, it just answered "failed".
type BashResult struct {
	Output    string `json:"output"`
	ExitCode  int    `json:"exit_code"`
	Cancelled bool   `json:"cancelled"`
	Truncated bool   `json:"truncated"`
}

// Event is one buffered milestone event from an agent run. High-frequency
// streaming deltas (message/thinking text, partial tool output) are consumed
// and dropped; the authoritative text arrives as message_end and through
// PromptWait / the last_text field.
type Event struct {
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	Tool         string          `json:"tool,omitempty"`
	Args         json.RawMessage `json:"args,omitempty"`
	Result       string          `json:"result,omitempty"`
	IsError      bool            `json:"is_error,omitempty"`
	Error        string          `json:"error,omitempty"`
	InputTokens  int             `json:"input_tokens,omitempty"`
	OutputTokens int             `json:"output_tokens,omitempty"`
}

// Code is the stable failure vocabulary of the pi backend. Every error the
// Session returns carries one of these codes, so a caller (and a test) can
// branch on the kind of failure without string-matching messages.
type Code string

const (
	// CodeOK is not an error code; it exists so callers have a named success
	// value to compare against.
	CodeOK Code = "ok"
	// CodeSpawnFailed means the pigo session could not be constructed: an
	// invalid working directory, an unknown tool name, an invalid thinking
	// level, or an unresolvable provider.
	CodeSpawnFailed Code = "spawn_failed"
	// CodeClosed means the session was already closed, or the agent run was
	// canceled because the session closed mid-turn.
	CodeClosed Code = "closed"
	// CodeCommandFailed means the agent rejected or failed a prompt — a model
	// or provider error, preserved in the message rather than swallowed.
	CodeCommandFailed Code = "command_failed"
	// CodeTimeout means an operation did not finish within its deadline.
	CodeTimeout Code = "timeout"
)

// Error is a pi backend failure. Code is the stable, testable part; the
// message is for humans and carries the underlying cause via Unwrap.
type Error struct {
	Code Code
	Op   string
	Err  error
}

func (e *Error) Error() string {
	if e.Op == "" {
		return fmt.Sprintf("%s: %v", e.Code, e.Err)
	}
	return fmt.Sprintf("%s: %s: %v", e.Op, e.Code, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// errf builds a coded error. op names the tool or operation that failed.
func errf(code Code, op, format string, args ...any) *Error {
	return &Error{Code: code, Op: op, Err: fmt.Errorf(format, args...)}
}
