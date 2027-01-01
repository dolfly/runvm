package console

// TO (rd_test) independent black-box QA for the DO-807 live-view HTTP
// surface. These cases are derived from the acceptance criteria (token
// rejection semantics, audit queryability, auth boundaries) and written
// against the wire protocol, not the implementation's own fixtures.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/stream"
	"github.com/dolfly/runvm/internal/tools"
)

// newQALiveConsole builds a console with a live hub whose factory only knows
// the target "sess-ok" (anything else reports ErrNoFrameSource, like a dead
// h5 session would).
func newQALiveConsole(t *testing.T, cfg stream.Config) (*httptest.Server, *stream.Hub) {
	t.Helper()
	srv, set := tools.New("test", tools.Limits{})
	store, err := resources.New(filepath.Join(t.TempDir(), "root"), 1<<20)
	if err != nil {
		t.Fatalf("resources.New: %v", err)
	}
	set.Resources = store

	audit, err := stream.NewAudit("")
	if err != nil {
		t.Fatalf("NewAudit: %v", err)
	}
	hub := stream.NewHub(cfg, audit, func(target string) (stream.Source, error) {
		if target != "sess-ok" {
			return nil, stream.ErrNoFrameSource
		}
		return stream.NewTestSource(16, 16, time.Millisecond), nil
	})

	h := New(Options{
		MCP:          srv.Handler(mcp.HTTPOptions{}),
		Server:       srv,
		Store:        store,
		Status:       func() (map[string]any, error) { return set.Status() },
		Flags:        func() (map[string]any, error) { return set.Flags() },
		SetFlag:      set.UpdateFlag,
		CloseSession: set.CloseSession,
		Live:         hub,
		Username:     "admin",
		Password:     "pw",
	})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	t.Cleanup(hub.Close)
	return ts, hub
}

// rawReq issues one request and returns the response with the body read as a
// string, so negative paths (which are not JSON) can be asserted verbatim.
func rawReq(t *testing.T, method, url string, cookies map[string]string, body io.Reader, contentType string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func qaCreateLink(t *testing.T, ts *httptest.Server, consoleCookie, target string) (token, url string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"target": target})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/live/create", consoleCookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %d, want 200 (%v)", resp.StatusCode, out)
	}
	token, _ = out["token"].(string)
	url, _ = out["url"].(string)
	if token == "" || url == "" || !strings.HasPrefix(url, "/v/") {
		t.Fatalf("malformed create response: %v", out)
	}
	exp, _ := out["expires_at"].(string)
	if exp == "" {
		t.Fatalf("create response missing expires_at: %v", out)
	}
	return token, url
}

// TestQALiveAuthBoundaries: /api/live/* is console-login territory while
// /v/* answers on token alone — and neither cookie substitutes for the other.
func TestQALiveAuthBoundaries(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})

	// Every /api/live/* endpoint rejects anonymous callers.
	for _, p := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/live/create", `{"target":"sess-ok"}`},
		{http.MethodPost, "/api/live/revoke", `{"token":"x"}`},
		{http.MethodGet, "/api/live/audit", ""},
	} {
		resp, _ := rawReq(t, p.method, ts.URL+p.path, nil, strings.NewReader(p.body), "application/json")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s anonymous = %d, want 401", p.method, p.path, resp.StatusCode)
		}
	}

	cookie := login(t, ts.URL, "admin", "pw")
	_, url := qaCreateLink(t, ts, cookie, "sess-ok")

	// The viewer URL is NOT behind the console login: a browser with nothing
	// but the link gets the page (the token is the credential).
	resp, body := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "<video") {
		t.Fatalf("anonymous viewer GET = %d, want 200 viewer page", resp.StatusCode)
	}
	viewer := ""
	for _, c := range resp.Cookies() {
		if c.Name == liveViewerCookie {
			viewer = c.Value
		}
	}

	// The console session cookie does NOT impersonate the bound viewer: the
	// operator holding the admin cookie but a fresh viewer cookie is still a
	// second use and must be refused.
	resp2, _ := rawReq(t, http.MethodGet, ts.URL+url, map[string]string{cookieName: cookie}, nil, "")
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("console-cookie second GET = %d, want 403 (one-time token)", resp2.StatusCode)
	}

	// And the live viewer cookie grants nothing on the console API.
	resp3, _ := rawReq(t, http.MethodGet, ts.URL+"/api/status", map[string]string{liveViewerCookie: viewer}, nil, "")
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("viewer cookie on /api/status = %d, want 401", resp3.StatusCode)
	}
}

// TestQALiveViewerCookieScope pins the cookie contract of the viewer binding.
func TestQALiveViewerCookieScope(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})
	cookie := login(t, ts.URL, "admin", "pw")
	_, url := qaCreateLink(t, ts, cookie, "sess-ok")

	resp, _ := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	var vc *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == liveViewerCookie {
			vc = c
		}
	}
	if vc == nil {
		t.Fatal("viewer GET issued no live-viewer cookie")
	}
	if vc.Path != "/v/" {
		t.Fatalf("viewer cookie Path = %q, want /v/ (must not leak to console/MCP)", vc.Path)
	}
	if !vc.HttpOnly {
		t.Fatal("viewer cookie must be HttpOnly")
	}
	if vc.SameSite != http.SameSiteLaxMode {
		t.Fatalf("viewer cookie SameSite = %v, want Lax", vc.SameSite)
	}
	if vc.MaxAge <= 0 {
		t.Fatalf("viewer cookie MaxAge = %d, want positive", vc.MaxAge)
	}
}

// TestQALiveRouteHygiene covers the routing edges of the /v/ tree.
func TestQALiveRouteHygiene(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})
	cookie := login(t, ts.URL, "admin", "pw")
	token, url := qaCreateLink(t, ts, cookie, "sess-ok")
	_ = token

	// Unknown token → 403 with the sentinel reason in the body (the viewer
	// page surfaces this string verbatim).
	resp, body := rawReq(t, http.MethodGet, ts.URL+"/v/0deadbeef", nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "unknown token") {
		t.Fatalf("unknown token GET = %d %q, want 403 + reason", resp.StatusCode, body)
	}
	// Empty /v/ and unknown sub-paths → 404.
	resp2, _ := rawReq(t, http.MethodGet, ts.URL+"/v/", nil, nil, "")
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /v/ = %d, want 404", resp2.StatusCode)
	}
	resp3, _ := rawReq(t, http.MethodGet, ts.URL+url+"/junk", nil, nil, "")
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /v/<tok>/junk = %d, want 404", resp3.StatusCode)
	}
	// Wrong methods → 405.
	resp4, _ := rawReq(t, http.MethodPost, ts.URL+url, nil, strings.NewReader("{}"), "application/json")
	if resp4.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v/<tok> = %d, want 405", resp4.StatusCode)
	}
	resp5, _ := rawReq(t, http.MethodGet, ts.URL+url+"/signal", nil, nil, "")
	if resp5.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v/<tok>/signal = %d, want 405", resp5.StatusCode)
	}
}

// TestQALiveSignalGate: signaling is authorized per request against the
// viewer binding — before consume, from a foreign cookie, and after revoke
// are all 403.
func TestQALiveSignalGate(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})
	cookie := login(t, ts.URL, "admin", "pw")
	token, url := qaCreateLink(t, ts, cookie, "sess-ok")

	sdp, _ := json.Marshal(map[string]string{"sdp": "v=0\r\n"})

	// Signal before the token was ever consumed → 403.
	resp, _ := rawReq(t, http.MethodPost, ts.URL+url+"/signal", map[string]string{liveViewerCookie: "stranger"}, bytes.NewReader(sdp), "application/json")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("signal pre-consume = %d, want 403", resp.StatusCode)
	}

	// Consume as viewer A.
	respA, _ := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	viewerA := ""
	for _, c := range respA.Cookies() {
		if c.Name == liveViewerCookie {
			viewerA = c.Value
		}
	}

	// Signal from a different viewer cookie than the one that consumed → 403.
	resp2, _ := rawReq(t, http.MethodPost, ts.URL+url+"/signal", map[string]string{liveViewerCookie: "viewer-b"}, bytes.NewReader(sdp), "application/json")
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("signal foreign viewer = %d, want 403", resp2.StatusCode)
	}

	// Malformed bodies are 400 even for the bound viewer.
	resp3, _ := rawReq(t, http.MethodPost, ts.URL+url+"/signal", map[string]string{liveViewerCookie: viewerA}, strings.NewReader("{not json"), "application/json")
	if resp3.StatusCode != http.StatusBadRequest {
		t.Fatalf("signal malformed JSON = %d, want 400", resp3.StatusCode)
	}
	empty, _ := json.Marshal(map[string]string{"sdp": ""})
	resp4, _ := rawReq(t, http.MethodPost, ts.URL+url+"/signal", map[string]string{liveViewerCookie: viewerA}, bytes.NewReader(empty), "application/json")
	if resp4.StatusCode != http.StatusBadRequest {
		t.Fatalf("signal empty sdp = %d, want 400", resp4.StatusCode)
	}

	// After revoke the bound viewer cannot signal either.
	rev, _ := json.Marshal(map[string]string{"token": token})
	doReq(t, http.MethodPost, ts.URL+"/api/live/revoke", cookie, bytes.NewReader(rev), "application/json")
	resp5, _ := rawReq(t, http.MethodPost, ts.URL+url+"/signal", map[string]string{liveViewerCookie: viewerA}, bytes.NewReader(sdp), "application/json")
	if resp5.StatusCode != http.StatusForbidden {
		t.Fatalf("signal after revoke = %d, want 403", resp5.StatusCode)
	}
}

// TestQALiveExpiryAndAudit drives a token to expiry and then queries the
// audit endpoint for the rejected record — the exact lookup acceptance
// criterion 4 prescribes.
func TestQALiveExpiryAndAudit(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: 80 * time.Millisecond})
	cookie := login(t, ts.URL, "admin", "pw")
	_, url := qaCreateLink(t, ts, cookie, "sess-ok")

	time.Sleep(150 * time.Millisecond)

	resp, body := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "expired") {
		t.Fatalf("expired token GET = %d %q, want 403 + expired reason", resp.StatusCode, body)
	}

	resp2, out := doReq(t, http.MethodGet, ts.URL+"/api/live/audit", cookie, nil, "")
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("audit = %d", resp2.StatusCode)
	}
	entries, _ := out["entries"].([]any)
	var sawIssued, sawExpired bool
	for _, e := range entries {
		m, _ := e.(map[string]any)
		if m["action"] == "issued" && m["who"] == "admin" && m["target"] == "sess-ok" {
			sawIssued = true
		}
		if m["action"] == "rejected" && strings.Contains(m["detail"].(string), "expired") {
			sawExpired = true
		}
	}
	if !sawIssued || !sawExpired {
		t.Fatalf("audit missing issued/rejected-expired: %v", entries)
	}
}

// TestQALiveCreateUnknownTarget: a link for a session that does not exist
// must fail at create time (400), never produce a link that dies later.
func TestQALiveCreateUnknownTarget(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})
	cookie := login(t, ts.URL, "admin", "pw")

	body, _ := json.Marshal(map[string]string{"target": "sess-gone"})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/live/create", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create unknown target = %d, want 400 (%v)", resp.StatusCode, out)
	}

	// Malformed JSON and missing target are 400 too.
	resp2, _ := rawReq(t, http.MethodPost, ts.URL+"/api/live/create", map[string]string{cookieName: cookie}, strings.NewReader("{"), "application/json")
	if resp2.StatusCode != http.StatusBadRequest {
		t.Fatalf("create malformed JSON = %d, want 400", resp2.StatusCode)
	}
}

// TestQALiveRevokeSemantics: revoke is immediate, visible in the audit, and
// reports ok=false for tokens that never existed.
func TestQALiveRevokeSemantics(t *testing.T) {
	ts, hub := newQALiveConsole(t, stream.Config{TokenTTL: time.Minute})
	cookie := login(t, ts.URL, "admin", "pw")
	token, url := qaCreateLink(t, ts, cookie, "sess-ok")

	// Consume as viewer A first, so we also prove revoke kills a *used* link.
	respA, _ := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	viewerA := ""
	for _, c := range respA.Cookies() {
		if c.Name == liveViewerCookie {
			viewerA = c.Value
		}
	}

	rev, _ := json.Marshal(map[string]string{"token": token})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/live/revoke", cookie, bytes.NewReader(rev), "application/json")
	if resp.StatusCode != http.StatusOK || out["ok"] != true {
		t.Fatalf("revoke = %d %v, want 200 ok:true", resp.StatusCode, out)
	}

	// The bound viewer is now refused as well.
	resp2, body := rawReq(t, http.MethodGet, ts.URL+url, map[string]string{liveViewerCookie: viewerA}, nil, "")
	if resp2.StatusCode != http.StatusForbidden || !strings.Contains(body, "revoked") {
		t.Fatalf("GET after revoke = %d %q, want 403 + revoked reason", resp2.StatusCode, body)
	}

	// Unknown token revoke reports ok:false (still 200 — it is an idempotent
	// operator action, not an error).
	rev2, _ := json.Marshal(map[string]string{"token": "never-issued"})
	resp3, out3 := doReq(t, http.MethodPost, ts.URL+"/api/live/revoke", cookie, bytes.NewReader(rev2), "application/json")
	if resp3.StatusCode != http.StatusOK || out3["ok"] != false {
		t.Fatalf("revoke unknown = %d %v, want 200 ok:false", resp3.StatusCode, out3)
	}

	// The hub audit shows the whole story in order.
	var actions []string
	for _, e := range hub.Audit() {
		actions = append(actions, e.Action)
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"issued", "consumed", "revoked", "rejected"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("audit story %q missing %q", joined, want)
		}
	}
}

// TestQALiveNilHub: a console built without the live hub must degrade
// cleanly — 404 under /v/, 503 on the API, no panics.
func TestQALiveNilHub(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "pw", 1<<20)

	resp, _ := rawReq(t, http.MethodGet, ts.URL+"/v/anything", nil, nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/v/<tok> without hub = %d, want 404", resp.StatusCode)
	}

	cookie := login(t, ts.URL, "admin", "pw")
	body, _ := json.Marshal(map[string]string{"target": "s"})
	resp2, _ := rawReq(t, http.MethodPost, ts.URL+"/api/live/create", map[string]string{cookieName: cookie}, bytes.NewReader(body), "application/json")
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("create without hub = %d, want 503", resp2.StatusCode)
	}
}

// TestQALiveReloadAfterTokenTTL verifies the F4-fixed contract: a viewer
// who reloads the page after the token TTL elapsed post-consume is still
// admitted (200). The token TTL bounds time-to-first-use only; once a
// viewer is bound, the viewer cookie (with its own, longer TTL) carries
// the session, matching docs/live-view.md §6. Before the fix this reload
// was refused 403 "token expired" while signaling (Authorize) still
// passed — two contradictory semantics on one token.
func TestQALiveReloadAfterTokenTTL(t *testing.T) {
	ts, _ := newQALiveConsole(t, stream.Config{TokenTTL: 100 * time.Millisecond})
	cookie := login(t, ts.URL, "admin", "pw")
	_, url := qaCreateLink(t, ts, cookie, "sess-ok")

	respA, _ := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	if respA.StatusCode != http.StatusOK {
		t.Fatalf("first GET = %d", respA.StatusCode)
	}
	viewerA := ""
	for _, c := range respA.Cookies() {
		if c.Name == liveViewerCookie {
			viewerA = c.Value
		}
	}

	time.Sleep(150 * time.Millisecond) // past the token TTL, within cookie MaxAge

	respB, body := rawReq(t, http.MethodGet, ts.URL+url, map[string]string{liveViewerCookie: viewerA}, nil, "")
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("bound-viewer reload after TTL = %d %q, want 200 (F4)", respB.StatusCode, strings.TrimSpace(body))
	}

	// A DIFFERENT viewer must still be refused after the TTL (second use).
	respC, _ := rawReq(t, http.MethodGet, ts.URL+url, nil, nil, "")
	if respC.StatusCode != http.StatusForbidden {
		t.Fatalf("second viewer after TTL = %d, want 403", respC.StatusCode)
	}

	// And a never-consumed token still expires on the TTL.
	_, url2 := qaCreateLink(t, ts, cookie, "sess-ok")
	time.Sleep(150 * time.Millisecond)
	respD, _ := rawReq(t, http.MethodGet, ts.URL+url2, nil, nil, "")
	if respD.StatusCode != http.StatusForbidden {
		t.Fatalf("unconsumed token after TTL = %d, want 403", respD.StatusCode)
	}
}
