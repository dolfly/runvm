//go:build linux

package stream

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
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

// TestVP8EncoderCloseRace reproduces DO-807 F1: the stream Close path destroys
// the codec while the send loop may still be encoding. Before the fix the
// process segfaulted (dlclose under an in-flight vpx_codec_encode). The test
// hammers Encode and Close concurrently and passes only if the process survives
// and every Encode either succeeds or reports errEncoderClosed. On machines
// without libvpx it is skipped, like the smoke test above.
func TestVP8EncoderCloseRace(t *testing.T) {
	enc, err := newVP8Encoder(64, 64, 15)
	if err != nil {
		t.Skipf("libvpx unavailable: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := NewTestSource(64, 64, 0)
			for {
				select {
				case <-stop:
					return
				default:
				}
				f, err := src.NextFrame(context.Background())
				if err != nil {
					return
				}
				if _, _, err := enc.Encode(f); err != nil {
					if errors.Is(err, errEncoderClosed) {
						return
					}
					t.Errorf("Encode: %v", err)
					return
				}
			}
		}()
	}

	// Let the encoders get moving, then Close under them.
	time.Sleep(20 * time.Millisecond)
	close(stop)
	if err := enc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wg.Wait()

	// Close is idempotent, and Encode after Close reports the sentinel rather
	// than touching the destroyed context.
	if err := enc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	f, _ := NewTestSource(64, 64, 0).NextFrame(context.Background())
	if _, _, err := enc.Encode(f); !errors.Is(err, errEncoderClosed) {
		t.Fatalf("Encode after Close = %v, want errEncoderClosed", err)
	}
}
