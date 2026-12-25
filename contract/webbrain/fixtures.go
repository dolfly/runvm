package webbrain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Fixture is one declarative contract fixture, mirroring the shape the Node
// gate reads from contract/webbrain/fixtures.json and
// contract/webbrain/corrupted/*.json. `dom` carries the plain actionability
// state (fixtures.json); `ref` + `elements` carry the ref-addressed shape the
// corrupted samples use to exercise the gate's structural rejection.
type Fixture struct {
	ID         string                    `json:"id"`
	Rule       string                    `json:"rule"`
	Kind       string                    `json:"kind"`
	SkipReason any                       `json:"skip_reason"`
	Corruption string                    `json:"corruption"`
	Action     string                    `json:"action"`
	Ref        string                    `json:"ref"`
	Elements   map[string]map[string]any `json:"elements"`
	DOM        map[string]any            `json:"dom"`
	Haystack   string                    `json:"haystack"`
	Needle     string                    `json:"needle"`
	MatchMode  string                    `json:"match_mode"`
	Expect     Expect                    `json:"expect"`
}

// Expect is a fixture's expected verdict. Pointers distinguish an explicit
// false/null from an absent field, matching the JSON's optional members.
type Expect struct {
	Actionable *bool   `json:"actionable"`
	Code       *string `json:"code"`
	Match      *bool   `json:"match"`
}

// FixtureDoc is the top-level document in fixtures.json.
type FixtureDoc struct {
	Fixtures []Fixture `json:"fixtures"`
}

// EvalResult is the outcome of evaluating one fixture against the Go oracle.
//
//   - Entry is the golden result entry ({kind, actionable, code} or
//     {kind, match}), present only when the fixture is evaluable.
//   - Reject is non-empty when the gate must structurally reject the fixture
//     (ref not found / action-type mismatch).
//   - Mismatch is non-empty when the engine's answer contradicts the
//     fixture's expectation (the gate must fail it).
type EvalResult struct {
	Entry    map[string]any
	Reject   string
	Mismatch string
}

// EvalFixture evaluates one fixture (or corrupted sample). Skip is handled by
// the caller, which routes skip_reason fixtures to the golden's skipped map.
func EvalFixture(f Fixture) EvalResult {
	if f.Kind == "text_match" {
		got := MatchesText(f.Haystack, f.Needle, f.MatchMode)
		entry := map[string]any{"kind": "text_match", "match": got}
		want := f.Expect.Match != nil && *f.Expect.Match
		if got != want {
			return EvalResult{Entry: entry, Mismatch: fmt.Sprintf(
				"matchesText(needle=%q, mode=%q) = %t, want %t", f.Needle, f.MatchMode, got, want)}
		}
		return EvalResult{Entry: entry}
	}

	if f.Kind != "actionability" {
		return EvalResult{Reject: fmt.Sprintf("fixture %q has unknown kind %q", f.ID, f.Kind)}
	}

	state, err := resolveTarget(f)
	if err != nil {
		return EvalResult{Reject: err.Error()}
	}

	actionable, code := Actionability(state)
	var codeVal any
	if code != "" {
		codeVal = code
	}
	entry := map[string]any{"kind": "actionability", "actionable": actionable, "code": codeVal}

	wantActionable := f.Expect.Actionable != nil && *f.Expect.Actionable
	wantCode := ""
	if f.Expect.Code != nil {
		wantCode = *f.Expect.Code
	}
	if actionable != wantActionable || code != wantCode {
		return EvalResult{Entry: entry, Mismatch: fmt.Sprintf(
			"actionability() = {actionable: %t, code: %q}, want {actionable: %t, code: %q}",
			actionable, code, wantActionable, wantCode)}
	}
	return EvalResult{Entry: entry}
}

// SkipReasonString returns the fixture's skip_reason when it is a non-empty
// string, and reports whether one was present. The gate treats a present but
// empty skip_reason as a hard error (skip must say why).
func (f Fixture) SkipReasonString() (string, bool) {
	switch v := f.SkipReason.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	default:
		return fmt.Sprint(v), true
	}
}

// Paths to the shared contract artifacts, relative to this package directory
// (contract/webbrain). `go test` runs with the package directory as its
// working directory, so these resolve to the committed files. The Node gate
// reads the same files from the repo root, which is what the profile
// equivalence gate compares.
var (
	FixturesPath = "fixtures.json"
	CorruptedDir = "corrupted"
	GoldenPath   = filepath.Join("golden", "golden.json")
	ProfilesDir  = "profiles"
)

// sha256Hex returns the lowercase hex SHA-256 of raw bytes.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// FileSHA256 hashes the raw bytes of one file.
func FileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return sha256Hex(b), nil
}

// CorruptedSHA256 hashes the corrupted set deterministically: for each
// *.json file sorted by base name, the digest updates with the base name,
// a newline, the raw file bytes and another newline. The Node gate uses the
// same recipe, so both implementations agree on the "same corrupted set"
// without either side needing to ship a manifest.
func CorruptedSHA256(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		h.Write([]byte(name))
		h.Write([]byte("\n"))
		h.Write(b)
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LoadFixtures reads and decodes fixtures.json.
func LoadFixtures(path string) (FixtureDoc, error) {
	var doc FixtureDoc
	raw, err := os.ReadFile(path)
	if err != nil {
		return doc, err
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return doc, err
	}
	return doc, nil
}

// LoadCorrupted reads every *.json corrupted sample in dir, sorted by name.
func LoadCorrupted(dir string) ([]Fixture, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	out := make([]Fixture, 0, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		var f Fixture
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("corrupted %s: %w", name, err)
		}
		out = append(out, f)
	}
	return out, nil
}
