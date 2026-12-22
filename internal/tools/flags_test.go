package tools

import (
	"encoding/json"
	"testing"
	"time"
)

func newFlagsSet(t *testing.T) *Set {
	t.Helper()
	_, set := New("test", Limits{MaxSessions: 8, IdleTimeout: 30 * time.Minute})
	return set
}

func TestUpdateFlagMaxSessions(t *testing.T) {
	set := newFlagsSet(t)

	updated, err := set.UpdateFlag("limits.max_sessions", json.RawMessage("3"))
	if err != nil {
		t.Fatalf("UpdateFlag: %v", err)
	}
	if updated["value"] != float64(3) {
		t.Errorf("updated value = %v, want 3", updated["value"])
	}

	// The change is reflected both in the flags document and in runvm_status.
	f, _ := set.flagByName("limits.max_sessions")
	if f.Value != 3 {
		t.Errorf("flags value = %v, want 3", f.Value)
	}
	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	lim := st["limits"].(map[string]any)
	if lim["max_sessions"] != 3 {
		t.Errorf("status limits.max_sessions = %v, want 3", lim["max_sessions"])
	}
	// The startup value stays put, so a reset (复位) knows the target.
	if f.Startup != 8 {
		t.Errorf("startup = %v, want 8", f.Startup)
	}
}

func TestUpdateFlagIdleTimeout(t *testing.T) {
	set := newFlagsSet(t)

	updated, err := set.UpdateFlag("limits.idle_timeout", json.RawMessage(`"45m"`))
	if err != nil {
		t.Fatalf("UpdateFlag: %v", err)
	}
	if updated["value"] != "45m0s" {
		t.Errorf("updated value = %v, want 45m0s", updated["value"])
	}

	f, _ := set.flagByName("limits.idle_timeout")
	if f.Value != "45m0s" {
		t.Errorf("flags value = %v, want 45m0s", f.Value)
	}
	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	lim := st["limits"].(map[string]any)
	if lim["idle_timeout"] != "45m0s" {
		t.Errorf("status limits.idle_timeout = %v, want 45m0s", lim["idle_timeout"])
	}
}

func TestUpdateFlagResetRestoresStartup(t *testing.T) {
	set := newFlagsSet(t)

	if _, err := set.UpdateFlag("limits.max_sessions", json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	// The console's reset action sends the startup value back.
	if _, err := set.UpdateFlag("limits.max_sessions", json.RawMessage("8")); err != nil {
		t.Fatal(err)
	}
	f, _ := set.flagByName("limits.max_sessions")
	if f.Value != 8 {
		t.Errorf("flags value = %v, want 8", f.Value)
	}
}

func TestUpdateFlagRejectsNonMutable(t *testing.T) {
	set := newFlagsSet(t)

	for _, name := range []string{
		"policy.default",     // locked security gate
		"policy.allow_shell", // locked security gate
		"console.password",   // locked credential
		"mcp.token",          // locked credential
		"resources.dir",      // restart-required
		"data.dir",           // restart-required
	} {
		if _, err := set.UpdateFlag(name, json.RawMessage(`"x"`)); err == nil {
			t.Errorf("UpdateFlag(%q) should be refused", name)
		}
	}

	if _, err := set.UpdateFlag("no.such.flag", json.RawMessage(`"x"`)); err == nil {
		t.Error("UpdateFlag on an unknown name should be refused")
	}
}

func TestUpdateFlagValidatesValue(t *testing.T) {
	set := newFlagsSet(t)

	if _, err := set.UpdateFlag("limits.max_sessions", json.RawMessage("-1")); err == nil {
		t.Error("negative max_sessions should be refused")
	}
	if _, err := set.UpdateFlag("limits.max_sessions", json.RawMessage(`"3"`)); err == nil {
		t.Error("string max_sessions should be refused (must be an int)")
	}
	if _, err := set.UpdateFlag("limits.idle_timeout", json.RawMessage(`"nonsense"`)); err == nil {
		t.Error("bad idle_timeout duration should be refused")
	}
	if _, err := set.UpdateFlag("limits.idle_timeout", json.RawMessage(`"-5m"`)); err == nil {
		t.Error("negative idle_timeout should be refused")
	}

	// A rejected change must not have leaked into the live value.
	f, _ := set.flagByName("limits.max_sessions")
	if f.Value != 8 {
		t.Errorf("max_sessions = %v after rejected writes, want 8", f.Value)
	}
}

// TestFlagsReflectInResourceRead proves the change is visible through the
// runvm://system/flags resource itself (the "改后立即生效" acceptance point),
// not only through the console's own flags list.
func TestFlagsReflectInResourceRead(t *testing.T) {
	srv, set := New("test", Limits{MaxSessions: 8, IdleTimeout: 30 * time.Minute})
	set.Resources = nil // the flags resource needs no store

	if _, err := set.UpdateFlag("limits.max_sessions", json.RawMessage("5")); err != nil {
		t.Fatal(err)
	}

	result := call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"runvm://system/flags"}}`)
	contents, _ := result["contents"].([]any)
	text, _ := contents[0].(map[string]any)["text"].(string)
	var doc struct {
		Flags []map[string]any `json:"flags"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("flags resource is not JSON: %v", err)
	}
	for _, f := range doc.Flags {
		if f["name"] == "limits.max_sessions" && f["value"] != float64(5) {
			t.Errorf("flags resource max_sessions = %v, want 5", f["value"])
		}
	}
}
