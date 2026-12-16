package h5

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestWebbrainFilesActionability pins the load order the actionability module
// depends on: it must load after accessibility-tree.js (so __wb_ax_lookup /
// __wb_ax_ref / __generateAccessibilityTree exist to wrap) and before
// content.js (so its check_actionability listener is registered ahead of the
// content script's own dispatch). A reordering that breaks either side would
// make every ref-addressed action fall through to content.js unchecked.
func TestWebbrainFilesActionability(t *testing.T) {
	if len(webbrainFiles) != 4 {
		t.Fatalf("webbrainFiles = %v, want shim/accessibility-tree/actionability/content", webbrainFiles)
	}
	want := []string{"shim.js", "accessibility-tree.js", "actionability.js", "content.js"}
	for i, name := range want {
		if webbrainFiles[i] != name {
			t.Errorf("webbrainFiles[%d] = %q, want %q (load order matters)", i, webbrainFiles[i], name)
		}
	}
}

// fixture is the declarative contract fixture shape, mirrored from
// contract/webbrain/fixtures.json. It is intentionally minimal: this test only
// checks the invariants the CI gate cannot express from Node.
type fixture struct {
	ID         string `json:"id"`
	Rule       string `json:"rule"`
	Kind       string `json:"kind"`
	SkipReason any    `json:"skip_reason"`
	Action     string `json:"action"`
	Expect     struct {
		Actionable *bool  `json:"actionable"`
		Code       string `json:"code"`
		Match      *bool  `json:"match"`
	} `json:"expect"`
}

// TestContractFixturesWellFormed guards the gate's input, not the engine: the
// Node runner (scripts/contract_actionability.js) evaluates each fixture
// against actionability.js, but a fixture that never exercises a rule, or a
// skip without a reason, is a hole in the gate no engine can catch. This test
// fails the Go suite on such holes so they are caught even before the Node job
// runs.
func TestContractFixturesWellFormed(t *testing.T) {
	path := filepath.Join("..", "..", "contract", "webbrain", "fixtures.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixtures: %v (contract fixture files must stay committed)", err)
	}
	var doc struct {
		Fixtures []fixture `json:"fixtures"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse fixtures: %v", err)
	}
	if len(doc.Fixtures) == 0 {
		t.Fatal("fixtures.json has no fixtures")
	}

	seen := map[string]bool{}
	negatives := 0
	for _, f := range doc.Fixtures {
		if f.ID == "" {
			t.Error("a fixture is missing its id")
		}
		if seen[f.ID] {
			t.Errorf("duplicate fixture id %q", f.ID)
		}
		seen[f.ID] = true

		switch f.SkipReason {
		case nil:
		default:
			if s, ok := f.SkipReason.(string); !ok || s == "" {
				t.Errorf("fixture %q: skip_reason must be a non-empty string when present", f.ID)
			}
			continue
		}
		switch f.Kind {
		case "actionability":
			if f.Action == "" {
				t.Errorf("fixture %q: actionability fixture is missing action", f.ID)
			}
			if f.Expect.Actionable == nil {
				t.Errorf("fixture %q: missing expect.actionable", f.ID)
			}
			if f.Expect.Actionable != nil && !*f.Expect.Actionable {
				if f.Expect.Code == "" {
					t.Errorf("fixture %q: a failing fixture must name its expect.code", f.ID)
				}
				negatives++
			}
		case "text_match":
			if f.Expect.Match == nil {
				t.Errorf("fixture %q: text_match fixture is missing expect.match", f.ID)
			}
		default:
			t.Errorf("fixture %q: unknown kind %q", f.ID, f.Kind)
		}
	}

	// The card requires at least three deliberately-breaking negative fixtures
	// to prove the gate can refuse, not just accept.
	if negatives < 3 {
		t.Errorf("want >= 3 negative actionability fixtures, got %d", negatives)
	}
}
