package console

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dolfly/runvm/internal/h5"
	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/resources"
	"github.com/dolfly/runvm/internal/tools"
)

func newConsole(t *testing.T, user, pass string, maxSize int64) (*httptest.Server, *tools.Set, *resources.Store) {
	t.Helper()
	srv, set := tools.New("test", tools.Limits{})
	store, err := resources.New(filepath.Join(t.TempDir(), "root"), maxSize)
	if err != nil {
		t.Fatalf("resources.New: %v", err)
	}
	set.Resources = store

	h := New(Options{
		MCP:          srv.Handler(mcp.HTTPOptions{}),
		Server:       srv,
		Store:        store,
		Status:       func() (map[string]any, error) { return set.Status() },
		Flags:        func() (map[string]any, error) { return set.Flags() },
		SetFlag:      set.UpdateFlag,
		CloseSession: set.CloseSession,
		Username:     user,
		Password:     pass,
	})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts, set, store
}

func login(t *testing.T, base, user, pass string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	resp, err := http.Post(base+"/api/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			if !c.HttpOnly {
				t.Error("session cookie must be HttpOnly")
			}
			if c.SameSite == http.SameSiteDefaultMode {
				t.Error("session cookie must set SameSite")
			}
			return c.Value
		}
	}
	t.Fatal("no session cookie returned")
	return ""
}

func doReq(t *testing.T, method, url, cookie string, body io.Reader, contentType string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestConsoleRequiresLogin(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)

	resp, _ := doReq(t, http.MethodGet, ts.URL+"/api/status", "", nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/status = %d, want 401", resp.StatusCode)
	}

	// The SPA shell and its assets are public, otherwise there is no login page.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/", "", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", resp.StatusCode)
	}
}

func TestConsoleLoginFlow(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)

	// Wrong password stays out.
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": "wrong"})
	resp, err := http.Post(ts.URL+"/api/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d, want 401", resp.StatusCode)
	}

	cookie := login(t, ts.URL, "admin", "s3cret")

	// The cookie now unlocks the data endpoints.
	resp, status := doReq(t, http.MethodGet, ts.URL+"/api/status", cookie, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated /api/status = %d, want 200", resp.StatusCode)
	}
	if _, ok := status["android"].(map[string]any); !ok {
		t.Fatalf("status has no android backend: %v", status)
	}

	// Logout revokes the session.
	doReq(t, http.MethodPost, ts.URL+"/api/logout", cookie, nil, "")
	// Reuse the old cookie value via a fresh request: it must now be invalid.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/api/status", cookie, nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after logout /api/status = %d, want 401", resp.StatusCode)
	}
}

func TestConsoleUploadThenListAndRead(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("hello console"), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	file, err := mw.CreateFormFile("file", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("hello console")); err != nil {
		t.Fatal(err)
	}
	if err := mw.WriteField("target", "docs/hello.txt"); err != nil {
		t.Fatal(err)
	}
	mw.Close()

	resp, meta := doReq(t, http.MethodPost, ts.URL+"/api/upload", cookie, &buf, mw.FormDataContentType())
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload = %d: %v", resp.StatusCode, meta)
	}
	if meta["uri"] != "runvm://files/docs/hello.txt" {
		t.Fatalf("upload uri = %v", meta["uri"])
	}

	_, list := doReq(t, http.MethodGet, ts.URL+"/api/resources", cookie, nil, "")
	found := false
	for _, item := range list["resources"].([]any) {
		entry := item.(map[string]any)
		if entry["uri"] == "runvm://user/docs/hello.txt" {
			found = true
			if entry["writable"] != true {
				t.Errorf("writable flag = %v", entry["writable"])
			}
		}
	}
	if !found {
		t.Fatalf("uploaded resource missing from list: %v", list)
	}

	// The legacy short form still reads the same file (contract not broken).
	_, read := doReq(t, http.MethodGet, ts.URL+"/api/resources/read?uri=runvm%3A%2F%2Ffiles%2Fdocs%2Fhello.txt", cookie, nil, "")
	if read["text"] != "hello console" {
		t.Fatalf("read text = %q", read["text"])
	}
}

func TestConsoleEditReadsBack(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	if _, err := store.Write("note.txt", []byte("v1")); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]string{"name": "note.txt", "content": "v2 edited"})
	resp, meta := doReq(t, http.MethodPut, ts.URL+"/api/resources/file", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("edit = %d: %v", resp.StatusCode, meta)
	}

	// MCP resources/read must reflect the edit immediately (the console saves
	// through the same store the MCP tool wraps).
	data, err := store.Read("note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "v2 edited" {
		t.Fatalf("store read = %q", data)
	}
}

func TestConsoleRejectsTraversalAndOversize(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "p", 4) // 4-byte cap makes oversize easy to hit
	cookie := login(t, ts.URL, "admin", "p")

	for _, name := range []string{"../evil", "/abs/path", "a/../../evil"} {
		body, _ := json.Marshal(map[string]string{"name": name, "content": "x"})
		resp, _ := doReq(t, http.MethodPut, ts.URL+"/api/resources/file", cookie, bytes.NewReader(body), "application/json")
		if resp.StatusCode == http.StatusOK {
			t.Errorf("write %q should be rejected", name)
		}
	}

	body, _ := json.Marshal(map[string]string{"name": "big.txt", "content": "12345"})
	resp, _ := doReq(t, http.MethodPut, ts.URL+"/api/resources/file", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize write = %d, want 413", resp.StatusCode)
	}

	// The store itself is untouched by the rejected writes.
	metas, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) != 0 {
		t.Fatalf("store has %d entries after rejected writes", len(metas))
	}
}

func TestDebugPageConfirmation(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	// Without confirm=true every state-changing tool is refused with a message
	// that names the confirm flag. The refusal happens before the handler runs,
	// so the heavy open tools are included here but never boot a backend.
	for _, name := range []string{"runvm_write", "runvm_upload", "h5_open", "android_open", "h5_eval", "runvm_close_all", "webbrain", "android_hook"} {
		req, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": map[string]any{}},
		})
		resp, out := doReq(t, http.MethodPost, ts.URL+"/api/debug", cookie, bytes.NewReader(req), "application/json")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("debug proxy status = %d", resp.StatusCode)
		}
		response := out["response"].(map[string]any)
		errObj, _ := response["error"].(map[string]any)
		if errObj == nil {
			t.Errorf("tools/call %s without confirm should be refused", name)
			continue
		}
		if code, _ := errObj["code"].(float64); int(code) != mcp.CodeInvalidParams {
			t.Errorf("tools/call %s error code = %v, want %d (-32602)", name, code, mcp.CodeInvalidParams)
		}
		if msg, _ := errObj["message"].(string); !strings.Contains(msg, "confirm") {
			t.Errorf("tools/call %s error message = %q, want it to mention confirm", name, msg)
		}
	}

	// With confirm=true the gate admits the call. Use only tools that fail
	// fast with empty arguments (no backend boot), so the test stays a unit
	// test: the server then answers with a tool-level isError result, never
	// the debug page's own refusal.
	for _, name := range []string{"runvm_write", "runvm_upload", "runvm_close_all", "android_hook", "android_java_stub", "h5_close", "ios_close"} {
		req, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"confirm": true,
			"params":  map[string]any{"name": name, "arguments": map[string]any{}},
		})
		resp, out := doReq(t, http.MethodPost, ts.URL+"/api/debug", cookie, bytes.NewReader(req), "application/json")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("debug proxy status = %d", resp.StatusCode)
		}
		response := out["response"].(map[string]any)
		if response["error"] != nil {
			t.Errorf("tools/call %s with confirm should pass the gate: %v", name, response["error"])
		}
	}

	// A read-only tool needs no confirm.
	req, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "runvm_status", "arguments": map[string]any{}},
	})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/debug", cookie, bytes.NewReader(req), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("debug proxy status = %d", resp.StatusCode)
	}
	response := out["response"].(map[string]any)
	if response["error"] != nil {
		t.Fatalf("runvm_status should succeed without confirm: %v", response["error"])
	}
	if response["result"] == nil {
		t.Fatal("runvm_status returned no result")
	}

	// An unknown method is refused too.
	req, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "resources/templates/list"})
	_, out = doReq(t, http.MethodPost, ts.URL+"/api/debug", cookie, bytes.NewReader(req), "application/json")
	response = out["response"].(map[string]any)
	if response["error"] == nil {
		t.Error("unknown method should be refused by the debug page")
	}
}

func TestDebugInvalidJSON(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	// An invalid JSON body must still produce a well-formed JSON-RPC error
	// response (HTTP 200), not an empty body. Regression for DO-723.
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/debug", cookie, bytes.NewReader([]byte("{not json")), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("invalid JSON debug proxy status = %d, want 200", resp.StatusCode)
	}
	response, ok := out["response"].(map[string]any)
	if !ok {
		t.Fatalf("response missing or not an object: %#v", out)
	}
	errObj, _ := response["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("invalid JSON should yield a JSON-RPC error, got %#v", response)
	}
	if code, _ := errObj["code"].(float64); int(code) != mcp.CodeParseError {
		t.Errorf("error code = %v, want %d (-32700)", errObj["code"], mcp.CodeParseError)
	}
	if msg, _ := errObj["message"].(string); msg == "" {
		t.Error("error message should not be empty")
	}
	// The raw body is echoed as a string (not a json.RawMessage), keeping the
	// whole response serializable.
	if _, ok := out["request"].(string); !ok {
		t.Errorf("request field should echo the raw body as a string, got %T", out["request"])
	}
}

func TestWriteJSONEncodeError(t *testing.T) {
	// writeJSON must not swallow a serialization failure: it answers 500 and
	// never commits a status header followed by a half-written body.
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, map[string]any{"bad": make(chan int)})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("encode failure status = %d, want 500", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("encode failure should not claim a JSON content type, got %q", ct)
	}
}

func TestDebugCatalogAndSchemaLint(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	_, catalog := doReq(t, http.MethodGet, ts.URL+"/api/debug/catalog", cookie, nil, "")
	toolsList := catalog["tools"].([]any)
	if len(toolsList) != 31 {
		t.Fatalf("tools = %d, want 31", len(toolsList))
	}
	// Every tool is callable now; `mutating` is derived from the tool's policy
	// declaration (non-zero Action or Axis). The split is stable: the 20
	// state-changing tools need confirmation, the 11 read-only ones do not.
	readOnly := map[string]bool{
		"runvm_status":       true,
		"ios_symbols":        true,
		"ios_imports":        true,
		"android_symbols":    true,
		"android_java_stubs": true,
		"h5_console":         true,
		"h5_screenshot":      true,
		"h5_pdf":             true,
		"pi_wait":            true,
		"pi_state":           true,
		"pi_events":          true,
	}
	mutatingCount, readOnlyCount := 0, 0
	for _, item := range toolsList {
		entry := item.(map[string]any)
		name := entry["name"].(string)
		if entry["callable"] != true {
			t.Errorf("tool %s callable = %v, want true", name, entry["callable"])
		}
		mutating, _ := entry["mutating"].(bool)
		if readOnly[name] {
			readOnlyCount++
			if mutating {
				t.Errorf("tool %s mutating = true, want false (read-only)", name)
			}
		} else {
			mutatingCount++
			if !mutating {
				t.Errorf("tool %s mutating = false, want true (state-changing)", name)
			}
		}
	}
	if mutatingCount != 20 || readOnlyCount != 11 {
		t.Errorf("tools split = %d mutating / %d read-only, want 20/11", mutatingCount, readOnlyCount)
	}
	if kinds := catalog["resource_kinds"].([]any); len(kinds) != 5 {
		t.Fatalf("resource_kinds = %d, want 5", len(kinds))
	}
	if prompts := catalog["prompts"].([]any); len(prompts) != 3 {
		t.Fatalf("prompts = %d, want 3", len(prompts))
	}

	// The catalog carries the server's own initialize answer, so the debug
	// page can show real connection info without re-deriving capabilities.
	init, ok := catalog["initialize"].(map[string]any)
	if !ok {
		t.Fatalf("catalog has no initialize: %v", catalog)
	}
	if info, _ := init["serverInfo"].(map[string]any); info["name"] != "runvm" || info["version"] != "test" {
		t.Errorf("serverInfo = %v, want runvm/test", init["serverInfo"])
	}
	if init["protocolVersion"] != mcp.ProtocolVersion {
		t.Errorf("protocolVersion = %v, want %v", init["protocolVersion"], mcp.ProtocolVersion)
	}
	caps, _ := init["capabilities"].(map[string]any)
	for _, want := range []string{"tools", "resources", "prompts"} {
		if _, ok := caps[want]; !ok {
			t.Errorf("capabilities missing %q: %v", want, caps)
		}
	}
	if res, _ := caps["resources"].(map[string]any); res["listChanged"] != true {
		t.Errorf("capabilities.resources.listChanged = %v, want true", res["listChanged"])
	}
	if tools_, _ := caps["tools"].(map[string]any); tools_["listChanged"] != false {
		t.Errorf("capabilities.tools.listChanged = %v, want false", tools_["listChanged"])
	}

	_, lint := doReq(t, http.MethodGet, ts.URL+"/api/debug/lint", cookie, nil, "")
	if lint["errors"] != float64(0) {
		t.Errorf("lint errors = %v, want 0", lint["errors"])
	}
	if lint["warnings"] != float64(3) {
		t.Errorf("lint warnings = %v, want 3", lint["warnings"])
	}

	got := map[string]bool{}
	for _, item := range lint["issues"].([]any) {
		issue := item.(map[string]any)
		got[issue["path"].(string)] = true
	}
	for _, want := range []string{
		"ios_call.properties.args.items",
		"android_call.properties.args.items",
		"android_java_stub.properties.returns",
	} {
		if !got[want] {
			t.Errorf("missing lint warning at %s (have %v)", want, got)
		}
	}
}

func TestMCPEndpointsPassThrough(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)

	// /mcp keeps working without a console cookie, and /healthz stays up.
	resp, err := http.Post(ts.URL+"/mcp", "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp = %d, want 200", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", resp.StatusCode)
	}
}

func TestResourceListCarriesSha256AndModTime(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	if _, err := store.Write("docs/report.json", []byte(`{"ok": true}`)); err != nil {
		t.Fatal(err)
	}

	_, list := doReq(t, http.MethodGet, ts.URL+"/api/resources", cookie, nil, "")
	found := false
	for _, item := range list["resources"].([]any) {
		entry := item.(map[string]any)
		if entry["uri"] != "runvm://user/docs/report.json" {
			continue
		}
		found = true
		if entry["writable"] != true {
			t.Errorf("writable = %v", entry["writable"])
		}
		// `name` must be the store-relative path, not the MCP display label
		// "Resource docs/report.json": the console file browser treats name
		// as the path (DO-143 QA regression).
		if entry["name"] != "docs/report.json" {
			t.Errorf("name = %q, want %q", entry["name"], "docs/report.json")
		}
		sha, _ := entry["sha256"].(string)
		if len(sha) != 64 {
			t.Errorf("sha256 = %q, want 64 hex chars", sha)
		}
		if mt, _ := entry["mod_time"].(string); mt == "" {
			t.Errorf("mod_time empty")
		}
	}
	if !found {
		t.Fatalf("file entry missing from list: %v", list)
	}
}

func TestResourceNamespacesGrouped(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	_, list := doReq(t, http.MethodGet, ts.URL+"/api/resources", cookie, nil, "")
	namespaces, ok := list["namespaces"].([]any)
	if !ok {
		t.Fatalf("/api/resources has no namespaces grouping: %v", list)
	}
	if len(namespaces) != 4 {
		t.Fatalf("namespaces = %d groups, want 4 (user/resources/agent/system): %v", len(namespaces), namespaces)
	}
	byName := map[string]map[string]any{}
	for _, item := range namespaces {
		entry := item.(map[string]any)
		byName[entry["name"].(string)] = entry
	}
	if byName["user"]["writable"] != true {
		t.Errorf("user group writable = %v, want true", byName["user"]["writable"])
	}
	// agent/ and system/ are read-only groups with children.
	for _, g := range []string{"agent", "system"} {
		if byName[g]["kind"] != "readonly" {
			t.Errorf("%s group kind = %v, want readonly", g, byName[g]["kind"])
		}
		if _, ok := byName[g]["children"].([]any); !ok {
			t.Errorf("%s group has no children: %v", g, byName[g])
		}
	}

	// Each reserved path is readable and returns structured JSON.
	for _, uri := range []string{"runvm://system/gpu", "runvm://system/monitor", "runvm://system/sessions", "runvm://system/flags", "runvm://system/status", "runvm://agent/tools", "runvm://agent/prompts"} {
		_, read := doReq(t, http.MethodGet, ts.URL+"/api/resources/read?uri="+url.QueryEscape(uri), cookie, nil, "")
		if read["text"] == nil && read["blob"] == nil {
			t.Errorf("read %s returned no content: %v", uri, read)
		}
		if _, isErr := read["error"]; isErr {
			t.Errorf("read %s errored: %v", uri, read)
		}
	}
}

func TestFlagsEndpoint(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)

	// Unauthenticated access is refused like every other /api/* route.
	resp, _ := doReq(t, http.MethodGet, ts.URL+"/api/flags", "", nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/flags = %d, want 401", resp.StatusCode)
	}

	cookie := login(t, ts.URL, "admin", "p")

	_, list := doReq(t, http.MethodGet, ts.URL+"/api/flags", cookie, nil, "")
	flags, ok := list["flags"].([]any)
	if !ok || len(flags) == 0 {
		t.Fatalf("flags = %T %v", list["flags"], list["flags"])
	}
	byName := map[string]map[string]any{}
	for _, item := range flags {
		f := item.(map[string]any)
		byName[f["name"].(string)] = f
	}
	if byName["limits.max_sessions"]["mutability"] != "runtime" {
		t.Errorf("max_sessions mutability = %v", byName["limits.max_sessions"]["mutability"])
	}
	if byName["policy.default"]["mutability"] != "locked" {
		t.Errorf("policy.default mutability = %v", byName["policy.default"]["mutability"])
	}

	// A runtime flag changes immediately and shows up in /api/status.
	body, _ := json.Marshal(map[string]any{"name": "limits.max_sessions", "value": 2})
	resp, updated := doReq(t, http.MethodPut, ts.URL+"/api/flags", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/flags = %d: %v", resp.StatusCode, updated)
	}
	if updated["ok"] != true {
		t.Errorf("updated = %v", updated)
	}
	_, status := doReq(t, http.MethodGet, ts.URL+"/api/status", cookie, nil, "")
	limits := status["limits"].(map[string]any)
	if limits["max_sessions"] != float64(2) {
		t.Errorf("status limits.max_sessions = %v, want 2", limits["max_sessions"])
	}

	// A locked security gate is refused, and an invalid value too.
	for _, tc := range []map[string]any{
		{"name": "policy.default", "value": "allow"},
		{"name": "limits.max_sessions", "value": -1},
	} {
		body, _ = json.Marshal(tc)
		resp, _ = doReq(t, http.MethodPut, ts.URL+"/api/flags", cookie, bytes.NewReader(body), "application/json")
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("PUT %v = %d, want 400", tc, resp.StatusCode)
		}
	}
}

func TestResourceOpsEndpoints(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	if _, err := store.Write("a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := store.Mkdir("dir"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write("dir/inner.txt", []byte("inner")); err != nil {
		t.Fatal(err)
	}

	// Rename a file.
	body, _ := json.Marshal(map[string]string{"name": "a.txt", "dest": "b.txt"})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/resources/rename", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rename = %d: %v", resp.StatusCode, out)
	}
	if data, err := store.Read("b.txt"); err != nil || string(data) != "hello" {
		t.Fatalf("after rename Read(b.txt) = %q, %v", data, err)
	}

	// Copy a directory tree.
	body, _ = json.Marshal(map[string]string{"name": "dir", "dest": "copied"})
	resp, out = doReq(t, http.MethodPost, ts.URL+"/api/resources/copy", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("copy = %d: %v", resp.StatusCode, out)
	}
	if data, err := store.Read("copied/inner.txt"); err != nil || string(data) != "inner" {
		t.Fatalf("after copy Read(copied/inner.txt) = %q, %v", data, err)
	}

	// Move (cut/paste) is the rename primitive.
	body, _ = json.Marshal(map[string]string{"name": "copied", "dest": "moved"})
	resp, out = doReq(t, http.MethodPost, ts.URL+"/api/resources/move", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("move = %d: %v", resp.StatusCode, out)
	}
	if data, err := store.Read("moved/inner.txt"); err != nil || string(data) != "inner" {
		t.Fatalf("after move Read(moved/inner.txt) = %q, %v", data, err)
	}

	// Delete a directory.
	body, _ = json.Marshal(map[string]string{"name": "moved"})
	resp, out = doReq(t, http.MethodPost, ts.URL+"/api/resources/delete", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d: %v", resp.StatusCode, out)
	}
	if _, err := store.Read("moved/inner.txt"); err == nil {
		t.Error("Read after delete = nil error, want error")
	}

	// Traversal is refused on every write path.
	for _, tc := range []struct {
		endpoint string
		body     map[string]string
	}{
		{"/api/resources/rename", map[string]string{"name": "b.txt", "dest": "../evil"}},
		{"/api/resources/copy", map[string]string{"name": "b.txt", "dest": "../evil"}},
		{"/api/resources/delete", map[string]string{"name": "../evil"}},
		{"/api/resources/delete", map[string]string{"name": "."}},
		{"/api/resources/rename", map[string]string{"name": ".", "dest": "moved"}},
		{"/api/resources/copy", map[string]string{"name": ".", "dest": "x"}},
	} {
		body, _ = json.Marshal(tc.body)
		resp, _ = doReq(t, http.MethodPost, ts.URL+tc.endpoint, cookie, bytes.NewReader(body), "application/json")
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s %v = %d, want 400", tc.endpoint, tc.body, resp.StatusCode)
		}
	}

	// The store root must survive the rejected root-delete.
	if _, err := store.Read("b.txt"); err != nil {
		t.Fatalf("b.txt missing after rejected root ops: %v", err)
	}
}

func TestSPADeepLinksServeShell(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)

	// The per-page routes must render the shell, not a Go 404, so a refresh or
	// a shared deep link works without any server-side routing table.
	for _, path := range []string{"/", "/index.html", "/sessions", "/resources", "/resources/tools", "/resources/screenshots", "/resources/files", "/debug"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, resp.StatusCode)
		}
		if !strings.Contains(string(body), "<div id=\"app\">") {
			t.Errorf("GET %s did not return the SPA shell", path)
		}
	}

	// A missing hashed asset is a real 404 (it has an extension), not a shell.
	resp, _ := doReq(t, http.MethodGet, ts.URL+"/assets/missing-abc123.js", "", nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /assets/missing-abc123.js = %d, want 404", resp.StatusCode)
	}

	// Traversal is refused even though the embed FS has no parent directory.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/../internal/console/console.go", "", nil, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /../... = %d, want 404", resp.StatusCode)
	}
}

func TestMkdirEndpoint(t *testing.T) {
	ts, _, _ := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	body, _ := json.Marshal(map[string]string{"name": "a/b/c"})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/resources/mkdir", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mkdir status = %d: %v", resp.StatusCode, out)
	}

	// The directory surfaces in /api/resources as a browse-only entry.
	_, list := doReq(t, http.MethodGet, ts.URL+"/api/resources", cookie, nil, "")
	found := false
	for _, item := range list["resources"].([]any) {
		e := item.(map[string]any)
		if e["uri"] == "runvm://user/a/b/c" {
			found = true
			if e["dir"] != true {
				t.Errorf("dir entry dir = %v", e["dir"])
			}
			if e["writable"] != true {
				t.Errorf("dir entry writable = %v", e["writable"])
			}
		}
	}
	if !found {
		t.Fatalf("mkdir directory not in resources list: %v", list)
	}

	// Traversal is refused.
	body, _ = json.Marshal(map[string]string{"name": "../evil"})
	resp, _ = doReq(t, http.MethodPost, ts.URL+"/api/resources/mkdir", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("mkdir traversal status = %d, want 400", resp.StatusCode)
	}
}

func TestArchiveEndpoints(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "p", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "p")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("docs/readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("zip hello")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write("bundle.zip", buf.Bytes()); err != nil {
		t.Fatal(err)
	}

	// List members.
	_, list := doReq(t, http.MethodGet, ts.URL+"/api/archive/list?name="+url.QueryEscape("bundle.zip"), cookie, nil, "")
	entries, ok := list["entries"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("archive list = %v", list)
	}

	// Read one member.
	_, read := doReq(t, http.MethodGet, ts.URL+"/api/archive/read?name="+url.QueryEscape("bundle.zip")+"&entry="+url.QueryEscape("docs/readme.txt"), cookie, nil, "")
	if read["text"] != "zip hello" {
		t.Errorf("archive read = %v", read)
	}

	// Extract to a directory.
	body, _ := json.Marshal(map[string]string{"name": "bundle.zip", "dest": "out"})
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/archive/extract", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("extract status = %d: %v", resp.StatusCode, out)
	}
	if n, _ := out["extracted"].(float64); n != 1 {
		t.Errorf("extracted = %v, want 1", out["extracted"])
	}

	// The extracted file appears in the resource list.
	_, rlist := doReq(t, http.MethodGet, ts.URL+"/api/resources", cookie, nil, "")
	for _, item := range rlist["resources"].([]any) {
		if e := item.(map[string]any); e["name"] == "out/docs/readme.txt" {
			return
		}
	}
	t.Fatalf("extracted file missing from resources: %v", rlist)
}

func TestSessionsClose(t *testing.T) {
	ts, set, _ := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	id1 := set.H5.Add(h5.NewDetached("https://a.example", true))
	id2 := set.H5.Add(h5.NewDetached("https://b.example", true))

	// Unauthenticated close is refused like every other /api/ endpoint.
	body, _ := json.Marshal(map[string]any{
		"sessions": []map[string]string{{"backend": "h5", "session": id1}},
	})
	resp, _ := doReq(t, http.MethodPost, ts.URL+"/api/sessions/close", "", bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated close = %d, want 401", resp.StatusCode)
	}

	cookie := login(t, ts.URL, "admin", "s3cret")

	// A single close returns the closed count and no per-item error.
	resp, out := doReq(t, http.MethodPost, ts.URL+"/api/sessions/close", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("close status = %d: %v", resp.StatusCode, out)
	}
	if n, _ := out["closed"].(float64); n != 1 {
		t.Errorf("closed = %v, want 1", out["closed"])
	}
	results := out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("results = %d items, want 1", len(results))
	}
	if errField, _ := results[0].(map[string]any)["error"]; errField != nil {
		t.Errorf("result carries an unexpected error: %v", errField)
	}

	// The session is gone and the reclaim history records it with a reason.
	st, err := set.Status()
	if err != nil {
		t.Fatal(err)
	}
	sessions := st["sessions"].(map[string]any)
	if got := len(sessions["h5"].([]map[string]any)); got != 1 {
		t.Errorf("h5 sessions after close = %d, want 1", got)
	}
	reclaimed := st["reclaimed"].([]tools.Reclaimed)
	if len(reclaimed) != 1 || reclaimed[0].Session != id1 || reclaimed[0].Reason == "" {
		t.Fatalf("reclaimed = %+v, want one entry for %s with a reason", reclaimed, id1)
	}

	// Batch close: one live session plus one already-gone session reports the
	// per-item error for the gone one and still closes the live one.
	body, _ = json.Marshal(map[string]any{
		"sessions": []map[string]string{
			{"backend": "h5", "session": id2},
			{"backend": "h5", "session": id1}, // already closed
		},
	})
	resp, out = doReq(t, http.MethodPost, ts.URL+"/api/sessions/close", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("batch close status = %d: %v", resp.StatusCode, out)
	}
	if n, _ := out["closed"].(float64); n != 1 {
		t.Errorf("batch closed = %v, want 1", out["closed"])
	}
	results = out["results"].([]any)
	errCount := 0
	for _, r := range results {
		if m := r.(map[string]any); m["error"] != nil {
			errCount++
		}
	}
	if errCount != 1 {
		t.Errorf("batch results should carry exactly one error, got %d", errCount)
	}

	// A malformed body is a 400, not a silent no-op.
	resp, _ = doReq(t, http.MethodPost, ts.URL+"/api/sessions/close", cookie, strings.NewReader("{not json"), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed close = %d, want 400", resp.StatusCode)
	}
	// An empty sessions list is refused too.
	body, _ = json.Marshal(map[string]any{"sessions": []any{}})
	resp, _ = doReq(t, http.MethodPost, ts.URL+"/api/sessions/close", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty close = %d, want 400", resp.StatusCode)
	}
}

const testWMLNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
const testSMLNS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"

// docxTestBytes builds a minimal docx with two paragraphs.
func docxTestBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document xmlns:w="` + testWMLNS + `"><w:body><w:p><w:r><w:t>hello</w:t></w:r></w:p><w:p><w:r><w:t>world</w:t></w:r></w:p></w:body></w:document>`))
	if err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// xlsxTestBytes builds a minimal xlsx with two cells.
func xlsxTestBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	sst, _ := zw.Create("xl/sharedStrings.xml")
	sst.Write([]byte(`<sst xmlns="` + testSMLNS + `"><si><t>alpha</t></si><si><t>beta</t></si></sst>`))
	sheet, _ := zw.Create("xl/worksheets/sheet1.xml")
	sheet.Write([]byte(`<worksheet xmlns="` + testSMLNS + `"><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>7</v></c></row></sheetData></worksheet>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDocumentPreviewReadSave(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "s3cret")

	if _, err := store.Write("docs/report.docx", docxTestBytes(t)); err != nil {
		t.Fatal(err)
	}

	// Preview renders the paragraph text.
	resp, out := doReq(t, http.MethodGet, ts.URL+"/api/document/preview?name="+url.QueryEscape("docs/report.docx"), cookie, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview status = %d: %v", resp.StatusCode, out)
	}
	if html, _ := out["html"].(string); !strings.Contains(html, "hello") {
		t.Errorf("preview html missing text: %v", out)
	}

	// Read returns the paragraph list.
	_, read := doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("docs/report.docx"), cookie, nil, "")
	paras, _ := read["paragraphs"].([]any)
	if len(paras) != 2 || paras[0] != "hello" || paras[1] != "world" {
		t.Fatalf("paragraphs = %v", read)
	}

	// Save rewrites the package; re-reading via the endpoint sees the new text.
	body, _ := json.Marshal(map[string]any{"name": "docs/report.docx", "paragraphs": []string{"edited one", "edited two"}})
	resp, out = doReq(t, http.MethodPut, ts.URL+"/api/document/save", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save status = %d: %v", resp.StatusCode, out)
	}
	_, read = doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("docs/report.docx"), cookie, nil, "")
	paras, _ = read["paragraphs"].([]any)
	if len(paras) != 2 || paras[0] != "edited one" || paras[1] != "edited two" {
		t.Errorf("paragraphs after save = %v", read)
	}
}

func TestDocumentXlsxSaveRoundTrip(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "s3cret")

	if _, err := store.Write("book.xlsx", xlsxTestBytes(t)); err != nil {
		t.Fatal(err)
	}
	_, read := doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("book.xlsx"), cookie, nil, "")
	grid, _ := read["grid"].([]any)
	if len(grid) != 1 {
		t.Fatalf("grid = %v", read)
	}
	row := grid[0].([]any)
	if row[0] != "alpha" || row[1] != "7" {
		t.Fatalf("grid row = %v", row)
	}

	body, _ := json.Marshal(map[string]any{"name": "book.xlsx", "grid": [][]string{{"beta", "8"}}})
	resp, out := doReq(t, http.MethodPut, ts.URL+"/api/document/save", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save status = %d: %v", resp.StatusCode, out)
	}
	_, read = doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("book.xlsx"), cookie, nil, "")
	grid, _ = read["grid"].([]any)
	row = grid[0].([]any)
	if row[0] != "beta" || row[1] != "8" {
		t.Errorf("grid after save = %v", read)
	}
}

func pptxTestBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("ppt/slides/slide1.xml")
	w.Write([]byte(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:p><a:r><a:t>slide text</a:t></a:r></a:p></p:sld>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDocumentReadOnlyKinds(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "s3cret")

	if _, err := store.Write("deck.pptx", pptxTestBytes(t)); err != nil {
		t.Fatal(err)
	}
	// pptx preview is allowed (it has no editable payload).
	resp, out := doReq(t, http.MethodGet, ts.URL+"/api/document/preview?name="+url.QueryEscape("deck.pptx"), cookie, nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("pptx preview status = %d, want 200: %v", resp.StatusCode, out)
	}
	// pptx read (edit payload) is refused: read-only.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("deck.pptx"), cookie, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("pptx read status = %d, want 400", resp.StatusCode)
	}
	// pdf has no server-side conversion.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/api/document/preview?name="+url.QueryEscape("x.pdf"), cookie, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("pdf preview status = %d, want 400", resp.StatusCode)
	}
	// Unknown extension is refused.
	resp, _ = doReq(t, http.MethodGet, ts.URL+"/api/document/preview?name="+url.QueryEscape("x.txt"), cookie, nil, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("txt preview status = %d, want 400", resp.StatusCode)
	}
}

func TestDocumentSavePayloadMismatch(t *testing.T) {
	ts, _, store := newConsole(t, "admin", "s3cret", resources.DefaultMaxSize)
	cookie := login(t, ts.URL, "admin", "s3cret")

	if _, err := store.Write("book.xlsx", xlsxTestBytes(t)); err != nil {
		t.Fatal(err)
	}

	// xlsx with a paragraphs payload (no grid) must be refused, not wipe the
	// sheet (QA C15).
	body, _ := json.Marshal(map[string]any{"name": "book.xlsx", "paragraphs": []string{"x"}})
	resp, _ := doReq(t, http.MethodPut, ts.URL+"/api/document/save", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("xlsx save with paragraphs payload = %d, want 400", resp.StatusCode)
	}
	// The sheet must still be intact after the refused save.
	_, read := doReq(t, http.MethodGet, ts.URL+"/api/document/read?name="+url.QueryEscape("book.xlsx"), cookie, nil, "")
	if grid, _ := read["grid"].([]any); len(grid) == 0 {
		t.Errorf("sheet was wiped by a mismatched save: %v", read)
	}

	// docx with a grid payload (no paragraphs) must be refused too.
	if _, err := store.Write("docs/report.docx", docxTestBytes(t)); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(map[string]any{"name": "docs/report.docx", "grid": [][]string{{"a"}}})
	resp, _ = doReq(t, http.MethodPut, ts.URL+"/api/document/save", cookie, bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("docx save with grid payload = %d, want 400", resp.StatusCode)
	}
}
