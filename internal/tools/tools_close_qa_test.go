package tools

// TO (rd_test) independent verification of DO-727's tools.CloseSession
// reclaim-reason semantics: the console endpoint always passes "console", but
// the tools layer itself must default an empty reason to "console" and record
// a custom reason verbatim — future callers (MCP tool, scheduled reaper)
// depend on that contract.

import (
	"testing"

	"github.com/dolfly/runvm/internal/h5"
)

func TestCloseSessionQADefaultReason(t *testing.T) {
	srv, set := New("test", Limits{})
	_ = srv
	id := set.H5.Add(h5.NewDetached("https://default-reason.example", true))

	if err := set.CloseSession("h5", id, ""); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	reclaimed := st["reclaimed"].([]Reclaimed)
	if len(reclaimed) != 1 {
		t.Fatalf("reclaimed = %d entries, want 1", len(reclaimed))
	}
	if reclaimed[0].Reason != "console" {
		t.Errorf("empty reason defaulted to %q, want console", reclaimed[0].Reason)
	}
}

func TestCloseSessionQACustomReasonVerbatim(t *testing.T) {
	srv, set := New("test", Limits{})
	_ = srv
	id := set.H5.Add(h5.NewDetached("https://custom-reason.example", true))

	if err := set.CloseSession("h5", id, "qa-probe"); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	reclaimed := st["reclaimed"].([]Reclaimed)
	if len(reclaimed) != 1 || reclaimed[0].Reason != "qa-probe" {
		t.Errorf("custom reason recorded as %v, want qa-probe", reclaimed)
	}
}
