package stream

import (
	"sync"
	"time"
)

// negotiator implements the codec "probe → cache → fallback" chain from the
// acceptance criteria. It is a pure function over (offered, encodable) with a
// per-remote cache, so the preference order and every fallback branch are
// unit-testable without any WebRTC machinery.
type negotiator struct {
	mu       sync.Mutex
	cache    map[string]cacheEntry
	cacheTTL time.Duration
	now      func() time.Time
}

type cacheEntry struct {
	codec   Codec
	checked time.Time
}

func newNegotiator(ttl time.Duration) *negotiator {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &negotiator{cache: map[string]cacheEntry{}, cacheTTL: ttl, now: time.Now}
}

// choose picks the codec to send to remote given the codecs it offered and the
// set we can actually encode. The preference order is fixed (H264 then VP8);
// the first offered∩encodable codec wins. ok is false when there is no
// overlap. On a miss the cache is invalidated so a later, better offer can
// still re-probe (the fallback never pins a bad result).
func (n *negotiator) choose(remote string, offered, encodable []Codec) (Codec, bool) {
	enc := make(map[Codec]bool, len(encodable))
	for _, c := range encodable {
		enc[c] = true
	}
	off := make(map[Codec]bool, len(offered))
	for _, c := range offered {
		off[c] = true
	}

	pick := Codec("")
	for _, c := range codecPreference {
		if off[c] && enc[c] {
			pick = c
			break
		}
	}
	if pick == "" {
		n.cacheDelete(remote)
		return "", false
	}

	n.mu.Lock()
	n.cache[remote] = cacheEntry{codec: pick, checked: n.now()}
	n.mu.Unlock()
	return pick, true
}

// cached returns a cached, still-fresh choice for remote.
func (n *negotiator) cached(remote string) (Codec, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.cache[remote]
	if !ok || n.now().Sub(e.checked) > n.cacheTTL {
		return "", false
	}
	return e.codec, true
}

func (n *negotiator) cacheDelete(remote string) {
	n.mu.Lock()
	delete(n.cache, remote)
	n.mu.Unlock()
}
