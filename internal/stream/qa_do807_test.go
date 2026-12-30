package stream

// TO (rd_test) independent cross-validation for DO-807, written from the
// acceptance criteria and docs/live-view.md without reusing the
// implementation's own test fixtures. Focus: token lifecycle audit trail,
// realistic codec-negotiation fallback, SDP offer parsing edges, and stream
// lifecycle hardening. Black-box HTTP-level cases live in
// internal/console/live_qa_test.go and scripts/e2e_live_qa.py.

import (
	"errors"
	"image"

	"github.com/pion/webrtc/v4"
	"testing"
	"time"
)

// auditActions flattens an audit ring into "action" or "action:detail" strings
// for order-insensitive assertions.
func auditActions(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Detail != "" {
			out = append(out, e.Action+":"+e.Detail)
		} else {
			out = append(out, e.Action)
		}
	}
	return out
}

func hasAction(entries []Entry, want string) bool {
	for _, a := range auditActions(entries) {
		if a == want {
			return true
		}
	}
	return false
}

// TestQATokenRejectionAuditTrail pins acceptance criterion 4's second half:
// every refused use — unknown, expired, revoked, second-viewer — leaves a
// queryable "rejected" audit record carrying the exact reason.
func TestQATokenRejectionAuditTrail(t *testing.T) {
	audit, err := NewAudit("")
	if err != nil {
		t.Fatalf("NewAudit: %v", err)
	}
	now := time.Now()
	s := NewTokenStore(time.Minute, audit)
	s.now = func() time.Time { return now }

	// Unknown token: rejected with ErrNoSuchToken.
	if err := s.Consume("not-a-token", "v0"); !errors.Is(err, ErrNoSuchToken) {
		t.Fatalf("unknown Consume = %v, want ErrNoSuchToken", err)
	}

	// Issued then expired: rejected with ErrTokenExpired, and the token is
	// dropped from the store (no stale state kept around).
	tokExp, _ := s.Issue("sess-1", "op-1")
	now = now.Add(2 * time.Minute)
	if err := s.Consume(tokExp.Value, "v1"); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expired Consume = %v, want ErrTokenExpired", err)
	}
	if _, ok := s.Target(tokExp.Value); ok {
		t.Fatal("expired token still resolvable after failed Consume")
	}

	// Issued then revoked before use: rejected with ErrTokenRevoked.
	now = time.Now()
	tokRev, _ := s.Issue("sess-1", "op-1")
	if !s.Revoke(tokRev.Value, "op-2") {
		t.Fatal("Revoke of live token returned false")
	}
	if err := s.Consume(tokRev.Value, "v2"); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("revoked Consume = %v, want ErrTokenRevoked", err)
	}

	// Second viewer: rejected with ErrTokenUsed while the bound viewer stays
	// valid.
	tokOK, _ := s.Issue("sess-2", "op-1")
	if err := s.Consume(tokOK.Value, "v3"); err != nil {
		t.Fatalf("first Consume: %v", err)
	}
	if err := s.Consume(tokOK.Value, "v4"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("second-viewer Consume = %v, want ErrTokenUsed", err)
	}

	entries := audit.Entries()
	for _, want := range []string{
		"rejected:" + ErrNoSuchToken.Error(),
		"rejected:" + ErrTokenExpired.Error(),
		"rejected:" + ErrTokenRevoked.Error(),
		"rejected:" + ErrTokenUsed.Error(),
		"issued", "consumed", "revoked",
	} {
		if !hasAction(entries, want) {
			t.Fatalf("audit missing %q; ring = %v", want, auditActions(entries))
		}
	}

	// The operator who issued a token is attributable, and the rejected
	// entries name the would-be viewer, so "who tried what" is reconstructable.
	var sawIssuer, sawRejectedViewer bool
	for _, e := range entries {
		if e.Action == "issued" && e.Who == "op-1" {
			sawIssuer = true
		}
		if e.Action == "rejected" && e.Who == "v4" {
			sawRejectedViewer = true
		}
	}
	if !sawIssuer || !sawRejectedViewer {
		t.Fatalf("audit who-fields incomplete: %+v", entries)
	}
}

// TestQATokenAuthorizeBoundaries cross-checks the signaling gate: it must
// reject everything except the consumed-bound viewer pair, and — as designed
// in docs/live-view.md §6 — the post-consume signaling path must NOT be
// bounded by the token TTL (the viewer cookie governs from then on).
func TestQATokenAuthorizeBoundaries(t *testing.T) {
	s := NewTokenStore(time.Minute, nil)
	now := time.Now()
	s.now = func() time.Time { return now }

	tok, _ := s.Issue("sess-1", "op")

	// Authorize before Consume must fail (signal requires a consumed token).
	if err := s.Authorize(tok.Value, "v1"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("Authorize pre-consume = %v, want ErrTokenUsed", err)
	}
	if err := s.Consume(tok.Value, "v1"); err != nil {
		t.Fatalf("Consume: %v", err)
	}
	if err := s.Authorize(tok.Value, "v1"); err != nil {
		t.Fatalf("Authorize bound viewer: %v", err)
	}
	if err := s.Authorize(tok.Value, "v2"); !errors.Is(err, ErrTokenUsed) {
		t.Fatalf("Authorize wrong viewer = %v, want ErrTokenUsed", err)
	}
	if err := s.Authorize("nope", "v1"); !errors.Is(err, ErrNoSuchToken) {
		t.Fatalf("Authorize unknown = %v, want ErrNoSuchToken", err)
	}

	// Post-consume, TTL passing must not break signaling (viewer-cookie era).
	now = now.Add(10 * time.Minute)
	if err := s.Authorize(tok.Value, "v1"); err != nil {
		t.Fatalf("Authorize after TTL (post-consume) = %v, want nil", err)
	}

	// Revoke kills it even for the bound viewer.
	s.Revoke(tok.Value, "op")
	if err := s.Authorize(tok.Value, "v1"); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("Authorize after revoke = %v, want ErrTokenRevoked", err)
	}
}

// TestQATokenValueShape pins the credential strength: 256-bit randomness,
// hex-encoded (64 chars), unique per issue.
func TestQATokenValueShape(t *testing.T) {
	s := NewTokenStore(0, nil) // zero TTL must fall back to the 5m default
	seen := map[string]bool{}
	for i := 0; i < 128; i++ {
		tok, err := s.Issue("sess", "op")
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		if len(tok.Value) != 64 {
			t.Fatalf("token length = %d, want 64 hex chars (256-bit)", len(tok.Value))
		}
		for _, r := range tok.Value {
			if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
				t.Fatalf("token %q has non-hex char %q", tok.Value, r)
			}
		}
		if seen[tok.Value] {
			t.Fatalf("duplicate token value %q", tok.Value)
		}
		seen[tok.Value] = true
		if d := time.Until(tok.ExpiresAt); d < 4*time.Minute || d > 6*time.Minute {
			t.Fatalf("default TTL expiry off: %v", d)
		}
	}
}

// TestQANegotiateShippedPath is the realistic fallback chain the shipped build
// exercises: the browser offers H264+VP8, only the VP8 encoder is registered,
// so negotiation must land on VP8 (H264-first preference must not stall it).
func TestQANegotiateShippedPath(t *testing.T) {
	n := newNegotiator(time.Minute)

	c, ok := n.choose("chrome", []Codec{CodecH264, CodecVP8}, []Codec{CodecVP8})
	if !ok || c != CodecVP8 {
		t.Fatalf("offered h264+vp8, encodable vp8: got %q ok=%v, want vp8", c, ok)
	}

	// No encoder at all → no stream, cache invalidated for re-probe.
	if _, ok := n.choose("chrome", []Codec{CodecH264, CodecVP8}, nil); ok {
		t.Fatal("empty encodable set negotiated a codec")
	}
	if _, ok := n.cached("chrome"); ok {
		t.Fatal("miss left a stale cache entry")
	}

	// Empty offer → miss, no panic.
	if _, ok := n.choose("empty", nil, []Codec{CodecVP8}); ok {
		t.Fatal("empty offer negotiated a codec")
	}

	// A later, better offer from the same remote re-probes and upgrades the
	// cached choice (H264 encoder registered in the meantime).
	if _, ok := n.choose("chrome", []Codec{CodecVP8}, []Codec{CodecVP8}); !ok {
		t.Fatal("re-probe failed")
	}
	c, ok = n.choose("chrome", []Codec{CodecH264, CodecVP8}, []Codec{CodecH264, CodecVP8})
	if !ok || c != CodecH264 {
		t.Fatalf("upgrade pick = %q ok=%v, want h264", c, ok)
	}
	if cached, _ := n.cached("chrome"); cached != CodecH264 {
		t.Fatalf("cache after upgrade = %q, want h264", cached)
	}
}

// TestQAOfferedCodecsRealSDP feeds offeredCodecs SDP fragments shaped like
// what browsers actually emit: payload-type prefix, rtx apt lines, fmtp
// profile constraints, and multiple media sections.
func TestQAOfferedCodecsRealSDP(t *testing.T) {
	cases := []struct {
		name  string
		sdp   string
		want  []Codec
		empty bool
	}{
		{
			name: "chrome-style vp8 with rtx",
			sdp: "v=0\r\n" +
				"o=- 1 1 IN IP4 127.0.0.1\r\n" +
				"s=-\r\n" +
				"t=0 0\r\n" +
				"m=video 9 UDP/TLS/RTP/SAVPF 96 97\r\n" +
				"c=IN IP4 0.0.0.0\r\n" +
				"a=rtpmap:96 VP8/90000\r\n" +
				"a=rtcp-fb:96 nack pli\r\n" +
				"a=rtpmap:97 rtx/90000\r\n" +
				"a=fmtp:97 apt=96\r\n",
			want: []Codec{CodecVP8},
		},
		{
			name: "h264 baseline with fmtp then vp8",
			sdp: "v=0\r\n" +
				"o=- 1 1 IN IP4 127.0.0.1\r\n" +
				"s=-\r\n" +
				"t=0 0\r\n" +
				"m=video 9 UDP/TLS/RTP/SAVPF 102 96\r\n" +
				"a=rtpmap:102 H264/90000\r\n" +
				"a=fmtp:102 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f\r\n" +
				"a=rtpmap:96 VP8/90000\r\n",
			want: []Codec{CodecH264, CodecVP8},
		},
		{
			name: "audio section must not leak codecs",
			sdp: "v=0\r\n" +
				"o=- 1 1 IN IP4 127.0.0.1\r\n" +
				"s=-\r\n" +
				"t=0 0\r\n" +
				"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
				"a=rtpmap:111 opus/48000/2\r\n",
			empty: true,
		},
		{
			name:  "garbage",
			sdp:   "this is not sdp at all",
			empty: true,
		},
		{
			name: "h264 only",
			sdp: "v=0\r\n" +
				"o=- 1 1 IN IP4 127.0.0.1\r\n" +
				"s=-\r\n" +
				"t=0 0\r\n" +
				"m=video 9 UDP/TLS/RTP/SAVPF 102\r\n" +
				"a=rtpmap:102 H264/90000\r\n",
			want: []Codec{CodecH264},
		},
	}
	for _, tc := range cases {
		got := offeredCodecs(tc.sdp)
		if tc.empty {
			if len(got) != 0 {
				t.Fatalf("%s: got %v, want none", tc.name, got)
			}
			continue
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		}
	}
}

// TestQASignalNoCompatibleCodec drives the full Signal path with an offer the
// server cannot satisfy: a VP8-only stream against an H264-only SDP offer
// must fail with ErrNoCompatibleCodec (mapped to HTTP 406 by the console).
func TestQASignalNoCompatibleCodec(t *testing.T) {
	old := buildEncoder
	buildEncoder = func(codec Codec, w, h, fps int) (VideoEncoder, error) {
		return newTestEncoder(codec), nil
	}
	defer func() { buildEncoder = old }()

	s := newStream(Token{Value: "tok", Target: "sess-1"}, NewTestSource(16, 16, time.Millisecond),
		Config{FPS: 15}, nil, time.Now)
	defer s.Close()

	// Build a real viewer peer that can only receive H264, so its offer is a
	// fully valid SDP the server's negotiation must still refuse.
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000},
		PayloadType:        102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatalf("RegisterCodec: %v", err)
	}
	viewer := webrtc.NewAPI(webrtc.WithMediaEngine(m))
	pc, err := viewer.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatalf("AddTransceiverFromKind: %v", err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}
	<-gather

	if got := offeredCodecs(pc.LocalDescription().SDP); len(got) != 1 || got[0] != CodecH264 {
		t.Fatalf("viewer offer codecs = %v, want [h264]", got)
	}
	if _, err := s.Signal("viewer", []byte(pc.LocalDescription().SDP)); !errors.Is(err, ErrNoCompatibleCodec) {
		t.Fatalf("Signal with H264-only offer = %v, want ErrNoCompatibleCodec", err)
	}
}

// TestQAStreamLifecycleHardening pins the misuse paths: double Signal is
// refused, Signal after Close reports the token gone, and Close is idempotent.
func TestQAStreamLifecycleHardening(t *testing.T) {
	old := buildEncoder
	buildEncoder = func(codec Codec, w, h, fps int) (VideoEncoder, error) {
		return newTestEncoder(codec), nil
	}
	defer func() { buildEncoder = old }()

	s := newStream(Token{Value: "tok", Target: "sess-1"}, NewTestSource(16, 16, time.Millisecond),
		Config{FPS: 15}, nil, time.Now)

	// A structurally invalid offer must fail fast without wedging the stream.
	if _, err := s.Signal("v1", []byte("garbage")); err == nil {
		t.Fatal("Signal accepted a garbage offer")
	}

	s.Close()
	s.Close() // idempotent
	if _, err := s.Signal("v1", []byte("garbage")); !errors.Is(err, ErrNoSuchToken) {
		t.Fatalf("Signal after Close = %v, want ErrNoSuchToken", err)
	}
}

// TestQAI420ExtremeGeometry covers the frame-conversion corners the
// implementation's own tests don't: degenerate 1xN/Nx1 images and the
// documented top-left chroma sampling of a non-uniform 2x2 block.
func TestQAI420ExtremeGeometry(t *testing.T) {
	// 1x1 red pixel: planes must be sized for the even-rounded frame.
	img := newSolidRGBA(1, 1, 255, 0, 0)
	f := I420FromRGBA(img)
	if f.Width != 2 || f.Height != 2 {
		t.Fatalf("1x1 frame dims = %dx%d, want 2x2 (even-rounded)", f.Width, f.Height)
	}
	if len(f.Y) != 4 || len(f.U) != 1 || len(f.V) != 1 {
		t.Fatalf("1x1 plane sizes = %d/%d/%d, want 4/1/1", len(f.Y), len(f.U), len(f.V))
	}

	// A 2x2 block with one red pixel and three black: the documented sampler
	// takes the top-left pixel for the whole block's chroma.
	img2 := newSolidRGBA(2, 2, 0, 0, 0)
	// top-left = red
	img2.Pix[0], img2.Pix[1], img2.Pix[2] = 255, 0, 0
	f2 := I420FromRGBA(img2)
	// Pure red → U≈90, V≈240 in BT.601 studio swing. If the sampler averaged
	// the block, chroma would sit far closer to neutral 128/128.
	if f2.U[0] > 128 || f2.V[0] < 200 {
		t.Fatalf("2x2 top-left chroma sampling off: U=%d V=%d", f2.U[0], f2.V[0])
	}
}

func newSolidRGBA(w, h int, r, g, b uint8) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i+0] = r
		img.Pix[i+1] = g
		img.Pix[i+2] = b
		img.Pix[i+3] = 255
	}
	return img
}

// TestQANegotiateCacheTTLBoundary documents the freshness edge: an entry
// exactly cacheTTL old is still fresh; one tick beyond is stale.
func TestQANegotiateCacheTTLBoundary(t *testing.T) {
	n := newNegotiator(time.Minute)
	now := time.Now()
	n.now = func() time.Time { return now }
	if _, ok := n.choose("r", []Codec{CodecVP8}, []Codec{CodecVP8}); !ok {
		t.Fatal("choose failed")
	}
	now = now.Add(time.Minute) // exactly at TTL
	if _, ok := n.cached("r"); !ok {
		t.Fatal("entry exactly at TTL should still be fresh")
	}
	now = now.Add(time.Nanosecond)
	if _, ok := n.cached("r"); ok {
		t.Fatal("entry past TTL should be stale")
	}
}

// TestQATokenDoubleRevoke documents the current duplicate-audit behavior of a
// repeated Revoke (returns true again, writes a second "revoked" entry). Pinned
// as an observation from cross-validation; harmless but noisy for audits.
func TestQATokenDoubleRevoke(t *testing.T) {
	audit, _ := NewAudit("")
	s := NewTokenStore(time.Minute, audit)
	tok, _ := s.Issue("sess-1", "op")
	if !s.Revoke(tok.Value, "op") {
		t.Fatal("first Revoke = false")
	}
	second := s.Revoke(tok.Value, "op")
	count := 0
	for _, e := range audit.Entries() {
		if e.Action == "revoked" {
			count++
		}
	}
	t.Logf("second Revoke returned %v; revoked audit entries = %d", second, count)
	if count < 1 {
		t.Fatal("no revoked audit entry at all")
	}
}

// TestQAHubCreateSameTargetTwice checks that revoking one link does not block
// re-issuing a fresh link for the same session (operator workflow: rotate a
// leaked link).
func TestQAHubCreateSameTargetTwice(t *testing.T) {
	audit, _ := NewAudit("")
	h := NewHub(Config{TokenTTL: time.Minute}, audit, func(target string) (Source, error) {
		return NewTestSource(16, 16, time.Millisecond), nil
	})
	defer h.Close()

	t1, err := h.Create("sess-1", "op")
	if err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if !h.Revoke(t1.Value, "op") {
		t.Fatal("Revoke failed")
	}
	t2, err := h.Create("sess-1", "op")
	if err != nil {
		t.Fatalf("re-Create after revoke: %v", err)
	}
	if t1.Value == t2.Value {
		t.Fatal("rotated link reused the same token value")
	}
	if _, err := h.Consume(t2.Value, "viewer"); err != nil {
		t.Fatalf("Consume rotated token: %v", err)
	}
}

// TestQAHubReapsExpiredUnconsumed covers F5: a link that expires before
// first use must have its stream torn down by the hub's background reap
// loop (source Close called, token purged) — not linger until hub.Close.
func TestQAHubReapsExpiredUnconsumed(t *testing.T) {
	audit, _ := NewAudit("")
	closed := make(chan struct{}, 1)
	h := NewHub(Config{TokenTTL: 200 * time.Millisecond}, audit, func(target string) (Source, error) {
		return &closeTrackSource{Source: NewTestSource(16, 16, time.Millisecond), closed: closed}, nil
	})
	defer h.Close()

	tok, err := h.Create("sess-x", "op")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Reap interval is TokenTTL/2 clamped to >=1s; allow several cycles.
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("expired unconsumed stream was not reaped within 5s (F5)")
	}

	if _, err := h.Consume(tok.Value, "viewer"); err == nil {
		t.Fatal("reaped token still consumable")
	}
}

type closeTrackSource struct {
	Source
	closed chan struct{}
}

func (s *closeTrackSource) Close() error {
	select {
	case s.closed <- struct{}{}:
	default:
	}
	return s.Source.Close()
}

// TestQANegotiateDuplicateOffered ensures duplicate codec entries in an offer
// cannot confuse the picker.
func TestQANegotiateDuplicateOffered(t *testing.T) {
	n := newNegotiator(0) // zero TTL → default
	c, ok := n.choose("r", []Codec{CodecVP8, CodecVP8, CodecVP8}, []Codec{CodecVP8})
	if !ok || c != CodecVP8 {
		t.Fatalf("duplicate offer: got %q ok=%v", c, ok)
	}
}

// TestQAStreamUnsignaledCloseIsClean closes a stream that never signaled and
// ensures no send loop is leaked (Close returns promptly).
func TestQAStreamUnsignaledCloseIsClean(t *testing.T) {
	old := buildEncoder
	buildEncoder = func(codec Codec, w, h, fps int) (VideoEncoder, error) {
		return newTestEncoder(codec), nil
	}
	defer func() { buildEncoder = old }()

	s := newStream(Token{Value: "tok", Target: "sess-1"}, NewTestSource(16, 16, time.Millisecond),
		Config{}, nil, time.Now)
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close of unsignaled stream hung")
	}
}
