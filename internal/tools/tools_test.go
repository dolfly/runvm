package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/android"
	"github.com/dolfly/runvm/internal/h5"
	"github.com/dolfly/runvm/internal/ios"
)

func TestScreenshotMapping(t *testing.T) {
	cases := []struct {
		name                   string
		imgW, imgH, cssW, cssH int
		dpr                    float64
		cropX, cropY           int
		want                   []string
		notWant                []string
	}{
		{
			name: "pixels equal viewport css",
			imgW: 1280, imgH: 800, cssW: 1280, cssH: 800, dpr: 1,
			want:    []string{"坐标一致", "1280x800 像素", "视口 1280x800 CSS"},
			notWant: []string{"x_视口 =", "/"},
		},
		{
			name: "dpr 2",
			imgW: 2560, imgH: 1600, cssW: 1280, cssH: 800, dpr: 2,
			want: []string{
				"x_视口 = x_像素 / 2",
				"y_视口 = y_像素 / 2",
				"（DPR 2）",
			},
			notWant: []string{"坐标一致", "+ 0"},
		},
		{
			name: "crop offset is summed before scaling",
			imgW: 100, imgH: 50, cssW: 50, cssH: 25, dpr: 2, cropX: 10, cropY: 20,
			want: []string{
				"x_视口 = (x_像素 + 10) / 2",
				"y_视口 = (y_像素 + 20) / 2",
			},
			notWant: []string{"坐标一致"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := screenshotMapping(tc.imgW, tc.imgH, tc.cssW, tc.cssH, tc.dpr, tc.cropX, tc.cropY)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("screenshotMapping(%q) missing %q; got %q", tc.name, want, got)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(got, notWant) {
					t.Errorf("screenshotMapping(%q) must not contain %q; got %q", tc.name, notWant, got)
				}
			}
		})
	}
}

func TestPNGSize(t *testing.T) {
	// A minimal PNG: 8-byte signature + IHDR (length 13, "IHDR", 2x1, 8-bit RGBA).
	png := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0, 0, 0, 13, 'I', 'H', 'D', 'R',
		0, 0, 0, 2, 0, 0, 0, 1, 8, 6, 0, 0, 0,
	}
	w, h, err := pngSize(png)
	if err != nil {
		t.Fatal(err)
	}
	if w != 2 || h != 1 {
		t.Errorf("pngSize = %dx%d, want 2x1", w, h)
	}

	if _, _, err := pngSize([]byte("not a png")); err == nil {
		t.Error("pngSize must reject a non-PNG payload")
	}
}

func TestWebbrainStatesViewportCoordinates(t *testing.T) {
	srv, _ := New("test", Limits{})
	for _, tool := range srv.Tools() {
		if tool.Name != "webbrain" {
			continue
		}
		if !strings.Contains(tool.Description, "`x/y` 为视口坐标") {
			t.Errorf("webbrain description must state x/y are viewport coordinates; got %q", tool.Description)
		}
		return
	}
	t.Error("webbrain tool is not registered")
}

func TestUnwrapJSONString(t *testing.T) {
	// webframe formats a returned string as JSON, so the poll envelope arrives
	// quoted and escaped; the unwrapper has to undo exactly that.
	cases := map[string]string{
		`"{\"ok\":true}"`: `{"ok":true}`,
		`{"ok":true}`:     `{"ok":true}`,
		`"plain"`:         `plain`,
		`"`:               `"`,
	}
	for in, want := range cases {
		if got := unwrapJSONString(in); got != want {
			t.Errorf("unwrapJSONString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReservedRespectsLimit(t *testing.T) {
	_, set := New("test", Limits{MaxSessions: 0})
	if err := set.reserved(); err != nil {
		t.Errorf("unlimited: %v", err)
	}

	_, set = New("test", Limits{MaxSessions: 1})
	if err := set.reserved(); err != nil {
		t.Errorf("empty store should allow one more: %v", err)
	}
	// Counting is all reserved does, so a detached placeholder session is
	// enough here; a real session needs an emulator or a browser.
	set.H5.Add(h5.NewDetached("https://example.com", true))
	if err := set.reserved(); err == nil {
		t.Error("limit should be enforced once full")
	}
}

func TestStartReaperDisabledWithoutTimeout(t *testing.T) {
	_, set := New("test", Limits{})
	set.StartReaper(context.Background()) // must be a no-op, not a goroutine
	if n := set.reap(time.Now()); n != 0 {
		t.Errorf("reap with no timeout closed %d sessions", n)
	}
}

func TestWebbrainToolUnknownAction(t *testing.T) {
	_, set := New("test", Limits{})
	id := set.H5.Add(nil) // a real session needs a browser; validation is pre-browser
	raw := json.RawMessage(`{"session":"` + id + `","action":"nope"}`)
	if _, err := set.webbrainTool(context.Background(), raw); err == nil {
		t.Error("unknown action should error")
	}
	raw = json.RawMessage(`{"session":"` + id + `"}`)
	if _, err := set.webbrainTool(context.Background(), raw); err == nil {
		t.Error("missing action should error")
	}
	raw = json.RawMessage(`{"session":"h5-404","action":"tree"}`)
	if _, err := set.webbrainTool(context.Background(), raw); err == nil {
		t.Error("unknown session should error")
	}
}

func TestWebbrainActionKind(t *testing.T) {
	for action, want := range map[string]string{
		"tree":        "perceive",
		"interactive": "perceive",
		"snapshot":    "perceive",
		"click":       "act",
		"type":        "act",
		"press":       "act",
		"scroll":      "act",
		"check":       "act",
		"page":        "other",
		"batch":       "other",
		"delay":       "other",
	} {
		if got := webbrainActionKind(action); got != want {
			t.Errorf("webbrainActionKind(%q) = %q, want %q", action, got, want)
		}
	}
}

func TestWebbrainBatchHasAct(t *testing.T) {
	if webbrainBatchHasAct(nil) {
		t.Error("nil steps should have no act")
	}
	if webbrainBatchHasAct([]h5.WebbrainBatchStep{{Kind: "delay"}, {Kind: "snapshot"}}) {
		t.Error("delay+snapshot steps should have no act")
	}
	if !webbrainBatchHasAct([]h5.WebbrainBatchStep{{Kind: "snapshot"}, {Kind: "act", Content: "click_ax"}}) {
		t.Error("a batch with a control step should report act")
	}
}

func TestWebbrainOpsMapping(t *testing.T) {
	maxDepth := 5
	maxChars := 1000
	repeat := 2
	clear := true
	checked := true
	x, y := 10, 20
	cases := []struct {
		name string
		in   webbrainAction
		want []webbrainOp
	}{
		{"page", webbrainAction{Action: "page"}, []webbrainOp{{content: "get_page_info"}}},
		{"interactive", webbrainAction{Action: "interactive"}, []webbrainOp{{content: "get_interactive_elements"}}},
		{"tree", webbrainAction{Action: "tree", Filter: "interactive", MaxDepth: &maxDepth, MaxChars: &maxChars, RefID: "ref_1"},
			[]webbrainOp{{content: "get_accessibility_tree", params: map[string]any{"filter": "interactive", "maxDepth": 5, "maxChars": 1000, "ref_id": "ref_1"}}}},
		{"snapshot", webbrainAction{Action: "snapshot", MaxChars: &maxChars},
			[]webbrainOp{
				{content: "get_page_info"},
				{content: "get_accessibility_tree", params: map[string]any{"filter": "interactive", "maxDepth": 12, "maxChars": 1000}},
			}},
		{"click ref", webbrainAction{Action: "click", RefID: "ref_2"},
			[]webbrainOp{{content: "click_ax", params: map[string]any{"ref_id": "ref_2"}}}},
		{"click text", webbrainAction{Action: "click", Text: "Save", TextMatch: "contains"},
			[]webbrainOp{{content: "click", params: map[string]any{"text": "Save", "textMatch": "contains"}}}},
		{"click coords", webbrainAction{Action: "click", X: &x, Y: &y},
			[]webbrainOp{{content: "click", params: map[string]any{"x": 10, "y": 20}}}},
		{"type", webbrainAction{Action: "type", RefID: "ref_3", Text: "hi", Clear: &clear},
			[]webbrainOp{{content: "type", params: map[string]any{"ref_id": "ref_3", "text": "hi", "clear": true}}}},
		{"press", webbrainAction{Action: "press", Key: "Enter", Repeat: &repeat},
			[]webbrainOp{{content: "press_keys", params: map[string]any{"key": "Enter", "repeat": 2}}}},
		{"scroll", webbrainAction{Action: "scroll", X: &x},
			[]webbrainOp{{content: "scroll", params: map[string]any{"x": 10}}}},
		{"check", webbrainAction{Action: "check", RefID: "ref_4", Checked: &checked},
			[]webbrainOp{{content: "set_checked", params: map[string]any{"ref_id": "ref_4", "checked": true}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := webbrainOps(tc.in)
			if err != nil {
				t.Fatalf("webbrainOps(%+v) error: %v", tc.in, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("webbrainOps(%+v) = %d ops, want %d", tc.in, len(got), len(tc.want))
			}
			for i := range got {
				if got[i].content != tc.want[i].content {
					t.Errorf("op[%d].content = %q, want %q", i, got[i].content, tc.want[i].content)
				}
				wantJSON, _ := json.Marshal(tc.want[i].params)
				gotJSON, _ := json.Marshal(got[i].params)
				if string(gotJSON) != string(wantJSON) {
					t.Errorf("op[%d].params = %s, want %s", i, gotJSON, wantJSON)
				}
			}
		})
	}
}

func TestWebbrainOpsErrors(t *testing.T) {
	cases := []struct {
		name string
		in   webbrainAction
	}{
		{"unknown", webbrainAction{Action: "nope"}},
		{"press missing key", webbrainAction{Action: "press"}},
		{"check missing ref", webbrainAction{Action: "check"}},
		{"batch is not an op", webbrainAction{Action: "batch"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := webbrainOps(tc.in); err == nil {
				t.Errorf("webbrainOps(%+v) should error", tc.in)
			}
		})
	}
}

func TestWebbrainBatchValidation(t *testing.T) {
	_, set := New("test", Limits{})
	id := set.H5.Add(nil) // batch validation is pre-browser; a real session never runs

	steps := func(n int) string {
		out := "["
		for i := 0; i < n; i++ {
			if i > 0 {
				out += ","
			}
			out += `{"action":"click","ref_id":"ref_1"}`
		}
		return out + "]"
	}
	cases := []struct {
		name string
		body string
	}{
		{"empty steps", `{"session":"` + id + `","action":"batch","steps":[]}`},
		{"nested batch", `{"session":"` + id + `","action":"batch","steps":[{"action":"batch","steps":[]}]}`},
		{"too many steps", `{"session":"` + id + `","action":"batch","steps":` + steps(21) + `}`},
		{"delay too long", `{"session":"` + id + `","action":"batch","steps":[{"action":"delay","milliseconds":10001}]}`},
		{"delay non-positive", `{"session":"` + id + `","action":"batch","steps":[{"action":"delay","milliseconds":0}]}`},
		{"unknown action", `{"session":"` + id + `","action":"batch","steps":[{"action":"nope"}]}`},
		{"missing step action", `{"session":"` + id + `","action":"batch","steps":[{"ref_id":"ref_1"}]}`},
		{"press missing key", `{"session":"` + id + `","action":"batch","steps":[{"action":"press"}]}`},
		{"check missing ref", `{"session":"` + id + `","action":"batch","steps":[{"action":"check"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := set.webbrainTool(context.Background(), json.RawMessage(tc.body)); err == nil {
				t.Errorf("batch %s should error", tc.name)
			}
		})
	}
}

func TestToolsRegistered(t *testing.T) {
	srv, _ := New("test", Limits{})
	want := []string{
		"runvm_status", "runvm_upload", "runvm_write", "runvm_close_all",
		"android_open", "android_symbols", "android_hook", "android_java_stub", "android_java_stubs", "android_call", "android_close",
		"ios_open", "ios_symbols", "ios_imports", "ios_call", "ios_close",
		"h5_open", "h5_eval", "h5_wait_for", "h5_console", "h5_screenshot", "h5_pdf", "h5_close",
		"webbrain",
		"pi_open", "pi_prompt", "pi_bash", "pi_wait", "pi_state", "pi_events", "pi_close",
	}
	have := map[string]bool{}
	for _, tool := range srv.Tools() {
		have[tool.Name] = true
		if tool.InputSchema == nil {
			t.Errorf("%s has no input schema", tool.Name)
		}
	}
	for _, name := range want {
		if !have[name] {
			t.Errorf("%s is not registered", name)
		}
	}
	if len(have) != len(want) {
		t.Errorf("tool count = %d, want %d: %v", len(have), len(want), have)
	}
}

func TestSweepDeadRemovesDeadH5Sessions(t *testing.T) {
	_, set := New("test", Limits{})
	set.H5.Add(h5.NewDetached("https://dead.example", false))
	set.H5.Add(h5.NewDetached("https://alive.example", true))

	if n := set.sweepDead(); n != 1 {
		t.Fatalf("sweepDead removed %d sessions, want 1", n)
	}
	if set.H5.Len() != 1 {
		t.Errorf("h5 store should hold 1 session after sweep, got %d", set.H5.Len())
	}
	reclaimed := set.reclaimedSnapshot()
	if len(reclaimed) != 1 || reclaimed[0].Reason != "dead" || reclaimed[0].Backend != "h5" {
		t.Errorf("reclaimed = %+v, want one dead h5 entry", reclaimed)
	}
}

func TestReservedSweepsDeadBeforeCounting(t *testing.T) {
	_, set := New("test", Limits{MaxSessions: 1})
	// A dead session still holds its slot until something sweeps it; reserved
	// must sweep first so a new h5_open can succeed without an explicit close.
	set.H5.Add(h5.NewDetached("https://dead.example", false))
	if err := set.reserved(); err != nil {
		t.Errorf("a dead session must not block a new open: %v", err)
	}
	if set.H5.Len() != 0 {
		t.Errorf("dead session should have been swept, got %d", set.H5.Len())
	}
}

func TestStatusH5DetailsAndReclaimed(t *testing.T) {
	_, set := New("test", Limits{})
	set.H5.Add(h5.NewDetached("https://alive.example", true))
	set.H5.Add(h5.NewDetached("https://dead.example", false))

	st, err := set.status(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := st.(map[string]any)
	sessions := root["sessions"].(map[string]any)
	if _, ok := sessions["android"]; !ok {
		t.Error("sessions.android key is missing")
	}
	if _, ok := sessions["ios"]; !ok {
		t.Error("sessions.ios key is missing")
	}
	h5s := sessions["h5"].([]map[string]any)
	if len(h5s) != 2 {
		t.Fatalf("h5 details = %d entries, want 2", len(h5s))
	}
	for _, d := range h5s {
		target, _ := d["target"].(string)
		want := "alive"
		if target == "https://dead.example" {
			want = "dead"
		}
		if d["state"] != want {
			t.Errorf("session %v (target %q) state = %v, want %v", d["session"], target, d["state"], want)
		}
		if d["last_used"] == "" {
			t.Errorf("session %v has no last_used", d["session"])
		}
	}
	if _, ok := root["reclaimed"]; !ok {
		t.Error("reclaimed key is missing from runvm_status")
	}
}

func TestCloseAllTool(t *testing.T) {
	_, set := New("test", Limits{})
	set.H5.Add(h5.NewDetached("https://a.example", true))
	set.H5.Add(h5.NewDetached("https://b.example", true))

	res, err := set.closeAll(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	if out["count"].(int) != 2 {
		t.Errorf("count = %v, want 2", out["count"])
	}
	if set.H5.Len() != 0 {
		t.Error("close_all must empty the h5 store")
	}
	if len(set.reclaimedSnapshot()) != 2 {
		t.Errorf("close_all must record each release, got %d", len(set.reclaimedSnapshot()))
	}

	set.H5.Add(h5.NewDetached("https://c.example", true))
	res, err = set.closeAll(context.Background(), json.RawMessage(`{"backends":["h5"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["count"].(int) != 1 {
		t.Errorf("h5-only close count = %v, want 1", res.(map[string]any)["count"])
	}

	if _, err := set.closeAll(context.Background(), json.RawMessage(`{"backends":["nope"]}`)); err == nil {
		t.Error("unknown backend must error")
	}
}

func TestCloseH5Idempotent(t *testing.T) {
	_, set := New("test", Limits{})
	id := set.H5.Add(h5.NewDetached("https://example.com", true))
	gone, err := set.closeH5(id)
	if !gone || err != nil {
		t.Fatalf("first close: gone=%v err=%v", gone, err)
	}
	gone, err = set.closeH5(id)
	if gone || err != nil {
		t.Errorf("second close: gone=%v err=%v, want (false, nil)", gone, err)
	}
}

func TestCloseSession(t *testing.T) {
	_, set := New("test", Limits{})
	id := set.H5.Add(h5.NewDetached("https://example.com", true))

	if err := set.CloseSession("h5", id, "console"); err != nil {
		t.Fatalf("CloseSession(h5) = %v", err)
	}
	if set.H5.Len() != 0 {
		t.Errorf("h5 store still holds %d sessions, want 0", set.H5.Len())
	}
	if got := set.reclaimedSnapshot(); len(got) != 1 {
		t.Fatalf("reclaimed = %d entries, want 1", len(got))
	} else if got[0].Backend != "h5" || got[0].Session != id || got[0].Reason != "console" {
		t.Errorf("reclaimed[0] = %+v, want h5/%s/console", got[0], id)
	}

	// A second close of the same id reports it as gone rather than silently
	// succeeding (the console surface shows this per-item error).
	if err := set.CloseSession("h5", id, "console"); err == nil {
		t.Error("second CloseSession must report the session as unknown")
	}
}

func TestCloseSessionErrors(t *testing.T) {
	_, set := New("test", Limits{})

	if err := set.CloseSession("h5", "h5-999", "console"); err == nil {
		t.Error("unknown h5 session must error")
	}
	if err := set.CloseSession("android", "android-999", "console"); err == nil {
		t.Error("unknown android session must error")
	}
	if err := set.CloseSession("ios", "ios-999", "console"); err == nil {
		t.Error("unknown ios session must error")
	}
	if err := set.CloseSession("wasm", "wasm-1", "console"); err == nil {
		t.Error("unknown backend must error")
	}
	// Backend matching is case-insensitive.
	if err := set.CloseSession("H5", "h5-1", "console"); err == nil {
		t.Error("case-insensitive H5 must still error on an unknown session, not on the backend")
	}
}

func TestReservedErrorNamesSessions(t *testing.T) {
	_, set := New("test", Limits{MaxSessions: 1})
	set.H5.Add(h5.NewDetached("https://example.com", true))
	err := set.reserved()
	if err == nil {
		t.Fatal("want a quota error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "h5-1 (https://example.com)") {
		t.Errorf("error must name the live session and its target, got %q", msg)
	}
	if !strings.Contains(msg, "runvm_close_all") {
		t.Errorf("error must point at runvm_close_all, got %q", msg)
	}
}

func TestReapRecordsReclaimed(t *testing.T) {
	_, set := New("test", Limits{IdleTimeout: time.Minute})
	id := set.H5.Add(h5.NewDetached("https://example.com", true))
	// NewDetached never touches, so last_used reads as epoch and is well past
	// any cutoff.
	if n := set.reap(time.Now().Add(2 * time.Minute)); n != 1 {
		t.Fatalf("reap closed %d sessions, want 1", n)
	}
	if set.H5.Len() != 0 {
		t.Error("reap must empty the h5 store")
	}
	reclaimed := set.reclaimedSnapshot()
	if len(reclaimed) != 1 || reclaimed[0].Session != id || reclaimed[0].Reason != "idle" || reclaimed[0].Backend != "h5" {
		t.Errorf("reclaimed = %+v, want one idle h5 entry for %s", reclaimed, id)
	}
}

// TestReadPathsTouchLastUsed pins that the read-only tool entries (which do not
// go through Call/Eval) still mark the session as used, so the idle reaper does
// not collect a session mid-inspection. Empty-path fixtures make the disk read
// fail, but touch happens before the read.
func TestReadPathsTouchLastUsed(t *testing.T) {
	_, set := New("test", Limits{})

	asess := &android.Session{}
	aid := set.Android.Add(asess)
	_, _ = set.androidSymbols(context.Background(), json.RawMessage(`{"session":"`+aid+`"}`))
	if asess.LastUsed().IsZero() {
		t.Error("android_symbols must touch the session's last_used")
	}

	isess := &ios.Session{}
	iid := set.IOS.Add(isess)
	_, _ = set.iosSymbols(context.Background(), json.RawMessage(`{"session":"`+iid+`"}`))
	if isess.LastUsed().IsZero() {
		t.Error("ios_symbols must touch the session's last_used")
	}

	isess2 := &ios.Session{}
	iid2 := set.IOS.Add(isess2)
	_, _ = set.iosImports(context.Background(), json.RawMessage(`{"session":"`+iid2+`"}`))
	if isess2.LastUsed().IsZero() {
		t.Error("ios_imports must touch the session's last_used")
	}
}

// TestWebbrainGuardOp pins which actions get the DO-494 actionability
// pre-check: only ref-addressed control actions are gated. Perception actions
// never gate (they read or mint refs), a click by text/selector/coords is
// resolved by content.js's own matching, and batch is deliberately absent —
// batch steps dispatch content actions directly, and adding a guard step to
// every batch step would regress DO-361's one-eval contract.
func TestWebbrainGuardOp(t *testing.T) {
	cases := []struct {
		name string
		in   webbrainAction
		want string // "" means nil guard
	}{
		{"click ref", webbrainAction{Action: "click", RefID: "ref_1"}, "check_actionability"},
		{"type ref", webbrainAction{Action: "type", RefID: "ref_2"}, "check_actionability"},
		{"scroll ref", webbrainAction{Action: "scroll", RefID: "ref_3"}, "check_actionability"},
		{"check ref", webbrainAction{Action: "check", RefID: "ref_4"}, "check_actionability"},
		{"click text (no ref)", webbrainAction{Action: "click", Text: "Save"}, ""},
		{"click coords (no ref)", webbrainAction{Action: "click"}, ""},
		{"page", webbrainAction{Action: "page", RefID: "ref_5"}, ""},
		{"tree", webbrainAction{Action: "tree", RefID: "ref_5"}, ""},
		{"snapshot", webbrainAction{Action: "snapshot", RefID: "ref_5"}, ""},
		{"interactive", webbrainAction{Action: "interactive", RefID: "ref_5"}, ""},
		{"press (no ref concept)", webbrainAction{Action: "press", Key: "Enter"}, ""},
		{"batch", webbrainAction{Action: "batch", RefID: "ref_5"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			guard := webbrainGuardOp(tc.in)
			if tc.want == "" {
				if guard != nil {
					t.Errorf("webbrainGuardOp(%+v) = %+v, want nil", tc.in, guard)
				}
				return
			}
			if guard == nil {
				t.Fatalf("webbrainGuardOp(%+v) = nil, want %q", tc.in, tc.want)
			}
			if guard.content != tc.want {
				t.Errorf("guard.content = %q, want %q", guard.content, tc.want)
			}
			if guard.params["ref_id"] != tc.in.RefID {
				t.Errorf("guard.params[ref_id] = %v, want %q", guard.params["ref_id"], tc.in.RefID)
			}
			if guard.params["action"] != tc.in.Action {
				t.Errorf("guard.params[action] = %v, want %q", guard.params["action"], tc.in.Action)
			}
		})
	}
}

func TestWebbrainGuardPassed(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want bool
	}{
		{"success true", map[string]any{"success": true, "actionable": true}, true},
		{"occluded refused", map[string]any{"success": false, "actionable": false, "code": "occluded"}, false},
		{"stale_epoch refused", map[string]any{"success": false, "actionable": false, "code": "stale_epoch"}, false},
		{"non-object passes", "unexpected", true},
		{"object without success passes", map[string]any{"code": "occluded"}, true},
		{"nil passes", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := webbrainGuardPassed(tc.in); got != tc.want {
				t.Errorf("webbrainGuardPassed(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
