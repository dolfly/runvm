// Package webbrain is runvm's contract-side twin of the page engine
// assets/h5/webbrain/actionability.js. It re-implements the same five
// actionability rules and text normalization in Go (rules, not code) so the
// contract is a question two runtimes answer identically:
//
//   - the JS engine, evaluated in Node by scripts/contract_actionability.js
//     and shipped into the page by the Go driver (internal/h5);
//   - this Go oracle, evaluated by `go test ./contract/webbrain`.
//
// Both implementations consume the same fixtures (fixtures.json), the same
// corrupted samples (corrupted/) and must reproduce the same golden snapshot
// (golden/golden.json). The profile equivalence gate
// (scripts/contract_equivalence.js) refuses to mark the two implementations
// `equivalent` unless both have run the same three artifacts. The page engine
// remains the production implementation; this package exists only to make the
// contract's shared answer checkable in Go, exactly as DO-494 framed it. It
// must not drift from actionability.js: TestGoldenSnapshot fails when it does.
package webbrain

import (
	"fmt"
	"sort"
	"strings"
)

// Error codes — the contract's vocabulary, mirrored from actionability.js.
const (
	CodeOccluded      = "occluded"
	CodeOutOfViewport = "out_of_viewport"
	CodeNotActionable = "not_actionable"
	CodeStaleEpoch    = "stale_epoch"
	CodeNotFound      = "not_found"
)

// NormalizeText mirrors actionability.js normalizeText: full-width ASCII
// folds to half-width, the full-width space U+3000 folds to an ordinary
// space, then runs of whitespace collapse to a single space with leading and
// trailing whitespace trimmed. The JS engine does NFKC first; for the
// contract's declared charset (ASCII, full-width ASCII U+FF01..U+FF5E, and
// U+3000) the explicit folding below is exactly equivalent, so no external
// normalization dependency is needed.
func NormalizeText(v string) string {
	s := foldFullWidthASCII(v)
	s = strings.ReplaceAll(s, "\u3000", " ")
	return strings.Join(strings.Fields(s), " ")
}

// foldFullWidthASCII maps U+FF01..U+FF5E to U+0021..U+007E (offset 0xFEE0),
// the same range the JS fallback in normalizeText covers.
func foldFullWidthASCII(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		b.WriteRune(r)
	}
	return b.String()
}

// MatchesText mirrors actionability.js matchesText: both sides are
// normalized first, an empty needle never matches, and the mode picks exact /
// prefix / contains comparison.
func MatchesText(haystack, needle, mode string) bool {
	h := NormalizeText(haystack)
	n := NormalizeText(needle)
	if n == "" {
		return false
	}
	switch mode {
	case "exact":
		return h == n
	case "prefix":
		return strings.HasPrefix(h, n)
	default: // contains
		return strings.Contains(h, n)
	}
}

// Actionability mirrors actionability.js actionability(state). state is the
// normalized snapshot of one element as decoded from a fixture's `dom` (or
// from an element in a corrupted sample's `elements` map), with `action` set.
// The first failing rule wins, in the order below (R5 → R3 → R4 → R1 → R2).
// It returns the verdict's actionable flag and error code; an empty code means
// no code (the JS verdict uses null).
func Actionability(state map[string]any) (actionable bool, code string) {
	action := strVal(state, "action")
	if action == "" {
		action = "click"
	}

	// R5 — ref frame epoch: a ref minted in an earlier snapshot is rejected
	// outright, even if the element is still connected.
	if cur, curOK := numVal(state, "currentEpoch"); curOK {
		if ep, epOK := numVal(state, "epoch"); epOK && ep != cur {
			return false, CodeStaleEpoch
		}
	}

	// R3 — not actionable: a detached element can never receive any action.
	if c, ok := boolVal(state, "connected"); ok && !c {
		return false, CodeNotActionable
	}

	// The rendering checks (display/visibility/opacity/size) apply only to
	// click, the one pointer action.
	if action == "click" {
		if strVal(state, "display") == "none" {
			return false, CodeNotActionable
		}
		switch strVal(state, "visibility") {
		case "hidden", "collapse":
			return false, CodeNotActionable
		}
		if opacityZero(state["opacity"]) {
			return false, CodeNotActionable
		}
		if w, h := rectSize(state["rect"]); !(w > 0) || !(h > 0) {
			return false, CodeNotActionable
		}
	}

	// R4 — text matching (click-by-text only): compare after normalization.
	if t, ok := state["text"]; ok && t != nil && t != "" {
		if !MatchesText(strVal(state, "elementText"), strVal(state, "text"), textMode(state)) {
			return false, CodeNotFound
		}
	}

	// R1/R2 apply only to click, the one pointer action.
	if action == "click" {
		// R1 — occlusion: never hard-click an element another surface covers.
		if b, _ := boolVal(state, "occluded"); b {
			return false, CodeOccluded
		}
		// R2 — off-viewport: the driver scrolls first and fails only when
		// scrolling cannot help. Both paths share the out_of_viewport code.
		if inv, _ := boolVal(state, "inViewport"); !inv {
			return false, CodeOutOfViewport
		}
	}

	return true, ""
}

// strVal returns the string value at key, or "" when the key is absent. It is
// the Go equivalent of reading a fixture field and treating a missing value as
// an empty string.
func strVal(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// numVal returns the numeric value at key. JSON numbers decode to float64, so
// integer epochs and rect sizes compare exactly.
func numVal(m map[string]any, key string) (float64, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	default:
		return 0, false
	}
}

// boolVal returns the boolean value at key, mirroring the JS engine's strict
// comparisons (connected === false, scrolled === true, scrollable === false).
func boolVal(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, false
	}
	b, ok := v.(bool)
	if !ok {
		return false, false
	}
	return b, true
}

// opacityZero mirrors `s.opacity === '0' || s.opacity === 0`: opacity may be
// the string "0" or the number 0 in the fixtures.
func opacityZero(v any) bool {
	switch t := v.(type) {
	case string:
		return t == "0"
	case float64:
		return t == 0
	case int:
		return t == 0
	default:
		return false
	}
}

// rectSize mirrors `Number(rect.width) || 0` and the same for height: a
// missing or non-numeric width/height is treated as 0.
func rectSize(v any) (float64, float64) {
	m, ok := v.(map[string]any)
	if !ok {
		return 0, 0
	}
	w, _ := numVal(m, "width")
	h, _ := numVal(m, "height")
	return w, h
}

// textMode mirrors `s.textMatch || 'contains'`.
func textMode(state map[string]any) string {
	m := strVal(state, "textMatch")
	if m == "" {
		return "contains"
	}
	return m
}

// checkActionType is the gate-side structural check (not part of the page
// engine) that rejects an action applied to an element type it cannot act on.
// click and scroll work on any element; check requires a checkbox or radio;
// type requires a text-editable input or textarea.
func checkActionType(action, tag string) error {
	switch action {
	case "check":
		if tag != "checkbox" && tag != "radio" {
			return fmt.Errorf("action %q is incompatible with element type %q (check requires checkbox or radio)", action, tag)
		}
	case "type":
		if tag != "input" && tag != "textarea" {
			return fmt.Errorf("action %q is incompatible with element type %q (type requires input or textarea)", action, tag)
		}
	}
	return nil
}

// resolveTarget resolves a fixture's action target to the engine's state
// object. A fixture with a `ref` addresses an element declared in `elements`
// (the corrupted samples use this shape); a plain fixture carries the state
// directly in `dom`. It returns a structural error when the ref does not
// resolve or the action is incompatible with the element type.
func resolveTarget(f Fixture) (map[string]any, error) {
	action := f.Action
	if action == "" {
		action = "click"
	}
	if f.Ref == "" {
		state := cloneMap(f.DOM)
		state["action"] = action
		return state, nil
	}
	el, ok := f.Elements[f.Ref]
	if !ok {
		keys := make([]string, 0, len(f.Elements))
		for k := range f.Elements {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("ref %q not found among the fixture's elements (have: %s)", f.Ref, strings.Join(keys, ", "))
	}
	if tag, ok := el["tag"].(string); ok && tag != "" {
		if err := checkActionType(action, tag); err != nil {
			return nil, err
		}
	}
	state := make(map[string]any, len(el)+1)
	for k, v := range el {
		if k != "tag" {
			state[k] = v
		}
	}
	state["action"] = action
	return state, nil
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}
