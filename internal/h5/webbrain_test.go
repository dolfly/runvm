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
