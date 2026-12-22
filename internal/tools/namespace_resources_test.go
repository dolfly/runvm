package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dolfly/runvm/internal/namespace"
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

func TestResourcesOverviewNamespaces(t *testing.T) {
	set := newNamespaceSet(t)
	overview := set.resourcesOverview()
	ns, ok := overview["namespaces"].([]namespace.Descriptor)
	if !ok {
		t.Fatalf("overview namespaces = %T, want []namespace.Descriptor", overview["namespaces"])
	}
	got := make([]string, 0, len(ns))
	for _, d := range ns {
		got = append(got, d.Name)
	}
	for _, want := range []string{"status", "resources", "monitor", "sessions", "profiles", "tools", "flags", "gpu", "files", "screenshot", "pdf"} {
		if !contains(got, want) {
			t.Errorf("overview namespaces missing %q: %v", want, got)
		}
	}
	if overview["scheme"] != "runvm://" {
		t.Errorf("scheme = %v", overview["scheme"])
	}
}

func TestMonitorData(t *testing.T) {
	set := newNamespaceSet(t)
	m := set.monitorData()
	if m["total_sessions"] != 0 || m["total_calls"] != 0 {
		t.Errorf("reserved counters must start at zero: %v", m)
	}
	if m["active_sessions"] != 0 {
		t.Errorf("active_sessions = %v, want 0", m["active_sessions"])
	}
	if m["reclaimed"] != 0 {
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
	f := set.flagsData()
	flags, ok := f["flags"].([]map[string]any)
	if !ok || len(flags) == 0 {
		t.Fatalf("flags = %T %v", f["flags"], f["flags"])
	}
	names := map[string]bool{}
	for _, flag := range flags {
		names[flag["name"].(string)] = true
	}
	if !names["max_sessions"] || !names["idle_timeout"] {
		t.Errorf("flags missing max_sessions/idle_timeout: %v", flags)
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
		case "name", "directory", "size_bytes", "last_modified", "active_sessions", "persistent":
		default:
			t.Errorf("unexpected profile field %q leaks content", k)
		}
	}
	raw, _ := json.Marshal(profiles)
	if strings.Contains(string(raw), "SECRET") {
		t.Error("profile metadata leaked cookie contents")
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
		if strings.HasPrefix(uri, "runvm://files/artifact/screenshot/h5-1/") {
			found = true
			if entry["namespace"] != "files:artifact" {
				t.Errorf("artifact namespace = %v, want files:artifact", entry["namespace"])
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
	read := call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"runvm://files/artifact/pdf/h5-2/`+name+`"}}`)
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

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
