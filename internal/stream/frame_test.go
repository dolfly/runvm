package stream

import (
	"context"
	"image"
	"testing"
	"time"
)

func TestI420FromRGBAKnownColors(t *testing.T) {
	cases := []struct {
		name  string
		color [3]uint8
		wantY uint8
		wantU uint8
		wantV uint8
	}{
		{"black", [3]uint8{0, 0, 0}, 0, 128, 128},
		{"white", [3]uint8{255, 255, 255}, 255, 128, 128},
		{"red", [3]uint8{255, 0, 0}, 76, 85, 255},
		{"green", [3]uint8{0, 255, 0}, 149, 43, 21},
		{"blue", [3]uint8{0, 0, 255}, 28, 255, 107},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, 2, 2))
			for i := 0; i < 4; i++ {
				img.Pix[i*4+0] = tc.color[0]
				img.Pix[i*4+1] = tc.color[1]
				img.Pix[i*4+2] = tc.color[2]
				img.Pix[i*4+3] = 255
			}
			f := I420FromRGBA(img)
			if f.Width != 2 || f.Height != 2 {
				t.Fatalf("dims = %dx%d, want 2x2", f.Width, f.Height)
			}
			if f.Y[0] != tc.wantY {
				t.Errorf("Y[0] = %d, want %d", f.Y[0], tc.wantY)
			}
			if f.U[0] != tc.wantU {
				t.Errorf("U[0] = %d, want %d", f.U[0], tc.wantU)
			}
			if f.V[0] != tc.wantV {
				t.Errorf("V[0] = %d, want %d", f.V[0], tc.wantV)
			}
		})
	}
}

func TestI420FromRGBAOddDimensions(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	f := I420FromRGBA(img)
	// Dimensions round up to even so chroma blocks are complete.
	if f.Width != 4 || f.Height != 4 {
		t.Fatalf("dims = %dx%d, want 4x4", f.Width, f.Height)
	}
	if len(f.Y) != 16 || len(f.U) != 4 || len(f.V) != 4 {
		t.Fatalf("plane sizes Y=%d U=%d V=%d, want 16/4/4", len(f.Y), len(f.U), len(f.V))
	}
}

func TestTestSourceHonorsCancellation(t *testing.T) {
	s := NewTestSource(4, 4, 50*time.Millisecond).(*testSource)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.NextFrame(ctx); err == nil {
		t.Fatal("NextFrame after cancel returned no error")
	}
}
