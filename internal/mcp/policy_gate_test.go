package mcp

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"

	"github.com/dolfly/runvm/internal/policy"
)

// policyTestServer builds a server with a dangerous tool whose handler counts
// invocations, gated by the given engine.
func policyTestServer(e *policy.Engine, action policy.Action) (*Server, *atomic.Int32) {
	srv := NewServer("test", "0")
	srv.SetPolicy(e, "stdio:test", "dev")
	var called atomic.Int32
	srv.Add(Tool{
		Name:        "danger",
		InputSchema: map[string]any{"type": "object"},
		Policy:      policy.Meta{Action: action},
		Handler: func(_ context.Context, _ json.RawMessage) (any, error) {
			called.Add(1)
			return "ran", nil
		},
	})
	srv.Add(Tool{
		Name:        "safe",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(_ context.Context, _ json.RawMessage) (any, error) {
			return "safe", nil
		},
	})
	return srv, &called
}

// toolText pulls the first text content out of a tools/call result.
func toolText(t *testing.T, res any) string {
	t.Helper()
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result is %T, want map", res)
	}
	content, ok := m["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result has no content: %v", m)
	}
	c0, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content[0] is %T", content[0])
	}
	text, _ := c0["text"].(string)
	return text
}

// TestGateAskThenApprove walks the full ask → re-send loop at the server layer
// and proves the handler is not run until the approval id is presented.
func TestGateAskThenApprove(t *testing.T) {
	srv, called := policyTestServer(policy.NewDefaultEngine(), policy.ActionCommit)

	first := serve(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"danger","arguments":{"x":1}}}`)
	text := toolText(t, first[0]["result"])
	var ask struct {
		ApprovalPending bool   `json:"approval_pending"`
		ApprovalID      string `json:"approval_id"`
	}
	if err := json.Unmarshal([]byte(text), &ask); err != nil {
		t.Fatalf("ask result is not JSON: %q", text)
	}
	if !ask.ApprovalPending || ask.ApprovalID == "" {
		t.Fatalf("ask result = %q, want approval_pending + approval_id", text)
	}
	if called.Load() != 0 {
		t.Fatal("handler ran on ask; the action must not happen until approved")
	}

	re := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"danger","arguments":{"x":1},"_policy":{"approval_id":"` + ask.ApprovalID + `"}}}`
	second := serve(t, srv, re)
	if text := toolText(t, second[0]["result"]); text != "ran" {
		t.Errorf("approved call result = %q, want ran", text)
	}
	if called.Load() != 1 {
		t.Fatalf("handler ran %d times after approval, want 1", called.Load())
	}
}

// TestGateStaleBlocksExecution is the mcp-layer half of acceptance criterion 2:
// when the target/parameters change between ask and re-send, the result is
// stale and the handler does not run.
func TestGateStaleBlocksExecution(t *testing.T) {
	srv, called := policyTestServer(policy.NewDefaultEngine(), policy.ActionCommit)

	first := serve(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"danger","arguments":{"x":1}}}`)
	var ask struct {
		ApprovalID string `json:"approval_id"`
	}
	_ = json.Unmarshal([]byte(toolText(t, first[0]["result"])), &ask)

	// Same approval id, different arguments: stale.
	re := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"danger","arguments":{"x":2},"_policy":{"approval_id":"` + ask.ApprovalID + `"}}}`
	second := serve(t, srv, re)
	var stale struct {
		Stale bool `json:"stale"`
	}
	if err := json.Unmarshal([]byte(toolText(t, second[0]["result"])), &stale); err != nil || !stale.Stale {
		t.Fatalf("changed-args result = %q, want stale", toolText(t, second[0]["result"]))
	}
	if res := second[0]["result"].(map[string]any); res["isError"] != true {
		t.Errorf("stale result should be isError")
	}
	if called.Load() != 0 {
		t.Fatal("handler ran on stale; the action must not happen")
	}
}

// TestGateDenyBlocksExecution checks a rule-level deny at the server layer.
func TestGateDenyBlocksExecution(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/policy.yaml"
	if err := os.WriteFile(path, []byte("default: ask\nrules:\n  - action: commit\n    decision: deny\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := policy.NewEngine(path)
	if err != nil {
		t.Fatal(err)
	}
	srv, called := policyTestServer(e, policy.ActionCommit)
	got := serve(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"danger","arguments":{}}}`)
	var deny struct {
		Denied bool `json:"denied"`
	}
	if err := json.Unmarshal([]byte(toolText(t, got[0]["result"])), &deny); err != nil || !deny.Denied {
		t.Fatalf("deny result = %q, want denied", toolText(t, got[0]["result"]))
	}
	if called.Load() != 0 {
		t.Fatal("handler ran on deny; the action must not happen")
	}
}

// TestGateSafeToolUnaffected checks a safe tool still runs when the gate is
// installed.
func TestGateSafeToolUnaffected(t *testing.T) {
	srv, _ := policyTestServer(policy.NewDefaultEngine(), policy.ActionCommit)
	got := serve(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"safe","arguments":{}}}`)
	if text := toolText(t, got[0]["result"]); text != "safe" {
		t.Errorf("safe tool = %q, want safe", text)
	}
}
