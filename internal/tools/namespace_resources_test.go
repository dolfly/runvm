package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/persist"
	"github.com/dolfly/runvm/internal/resources"
)

func newNamespaceSet(t *testing.T) *Set {
	t.Helper()
	_, set := New("test", Limits{MaxSessions: 8})
	store, err := resources.New(filepath.Join(t.TempDir(), "res"), 0)
	if err != nil {
		t.Fatalf("resources.New: %v", err)
	}
	set.Resources = store
	return set
}

func TestNamespaceResourcesRegistered(t *testing.T) {
	srv, _ := New("test", Limits{})
	list := call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`)
	entries, _ := list["resources"].([]any)
	uris := map[string]bool{}
	for _, e := range entries {
		uris[e.(map[string]any)["uri"].(string)] = true
	}
	for _, want := range []string{
		"runvm://system/status",
		"runvm://system/monitor",
		"runvm://system/sessions",
		"runvm://system/profiles",
		"runvm://system/flags",
		"runvm://system/gpu",
		"runvm://agent/tools",
		"runvm://agent/prompts",
	} {
		if !uris[want] {
			t.Errorf("resources/list missing %q: %v", want, uris)
		}
	}
}

func TestMonitorData(t *testing.T) {
	set := newNamespaceSet(t)
	m := set.monitorData()
	if m["total_sessions"] != int64(0) || m["total_calls"] != int64(0) {
		t.Errorf("counters must start at zero: %v", m)
	}
	if m["active_sessions"] != 0 {
		t.Errorf("active_sessions = %v, want 0", m["active_sessions"])
	}
	if m["reclaimed"] != int64(0) {
		t.Errorf("reclaimed = %v, want 0", m["reclaimed"])
	}
}

func TestSessionsAndGpuData(t *testing.T) {
	set := newNamespaceSet(t)
	s := set.sessionsData()
	sessions, ok := s["sessions"].(map[string]any)
	if !ok {
		t.Fatalf("sessions data = %T", s["sessions"])
	}
	for _, k := range []string{"android", "ios", "h5"} {
		if _, ok := sessions[k]; !ok {
			t.Errorf("sessions data missing %q", k)
		}
	}
	if _, ok := s["reclaimed"]; !ok {
		t.Error("sessions data missing reclaimed")
	}

	g := set.gpuData()
	for _, k := range []string{"android", "ios", "h5"} {
		if _, ok := g[k]; !ok {
			t.Errorf("gpu data missing %q", k)
		}
	}
}

func TestFlagsData(t *testing.T) {
	set := newNamespaceSet(t)
	flags := set.flags()
	if len(flags) == 0 {
		t.Fatalf("flags = %v", flags)
	}
	byName := map[string]Flag{}
	for _, f := range flags {
		byName[f.Name] = f
	}
	for _, want := range []string{"limits.max_sessions", "limits.idle_timeout"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("flags missing %q: %v", want, flags)
		}
	}
	// Every flag carries the full annotation set the console and the design
	// document depend on: type, mutability and persistence.
	for _, f := range flags {
		if f.Type == "" {
			t.Errorf("flag %q has no type", f.Name)
		}
		switch f.Mutability {
		case MutabilityRuntime, MutabilityRestart, MutabilityLocked:
		default:
			t.Errorf("flag %q mutability = %q, want runtime|restart|locked", f.Name, f.Mutability)
		}
	}
	// The two runtime flags are the only ones a client may change.
	if byName["limits.max_sessions"].Mutability != MutabilityRuntime {
		t.Errorf("max_sessions mutability = %q", byName["limits.max_sessions"].Mutability)
	}
	if byName["limits.idle_timeout"].Mutability != MutabilityRuntime {
		t.Errorf("idle_timeout mutability = %q", byName["limits.idle_timeout"].Mutability)
	}
	// Policy gates and credentials are locked (never runtime-writable).
	for _, name := range []string{"policy.default", "policy.allow_shell", "console.password", "mcp.token"} {
		if f, ok := byName[name]; !ok || f.Mutability != MutabilityLocked {
			t.Errorf("flag %q must be locked, got %v", name, f)
		}
	}
}

func TestProfilesDataMetadataOnly(t *testing.T) {
	_, set := New("test", Limits{})
	store, err := persist.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	set.Persist = store

	// A profile directory with a secret inside: the data must surface the
	// profile's metadata but never the secret's contents.
	profileDir, err := store.ProfileDir("alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "cookie.txt"), []byte("session=SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	profiles, err := set.profilesData()
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 {
		t.Fatalf("profiles = %d, want 1: %v", len(profiles), profiles)
	}
	p := profiles[0]
	if p["name"] != "alice" {
		t.Errorf("name = %v", p["name"])
	}
	if p["size_bytes"].(int64) == 0 {
		t.Errorf("size_bytes = %v, want > 0 (cookie file counted)", p["size_bytes"])
	}
	// Only metadata keys; no content leaks.
	for k := range p {
		switch k {
		case "name", "directory", "size_bytes", "size_stale", "last_modified", "active_sessions", "persistent":
		default:
			t.Errorf("unexpected profile field %q leaks content", k)
		}
	}
	raw, _ := json.Marshal(profiles)
	if strings.Contains(string(raw), "SECRET") {
		t.Error("profile metadata leaked cookie contents")
	}
}

func TestProfileSizeCacheHit(t *testing.T) {
	set := newNamespaceSet(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	size1, stale1 := set.profileSizeAt(dir, now)
	if stale1 {
		t.Fatalf("first read must be a fresh compute, got stale=true")
	}
	if size1 == 0 {
		t.Fatalf("size1 = %d, want > 0", size1)
	}

	// Grow the directory inside the TTL window: a cache hit must still return
	// the cached size and mark it stale, without re-walking the tree.
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	size2, stale2 := set.profileSizeAt(dir, now.Add(time.Second))
	if !stale2 {
		t.Fatalf("second read within TTL must be a cache hit (stale=true)")
	}
	if size2 != size1 {
		t.Fatalf("cache hit size = %d, want cached %d", size2, size1)
	}
}

func TestProfileSizeCacheInvalidation(t *testing.T) {
	set := newNamespaceSet(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	size1, _ := set.profileSizeAt(dir, now)

	// Grow the directory and advance past the TTL: the next read must
	// recompute and reflect the larger tree.
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("world"), 0o600); err != nil {
		t.Fatal(err)
	}
	size2, stale2 := set.profileSizeAt(dir, now.Add(profileSizeTTL+time.Second))
	if stale2 {
		t.Fatalf("read after TTL must be a fresh compute, got stale=true")
	}
	if size2 <= size1 {
		t.Fatalf("size after invalidation = %d, want > %d", size2, size1)
	}
}

func TestLandArtifactAppearsInCatalog(t *testing.T) {
	srv, set := New("test", Limits{})
	artifacts, err := resources.New(filepath.Join(t.TempDir(), "artifacts"), 0)
	if err != nil {
		t.Fatal(err)
	}
	set.Artifacts = artifacts

	set.landArtifact("screenshot", "h5-1", "png", []byte{0x89, 'P', 'N', 'G'})

	list := call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`)
	entries, _ := list["resources"].([]any)
	found := false
	for _, e := range entries {
		entry := e.(map[string]any)
		uri, _ := entry["uri"].(string)
		if strings.HasPrefix(uri, "runvm://resources/screenshot/h5-1/") {
			found = true
			if entry["namespace"] != "resources" {
				t.Errorf("artifact namespace = %v, want resources", entry["namespace"])
			}
		}
	}
	if !found {
		t.Fatalf("landed artifact missing from resources/list: %v", entries)
	}
}

func TestArtifactReadRoundTrip(t *testing.T) {
	srv, set := New("test", Limits{})
	artifacts, err := resources.New(filepath.Join(t.TempDir(), "artifacts"), 0)
	if err != nil {
		t.Fatal(err)
	}
	set.Artifacts = artifacts

	set.landArtifact("pdf", "h5-2", "pdf", []byte("%PDF-1.4\x00"))
	name := artifactSuffix(t, artifacts, "pdf/h5-2")
	read := call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"runvm://resources/pdf/h5-2/`+name+`"}}`)
	contents, _ := read["contents"].([]any)
	blob, _ := contents[0].(map[string]any)["blob"].(string)
	if blob == "" {
		t.Fatalf("artifact read returned no blob: %v", read)
	}
}

// artifactSuffix returns the single landed file name under the given artifact
// path, so a test can read it back through resources/read.
func artifactSuffix(t *testing.T, store *resources.Store, path string) string {
	t.Helper()
	metas, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metas {
		if strings.HasPrefix(m.Name, path+"/") {
			return strings.TrimPrefix(m.Name, path+"/")
		}
	}
	t.Fatalf("no artifact under %q: %v", path, metas)
	return ""
}
