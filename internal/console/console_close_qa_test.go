package console

// TO (rd_test) independent verification of DO-727: the session close
// endpoint. These tests complement the implementation-side TestSessionsClose
// with the boundary and concurrency angles a caller can actually hit:
// duplicate ids inside one batch, unknown backends isolated per item,
// backend-name normalization at the HTTP boundary, the reclaim reason visible
// through the same /api/status document the sessions page renders, concurrent
// double-close, the method gate, and closing a session whose tab already died.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/dolfly/runvm/internal/h5"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/tools"
)

// closeItems is one element of the POST /api/sessions/close request body.
type closeItems struct {
	Backend string `json:"backend"`
	Session string `json:"session"`
}

func postClose(t *testing.T, base, cookie string, items []closeItems) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"sessions": items})
	if err != nil {
		t.Fatal(err)
	}
	resp, out := doReq(t, http.MethodPost, base+"/api/sessions/close", cookie, bytes.NewReader(body), "application/json")
	return resp.StatusCode, out
}

func resultErrors(t *testing.T, out map[string]any) []string {
	t.Helper()
	results, ok := out["results"].([]any)
	if !ok {
		t.Fatalf("results missing or wrong type: %v", out)
	}
	errs := make([]string, len(results))
	for i, r := range results {
		if e, _ := r.(map[string]any)["error"].(string); e != "" {
			errs[i] = e
		}
	}
	return errs
}

// The same session listed twice in one batch must not double-count: the first
// entry closes it, the second reports a per-item failure instead of inflating
// the closed counter the UI toasts.
func TestSessionsCloseQADuplicateInBatch(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id := set.H5.Add(h5.NewDetached("https://dup.example", true))
	cookie := login(t, ts.URL, "admin", "s3cret")

	code, out := postClose(t, ts.URL, cookie, []closeItems{{"h5", id}, {"h5", id}})
	if code != http.StatusOK {
		t.Fatalf("status = %d: %v", code, out)
	}
	if n, _ := out["closed"].(float64); n != 1 {
		t.Errorf("closed = %v, want 1 for a duplicated id", out["closed"])
	}
	errs := resultErrors(t, out)
	if errs[0] != "" {
		t.Errorf("first entry errored: %q", errs[0])
	}
	if !strings.Contains(errs[1], "unknown session") {
		t.Errorf("second entry error = %q, want unknown session", errs[1])
	}
}

// An unknown backend must fail its own item only, and the error must name the
// valid backends so an API caller can recover.
func TestSessionsCloseQAUnknownBackendIsolated(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id := set.H5.Add(h5.NewDetached("https://ok.example", true))
	cookie := login(t, ts.URL, "admin", "s3cret")

	code, out := postClose(t, ts.URL, cookie, []closeItems{{"wasm", "w-1"}, {"h5", id}})
	if code != http.StatusOK {
		t.Fatalf("status = %d: %v", code, out)
	}
	if n, _ := out["closed"].(float64); n != 1 {
		t.Errorf("closed = %v, want 1 (the valid item still closes)", out["closed"])
	}
	errs := resultErrors(t, out)
	if !strings.Contains(errs[0], `unknown backend "wasm"`) || !strings.Contains(errs[0], "android|ios|h5") {
		t.Errorf("unknown-backend error = %q, want it to name the valid backends", errs[0])
	}
	if errs[1] != "" {
		t.Errorf("valid item errored: %q", errs[1])
	}
}

// Backend matching is normalized (case-insensitive, surrounding whitespace)
// over HTTP too, not just inside tools.CloseSession.
func TestSessionsCloseQABackendNormalization(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id1 := set.H5.Add(h5.NewDetached("https://a.example", true))
	id2 := set.H5.Add(h5.NewDetached("https://b.example", true))
	cookie := login(t, ts.URL, "admin", "s3cret")

	code, out := postClose(t, ts.URL, cookie, []closeItems{{"H5", id1}, {" h5 ", id2}})
	if code != http.StatusOK {
		t.Fatalf("status = %d: %v", code, out)
	}
	if n, _ := out["closed"].(float64); n != 2 {
		t.Errorf("closed = %v, want 2 for normalized backend names", out["closed"])
	}
	for _, e := range resultErrors(t, out) {
		if e != "" {
			t.Errorf("unexpected per-item error: %q", e)
		}
	}
}

// The sessions page renders the reclaim history from /api/status, so the
// reason the console writes must be visible through that same document — not
// just in the internal tools state.
func TestSessionsCloseQAReclaimReasonViaStatus(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id := set.H5.Add(h5.NewDetached("https://reason.example", true))
	cookie := login(t, ts.URL, "admin", "s3cret")

	if code, out := postClose(t, ts.URL, cookie, []closeItems{{"h5", id}}); code != http.StatusOK {
		t.Fatalf("close status = %d: %v", code, out)
	}

	resp, st := doReq(t, http.MethodGet, ts.URL+"/api/status", cookie, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	reclaimed, ok := st["reclaimed"].([]any)
	if !ok || len(reclaimed) == 0 {
		t.Fatalf("reclaimed missing from /api/status: %v", st["reclaimed"])
	}
	found := false
	for _, r := range reclaimed {
		m, _ := r.(map[string]any)
		if m["session"] == id {
			found = true
			if m["backend"] != "h5" || m["reason"] != "console" {
				t.Errorf("reclaim entry = %v, want backend=h5 reason=console", m)
			}
			if at, _ := m["at"].(string); at == "" {
				t.Errorf("reclaim entry has no timestamp: %v", m)
			}
		}
	}
	if !found {
		t.Errorf("closed session %s absent from reclaimed: %v", id, reclaimed)
	}
}

// Two operators (or a double-click racing a refresh) closing the same session
// concurrently: exactly one wins, exactly one reclaim record exists, and the
// loser gets a per-item error rather than a 500.
func TestSessionsCloseQAConcurrentDoubleClose(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id := set.H5.Add(h5.NewDetached("https://race.example", true))
	cookie := login(t, ts.URL, "admin", "s3cret")

	var wg sync.WaitGroup
	closed := make([]int, 2)
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			code, out := postClose(t, ts.URL, cookie, []closeItems{{"h5", id}})
			codes[n] = code
			if c, ok := out["closed"].(float64); ok {
				closed[n] = int(c)
			}
		}(i)
	}
	wg.Wait()
	for n, code := range codes {
		if code != http.StatusOK {
			t.Errorf("request %d status = %d, want 200 even for the loser", n, code)
		}
	}
	if got := closed[0] + closed[1]; got != 1 {
		t.Errorf("total closed = %d, want exactly 1 across the race", got)
	}

	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	reclaimed := st["reclaimed"].([]tools.Reclaimed)
	count := 0
	for _, r := range reclaimed {
		if r.Session == id {
			count++
		}
	}
	if count != 1 {
		t.Errorf("reclaim records for raced close = %d, want exactly 1", count)
	}
}

// The route is registered as POST only; other methods must not reach the
// handler (the mux gates them to 404).
func TestSessionsCloseQAMethodGate(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "s3cret")
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		resp, _ := doReq(t, method, ts.URL+"/api/sessions/close", cookie, nil, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s /api/sessions/close = %d, want 404", method, resp.StatusCode)
		}
	}
}

// A session whose tab already died (state=dead in the table) is exactly the
// row an operator wants to clean up: closing it must succeed and drop it from
// the live list.
func TestSessionsCloseQADeadSessionCloseable(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id := set.H5.Add(h5.NewDetached("https://dead.example", false))
	cookie := login(t, ts.URL, "admin", "s3cret")

	code, out := postClose(t, ts.URL, cookie, []closeItems{{"h5", id}})
	if code != http.StatusOK {
		t.Fatalf("status = %d: %v", code, out)
	}
	if n, _ := out["closed"].(float64); n != 1 {
		t.Errorf("closed = %v, want 1 for a dead session", out["closed"])
	}
	if errs := resultErrors(t, out); errs[0] != "" {
		t.Errorf("dead-session close errored: %q", errs[0])
	}

	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st["sessions"].(map[string]any)["h5"].([]map[string]any) {
		if s["session"] == id {
			t.Errorf("dead session still listed live after close: %v", s)
		}
	}
	_ = fmt.Sprint() // keep fmt imported if assertions change
}
