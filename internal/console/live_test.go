package console

import (
	"bytes"
	"encoding/json"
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

// newLiveConsole builds a console handler wired to a live-view hub whose
// source factory returns a deterministic test source (no native libs, no h5
// backend). It exercises the HTTP wiring around the stream package without
// touching WebRTC media negotiation, which is covered in the stream package.
func newLiveConsole(t *testing.T) (*httptest.Server, *stream.Hub) {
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
	hub := stream.NewHub(stream.Config{TokenTTL: time.Minute}, audit, func(target string) (stream.Source, error) {
		if target == "" {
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

// liveGet performs a GET on a live-view URL with an optional live-viewer
// cookie and returns the response plus the viewer cookie the response issued
// (if any). The caller owns the response body.
func liveGet(t *testing.T, url, viewerCookie string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if viewerCookie != "" {
		req.AddCookie(&http.Cookie{Name: liveViewerCookie, Value: viewerCookie})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	issued := ""
	for _, c := range resp.Cookies() {
		if c.Name == liveViewerCookie {
			issued = c.Value
		}
	}
	return resp, issued
}

func TestLiveCreateRequiresLogin(t *testing.T) {
	ts, _ := newLiveConsole(t)
	body, _ := json.Marshal(map[string]string{"target": "sess-1"})
	resp, err := http.Post(ts.URL+"/api/live/create", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("create without login = %d, want 401", resp.StatusCode)
	}
}

func TestLiveViewerFlow(t *testing.T) {
	ts, hub := newLiveConsole(t)
	cookie := login(t, ts.URL, "admin", "pw")

	// A missing target is a 400, not a panic or a silent empty link.
	empty, _ := json.Marshal(map[string]string{"target": ""})
	resp, _ := doReq(t, http.MethodPost, ts.URL+"/api/live/create", cookie, bytes.NewReader(empty), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create with empty target = %d, want 400", resp.StatusCode)
	}

	// Create a link as the console operator.
	body, _ := json.Marshal(map[string]string{"target": "sess-1"})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/live/create", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %d, want 200", resp.StatusCode)
	}
	token, _ := out["token"].(string)
	url, _ := out["url"].(string)
	if token == "" || url == "" {
		t.Fatalf("create response missing token/url: %v", out)
	}

	// The viewer page is served without the console login and binds a cookie.
	viewerURL := ts.URL + url
	vresp, v1 := liveGet(t, viewerURL, "")
	defer vresp.Body.Close()
	if vresp.StatusCode != http.StatusOK {
		t.Fatalf("first viewer GET = %d, want 200", vresp.StatusCode)
	}
	if ct := vresp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("viewer content-type = %q, want text/html", ct)
	}
	if v1 == "" {
		t.Fatal("first viewer GET did not issue a live-viewer cookie")
	}

	// A reload by the already-bound viewer is not a new use.
	vresp2, _ := liveGet(t, viewerURL, v1)
	vresp2.Body.Close()
	if vresp2.StatusCode != http.StatusOK {
		t.Fatalf("reload by bound viewer = %d, want 200", vresp2.StatusCode)
	}

	// A different viewer (different cookie) is refused: the URL is one-time.
	vresp3, _ := liveGet(t, viewerURL, "other-viewer")
	vresp3.Body.Close()
	if vresp3.StatusCode != http.StatusForbidden {
		t.Fatalf("second viewer GET = %d, want 403", vresp3.StatusCode)
	}

	// Signaling requires a body, and then a bound viewer.
	sigURL := viewerURL + "/signal"
	noBody, _ := doReq(t, http.MethodPost, sigURL, "", bytes.NewReader(nil), "application/json")
	if noBody.StatusCode != http.StatusBadRequest {
		t.Fatalf("signal with empty body = %d, want 400", noBody.StatusCode)
	}
	badSDP, _ := json.Marshal(map[string]string{"sdp": "x"})
	wrongViewer, _ := doReq(t, http.MethodPost, sigURL, "", bytes.NewReader(badSDP), "application/json")
	// doReq only sends the console cookie; there is no viewer cookie here, so
	// the hub sees a fresh viewer that never consumed the token.
	if wrongViewer.StatusCode != http.StatusForbidden {
		t.Fatalf("signal from unconsumed viewer = %d, want 403", wrongViewer.StatusCode)
	}

	// Revoke tears the link down.
	revokeBody, _ := json.Marshal(map[string]string{"token": token})
	revokeResp, revokeOut := doReq(t, http.MethodPost, ts.URL+"/api/live/revoke", cookie, bytes.NewReader(revokeBody), "application/json")
	if revokeResp.StatusCode != http.StatusOK || revokeOut["ok"] != true {
		t.Fatalf("revoke = %d %v, want 200 ok", revokeResp.StatusCode, revokeOut)
	}
	vresp4, _ := liveGet(t, viewerURL, v1)
	vresp4.Body.Close()
	if vresp4.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer GET after revoke = %d, want 403", vresp4.StatusCode)
	}

	// The audit ring records the operator action at least.
	auditResp, auditOut := doReq(t, http.MethodGet, ts.URL+"/api/live/audit", cookie, nil, "")
	if auditResp.StatusCode != http.StatusOK {
		t.Fatalf("audit = %d, want 200", auditResp.StatusCode)
	}
	entries, _ := auditOut["entries"].([]any)
	if len(entries) == 0 {
		t.Fatal("audit entries empty after create/consume/revoke")
	}

	// The hub's own view agrees with what the endpoint reported.
	if got := hub.Audit(); len(got) == 0 {
		t.Fatal("hub audit empty")
	}
}
