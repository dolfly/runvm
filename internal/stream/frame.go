package stream

import (
	"context"
	"image"
	"image/draw"
	"time"
)

// Frame is one planar YUV 4:2:0 image (I420) plus a presentation timestamp.
// The strides allow the encoder to consume rows without copying, though the
// shipped VP8 encoder is handed width/height and assumes tightly packed
// planes (stride == width).
type Frame struct {
	Width  int
	Height int
	Y      []byte
	U      []byte
	V      []byte
	PTS    time.Duration
}

// Source produces consecutive frames. Implementations are expected to block in
// NextFrame until a new frame is ready or ctx is done, so the send loop can
// pace itself against real capture timing.
type Source interface {
	// NextFrame returns the next frame, or ctx.Err() when the context ends.
	NextFrame(ctx context.Context) (Frame, error)
	// Dimensions is the frame size this source emits.
	Dimensions() (width, height int)
	// Close releases the source; idempotent.
	Close() error
}

// I420FromImage converts any image.Image into a tightly packed I420 Frame by
// drawing through RGBA first. It is the conversion step between the PNG the h5
// capture layer returns and the YUV the encoder consumes.
func I420FromImage(img image.Image) Frame {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	return I420FromRGBA(rgba)
}

// I420FromRGBA converts RGBA pixels to a tightly packed I420 Frame.
func I420FromRGBA(src *image.RGBA) Frame {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	// Round up to even so the 2x2 chroma blocks are always complete.
	ew, eh := (w+1)&^1, (h+1)&^1
	f := Frame{
		Width:  ew,
		Height: eh,
		Y:      make([]byte, ew*eh),
		U:      make([]byte, ew*eh/4),
		V:      make([]byte, ew*eh/4),
	}
	p := src.Pix
	stride := src.Stride

	for y := 0; y < h; y++ {
		row := p[y*stride:]
		yi := y * ew
		for x := 0; x < w; x++ {
			r := int(row[x*4+0])
			g := int(row[x*4+1])
			b := int(row[x*4+2])
			f.Y[yi+x] = clampY((77*r + 150*g + 29*b) >> 8)
		}
		// Pad the odd column, if any.
		for x := w; x < ew; x++ {
			f.Y[yi+x] = 16
		}
	}
	// Pad odd rows with black luma.
	for y := h; y < eh; y++ {
		for x := 0; x < ew; x++ {
			f.Y[y*ew+x] = 16
		}
	}

	// Chroma: one U/V sample per 2x2 block, from the top-left pixel.
	for by := 0; by < eh; by += 2 {
		for bx := 0; bx < ew; bx += 2 {
			// Clamp source coordinates into the real (non-padded) image.
			sx, sy := bx, by
			if sx >= w {
				sx = w - 1
			}
			if sy >= h {
				sy = h - 1
			}
			off := sy*stride + sx*4
			r := int(p[off+0])
			g := int(p[off+1])
			b := int(p[off+2])
			ci := (by/2)*(ew/2) + (bx / 2)
			f.U[ci] = clampUV((-43*r-85*g+128*b)>>8 + 128)
			f.V[ci] = clampUV((128*r-107*g-21*b)>>8 + 128)
		}
	}
	return f
}

func clampY(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

func clampUV(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}

// testSource is a deterministic source for unit tests: it emits a fixed
// checkerboard and honors ctx cancellation. It is the frame half of the
// "encoder + pipeline are testable without native libs" split.
type testSource struct {
	w, h  int
	seq   int
	delay time.Duration
}

// NewTestSource returns a Source producing w×h frames with no I/O.
func NewTestSource(w, h int, delay time.Duration) Source {
	return &testSource{w: w, h: h, delay: delay}
}

func (s *testSource) Dimensions() (int, int) { return s.w, s.h }

func (s *testSource) NextFrame(ctx context.Context) (Frame, error) {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return Frame{}, ctx.Err()
		}
	}
	f := Frame{Width: s.w, Height: s.h, Y: make([]byte, s.w*s.h), U: make([]byte, s.w*s.h/4), V: make([]byte, s.w*s.h/4), PTS: time.Duration(s.seq) * time.Second / 30}
	// A simple moving pattern so consecutive frames differ.
	for i := range f.Y {
		f.Y[i] = byte((i + s.seq*16) & 0xff)
	}
	for i := range f.U {
		f.U[i] = 128
		f.V[i] = 128
	}
	s.seq++
	return f, nil
}

func (s *testSource) Close() error { return nil }
