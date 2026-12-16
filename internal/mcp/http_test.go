package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func httpServer(t *testing.T, opt HTTPOptions) *httptest.Server {
	t.Helper()
	srv := newTestServer()
	srv.Add(Tool{
		Name:        "slow",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				return "finished", nil
			}
		},
	})
	ts := httptest.NewServer(srv.Handler(opt))
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, body string, header map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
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

func TestHTTPInitializeAndList(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})

	resp, body := post(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get("Mcp-Session-Id") == "" {
		t.Error("initialize should hand back a session id")
	}
	result, _ := body["result"].(map[string]any)
	if result["protocolVersion"] != ProtocolVersion {
		t.Errorf("protocolVersion = %v", result["protocolVersion"])
	}

	_, body = post(t, ts.URL, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	list, _ := body["result"].(map[string]any)
	if tools, _ := list["tools"].([]any); len(tools) != 3 {
		t.Errorf("tools = %d, want 3", len(tools))
	}
}

func TestHTTPNotificationIsAccepted(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})
	resp, _ := post(t, ts.URL, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status = %d, want 202 with no body", resp.StatusCode)
	}
}

func TestHTTPBatch(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(
		`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"ping"}]`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var batch []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&batch); err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 {
		t.Fatalf("batch response has %d entries", len(batch))
	}
}

func TestHTTPRequiresToken(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret"})

	resp, _ := post(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: status = %d, want 401", resp.StatusCode)
	}
	if resp.Header.Get("WWW-Authenticate") == "" {
		t.Error("401 should advertise the scheme")
	}

	resp, _ = post(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Authorization": "Bearer wrong"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: status = %d, want 401", resp.StatusCode)
	}

	resp, _ = post(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Authorization": "Bearer s3cret"})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("right token: status = %d, want 200", resp.StatusCode)
	}
}

func TestHTTPGetIsRefused(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})
	resp, err := http.Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", resp.StatusCode)
	}
	if allow := resp.Header.Get("Allow"); !strings.Contains(allow, "POST") {
		t.Errorf("Allow = %q", allow)
	}
}

func TestHTTPCancelStopsRunningCall(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})

	done := make(chan map[string]any, 1)
	go func() {
		_, body := post(t, ts.URL, `{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"slow","arguments":{}}}`, nil)
		done <- body
	}()

	// Give the call a moment to register its cancel function.
	time.Sleep(150 * time.Millisecond)
	resp, _ := post(t, ts.URL, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":42}}`, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel status = %d", resp.StatusCode)
	}

	select {
	case body := <-done:
		result, _ := body["result"].(map[string]any)
		if result["isError"] != true {
			t.Errorf("cancelled call should come back as isError: %v", body)
		}
		content, _ := result["content"].([]any)
		if len(content) == 0 {
			t.Fatal("cancelled call has no content")
		}
		text, _ := content[0].(map[string]any)["text"].(string)
		if !strings.Contains(text, "context canceled") {
			t.Errorf("text = %q, want a cancellation", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not stop the call")
	}
}

func TestHealthz(t *testing.T) {
	ts := httpServer(t, HTTPOptions{})
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d", resp.StatusCode)
	}
}

// serveMCPRequest drives the handler directly (no real socket), so a test can
// pin RemoteAddr to loopback and trip exactly one gate at a time.
func serveMCPRequest(t *testing.T, opt HTTPOptions, method, target, body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	srv := newTestServer()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345" // loopback, so only the gate under test trips
	if mutate != nil {
		mutate(req)
	}
	rr := httptest.NewRecorder()
	srv.Handler(opt).ServeHTTP(rr, req)
	return rr
}

func TestAllowedSource(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:1234", true},
		{"[::1]:1234", true},
		{"10.0.0.5:1234", true},
		{"172.16.0.1:1234", true},
		{"192.168.1.7:1234", true},
		{"[fd00::1]:1234", true}, // ULA
		{"8.8.8.8:1234", false},
		{"203.0.113.7:1234", false},
		{"not-an-ip:1234", false},
	}
	for _, c := range cases {
		if got := allowedSource(c.addr); got != c.want {
			t.Errorf("allowedSource(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

func TestMCPRejectsNonPrivateSource(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{}, http.MethodPost, "http://127.0.0.1/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.RemoteAddr = "203.0.113.7:55555"
		})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
}

func TestMCPRejectsOrigin(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{}, http.MethodPost, "http://127.0.0.1/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.Header.Set("Origin", "https://evil.example")
		})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
}

func TestMCPRejectsUndeclaredHost(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{}, http.MethodPost, "http://127.0.0.1/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.Host = "evil.example"
		})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
}

func TestMCPAllowsDeclaredHost(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{AllowedHosts: []string{"runvm.example.com"}},
		http.MethodPost, "http://runvm.example.com/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
}

func TestMCPRateLimitsAuthFailures(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret"})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	for i := 0; i < defaultAuthFailures; i++ {
		resp, _ := post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer wrong"})
		if i < defaultAuthFailures-1 {
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("failure %d: status = %d, want 401", i+1, resp.StatusCode)
			}
		} else if resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("failure %d: status = %d, want 429", i+1, resp.StatusCode)
		}
	}

	// A correct token always succeeds and resets the counter.
	resp, _ := post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer s3cret"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("correct token after throttle: status = %d, want 200", resp.StatusCode)
	}
}

func TestRateLimiterConcurrent(t *testing.T) {
	rl := newRateLimiter(0, 0)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := rateKey{source: "127.0.0.1", prefix: "abc"}
			for j := 0; j < 100; j++ {
				rl.fail(key)
				rl.reset(key)
			}
		}()
	}
	wg.Wait()
}

func TestHTTPProgressUsesSSE(t *testing.T) {
	srv := newTestServer()
	srv.Add(Tool{
		Name:        "work",
		InputSchema: map[string]any{"type": "object"},
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			Notify(ctx, 0.5, "halfway")
			return "done", nil
		},
	})
	ts := httptest.NewServer(srv.Handler(HTTPOptions{}))
	defer ts.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"work","arguments":{},"_meta":{"progressToken":"tok"}}}`
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)
	if !strings.Contains(text, "notifications/progress") || !strings.Contains(text, `"progressToken":"tok"`) {
		t.Errorf("stream has no progress notification:\n%s", text)
	}
	if !strings.Contains(text, `"result"`) {
		t.Errorf("stream has no final result:\n%s", text)
	}
	if strings.Count(text, "event: message") < 2 {
		t.Errorf("want a progress event and a result event:\n%s", text)
	}
}
