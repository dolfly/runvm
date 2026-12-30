package stream

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// Stream is one server-side live view: a token, a frame source, an encoder and
// (once the viewer signals) a Pion peer connection that pushes encoded frames
// out as a single video track. SRTP, DTLS and ICE are all Pion's — this file
// never touches crypto, so the DO-799 SRTP-auth-tag pitfall has no code path
// here.
type Stream struct {
	token  string
	target string
	viewer string

	src       Source
	cfg       Config
	codec     Codec
	enc       VideoEncoder
	canEncode bool
	neg       *negotiator
	audit     *Audit

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	pc      *webrtc.PeerConnection
	track   *webrtc.TrackLocalStaticSample
	started bool
	closed  bool
}

// buildEncoder is the encoder factory, a package var so tests can substitute
// the deterministic testEncoder in place of the native libvpx one.
var buildEncoder = newVideoEncoder

// newStream builds the server side of a stream for one target. The encoder is
// brought up here so the offer/answer exchange only needs to pick a codec, not
// build one mid-signal.
func newStream(token Token, src Source, cfg Config, audit *Audit, now func() time.Time) *Stream {
	w, h := src.Dimensions()
	if w <= 0 || h <= 0 {
		w, h = cfg.Width, cfg.Height
	}
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
	}
	fps := cfg.FPS
	if fps <= 0 {
		fps = 15
	}

	enc, err := buildEncoder(CodecVP8, w, h, fps)
	s := &Stream{
		token:  token.Value,
		target: token.Target,
		src:    src,
		cfg:    cfg,
		enc:    enc,
		neg:    newNegotiator(30 * time.Second),
		audit:  audit,
	}
	s.neg.now = now
	if err == nil {
		s.codec = CodecVP8
		s.canEncode = true
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// encodable lists the codecs this stream can actually produce. With only the
// VP8 encoder shipped, it is at most {VP8}.
func (s *Stream) encodable() []Codec {
	if s.canEncode {
		return []Codec{s.codec}
	}
	return nil
}

// Signal performs the non-trickle offer/answer exchange. It authorizes the
// caller first (via the hub), negotiates the codec, builds the peer and returns
// the complete answer SDP. The send loop starts once ICE connects.
func (s *Stream) Signal(viewer string, offer []byte) ([]byte, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrNoSuchToken
	}
	if s.pc != nil {
		s.mu.Unlock()
		return nil, errors.New("stream: already signaled")
	}
	s.mu.Unlock()

	pc, err := s.newPeer()
	if err != nil {
		return nil, err
	}

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  string(offer),
	}); err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("stream: set remote offer: %w", err)
	}

	offered := offeredCodecs(string(offer))
	codec, ok := s.neg.choose(viewer, offered, s.encodable())
	if !ok {
		_ = pc.Close()
		return nil, ErrNoCompatibleCodec
	}

	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: codecMime(codec), ClockRate: 90000},
		"video", "runvm-live",
	)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("stream: video track: %w", err)
	}
	if _, err := pc.AddTrack(track); err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("stream: add track: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("stream: create answer: %w", err)
	}

	// Non-trickle: block until ICE gathering completes so the answer carries
	// every candidate and the viewer needs no second signaling round.
	gatherComplete := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		return nil, fmt.Errorf("stream: set local answer: %w", err)
	}
	select {
	case <-gatherComplete:
	case <-time.After(5 * time.Second):
	}

	s.mu.Lock()
	s.pc = pc
	s.track = track
	s.viewer = viewer
	s.mu.Unlock()

	// Bind the connection lifecycle so a dead peer tears the stream down.
	pc.OnICEConnectionStateChange(func(st webrtc.ICEConnectionState) {
		if st == webrtc.ICEConnectionStateFailed || st == webrtc.ICEConnectionStateClosed {
			s.Close()
		}
	})

	go s.sendLoop(codec)

	final := pc.LocalDescription()
	if final == nil {
		_ = pc.Close()
		return nil, errors.New("stream: no local description after gather")
	}
	return []byte(final.SDP), nil
}

func (s *Stream) newPeer() (*webrtc.PeerConnection, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeVP8,
			ClockRate: 90000,
			RTCPFeedback: []webrtc.RTCPFeedback{
				{Type: "nack"},
				{Type: "nack", Parameter: "pli"},
			},
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, fmt.Errorf("stream: register vp8: %w", err)
	}
	se := webrtc.SettingEngine{}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(se))
	return api.NewPeerConnection(webrtc.Configuration{})
}

// sendLoop reads frames, encodes them and writes them to the track, paced to
// the configured FPS. The source blocks until a frame is ready, so capture
// cost is the natural backpressure; the ticker only prevents a source that
// produces faster than the target from spinning.
func (s *Stream) sendLoop(codec Codec) {
	interval := time.Second / time.Duration(s.fps())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Wait for ICE to connect before writing; a frame written before that is
	// dropped by the transport anyway, and we do not want to burn CPU early.
	for {
		s.mu.Lock()
		pc := s.pc
		s.mu.Unlock()
		if pc == nil || pc.ICEConnectionState() == webrtc.ICEConnectionStateConnected {
			break
		}
		if pc.ICEConnectionState() == webrtc.ICEConnectionStateFailed ||
			pc.ICEConnectionState() == webrtc.ICEConnectionStateClosed {
			return
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-s.ctx.Done():
			return
		}
	}

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}

		frame, err := s.src.NextFrame(s.ctx)
		if err != nil {
			s.auditRecord("error", err.Error())
			return
		}
		data, _, err := s.enc.Encode(frame)
		if err != nil {
			if errors.Is(err, errEncoderClosed) {
				return // stream is being torn down; not a fault
			}
			s.auditRecord("error", err.Error())
			return
		}

		s.mu.Lock()
		track := s.track
		s.mu.Unlock()
		if track == nil {
			return
		}
		if err := track.WriteSample(media.Sample{Data: data, Duration: interval}); err != nil {
			s.auditRecord("error", err.Error())
			return
		}
	}
}

func (s *Stream) fps() int {
	if s.cfg.FPS > 0 {
		return s.cfg.FPS
	}
	return 15
}

func (s *Stream) auditRecord(action, detail string) {
	if s.audit != nil {
		s.audit.Record(s.viewer, s.target, action, detail)
	}
}

// Close tears down the peer, encoder and source. It is idempotent and never
// closes the h5 session behind the source — the session still owns its display.
func (s *Stream) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	pc := s.pc
	s.mu.Unlock()

	s.cancel()
	if pc != nil {
		_ = pc.Close()
	}
	if s.enc != nil {
		_ = s.enc.Close()
	}
	if s.src != nil {
		_ = s.src.Close()
	}
	s.auditRecord("closed", "")
}

// offeredCodecs extracts the video codecs the viewer's offer can receive. It
// parses the offer SDP string independently of Pion's own parse so it never
// mutates the peer connection's shared SessionDescription (which Pion reads
// concurrently from its operations goroutine).
func offeredCodecs(offer string) []Codec {
	var parsed sdp.SessionDescription
	if err := parsed.UnmarshalString(offer); err != nil {
		return nil
	}
	seen := map[Codec]bool{}
	var out []Codec
	for _, md := range parsed.MediaDescriptions {
		if md.MediaName.Media != "video" {
			continue
		}
		for _, a := range md.Attributes {
			if a.Key != "rtpmap" {
				continue
			}
			// a.Value is "96 VP8/90000" or "96 H264/90000".
			fields := strings.Fields(a.Value)
			if len(fields) < 2 {
				continue
			}
			name := strings.SplitN(fields[1], "/", 2)[0]
			switch name {
			case "VP8":
				if !seen[CodecVP8] {
					seen[CodecVP8] = true
					out = append(out, CodecVP8)
				}
			case "H264":
				if !seen[CodecH264] {
					seen[CodecH264] = true
					out = append(out, CodecH264)
				}
			}
		}
	}
	return out
}

// codecMime maps a Codec to its RTP MIME type.
func codecMime(c Codec) string {
	switch c {
	case CodecH264:
		return webrtc.MimeTypeH264
	default:
		return webrtc.MimeTypeVP8
	}
}
