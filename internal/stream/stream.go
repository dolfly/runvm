// Package stream implements the live-view thin shell: a one-time token URL
// whose WebRTC media path streams an h5 session's WebView into a browser with
// no client and no plugin.
//
// Design and trade-offs (notably the codec decision under CGO_ENABLED=0) are
// documented in docs/live-view.md. The package is pure Go: the WebRTC media
// layer is Pion, and the only native dependency (the VP8 encoder) is loaded at
// runtime through purego, the same way golem loads libunicorn and webframe
// loads WebKitGTK.
package stream

import (
	"errors"
	"time"
)

// Codec is a video codec the media path can carry.
type Codec string

const (
	// CodecH264 is H.264 baseline (profile-level-id 42001f). It is preferred
	// in negotiation but no encoder is registered in the initial cut; see
	// docs/live-view.md §4 for why.
	CodecH264 Codec = "h264"
	// CodecVP8 is the codec the shipped encoder produces.
	CodecVP8 Codec = "vp8"
)

// codecPreference is the fixed negotiation order: H264 baseline first, VP8 as
// the fallback. A future H264 encoder slots in without touching signaling.
var codecPreference = []Codec{CodecH264, CodecVP8}

// Errors a caller can distinguish. Every refusal on the token path is also
// recorded in the audit log with one of these as the reason, so the
// "rejected" trail the acceptance criteria require is always queryable.
var (
	// ErrNoSuchToken means the token is unknown (never issued, or already
	// revoked and purged).
	ErrNoSuchToken = errors.New("stream: unknown token")
	// ErrTokenUsed means the one-time token was already consumed.
	ErrTokenUsed = errors.New("stream: token already used")
	// ErrTokenExpired means the token's TTL elapsed before use.
	ErrTokenExpired = errors.New("stream: token expired")
	// ErrTokenRevoked means the token was explicitly revoked.
	ErrTokenRevoked = errors.New("stream: token revoked")
	// ErrEncoderUnavailable means no codec encoder could be brought up (native
	// lib absent or failed its smoke check), so no frames can be produced.
	ErrEncoderUnavailable = errors.New("stream: video encoder unavailable")
	// ErrNoCompatibleCodec means the viewer and this server share no codec.
	ErrNoCompatibleCodec = errors.New("stream: no compatible codec")
	// ErrNoFrameSource means the h5 session the stream targets is gone or
	// cannot be captured.
	ErrNoFrameSource = errors.New("stream: no frame source for session")

	// errEncoderClosed means Encode was called on an encoder the stream Close
	// path already destroyed. The send loop treats it as "shutting down", not
	// a fault worth auditing.
	errEncoderClosed = errors.New("stream: encoder closed")
)

// Config carries the runtime knobs of a stream. Zero values are replaced with
// defaults by Hub, so callers only set what they override.
type Config struct {
	// TokenTTL is how long an issued token stays valid before first use.
	TokenTTL time.Duration
	// Width and Height are the capture/encode resolution; 1280x720 by default.
	Width  int
	Height int
	// FPS is the target frame rate the send loop paces to.
	FPS int
}
