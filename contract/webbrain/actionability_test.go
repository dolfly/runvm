package webbrain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// evaluateFixtures evaluates every fixture in a FixtureDoc against the Go
// oracle and returns the golden-shaped results, the explicit skip records, and
// the summary. Failures are reported through t so a drifted implementation
// fails the Go suite.
func evaluateFixtures(t *testing.T, doc FixtureDoc) (results, skipped map[string]any, summary map[string]any, failed []string) {
	t.Helper()
	results = map[string]any{}
	skipped = map[string]any{}
	passed, skippedCount, failedCount := 0, 0, 0
	seen := map[string]bool{}

	for _, f := range doc.Fixtures {
		if f.ID == "" {
			t.Error("a fixture is missing its id")
			continue
		}
		if seen[f.ID] {
			t.Errorf("duplicate fixture id %q", f.ID)
		}
		seen[f.ID] = true

		if reason, ok := f.SkipReasonString(); ok {
			if strings.TrimSpace(reason) == "" {
				t.Errorf("fixture %q: skip_reason must be a non-empty string", f.ID)
			}
			skipped[f.ID] = reason
			skippedCount++
			continue
		}

		r := EvalFixture(f)
		switch {
		case r.Reject != "":
			t.Errorf("fixture %q was structurally rejected: %s", f.ID, r.Reject)
			failedCount++
			failed = append(failed, f.ID)
		case r.Mismatch != "":
			t.Errorf("fixture %q: %s", f.ID, r.Mismatch)
			failedCount++
			failed = append(failed, f.ID)
		default:
			results[f.ID] = r.Entry
			passed++
		}
	}

	summary = map[string]any{
		"total":   float64(len(doc.Fixtures)),
		"passed":  float64(passed),
		"skipped": float64(skippedCount),
		"failed":  float64(failedCount),
	}
	return results, skipped, summary, failed
}

// goldenDoc is the shape of golden/golden.json.
type goldenDoc struct {
	Version int            `json:"version"`
	Results map[string]any `json:"results"`
	Skipped map[string]any `json:"skipped"`
	Summary map[string]any `json:"summary"`
}

// TestGoldenSnapshot verifies the Go oracle reproduces the shared golden
// snapshot. The golden is the frozen correct answer both implementations must
// produce; when this test fails it means the Go twin has drifted from
// actionability.js (or the golden was changed without the explicit update
// flow in README.md).
func TestGoldenSnapshot(t *testing.T) {
	doc, err := LoadFixtures(FixturesPath)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	results, skipped, summary, failed := evaluateFixtures(t, doc)
	if len(failed) > 0 {
		t.Fatalf("Go oracle failed %d fixtures; golden comparison aborted", len(failed))
	}

	raw, err := os.ReadFile(GoldenPath)
	if err != nil {
		t.Fatalf("read golden snapshot: %v (run `node scripts/contract_actionability.js --update-golden '<reason>'` to (re)generate it)", err)
	}
	var golden goldenDoc
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse golden snapshot: %v", err)
	}
	if golden.Version != 1 {
		t.Fatalf("golden snapshot version = %d, want 1", golden.Version)
	}
	if !reflect.DeepEqual(golden.Results, results) {
		t.Errorf("golden results diverged from the Go oracle\n  golden: %s\n  go:     %s",
			pretty(golden.Results), pretty(results))
	}
	if !reflect.DeepEqual(golden.Skipped, skipped) {
		t.Errorf("golden skipped diverged from the Go oracle\n  golden: %s\n  go:     %s",
			pretty(golden.Skipped), pretty(skipped))
	}
	if !reflect.DeepEqual(golden.Summary, summary) {
		t.Errorf("golden summary diverged from the Go oracle\n  golden: %s\n  go:     %s",
			pretty(golden.Summary), pretty(summary))
	}
}

// TestCorruptedRejected verifies every corrupted sample is rejected by the Go
// side: either a structural rejection (ref not found / action-type mismatch)
// or an engine mismatch. A corrupted sample that the oracle would accept is a
// leak in the gate, exactly the failure mode DO-745 requires the samples to
// prove absent.
func TestCorruptedRejected(t *testing.T) {
	corrupted, err := LoadCorrupted(CorruptedDir)
	if err != nil {
		t.Fatalf("read corrupted samples: %v", err)
	}
	if len(corrupted) < 3 {
		t.Fatalf("want >= 3 corrupted samples, got %d", len(corrupted))
	}

	rejected := map[string]string{}
	for _, f := range corrupted {
		if f.ID == "" {
			t.Error("a corrupted sample is missing its id")
			continue
		}
		if strings.TrimSpace(f.Corruption) == "" {
			t.Errorf("corrupted sample %q is missing its corruption description", f.ID)
		}
		r := EvalFixture(f)
		switch {
		case r.Reject != "":
			rejected[f.ID] = "reject: " + r.Reject
		case r.Mismatch != "":
			rejected[f.ID] = "mismatch: " + r.Mismatch
		default:
			t.Errorf("corrupted sample %q was ACCEPTED — the gate is leaky", f.ID)
		}
	}
	if len(rejected) != len(corrupted) {
		t.Fatalf("gate accepted %d of %d corrupted samples", len(corrupted)-len(rejected), len(corrupted))
	}
}

// TestEmitGoProfile regenerates profiles/go.json. It is off by default; the
// committed profile is verified for freshness by scripts/contract_equivalence.js
// in CI, and re-emitted here only through the explicit update flow.
func TestEmitGoProfile(t *testing.T) {
	if os.Getenv("RUNVM_CONTRACT_EMIT_PROFILE") != "1" {
		t.Skip("set RUNVM_CONTRACT_EMIT_PROFILE=1 to regenerate profiles/go.json")
	}
	start := time.Now()

	doc, err := LoadFixtures(FixturesPath)
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	_, _, _, failed := evaluateFixtures(t, doc)
	if len(failed) > 0 {
		t.Fatalf("Go oracle failed %d fixtures; refusing to emit a profile", len(failed))
	}
	corrupted, err := LoadCorrupted(CorruptedDir)
	if err != nil {
		t.Fatalf("read corrupted samples: %v", err)
	}
	rejectedCount := 0
	for _, f := range corrupted {
		r := EvalFixture(f)
		if r.Reject != "" || r.Mismatch != "" {
			rejectedCount++
		}
	}
	if rejectedCount != len(corrupted) {
		t.Fatalf("gate accepted %d corrupted samples; refusing to emit a profile", len(corrupted)-rejectedCount)
	}

	fixturesSHA, err := FileSHA256(FixturesPath)
	if err != nil {
		t.Fatal(err)
	}
	corruptedSHA, err := CorruptedSHA256(CorruptedDir)
	if err != nil {
		t.Fatal(err)
	}
	goldenSHA, err := FileSHA256(GoldenPath)
	if err != nil {
		t.Fatal(err)
	}

	profile := map[string]any{
		"profile":          "go",
		"implementation":   "contract/webbrain (Go twin of assets/h5/webbrain/actionability.js)",
		"fixtures_sha256":  fixturesSHA,
		"corrupted_sha256": corruptedSHA,
		"golden_sha256":    goldenSHA,
		"run_at":           time.Now().UTC().Format(time.RFC3339),
		"duration_ms":      time.Since(start).Milliseconds(),
	}
	out, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, '\n')
	if err := os.MkdirAll(ProfilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ProfilesDir, "go.json"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote profiles/go.json: fixtures=%s corrupted=%s golden=%s duration_ms=%d",
		fixturesSHA[:12], corruptedSHA[:12], goldenSHA[:12], profile["duration_ms"])
}

func pretty(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
