// Package pi drives a Pi coding agent as a long-lived child process over its
// JSONL RPC protocol.
//
// Pi's RPC mode ("pi --mode rpc") is a bidirectional, line-delimited JSON
// stream on the child's stdin/stdout: commands go in, responses and session
// events come out. runvm hosts one pi process per session — mirroring how h5
// hosts one page per process — correlates command responses by id, buffers a
// bounded tail of session events, and exposes the whole thing as a pi_* tool
// family through the MCP surface. MCP stays the single entry point: pi is one
// more backend, not a second RPC dialect.
//
// The wire contract is Pi's own, documented at
// https://github.com/earendil-works/pi/blob/main/packages/coding-agent/src/modes/rpc
// (RPC mode, commands, and the JSON event stream). Only the records this
// backend consumes are modelled here; the rest are buffered verbatim.
package pi

import (
	"encoding/json"
	"fmt"
)

// request is one command written to the child's stdin. Only the fields a given
// command type uses are set; encoding/json omits the rest, so an empty field
// never becomes a spurious zero value on the wire.
type request struct {
	ID                 string `json:"id,omitempty"`
	Type               string `json:"type"`
	Message            string `json:"message,omitempty"`
	StreamingBehavior  string `json:"streamingBehavior,omitempty"`
	Command            string `json:"command,omitempty"`
	ExcludeFromContext bool   `json:"excludeFromContext,omitempty"`
}

// record is one line from the child's stdout. Type tells the consumer which
// family it belongs to; the remaining fields are read only by the consumers
// that care, so a record can carry more than this struct models and still
// decode.
type record struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command,omitempty"`
	Success bool            `json:"success"`
	Error   string          `json:"error,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Aborted bool            `json:"aborted,omitempty"`

	// assistantMessageEvent is the nested update on message_update records;
	// its type decides whether a message_update is a milestone worth buffering
	// or a high-frequency delta.
	AssistantMessageEvent struct {
		Type string `json:"type"`
	} `json:"assistantMessageEvent,omitempty"`
}

// Event is one buffered session event, kept as it appeared on the wire. The
// buffer holds a bounded tail (see maxBufferedEvents), so a run that streams a
// lot of text cannot grow the server's memory without bound.
type Event struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"raw"`
}

// Code is the stable failure vocabulary of the pi backend. Every error the
// Session returns carries one of these codes, so a caller (and a test) can
// branch on the kind of failure without string-matching messages.
type Code string

const (
	// CodeOK is not an error code; it exists so callers have a named success
	// value to compare against.
	CodeOK Code = "ok"
	// CodeSpawnFailed means the pi child could not be started at all.
	CodeSpawnFailed Code = "spawn_failed"
	// CodeNotReady means the child started but never answered the readiness
	// probe (get_state), so it was torn down.
	CodeNotReady Code = "not_ready"
	// CodeClosed means the session was already closed, or the child exited
	// before an answer arrived.
	CodeClosed Code = "closed"
	// CodeWriteFailed means a command could not be written to the child.
	CodeWriteFailed Code = "write_failed"
	// CodeCommandFailed means the child answered a command with success:false.
	CodeCommandFailed Code = "command_failed"
	// CodeParseFailed means the child's reply could not be decoded.
	CodeParseFailed Code = "parse_failed"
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

// errf builds a coded error. op names the command or tool that failed.
func errf(code Code, op, format string, args ...any) *Error {
	return &Error{Code: code, Op: op, Err: fmt.Errorf(format, args...)}
}

// bufferable reports whether a record is worth keeping in the bounded event
// buffer. Milestone events (turns, messages, tool results, settle, compaction,
// retries, errors) are kept; high-frequency streaming deltas are consumed and
// dropped, because the authoritative content arrives as message_end or through
// get_messages / get_last_assistant_text.
func bufferable(r record) bool {
	switch r.Type {
	case "agent_start", "agent_end", "agent_settled",
		"turn_start", "turn_end",
		"message_start", "message_end",
		"tool_execution_start", "tool_execution_end",
		"bash_execution_update",
		"compaction_start", "compaction_end",
		"auto_retry_start", "auto_retry_end",
		"summarization_retry_scheduled", "summarization_retry_attempt_start", "summarization_retry_finished",
		"queue_update", "entry_appended", "session_info_changed", "thinking_level_changed",
		"extension_error":
		return true
	case "message_update":
		switch r.AssistantMessageEvent.Type {
		case "text_end", "thinking_end", "toolcall_end", "done", "error":
			return true
		}
		return false
	}
	return false
}
