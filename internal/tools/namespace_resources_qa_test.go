package tools

// DO-724 TO independent QA: runvm://system/profiles size_bytes TTL cache.
// These tests exercise the cache end-to-end through profilesData() with a
// real clock (the dev-side tests drive the profileSizeAt seam instead), from
// the perspective of the acceptance criteria:
//   ② consecutive reads are cheap (cache hit serves stale value fast)
//   ③ the cache invalidates (TTL expiry recomputes after content growth)
//   ⑤ only metadata is exposed — never profile contents (cookie/localStorage)

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/persist"
)

// newProfilesQASet builds a Set with a temp persist store and one profile
// directory, returning the set and the profile dir.
func newProfilesQASet(t *testing.T, profile string) (*Set, string) {
	t.Helper()
	_, set := New("test", Limits{MaxSessions: 8})
	store, err := persist.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	set.Persist = store
	dir, err := store.ProfileDir(profile)
	if err != nil {
		t.Fatal(err)
	}
	return set, dir
}

// profileEntry extracts the single named profile from profilesData output.
func profileEntry(t *testing.T, profiles []map[string]any, name string) map[string]any {
	t.Helper()
	for _, p := range profiles {
		if p["name"] == name {
			return p
		}
	}
	t.Fatalf("profile %q missing from profilesData output: %v", name, profiles)
	return nil
}

// TestQAProfilesCacheHitServesStaleEndToEnd verifies acceptance ② via the
// real profilesData path: a second read within the TTL returns the cached
// (pre-growth) size with size_stale=true and is orders of magnitude cheaper
// than a full walk.
func TestQAProfilesCacheHitServesStaleEndToEnd(t *testing.T) {
	set, dir := newProfilesQASet(t, "xhs")
	if err := os.WriteFile(filepath.Join(dir, "a.db"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}

	first := profileEntry(t, mustProfiles(t, set), "xhs")
	if stale, ok := first["size_stale"].(bool); !ok || stale {
		t.Fatalf("first read must be a fresh compute (size_stale=false), got %v", first["size_stale"])
	}
	size1, _ := first["size_bytes"].(int64)

	// Grow the profile inside the TTL window.
	if err := os.WriteFile(filepath.Join(dir, "b.db"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	second := profileEntry(t, mustProfiles(t, set), "xhs")
	elapsed := time.Since(start)

	if stale, _ := second["size_stale"].(bool); !stale {
		t.Fatalf("second read within TTL must be a cache hit (size_stale=true), got %v", second["size_stale"])
	}
	if got := second["size_bytes"]; got != size1 {
		t.Fatalf("cache hit must return the cached size %v, got %v", size1, got)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("cached read took %v, want well under the full-walk cost", elapsed)
	}
}

// TestQAProfilesCacheInvalidatesAfterTTL verifies acceptance ③ end-to-end:
// after the TTL expires, profilesData recomputes and reports the grown size
// with size_stale=false.
func TestQAProfilesCacheInvalidatesAfterTTL(t *testing.T) {
	set, dir := newProfilesQASet(t, "xhs")
	if err := os.WriteFile(filepath.Join(dir, "a.db"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	size1, _ := profileEntry(t, mustProfiles(t, set), "xhs")["size_bytes"].(int64)

	// Grow the profile, then wait out the TTL (plus margin for scheduling).
	if err := os.WriteFile(filepath.Join(dir, "b.db"), make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(profileSizeTTL + 500*time.Millisecond)

	after := profileEntry(t, mustProfiles(t, set), "xhs")
	if stale, _ := after["size_stale"].(bool); stale {
		t.Fatalf("read after TTL must be a fresh compute (size_stale=false), got %v", after["size_stale"])
	}
	size2, _ := after["size_bytes"].(int64)
	if size2 <= size1 {
		t.Fatalf("size after invalidation = %d, want > %d (grown tree must be reflected)", size2, size1)
	}
}

// TestQAProfilesCacheIsolatedPerProfile: two profiles cache independently —
// one profile's cached entry must not bleed into or invalidate the other's.
func TestQAProfilesCacheIsolatedPerProfile(t *testing.T) {
	set, dirA := newProfilesQASet(t, "alice")
	store := set.Persist
	dirB, err := store.ProfileDir("bob")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dirA, dirB} {
		if err := os.WriteFile(filepath.Join(d, "a.db"), make([]byte, 1024), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	profiles := mustProfiles(t, set)
	sizeA1, _ := profileEntry(t, profiles, "alice")["size_bytes"].(int64)
	sizeB1, _ := profileEntry(t, profiles, "bob")["size_bytes"].(int64)

	// Grow only bob, within the TTL: both profiles still serve cached values,
	// each its own.
	if err := os.WriteFile(filepath.Join(dirB, "b.db"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles = mustProfiles(t, set)
	if got, _ := profileEntry(t, profiles, "alice")["size_bytes"].(int64); got != sizeA1 {
		t.Fatalf("alice cached size changed: %d -> %d", sizeA1, got)
	}
	if got, _ := profileEntry(t, profiles, "bob")["size_bytes"].(int64); got != sizeB1 {
		t.Fatalf("bob cached size changed within TTL: %d -> %d", sizeB1, got)
	}

	// After TTL: alice stays the same, bob reflects the growth — the cache is
	// keyed per directory, not global.
	time.Sleep(profileSizeTTL + 500*time.Millisecond)
	profiles = mustProfiles(t, set)
	if got, _ := profileEntry(t, profiles, "alice")["size_bytes"].(int64); got != sizeA1 {
		t.Fatalf("alice size changed after TTL without content change: %d -> %d", sizeA1, got)
	}
	if got, _ := profileEntry(t, profiles, "bob")["size_bytes"].(int64); got <= sizeB1 {
		t.Fatalf("bob size after TTL = %d, want > %d", got, sizeB1)
	}
}

// TestQAProfilesConcurrentReads: hammer profilesData from many goroutines.
// Under -race this proves the cache mutex is sound; functionally every read
// must return a consistent single entry.
func TestQAProfilesConcurrentReads(t *testing.T) {
	set, dir := newProfilesQASet(t, "xhs")
	if err := os.WriteFile(filepath.Join(dir, "a.db"), make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			profiles, err := set.profilesData()
			if err != nil {
				errs <- err
				return
			}
			if len(profiles) != 1 {
				errs <- fmt.Errorf("read %d: got %d profiles, want 1", i, len(profiles))
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestQAProfilesNoContentLeakAcrossCache verifies acceptance ⑤ on the cached
// path too: plant secrets inside the profile, read twice (fresh + cached),
// and assert the serialized payload never contains the secret and only
// carries metadata keys.
func TestQAProfilesNoContentLeakAcrossCache(t *testing.T) {
	set, dir := newProfilesQASet(t, "xhs")
	secret := "session=SECRET-qa-do724"
	if err := os.WriteFile(filepath.Join(dir, "cookie.txt"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Local Storage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Local Storage", "leveldb.log"), []byte("token=SECRET-qa-do724"), 0o600); err != nil {
		t.Fatal(err)
	}

	allowed := map[string]bool{
		"name": true, "directory": true, "size_bytes": true, "size_stale": true,
		"last_modified": true, "active_sessions": true, "persistent": true,
	}
	// Fresh read then cached read: neither may leak.
	for i := 0; i < 2; i++ {
		profiles := mustProfiles(t, set)
		p := profileEntry(t, profiles, "xhs")
		for k := range p {
			if !allowed[k] {
				t.Errorf("read %d: unexpected field %q may leak content", i, k)
			}
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(raw); strings.Contains(got, "SECRET-qa-do724") || strings.Contains(got, "session=") || strings.Contains(got, "token=") {
			t.Errorf("read %d: payload leaks profile content: %s", i, got)
		}
	}
}

func mustProfiles(t *testing.T, set *Set) []map[string]any {
	t.Helper()
	profiles, err := set.profilesData()
	if err != nil {
		t.Fatal(err)
	}
	return profiles
}
