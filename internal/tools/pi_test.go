package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// j marshals a small argument map for the pi_* handlers under test.
func j(v map[string]any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return json.RawMessage(b)
}

// hermeticOpenArgs opens a session against a never-contacted endpoint, so
// pi_open succeeds without a model or network.
func hermeticOpenArgs(cwd string) json.RawMessage {
	return j(map[string]any{
		"cwd":      cwd,
		"base_url": "http://127.0.0.1:0",
		"protocol": "openai",
		"api_key":  "test-key",
	})
}

func TestPiOpenRejectsMissingCwd(t *testing.T) {
	_, set := New("test", Limits{})
	if _, err := set.piOpen(context.Background(), j(map[string]any{"cwd": "/definitely/not/a/real/dir"})); err == nil {
		t.Fatal("pi_open with a missing cwd must fail")
	} else if !strings.Contains(err.Error(), "spawn_failed") {
		t.Errorf("error = %v, want a spawn_failed-coded error", err)
	}
}

func TestPiLifecycle(t *testing.T) {
	_, set := New("test", Limits{})
	dir := t.TempDir()

	out, err := set.piOpen(context.Background(), hermeticOpenArgs(dir))
	if err != nil {
		t.Fatalf("pi_open: %v", err)
	}
	id := out.(map[string]any)["session"].(string)
	if id == "" {
		t.Fatal("pi_open returned an empty session id")
	}

	// pi_state reports the session's working directory without a model round-trip.
	state, err := set.piState(context.Background(), j(map[string]any{"session": id}))
	if err != nil {
		t.Fatalf("pi_state: %v", err)
	}
	st := state.(map[string]any)
	if wd, _ := st["working_dir"].(string); wd == "" {
		t.Errorf("pi_state missing working_dir: %+v", st)
	}

	// pi_bash runs a command in the working directory.
	res, err := set.piBash(context.Background(), j(map[string]any{"session": id, "command": "echo hi"}))
	if err != nil {
		t.Fatalf("pi_bash: %v", err)
	}
	r := res.(map[string]any)
	if r["exit_code"].(int) != 0 || strings.TrimSpace(r["output"].(string)) != "hi" {
		t.Errorf("pi_bash = %+v", r)
	}

	// A fresh session has no buffered events.
	ev, err := set.piEvents(context.Background(), j(map[string]any{"session": id}))
	if err != nil {
		t.Fatalf("pi_events: %v", err)
	}
	if n := ev.(map[string]any)["count"].(int); n != 0 {
		t.Errorf("pi_events count = %d, want 0", n)
	}

	// pi_close closes the session; a second close reports it as unknown.
	done, err := set.piClose(context.Background(), j(map[string]any{"session": id}))
	if err != nil {
		t.Fatalf("pi_close: %v", err)
	}
	if done.(map[string]any)["closed"] != id {
		t.Errorf("pi_close = %+v", done)
	}
	if _, err := set.piClose(context.Background(), j(map[string]any{"session": id})); err == nil {
		t.Error("second pi_close must report the session as unknown")
	}
}

func TestPiPromptValidation(t *testing.T) {
	_, set := New("test", Limits{})

	// Open a real session so the empty-message check (which runs after session
	// resolution) is the error that surfaces.
	out, err := set.piOpen(context.Background(), hermeticOpenArgs(t.TempDir()))
	if err != nil {
		t.Fatalf("pi_open: %v", err)
	}
	id := out.(map[string]any)["session"].(string)
	defer set.closePi(id)

	if _, err := set.piPrompt(context.Background(), j(map[string]any{"session": id, "message": "   "})); err == nil || !strings.Contains(err.Error(), "message is required") {
		t.Errorf("empty message error = %v, want a required-message error", err)
	}
	if _, err := set.piPrompt(context.Background(), j(map[string]any{"session": "nope", "message": "hi"})); err == nil || !strings.Contains(err.Error(), "unknown pi session") {
		t.Errorf("unknown session error = %v, want an unknown-session error", err)
	}
}
