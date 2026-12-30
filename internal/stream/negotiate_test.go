package stream

import (
	"testing"
	"time"
)

func TestNegotiatePreferenceAndFallback(t *testing.T) {
	n := newNegotiator(time.Minute)

	// Both codecs offered and encodable → H264 preferred.
	c, ok := n.choose("r1", []Codec{CodecVP8, CodecH264}, []Codec{CodecH264, CodecVP8})
	if !ok || c != CodecH264 {
		t.Fatalf("both offered: got %q ok=%v, want h264", c, ok)
	}

	// Only VP8 offered (the common browser-no-H264 case) → fall back to VP8.
	c, ok = n.choose("r2", []Codec{CodecVP8}, []Codec{CodecH264, CodecVP8})
	if !ok || c != CodecVP8 {
		t.Fatalf("vp8 only: got %q ok=%v, want vp8", c, ok)
	}

	// Viewer offers VP8 but we can only encode H264 → no overlap.
	if _, ok := n.choose("r3", []Codec{CodecVP8}, []Codec{CodecH264}); ok {
		t.Fatal("no overlap: choose returned ok=true, want false")
	}
}

func TestNegotiateCacheInvalidatedOnMiss(t *testing.T) {
	n := newNegotiator(time.Minute)

	// First negotiation succeeds and caches VP8.
	if _, ok := n.choose("r1", []Codec{CodecVP8}, []Codec{CodecVP8}); !ok {
		t.Fatal("first choose failed")
	}
	if c, ok := n.cached("r1"); !ok || c != CodecVP8 {
		t.Fatalf("cached = %q ok=%v, want vp8", c, ok)
	}

	// A later miss (encoder gone) invalidates the cache.
	if _, ok := n.choose("r1", []Codec{CodecVP8}, nil); ok {
		t.Fatal("choose with empty encodable returned ok")
	}
	if _, ok := n.cached("r1"); ok {
		t.Fatal("cache not invalidated after miss")
	}
}

func TestNegotiateCacheTTL(t *testing.T) {
	n := newNegotiator(time.Minute)
	now := time.Now()
	n.now = func() time.Time { return now }

	if _, ok := n.choose("r1", []Codec{CodecVP8}, []Codec{CodecVP8}); !ok {
		t.Fatal("choose failed")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := n.cached("r1"); ok {
		t.Fatal("stale cache entry still fresh")
	}
}
