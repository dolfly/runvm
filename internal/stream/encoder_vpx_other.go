//go:build !linux

package stream

// newVP8Encoder is unavailable off Linux: the initial cut ships the libvpx
// soft encoder for Linux only (the deployment target). macOS/Windows return
// ErrEncoderUnavailable, so negotiation falls back to "no codec" and the
// stream fails loudly and audited rather than pretending to work.
func newVP8Encoder(w, h, fps int) (VideoEncoder, error) {
	return unavailableEncoder{codec: CodecVP8}, ErrEncoderUnavailable
}
