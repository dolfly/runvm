package h5

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// WebbrainGuardDefaultThreshold is the default Jaccard similarity a page's
// interactive structure must keep against the last observed snapshot for a
// control action to be allowed. At or above it the action proceeds; below it
// the action is refused before dispatch. See docs/tools.md for the rationale.
const WebbrainGuardDefaultThreshold = 0.6

// ErrWebbrainScreenChanged is the structural-guard sentinel: the page no
// longer matches the last observed snapshot, so the action was refused before
// it could click/type/scroll/check the wrong screen. It is the "ref_stale"
// family error for the case DO-363's ref-id machinery does not cover — the
// ref still resolves, but the screen changed under it.
var ErrWebbrainScreenChanged = errors.New("page structure changed, please re-snapshot (ref_stale)")

// WebbrainFingerprint is one page-side structural sample, produced by the
// shim's window.__webbrainFingerprint (see assets/h5/webbrain/shim.js).
type WebbrainFingerprint struct {
	// Origin and Path locate the screen; a path change is tolerated only when
	// an SPA app root is present and unchanged (see sameScreen).
	Origin string `json:"origin"`
	Path   string `json:"path"`
	// Root is the app-root element signature (e.g. "#root", "#app"); empty when
	// the page has none of the known SPA mount selectors.
	Root string `json:"root"`
	// Elements is the sorted set of interactive-element signatures
	// (tag#id.class[role]).
	Elements []string `json:"elements"`
}

// webbrainGuardThreshold reads RUNVM_WEBBRAIN_GUARD_THRESHOLD when set, else
// the default. Invalid or out-of-range values fall back to the default so a
// misconfigured environment degrades to the documented conservative value
// instead of disabling the guard or rejecting everything.
func webbrainGuardThreshold() float64 {
	if v := os.Getenv("RUNVM_WEBBRAIN_GUARD_THRESHOLD"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			return f
		}
	}
	return WebbrainGuardDefaultThreshold
}

// sameScreen reports whether two fingerprints describe the same screen's
// location. Origin must match. Path must match too, except on a single-page
// app: when a stable app root (e.g. #root/#app) is present and unchanged, a
// path change is treated as client-side routing rather than a new screen, and
// the element Jaccard below still decides whether the screen actually changed.
func (f *WebbrainFingerprint) sameScreen(o *WebbrainFingerprint) bool {
	if f == nil || o == nil {
		return false
	}
	if f.Origin != o.Origin {
		return false
	}
	if f.Path == o.Path {
		return true
	}
	return f.Root != "" && f.Root == o.Root
}

// Jaccard returns the Jaccard similarity of two element-signature sets in
// [0,1]: |A∩B| / |A∪B|. Two empty sets are maximally similar (1) so a page
// with no interactive elements is never spuriously refused.
func Jaccard(a, b []string) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	sa := make(map[string]struct{}, len(a))
	for _, x := range a {
		sa[x] = struct{}{}
	}
	sb := make(map[string]struct{}, len(b))
	for _, x := range b {
		sb[x] = struct{}{}
	}
	inter := 0
	for x := range sa {
		if _, ok := sb[x]; ok {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union <= 0 {
		return 1
	}
	return float64(inter) / float64(union)
}

// recordWebbrainFingerprint stores the latest observed fingerprint as the new
// guard baseline. A nil sample is a no-op (the shim predates the guard).
func (s *Session) recordWebbrainFingerprint(f *WebbrainFingerprint) {
	if f == nil {
		return
	}
	s.guardMu.Lock()
	s.guard = f
	s.guardMu.Unlock()
}

// checkWebbrainGuard refuses the pending action when the current fingerprint
// no longer matches the last observed one. A nil baseline (no snapshot read
// yet) always passes, as does a nil current sample (guard unavailable).
func (s *Session) checkWebbrainGuard(cur *WebbrainFingerprint, threshold float64) error {
	if cur == nil {
		return nil
	}
	s.guardMu.Lock()
	last := s.guard
	s.guardMu.Unlock()
	if last == nil {
		return nil
	}
	if !cur.sameScreen(last) {
		return fmt.Errorf("%w: screen moved (origin/path/app-root no longer match)", ErrWebbrainScreenChanged)
	}
	if sim := Jaccard(last.Elements, cur.Elements); sim < threshold {
		return fmt.Errorf("%w: structure similarity %.3f below threshold %.3f", ErrWebbrainScreenChanged, sim, threshold)
	}
	return nil
}

// webbrainFingerprintJS evaluates the shim's fingerprint function. When the
// page's shim predates the guard (no __webbrainFingerprint), it yields null,
// which webbrainFingerprint decodes to (nil, nil) so the guard simply skips.
const webbrainFingerprintJS = `(window.__webbrainFingerprint ? JSON.stringify(window.__webbrainFingerprint()) : 'null')`

// webbrainFingerprint samples the page's interactive structure. It returns a
// nil fingerprint (and nil error) when the injected shim has no fingerprint
// support, which the guard treats as "skip".
func webbrainFingerprint(ctx context.Context, s *Session) (*WebbrainFingerprint, error) {
	raw, err := s.Eval(ctx, webbrainFingerprintJS, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("webbrain: fingerprint: %w", err)
	}
	var payload string
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, fmt.Errorf("webbrain: fingerprint: decode envelope: %w (raw=%s)", err, raw)
	}
	if payload == "null" {
		return nil, nil
	}
	var fp WebbrainFingerprint
	if err := json.Unmarshal([]byte(payload), &fp); err != nil {
		return nil, fmt.Errorf("webbrain: fingerprint: decode payload: %w (raw=%s)", err, payload)
	}
	return &fp, nil
}

// CheckWebbrainGuard samples the current fingerprint and refuses the pending
// control action when the page no longer matches the last observed snapshot.
// It is the execution-time second gate behind DO-363's ref-id validity check.
//
// Callers that sit in front of a page action must call EnsureWebbrainThenGuard
// instead: sampling before injection reads a nil fingerprint after a full page
// navigation and silently passes the first post-navigation action (DO-498).
func CheckWebbrainGuard(ctx context.Context, s *Session) error {
	cur, err := webbrainFingerprint(ctx, s)
	if err != nil {
		return err
	}
	return s.checkWebbrainGuard(cur, webbrainGuardThreshold())
}

// EnsureWebbrainThenGuard re-injects the WebBrain scripts if a full page
// navigation dropped the page globals, then samples the structural fingerprint
// and checks it against the last observed baseline. The order is the whole
// point: sampling before injection reads a nil fingerprint (the shim that
// defines __webbrainFingerprint is gone with the old document), so the guard
// would pass the very first control action after a navigation — exactly the
// action most likely to land on the wrong screen. Injecting first makes the
// guard refuse it with the same ref_stale-family error the second action gets.
func EnsureWebbrainThenGuard(ctx context.Context, s *Session) error {
	if err := EnsureWebbrain(ctx, s); err != nil {
		return err
	}
	return CheckWebbrainGuard(ctx, s)
}

// RecordWebbrainFingerprint samples the current fingerprint and stores it as
// the new guard baseline, called after a perception read (tree/interactive/
// snapshot). Errors are returned for the caller to surface or ignore; a nil
// sample (shim without support) records nothing.
func RecordWebbrainFingerprint(ctx context.Context, s *Session) error {
	cur, err := webbrainFingerprint(ctx, s)
	if err != nil {
		return err
	}
	s.recordWebbrainFingerprint(cur)
	return nil
}
