package mcp

// QA cross-validation for DO-492 (the four inbound gates), test-only and
// independent of the delivery branch. These cases probe the edges the
// delivery tests did not: proxy-header spoofing, IPv4-mapped IPv6 sources,
// Host normalization, /healthz gating, and the rate limiter's
// reset/prefix/window/eviction semantics.

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Gate 1: a public source must never talk its way in with proxy headers —
// only RemoteAddr counts.
func TestQASourceIgnoresProxyHeaders(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{}, http.MethodPost, "http://127.0.0.1/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.RemoteAddr = "203.0.113.7:55555"
			req.Header.Set("X-Forwarded-For", "127.0.0.1")
			req.Header.Set("X-Real-Ip", "127.0.0.1")
		})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (proxy headers must not spoof a private source)", rr.Code)
	}
}

// Gate 1: a LAN client (private, non-loopback) reaches the endpoint — the
// CT131 deployment shape.
func TestQAPrivateSourceIsAllowed(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{AllowedHosts: []string{"runvm.lan"}},
		http.MethodPost, "http://runvm.lan/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.RemoteAddr = "192.168.14.10:55555"
		})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a private source on a declared host", rr.Code)
	}
}

// Gate 1: IPv4-mapped IPv6 classifies like its IPv4 address; link-local and
// public v6 stay out; ULA boundaries stay in.
func TestQAAllowedSourceIPv6Forms(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"[::ffff:127.0.0.1]:1234", true},   // v4-mapped loopback
		{"[::ffff:192.168.1.7]:1234", true}, // v4-mapped private
		{"[::ffff:8.8.8.8]:1234", false},    // v4-mapped public
		{"[fc00::1]:1234", true},            // ULA lower boundary
		{"[fdff::1]:1234", true},            // ULA upper region
		{"[fe80::1]:1234", false},           // link-local is neither loopback nor RFC1918/ULA
		{"[2001:4860:4860::8888]:1234", false},
		{"127.0.0.1", true}, // no port at all
		{"", false},
	}
	for _, c := range cases {
		if got := allowedSource(c.addr); got != c.want {
			t.Errorf("allowedSource(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

// Gate 2: any non-empty Origin trips, including the sandboxed-frame "null".
func TestQAOriginNullIsRefused(t *testing.T) {
	rr := serveMCPRequest(t, HTTPOptions{}, http.MethodPost, "http://127.0.0.1/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
			req.Header.Set("Origin", "null")
		})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
}

// Gate 3: Host matching strips any port, ignores case, handles v6 brackets,
// normalizes declared entries, and falls back to loopback on a blank list.
func TestQAHostGateNormalization(t *testing.T) {
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	cases := []struct {
		name string
		opt  HTTPOptions
		host string
		want int
	}{
		{"default set accepts uppercase with port", HTTPOptions{}, "LOCALHOST:9999", http.StatusOK},
		{"default set accepts v6 brackets with port", HTTPOptions{}, "[::1]:8765", http.StatusOK},
		{"default set accepts bare v6", HTTPOptions{}, "::1", http.StatusOK},
		{"declared entry carrying a port is normalized", HTTPOptions{AllowedHosts: []string{"runvm.example.com:8443"}}, "RunVM.Example.Com:5443", http.StatusOK},
		{"declared host refuses lookalike", HTTPOptions{AllowedHosts: []string{"runvm.example.com"}}, "evil-runvm.example.com", http.StatusForbidden},
		{"trailing dot is a different host", HTTPOptions{}, "localhost.", http.StatusForbidden},
		{"blank declared list falls back to loopback", HTTPOptions{AllowedHosts: []string{" ", ""}}, "127.0.0.1:1", http.StatusOK},
		{"blank declared list still refuses public name", HTTPOptions{AllowedHosts: []string{" ", ""}}, "runvm.example.com", http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := serveMCPRequest(t, c.opt, http.MethodPost, "http://127.0.0.1/mcp", ping, func(req *http.Request) {
				req.Host = c.host
			})
			if rr.Code != c.want {
				t.Errorf("host %q: status = %d, want %d", c.host, rr.Code, c.want)
			}
		})
	}
}

// /healthz passes gates 1–3 but never asks for a token, even when one is set.
func TestQAHealthzGates(t *testing.T) {
	opt := HTTPOptions{Token: "s3cret"}
	cases := []struct {
		name   string
		mutate func(*http.Request)
		want   int
	}{
		{"no token needed", nil, http.StatusOK},
		{"Origin refused", func(req *http.Request) { req.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
		{"undeclared Host refused", func(req *http.Request) { req.Host = "evil.example" }, http.StatusForbidden},
		{"public source refused", func(req *http.Request) { req.RemoteAddr = "203.0.113.7:55555" }, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rr := serveMCPRequest(t, opt, http.MethodGet, "http://127.0.0.1/healthz", "", c.mutate)
			if rr.Code != c.want {
				t.Errorf("status = %d, want %d", rr.Code, c.want)
			}
		})
	}
}

// Gate 4: "the correct token always passes and clears the count" — verified
// against the bucket the failures actually accumulate in: guesses that share
// the real token's first 8 bytes (the bucket key) are throttled, and a
// successful auth clears that bucket. Buckets of other prefixes are
// independent by design and are covered by TestQARateLimitPerTokenPrefix.
func TestQARateLimitResetOnSuccess(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret-long-token", MaxAuthFailures: 2})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	// Same 8-byte prefix as the real token: same bucket.
	guess := map[string]string{"Authorization": "Bearer s3cret-lXXXX"}
	right := map[string]string{"Authorization": "Bearer s3cret-long-token"}

	resp, _ := post(t, ts.URL, ping, guess)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first guess: status = %d, want 401", resp.StatusCode)
	}
	resp, _ = post(t, ts.URL, ping, guess)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second guess: status = %d, want 429", resp.StatusCode)
	}
	// The correct token is never throttled and clears its prefix bucket.
	resp, _ = post(t, ts.URL, ping, right)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("correct token after throttle: status = %d, want 200", resp.StatusCode)
	}
	resp, _ = post(t, ts.URL, ping, guess)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("guess after reset: status = %d, want 401 (bucket must be cleared)", resp.StatusCode)
	}
}

// Gate 4: distinct token prefixes throttle independently — one attacker's
// guesses do not lock out another probe shape.
func TestQARateLimitPerTokenPrefix(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret", MaxAuthFailures: 2})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	resp, _ := post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer wrong-aaaa"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first aaaa: status = %d, want 401", resp.StatusCode)
	}
	resp, _ = post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer wrong-aaaa"})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second aaaa: status = %d, want 429", resp.StatusCode)
	}
	// A different prefix starts its own count.
	resp, _ = post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer wrong-bbbb"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first bbbb after aaaa throttled: status = %d, want 401", resp.StatusCode)
	}
}

// Gate 4: a missing Authorization header is an auth failure too and throttles
// under the empty prefix.
func TestQARateLimitMissingHeader(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret", MaxAuthFailures: 2})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	resp, _ := post(t, ts.URL, ping, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first: status = %d, want 401", resp.StatusCode)
	}
	resp, _ = post(t, ts.URL, ping, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second: status = %d, want 429", resp.StatusCode)
	}
	// The correct token still passes and clears the empty-prefix bucket.
	resp, _ = post(t, ts.URL, ping, map[string]string{"Authorization": "Bearer s3cret"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("correct token: status = %d, want 200", resp.StatusCode)
	}
}

// Gate 4: failures older than the window stop counting.
func TestQARateLimitWindowExpiry(t *testing.T) {
	ts := httpServer(t, HTTPOptions{Token: "s3cret", MaxAuthFailures: 2, AuthWindow: 60 * time.Millisecond})
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	wrong := map[string]string{"Authorization": "Bearer wrong"}

	resp, _ := post(t, ts.URL, ping, wrong)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("first: status = %d, want 401", resp.StatusCode)
	}
	resp, _ = post(t, ts.URL, ping, wrong)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second inside window: status = %d, want 429", resp.StatusCode)
	}
	time.Sleep(120 * time.Millisecond)
	resp, _ = post(t, ts.URL, ping, wrong)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("third after window: status = %d, want 401 (window must reset)", resp.StatusCode)
	}
}

// The failure map evicts expired entries once it grows past maxTrackedKeys,
// so a spray of distinct prefixes cannot pin memory forever.
func TestQARateLimiterEvictsExpiredEntries(t *testing.T) {
	rl := newRateLimiter(100, 20*time.Millisecond)
	for i := 0; i < maxTrackedKeys+100; i++ {
		rl.fail(rateKey{source: "127.0.0.1", prefix: fmt.Sprintf("pfx-%d", i)})
	}
	time.Sleep(40 * time.Millisecond) // everything is now outside the window
	rl.fail(rateKey{source: "127.0.0.1", prefix: "fresh"})

	rl.mu.Lock()
	n := len(rl.failures)
	rl.mu.Unlock()
	if n >= maxTrackedKeys {
		t.Fatalf("failures map holds %d entries after eviction, want < %d", n, maxTrackedKeys)
	}
}

// Distinct-key pressure across goroutines exercises the eviction path under
// -race (the delivery's concurrent test hammers a single key).
func TestQARateLimiterConcurrentDistinctKeys(t *testing.T) {
	rl := newRateLimiter(3, time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				rl.fail(rateKey{source: fmt.Sprintf("10.0.0.%d", id), prefix: fmt.Sprintf("p-%d", j)})
			}
		}(i)
	}
	wg.Wait()
}
