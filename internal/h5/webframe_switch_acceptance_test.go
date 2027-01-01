// Independent TO acceptance tests for the DO-927 webframe fork switch:
// runvm's webframe replace moved from dolfly/webframe-fork v0.3.0 to
// dolfly/webframe v0.2.1-fix.1 (upstream tractordev/webframe main + the
// fork's Snapshot/PrintPDF migration on the dev branch).
//
// These tests are owned by the tester, not the implementer. The dev side
// proved the switch compiles and the suite stays green; this file pins the
// three contracts the switch must NOT silently break, from angles the dev
// tests do not cover:
//
//  1. Dependency identity: go.mod must replace tractor.dev/webframe with the
//     dolfly/webframe fork at a规范 tag (v<upstream>-fix.N), and neither
//     go.mod nor go.sum may still reference the retired webframe-fork repo.
//  2. API surface: the h5 host compiles against Frame.Snapshot /
//     Frame.PrintPDF and the two sentinel errors; those must exist with
//     these exact signatures, and the sentinels must be distinct values.
//  3. Cross-module sentinel identity: host.go marks unsupported backends by
//     prefixing "unsupported: " only when errors.Is matches webframe's
//     sentinel; deliver() maps that marker back to the session sentinel per
//     op, which is what lets Screenshot/PDF fall back to the raster path.
//     Feeding the REAL webframe sentinel text (not a hand-written string)
//     breaks this test the day the fork rewords or re-wraps those errors.
package h5

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"tractor.dev/webframe"
)

// readRepoFile reads a file at the repository root (two levels up from
// internal/h5).
func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// TestWebframeReplacePinnedToDolflyFork pins AC-B1: the replace directive
// resolves tractor.dev/webframe to the dolfly/webframe fork at a
// v<upstream>-fix.N tag, and the retired webframe-fork repo is gone from the
// module graph inputs.
func TestWebframeReplacePinnedToDolflyFork(t *testing.T) {
	gomod := readRepoFile(t, "go.mod")

	re := regexp.MustCompile(`(?m)^replace\s+tractor\.dev/webframe\s+=>\s+(\S+)\s+(v\S+)\s*$`)
	m := re.FindStringSubmatch(gomod)
	if m == nil {
		t.Fatal("go.mod: no `replace tractor.dev/webframe => ...` directive found")
	}
	if got, want := m[1], "github.com/dolfly/webframe"; got != want {
		t.Fatalf("replace target = %s, want %s (dolfly/webframe-fork is retired)", got, want)
	}
	// Fork release tags follow v<upstream>-fix.N (analysis口径, R-B3); the
	// first migrated release is v0.2.1-fix.1.
	if !regexp.MustCompile(`^v\d+\.\d+\.\d+-fix\.\d+$`).MatchString(m[2]) {
		t.Fatalf("replace version = %s, want a v<upstream>-fix.N fork tag", m[2])
	}

	for _, f := range []string{"go.mod", "go.sum"} {
		if strings.Contains(readRepoFile(t, f), "webframe-fork") {
			t.Fatalf("%s still references the retired webframe-fork repo", f)
		}
	}
}

// TestWebframeAPIContract pins AC-B2's compile surface: the exact methods and
// sentinel errors internal/h5/host.go uses must exist on the fork with these
// signatures, and the two sentinels must not collapse into one value (a fork
// edit that aliases them would misroute every fallback).
func TestWebframeAPIContract(t *testing.T) {
	var _ interface{ Snapshot() ([]byte, error) } = (*webframe.Frame)(nil)
	var _ interface{ PrintPDF() ([]byte, error) } = (*webframe.Frame)(nil)

	if webframe.ErrSnapshotUnsupported == nil || webframe.ErrPrintUnsupported == nil {
		t.Fatal("webframe sentinel errors must be non-nil")
	}
	if errors.Is(webframe.ErrSnapshotUnsupported, webframe.ErrPrintUnsupported) ||
		errors.Is(webframe.ErrPrintUnsupported, webframe.ErrSnapshotUnsupported) {
		t.Fatal("snapshot/print sentinels must be distinct errors")
	}
	// Wrapping must preserve identity: host.go matches through fmt.Errorf
	// chains, so a sentinel that breaks errors.Is breaks every fallback.
	wrapped := errors.Join(errors.New("ctx"), webframe.ErrSnapshotUnsupported)
	if !errors.Is(wrapped, webframe.ErrSnapshotUnsupported) {
		t.Fatal("ErrSnapshotUnsupported must survive errors.Join wrapping")
	}
}

// TestDeliverMapsRealWebframeSentinels is the cross-module contract the dev
// suite cannot pin with hand-written strings: host.go produces
// "unsupported: " + err.Error() only when errors.Is(err, webframe.Err*Unsupported)
// holds, and deliver() maps that marker back to the session sentinel for the
// op. The fallback chain (Screenshot → window capture, PDF → raster encodePDF)
// keys on those session sentinels, so drifting either side silently disables
// the Linux/Windows raster fallback. Feeding the fork's REAL sentinel text
// here turns a rewording on either side into a test failure.
func TestDeliverMapsRealWebframeSentinels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		op      string
		hostErr error // the sentinel host.go's errors.Is would match
		want    error // the session sentinel deliver() must produce
	}{
		{"snapshot", "snapshot", webframe.ErrSnapshotUnsupported, errSnapshotUnsupported},
		{"printpdf", "printpdf", webframe.ErrPrintUnsupported, errPrintUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fakeSession(t)
			w := &waiter{op: tc.op, ch: make(chan evalReply, 1)}
			s.pending[1] = w

			// host.go's exact formatting for a matched sentinel.
			ok := false
			s.deliver(hostMsg{ID: 1, OK: &ok, Error: "unsupported: " + tc.hostErr.Error()})

			err := (<-w.ch).err
			if !errors.Is(err, tc.want) {
				t.Fatalf("deliver(%q) err = %v, want errors.Is → %v",
					"unsupported: "+tc.hostErr.Error(), err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.hostErr.Error()) {
				t.Fatalf("the fork's sentinel text must survive for diagnostics: %v", err)
			}
		})
	}
}
