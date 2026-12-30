package stream

import (
	"bytes"
	"context"
	"image"
	_ "image/png" // registers the PNG decoder for the capture payload
	"time"

	"github.com/dolfly/runvm/internal/h5"
)

// h5Source adapts an h5 session's capture into the continuous Source the send
// loop consumes. It reuses the session's rasterization (no new capture layer):
// every NextFrame grabs one PNG and converts it to I420.
type h5Source struct {
	sess *h5.Session
	w, h int
}

// NewH5Source wraps a live h5 session as a frame source. The session must be
// alive and own its display for captures to succeed.
func NewH5Source(sess *h5.Session) (Source, error) {
	if sess == nil || !sess.Alive() {
		return nil, ErrNoFrameSource
	}
	// Dimensions come from the first capture rather than an option: the page
	// host decides its own viewport, and the encoder must match reality.
	png, err := sess.CapturePNG()
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(png))
	if err != nil {
		return nil, err
	}
	return &h5Source{sess: sess, w: img.Bounds().Dx(), h: img.Bounds().Dy()}, nil
}

func (s *h5Source) Dimensions() (int, int) { return s.w, s.h }

func (s *h5Source) NextFrame(ctx context.Context) (Frame, error) {
	if err := ctx.Err(); err != nil {
		return Frame{}, err
	}
	png, err := s.sess.CapturePNG()
	if err != nil {
		return Frame{}, err
	}
	img, _, err := image.Decode(bytes.NewReader(png))
	if err != nil {
		return Frame{}, err
	}
	f := I420FromImage(img)
	f.PTS = time.Since(s.sess.CreatedAt())
	return f, nil
}

// Close is a no-op: the source borrows the session's display and must not tear
// it down — the session still owns its Xvfb and keeps using it after the stream
// ends. The headless output's create/delete pairing stays with the session
// lifecycle (Pdeathsig + reaper), which is the guarantee the acceptance
// criteria check.
func (s *h5Source) Close() error { return nil }
