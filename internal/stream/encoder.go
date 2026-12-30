package stream

// VideoEncoder turns frames into the wire bytes of a single codec. It is the
// seam behind which the native VP8 encoder (purego→libvpx) and the test
// encoder both live, so negotiation and the WebRTC pipeline are testable
// without any native library.
type VideoEncoder interface {
	// Codec reports which codec this encoder produces.
	Codec() Codec
	// Encode encodes one frame. keyframe reports whether data is an
	// independently decodable frame (a viewer joining mid-stream needs one).
	Encode(f Frame) (data []byte, keyframe bool, err error)
	// Close releases encoder resources; idempotent.
	Close() error
}

// testEncoder produces deterministic "encoded" frames without a codec. It is
// for unit tests of the pipeline, negotiation and hub, never for real media.
type testEncoder struct {
	codec Codec
	seq   int
}

func newTestEncoder(codec Codec) *testEncoder { return &testEncoder{codec: codec} }

func (e *testEncoder) Codec() Codec { return e.codec }

func (e *testEncoder) Encode(f Frame) ([]byte, bool, error) {
	e.seq++
	// One marker byte per frame so a test can count frames, plus the frame
	// size so a test can tell real content flowed through.
	out := make([]byte, 0, 1+8)
	out = append(out, byte(e.seq&0xff))
	for i := 0; i < 8; i++ {
		out = append(out, byte((f.Width>>(8*i))&0xff))
	}
	return out, e.seq == 1, nil
}

func (e *testEncoder) Close() error { return nil }

// newVideoEncoder builds the production encoder for codec. CodecVP8 resolves
// the libvpx soft encoder (Linux) or an unavailable one elsewhere; CodecH264
// has no encoder in the initial cut (docs/live-view.md §4), so it is never
// reported as encodable.
func newVideoEncoder(codec Codec, w, h, fps int) (VideoEncoder, error) {
	switch codec {
	case CodecVP8:
		enc, err := newVP8Encoder(w, h, fps)
		if err != nil {
			return unavailableEncoder{codec: CodecVP8}, err
		}
		return enc, nil
	default:
		return unavailableEncoder{codec: codec}, ErrEncoderUnavailable
	}
}

// unavailableEncoder is the encoder the hub installs when no native encoder is
// available: every Encode fails with ErrEncoderUnavailable so the stream fails
// loudly and the audit records it, rather than emitting a broken stream.
type unavailableEncoder struct{ codec Codec }

func (e unavailableEncoder) Codec() Codec { return e.codec }
func (e unavailableEncoder) Encode(Frame) ([]byte, bool, error) {
	return nil, false, ErrEncoderUnavailable
}
func (e unavailableEncoder) Close() error { return nil }
