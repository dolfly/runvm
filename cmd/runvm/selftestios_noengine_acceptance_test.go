//go:build !unicorn

package main

import (
	"path/filepath"
	"testing"

	"github.com/dolfly/runvm/internal/ios"
	"github.com/dolfly/runvm/internal/ios/iosprobe"
)

// DO-925 acceptance (test-side). These tests pin the behaviour the issue
// acceptance criteria ask for, from the opposite direction of the
// implementation's unit test: instead of hand-crafted error strings, they
// feed iosOpenCode the real errors ios.Open produces in a no-engine build.
// The !unicorn tag keeps them deterministic — without a compiled CPU backend
// every engine boot must fail, so the skip/fail mapping is fully decidable.

// TestSelftestIOSNoEngineSkips is the end-to-end acceptance: with no CPU
// backend compiled in, the iOS probe must report skip (2), never fail (1) —
// a 1 would make selftest os.Exit before the h5 capture path runs.
func TestSelftestIOSNoEngineSkips(t *testing.T) {
	if got := selftestIOS(); got != 2 {
		t.Fatalf("selftestIOS() = %d, want 2 (skip) in a no-engine build", got)
	}
}

// TestIOSOpenCodeRealNoBackendError guards against sentinel drift: the
// implementation matches golem's no-backend sentinel by message text, so a
// golem rewording would silently regress selftest to fail(1). Feeding the
// real error ios.Open produces on the embedded probe fails this test the day
// that text changes.
func TestIOSOpenCodeRealNoBackendError(t *testing.T) {
	path, cleanup, err := iosprobe.Write()
	if err != nil {
		t.Fatalf("iosprobe.Write: %v", err)
	}
	defer cleanup()

	_, err = ios.Open(path, ios.OpenOptions{Pool: 1})
	if err == nil {
		t.Fatal("ios.Open succeeded in a !unicorn build; no-engine mapping is untestable")
	}
	if got := iosOpenCode(err); got != 2 {
		t.Fatalf("iosOpenCode(real no-backend error) = %d, want 2; error was: %v", got, err)
	}
}

// TestIOSOpenCodeRealMissingFile is the live counterpart of the case above:
// a real open failure that is NOT the no-backend sentinel must still map to
// fail (1), so the mapping cannot degenerate into "every error skips".
func TestIOSOpenCodeRealMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-probe.dylib")
	_, err := ios.Open(missing, ios.OpenOptions{Pool: 1})
	if err == nil {
		t.Fatalf("ios.Open(%q) succeeded; want a stat failure", missing)
	}
	if got := iosOpenCode(err); got != 1 {
		t.Fatalf("iosOpenCode(real missing-file error) = %d, want 1; error was: %v", got, err)
	}
}

// TestIOSOpenCodeNil pins the defensive branch: nil never reaches the mapper
// in practice (it is only called when err != nil), but if it ever does it
// must not be read as a skip.
func TestIOSOpenCodeNil(t *testing.T) {
	if got := iosOpenCode(nil); got != 1 {
		t.Fatalf("iosOpenCode(nil) = %d, want 1", got)
	}
}
