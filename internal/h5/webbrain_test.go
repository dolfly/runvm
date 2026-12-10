package h5

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWebbrainBatchStepJSONKeys(t *testing.T) {
	// The page-side driver reads action/kind/content/params/timeout_ms off the
	// marshalled step; a rename in Go silently breaks the JS unless pinned.
	step := WebbrainBatchStep{
		Action:    "click",
		Kind:      "act",
		Content:   "click_ax",
		Params:    map[string]any{"ref_id": "ref_1"},
		TimeoutMS: 60000,
	}
	b, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		`"action":"click"`,
		`"kind":"act"`,
		`"content":"click_ax"`,
		`"params":{"ref_id":"ref_1"}`,
		`"timeout_ms":60000`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("marshalled step %s missing %s", got, want)
		}
	}
}

func TestWebbrainBatchJS(t *testing.T) {
	steps, err := json.Marshal([]WebbrainBatchStep{
		{Action: "delay", Kind: "delay", Params: map[string]any{"milliseconds": 500}, TimeoutMS: 60000},
	})
	if err != nil {
		t.Fatal(err)
	}
	js := webbrainBatchJS(string(steps), true, false)
	for _, want := range []string{
		"JSON.stringify(await (async()=>{",
		`"action":"delay"`,
		"const stopOnError = true;",
		"const snapshotAtEnd = false;",
		"window.__webbrainRun",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("webbrainBatchJS output missing %s", want)
		}
	}
}

func TestDecodeWebbrainPayload(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    any
		wantErr bool
	}{
		{
			name:    "object response",
			payload: `{"title":"Example Domain","url":"https://example.com"}`,
			want:    map[string]any{"title": "Example Domain", "url": "https://example.com"},
		},
		{
			// get_interactive_elements is the one handler that returns a bare
			// JSON array; decoding it as a map used to fail every page.
			name:    "array response from get_interactive_elements",
			payload: `[{"index":0,"tag":"button","role":"button","text":"Learn more"},{"index":1,"tag":"a","role":"link","text":"Domains"}]`,
			want: []any{
				map[string]any{"index": float64(0), "tag": "button", "role": "button", "text": "Learn more"},
				map[string]any{"index": float64(1), "tag": "a", "role": "link", "text": "Domains"},
			},
		},
		{
			name:    "empty array",
			payload: `[]`,
			want:    []any{},
		},
		{
			name:    "invalid json",
			payload: `not json`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeWebbrainPayload(tc.payload)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("decodeWebbrainPayload(%q) = %v, want error", tc.payload, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeWebbrainPayload(%q) error: %v", tc.payload, err)
			}
			wantJSON, _ := json.Marshal(tc.want)
			gotJSON, _ := json.Marshal(got)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("decodeWebbrainPayload(%q) = %s, want %s", tc.payload, gotJSON, wantJSON)
			}
		})
	}
}

// TestRefFailureSurvivesDecode pins the contract behind webbrain's readable
// failures. content.js returns a failure object (not a thrown error) when a
// ref_id no longer resolves, and WebbrainAct passes that object through
// decodeWebbrainPayload verbatim to the caller. This test proves the failure
// carries the ref value and the reason — it is not swallowed into an empty
// result — so the model can read "which ref, why" and re-read the tree instead
// of guessing. It runs without a browser: it exercises the one Go boundary
// where that detail could be dropped.
func TestRefFailureSurvivesDecode(t *testing.T) {
	cases := []struct {
		name       string
		payload    string
		wantRef    string
		wantReason string
		wantFlag   string // extra field that must survive, "" when none
	}{
		{
			name:       "navigation invalidates a ref",
			payload:    `{"success":false,"error":"ref_id ref_7 belongs to a previous page or route. Re-read the accessibility tree and choose a fresh ref_id before clicking.","staleRef":true,"documentChanged":true,"routeChanged":false,"documentToken":"tok-123","refScopeUrl":"https://example.com/new","dispatched":false,"noDispatch":true,"fallbackAttempted":false}`,
			wantRef:    "ref_7",
			wantReason: "previous page or route",
			wantFlag:   "staleRef",
		},
		{
			name:       "ref removed with the element",
			payload:    `{"success":false,"error":"ref_id ref_9 not found. The element may have been removed or the page replaced. Re-read the accessibility tree to get fresh ids — do NOT guess ref numbers or invent placeholders.","suggestions":[{"ref":"ref_8","role":"link","name":"Home"}],"dispatched":false,"noDispatch":true,"fallbackAttempted":false}`,
			wantRef:    "ref_9",
			wantReason: "not found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeWebbrainPayload(tc.payload)
			if err != nil {
				t.Fatalf("decodeWebbrainPayload(%s) error: %v", tc.name, err)
			}
			m, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("failure payload decoded to %T, want an object", got)
			}
			if len(m) == 0 {
				t.Fatal("failure payload decoded to an empty object — the error would be swallowed")
			}
			if success, ok := m["success"].(bool); !ok || success {
				t.Errorf("success = %v (%T), want false", m["success"], m["success"])
			}
			msg, _ := m["error"].(string)
			if !strings.Contains(msg, tc.wantRef) {
				t.Errorf("error text should carry the ref value %q, got %q", tc.wantRef, msg)
			}
			if !strings.Contains(msg, tc.wantReason) {
				t.Errorf("error text should carry the reason %q, got %q", tc.wantReason, msg)
			}
			if tc.wantFlag != "" {
				if v, ok := m[tc.wantFlag].(bool); !ok || !v {
					t.Errorf("%s = %v (%T), want true", tc.wantFlag, m[tc.wantFlag], m[tc.wantFlag])
				}
			}
		})
	}
}
