package h5

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestWebbrainFingerprintJSON pins the page↔Go contract: the shim's
// __webbrainFingerprint returns exactly these keys, and a rename on either side
// silently breaks the guard.
func TestWebbrainFingerprintJSON(t *testing.T) {
	raw := `{"origin":"https://example.com","path":"/login?x=1","root":"div#app.main","elements":["a#signup.btn","button.btn","input#user"]}`
	var fp WebbrainFingerprint
	if err := json.Unmarshal([]byte(raw), &fp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if fp.Origin != "https://example.com" || fp.Path != "/login?x=1" || fp.Root != "div#app.main" {
		t.Errorf("location fields decoded wrong: %+v", fp)
	}
	if len(fp.Elements) != 3 || fp.Elements[0] != "a#signup.btn" {
		t.Errorf("elements decoded wrong: %v", fp.Elements)
	}
}

func TestJaccard(t *testing.T) {
	cases := []struct {
		name string
		a, b []string
		want float64
	}{
		{"both empty", nil, nil, 1},
		{"identical", []string{"a", "b"}, []string{"a", "b"}, 1},
		{"disjoint", []string{"a", "b"}, []string{"c", "d"}, 0},
		{"half overlap", []string{"a", "b"}, []string{"a"}, 0.5},
		{"two thirds", []string{"a", "b", "c"}, []string{"a", "b"}, 2.0 / 3.0},
		{"dup tolerant", []string{"a", "a", "b"}, []string{"a", "b"}, 1},
		{"one empty", []string{"a"}, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Jaccard(tc.a, tc.b)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("Jaccard(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestWebbrainFingerprintSameScreen(t *testing.T) {
	cases := []struct {
		name string
		f, o *WebbrainFingerprint
		want bool
	}{
		{
			name: "same path",
			f:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: "#app", Elements: []string{"b"}},
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: "#app", Elements: []string{"a"}},
			want: true,
		},
		{
			name: "origin differs",
			f:    &WebbrainFingerprint{Origin: "https://y", Path: "/a", Root: "#app"},
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: "#app"},
			want: false,
		},
		{
			name: "path differs with stable app root",
			f:    &WebbrainFingerprint{Origin: "https://x", Path: "/b", Root: "#app"},
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: "#app"},
			want: true,
		},
		{
			name: "path differs with no app root",
			f:    &WebbrainFingerprint{Origin: "https://x", Path: "/b", Root: ""},
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: ""},
			want: false,
		},
		{
			name: "path differs with different app root",
			f:    &WebbrainFingerprint{Origin: "https://x", Path: "/b", Root: "#other"},
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a", Root: "#app"},
			want: false,
		},
		{
			name: "nil current",
			f:    nil,
			o:    &WebbrainFingerprint{Origin: "https://x", Path: "/a"},
			want: false,
		},
		{
			name: "nil other",
			f:    &WebbrainFingerprint{Origin: "https://x", Path: "/a"},
			o:    nil,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.sameScreen(tc.o); got != tc.want {
				t.Errorf("sameScreen(%+v, %+v) = %v, want %v", tc.f, tc.o, got, tc.want)
			}
		})
	}
}

func TestCheckWebbrainGuardUseCases(t *testing.T) {
	baseline := &WebbrainFingerprint{
		Origin:   "https://x",
		Path:     "/a",
		Elements: []string{"a#login.btn", "button.btn", "input#q"},
	}
	s := NewDetached("about:blank", true)
	s.recordWebbrainFingerprint(baseline)

	// 1. Structure unchanged -> pass.
	unchanged := &WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a#login.btn", "button.btn", "input#q"}}
	if err := s.checkWebbrainGuard(unchanged, 0.6); err != nil {
		t.Errorf("unchanged structure should pass, got %v", err)
	}

	// 3. Same page, text-only change: the interactive set is identical, so the
	//    guard must not false-kill.
	textOnly := &WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a#login.btn", "button.btn", "input#q"}}
	if err := s.checkWebbrainGuard(textOnly, 0.6); err != nil {
		t.Errorf("text-only change should pass, got %v", err)
	}

	// 2. Structure greatly changed -> reject with the ref_stale-family sentinel.
	changed := &WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"div#nav", "span#x", "p"}}
	if err := s.checkWebbrainGuard(changed, 0.6); !errors.Is(err, ErrWebbrainScreenChanged) {
		t.Errorf("greatly changed structure should reject with ErrWebbrainScreenChanged, got %v", err)
	}

	// A screen move (origin/path) also rejects.
	moved := &WebbrainFingerprint{Origin: "https://x", Path: "/b", Elements: []string{"a#login.btn", "button.btn", "input#q"}}
	if err := s.checkWebbrainGuard(moved, 0.6); !errors.Is(err, ErrWebbrainScreenChanged) {
		t.Errorf("screen move should reject with ErrWebbrainScreenChanged, got %v", err)
	}

	// No baseline yet -> pass.
	fresh := NewDetached("about:blank", true)
	if err := fresh.checkWebbrainGuard(changed, 0.6); err != nil {
		t.Errorf("no baseline should pass, got %v", err)
	}
}

func TestCheckWebbrainGuardThresholdBoundary(t *testing.T) {
	s := NewDetached("about:blank", true)
	s.recordWebbrainFingerprint(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a", "b"}})
	// One element still matches -> Jaccard = 1/2.
	cur := &WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a"}}

	// Exactly at the threshold: similarity < threshold is false -> pass.
	if err := s.checkWebbrainGuard(cur, 0.5); err != nil {
		t.Errorf("similarity 0.5 at threshold 0.5 should pass, got %v", err)
	}
	// Just above the threshold: similarity 0.5 < 0.5001 -> reject.
	if err := s.checkWebbrainGuard(cur, 0.5001); !errors.Is(err, ErrWebbrainScreenChanged) {
		t.Errorf("similarity 0.5 at threshold 0.5001 should reject with ErrWebbrainScreenChanged, got %v", err)
	}
	// Well below the default threshold -> reject.
	if err := s.checkWebbrainGuard(cur, WebbrainGuardDefaultThreshold); !errors.Is(err, ErrWebbrainScreenChanged) {
		t.Errorf("similarity 0.5 at threshold 0.6 should reject with ErrWebbrainScreenChanged, got %v", err)
	}
}

func TestCheckWebbrainGuardNilSample(t *testing.T) {
	s := NewDetached("about:blank", true)
	// A nil current sample (shim without fingerprint support) never blocks.
	if err := s.checkWebbrainGuard(nil, 0.6); err != nil {
		t.Errorf("nil current sample should pass, got %v", err)
	}
	// A nil baseline is a no-op even with a live sample.
	if err := s.checkWebbrainGuard(&WebbrainFingerprint{Origin: "https://x", Path: "/a"}, 0.6); err != nil {
		t.Errorf("nil baseline should pass, got %v", err)
	}
	// recordWebbrainFingerprint(nil) must not clobber an existing baseline.
	s.recordWebbrainFingerprint(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a"}})
	s.recordWebbrainFingerprint(nil)
	if err := s.checkWebbrainGuard(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a"}}, 0.6); err != nil {
		t.Errorf("nil record must not clobber the baseline, got %v", err)
	}
}

// readEvalCmd reads one host command line from the pipe and asserts it is an
// eval. fakeSession's host side is the read end of an os.Pipe, and each eval is
// written as one JSON line, so a bufio.Reader created once drives the whole
// ping-pong without dropping buffered bytes.
func readEvalCmd(t *testing.T, br *bufio.Reader) hostCmd {
	t.Helper()
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read eval command: %v", err)
	}
	var cmd hostCmd
	if err := json.Unmarshal(line, &cmd); err != nil {
		t.Fatalf("decode eval command %q: %v", line, err)
	}
	if cmd.Op != "eval" {
		t.Fatalf("host command op = %q, want eval", cmd.Op)
	}
	return cmd
}

// deliverEvalResult answers an eval command the way a page host would, with a
// success result string. webframe formats a returned JS string as JSON, so the
// Result here is the raw formatted text (e.g. `"ready"` for the string ready).
func deliverEvalResult(t *testing.T, s *Session, cmd hostCmd, result string) {
	t.Helper()
	ok := true
	s.deliver(hostMsg{ID: cmd.ID, OK: &ok, Result: result})
}

// TestEnsureWebbrainThenGuardRefusesFirstActionAfterNavigation is the DO-498
// regression test. It drives EnsureWebbrainThenGuard through a fake host whose
// page has just navigated: __webbrainReady is missing, so the guard must
// re-inject first, then sample the new page's fingerprint. The new page differs
// from the recorded baseline, so the first control action must be refused with
// the ref_stale-family sentinel instead of passing on a nil sample.
func TestEnsureWebbrainThenGuardRefusesFirstActionAfterNavigation(t *testing.T) {
	s, r := fakeSession(t)
	br := bufio.NewReader(r)

	// Baseline recorded during an earlier perception read of page A.
	s.recordWebbrainFingerprint(&WebbrainFingerprint{
		Origin:   "https://example.com",
		Path:     "/a",
		Elements: []string{"a#signup.btn", "button.btn", "input#user"},
	})

	// Point the injector at stub assets: the fake host never executes the
	// scripts, it only needs the files to exist so InjectWebbrain can read them.
	base := t.TempDir()
	dir := filepath.Join(base, "h5", "webbrain")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range webbrainFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("// stub\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("RUNVM_ASSETS", base)

	done := make(chan error, 1)
	go func() { done <- EnsureWebbrainThenGuard(context.Background(), s) }()

	// 1. Ready probe: a full navigation wiped the page globals.
	cmd := readEvalCmd(t, br)
	if !strings.Contains(cmd.JS, "__webbrainReady") {
		t.Fatalf("first eval must be the ready probe, got %q", cmd.JS)
	}
	deliverEvalResult(t, s, cmd, `"missing"`)

	// 2..N. Script re-injection, one eval per file.
	for i := 0; i < len(webbrainFiles); i++ {
		cmd = readEvalCmd(t, br)
		if !strings.Contains(cmd.JS, "// stub") {
			t.Fatalf("injection eval %d must carry the stub script, got %q", i, cmd.JS)
		}
		deliverEvalResult(t, s, cmd, `"ok"`)
	}

	// Post-injection verification probe: injection stuck.
	cmd = readEvalCmd(t, br)
	if !strings.Contains(cmd.JS, "__webbrainReady") {
		t.Fatalf("expected the post-injection ready probe, got %q", cmd.JS)
	}
	deliverEvalResult(t, s, cmd, `"ready"`)

	// Fingerprint sample: the page is now B, whose structure differs from A.
	cmd = readEvalCmd(t, br)
	if !strings.Contains(cmd.JS, "__webbrainFingerprint") {
		t.Fatalf("expected the fingerprint sample, got %q", cmd.JS)
	}
	fpJSON, err := json.Marshal(WebbrainFingerprint{
		Origin:   "https://example.com",
		Path:     "/b",
		Elements: []string{"div#nav", "span#x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The page returns the fingerprint as a JSON string; webframe formats that
	// string as JSON again, so the host result is the JSON-encoded JSON string.
	result, err := json.Marshal(string(fpJSON))
	if err != nil {
		t.Fatal(err)
	}
	deliverEvalResult(t, s, cmd, string(result))

	if err := <-done; !errors.Is(err, ErrWebbrainScreenChanged) {
		t.Fatalf("first post-navigation action: got %v, want ErrWebbrainScreenChanged", err)
	}
}

// TestGuardRefusalDoesNotUpdateBaseline covers acceptance #2: a refused action
// must not touch the baseline, so the second post-navigation action is refused
// the same way (the baseline stays stale until the caller re-reads the page).
func TestGuardRefusalDoesNotUpdateBaseline(t *testing.T) {
	baseline := &WebbrainFingerprint{
		Origin:   "https://example.com",
		Path:     "/a",
		Elements: []string{"a#signup.btn", "button.btn"},
	}
	s := NewDetached("about:blank", true)
	s.recordWebbrainFingerprint(baseline)

	pageB := &WebbrainFingerprint{
		Origin:   "https://example.com",
		Path:     "/b",
		Elements: []string{"div#nav", "span#x"},
	}

	for i := 0; i < 2; i++ {
		if err := s.checkWebbrainGuard(pageB, WebbrainGuardDefaultThreshold); !errors.Is(err, ErrWebbrainScreenChanged) {
			t.Fatalf("action %d: got %v, want ErrWebbrainScreenChanged", i+1, err)
		}
	}

	s.guardMu.Lock()
	still := s.guard
	s.guardMu.Unlock()
	if still != baseline {
		t.Error("a refused action must not replace the baseline")
	}
}

// TestCheckWebbrainGuardConcurrent exercises the guard mutex under -race:
// concurrent reads (check) and writes (record) must not race.
func TestCheckWebbrainGuardConcurrent(t *testing.T) {
	s := NewDetached("about:blank", true)
	s.recordWebbrainFingerprint(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a", "b"}})

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.checkWebbrainGuard(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a"}}, 0.5)
			s.recordWebbrainFingerprint(&WebbrainFingerprint{Origin: "https://x", Path: "/a", Elements: []string{"a"}})
		}()
	}
	wg.Wait()
}
