//go:build linux

package stream

import (
	"context"
	"testing"
)

// TestVP8EncoderSmoke exercises the real libvpx binding when the library is
// present (the deployment target installs it). On machines without libvpx the
// test is skipped rather than failed, so the repo's other environments stay
// green while a real encoder regression still fails loudly where it matters.
func TestVP8EncoderSmoke(t *testing.T) {
	enc, err := newVP8Encoder(64, 64, 15)
	if err != nil {
		t.Skipf("libvpx unavailable: %v", err)
	}
	defer enc.Close()

	src := NewTestSource(64, 64, 0)
	f1, err := src.NextFrame(context.Background())
	if err != nil {
		t.Fatalf("frame 1: %v", err)
	}
	data, key, err := enc.Encode(f1)
	if err != nil {
		t.Fatalf("encode frame 1: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("encoded frame 1 is empty")
	}
	if !key {
		t.Fatal("first frame must be a keyframe")
	}

	f2, err := src.NextFrame(context.Background())
	if err != nil {
		t.Fatalf("frame 2: %v", err)
	}
	if _, _, err := enc.Encode(f2); err != nil {
		t.Fatalf("encode frame 2: %v", err)
	}
}
