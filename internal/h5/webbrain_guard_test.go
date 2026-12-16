package h5

import (
	"encoding/json"
	"errors"
	"math"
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
