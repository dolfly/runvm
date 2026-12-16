package mcp

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The inbound guard is the DNS-rebinding / cross-origin defense for the MCP
// HTTP transport. It implements the four gates, in order:
//
//  1. the source address must be loopback or a private network address;
//  2. an Origin header is always refused (browsers send one, MCP clients do not);
//  3. the Host header must be one the operator declared;
//  4. the bearer token is compared in constant time, and repeated failures are
//     rate-limited (429) per source + token prefix.
//
// It never trusts X-Forwarded-For or any other proxy-supplied header: the
// transport is meant to be reached directly, not through a reverse proxy that
// rewrites the source.

const (
	// defaultAuthFailures is how many bearer-token failures one source+prefix
	// may rack up inside defaultAuthWindow before it is answered with 429.
	defaultAuthFailures = 5
	// defaultAuthWindow is the sliding window those failures are counted over.
	defaultAuthWindow = time.Minute
)

// loopbackHosts is the Host allow-list when the operator declares none: the
// names a loopback-bound server is reached on.
var loopbackHosts = hostSet{
	"127.0.0.1": {},
	"localhost": {},
	"::1":       {},
}

// hostSet is the set of Host header values the transport accepts, keyed by
// bare, lowercased hostname (port stripped).
type hostSet map[string]struct{}

// normalizeHosts turns the operator's declared host list into a hostSet. An
// empty or blank-only list falls back to loopbackHosts, so a default run is
// safe by construction rather than wide open.
func normalizeHosts(declared []string) hostSet {
	set := make(hostSet, len(declared))
	for _, h := range declared {
		if h = strings.TrimSpace(h); h == "" {
			continue
		}
		set[hostOnly(h)] = struct{}{}
	}
	if len(set) == 0 {
		return loopbackHosts
	}
	return set
}

func (s hostSet) has(hostHeader string) bool {
	_, ok := s[hostOnly(hostHeader)]
	return ok
}

// hostOnly strips the port and brackets from a Host value and lowercases it,
// so "RunVM.Example.Com:8765" and "[::1]:8765" both match their bare names.
func hostOnly(host string) string {
	host = strings.TrimSpace(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// guard applies gates 1–3 (source, Origin, Host) and writes the rejection
// response, returning true when the request is refused.
func guard(w http.ResponseWriter, r *http.Request, allowed hostSet) bool {
	if !allowedSource(r.RemoteAddr) {
		http.Error(w, "forbidden: source address is not loopback or private", http.StatusForbidden)
		return true
	}
	if r.Header.Get("Origin") != "" {
		http.Error(w, "forbidden: Origin header is not allowed", http.StatusForbidden)
		return true
	}
	if !allowed.has(r.Host) {
		http.Error(w, "forbidden: Host header is not allowed", http.StatusForbidden)
		return true
	}
	return false
}

// allowedSource reports whether a RemoteAddr host is loopback or a private
// network address (RFC 1918 / RFC 4193 ULA). It parses the address directly
// and rejects anything it cannot parse.
func allowedSource(remoteAddr string) bool {
	ip := net.ParseIP(sourceHost(remoteAddr))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// sourceHost returns the host part of a RemoteAddr, stripping any port.
func sourceHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return strings.Trim(remoteAddr, "[]")
	}
	return host
}

// tokenPrefix returns a short bucket key for a presented bearer token: the
// first eight bytes after "Bearer ". Distinct guesses from one source are
// tracked separately, and the full token is never stored.
func tokenPrefix(authHeader string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(authHeader, prefix) {
		return ""
	}
	got := strings.TrimPrefix(authHeader, prefix)
	if len(got) <= 8 {
		return got
	}
	return got[:8]
}

// rateKey buckets auth failures by source and token prefix.
type rateKey struct {
	source string
	prefix string
}

// rateLimiter throttles repeated bearer-token failures per source+prefix. It
// is safe for concurrent use: every field is guarded by mu.
type rateLimiter struct {
	mu       sync.Mutex
	window   time.Duration
	maxFail  int
	failures map[rateKey]rateEntry
}

type rateEntry struct {
	windowStart time.Time
	count       int
}

// maxTrackedKeys bounds the map so a flood of distinct token prefixes cannot
// grow memory without limit; past it, expired entries are evicted lazily.
const maxTrackedKeys = 1024

func newRateLimiter(maxFail int, window time.Duration) *rateLimiter {
	if maxFail <= 0 {
		maxFail = defaultAuthFailures
	}
	if window <= 0 {
		window = defaultAuthWindow
	}
	return &rateLimiter{
		window:   window,
		maxFail:  maxFail,
		failures: make(map[rateKey]rateEntry),
	}
}

// fail records one failed bearer comparison and reports whether the key has
// now crossed the throttle threshold (the caller should answer 429 instead of
// 401). A successful comparison resets the key, so only *consecutive* failures
// count.
func (l *rateLimiter) fail(key rateKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	e := l.failures[key]
	if now.Sub(e.windowStart) > l.window {
		e = rateEntry{windowStart: now, count: 1}
	} else {
		e.count++
	}
	l.failures[key] = e

	if len(l.failures) > maxTrackedKeys {
		for k, ent := range l.failures {
			if now.Sub(ent.windowStart) > l.window {
				delete(l.failures, k)
			}
		}
	}
	return e.count >= l.maxFail
}

// reset clears a key after a successful bearer comparison.
func (l *rateLimiter) reset(key rateKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}
