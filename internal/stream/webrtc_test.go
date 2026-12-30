package stream

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// TestStreamSignalAndSendLoop exercises the whole offer/answer + send path over
// loopback ICE: a viewer peer offers VP8, the stream answers, and once ICE
// connects the send loop must deliver RTP. A deterministic test encoder stands
// in for libvpx, so this runs everywhere without native libraries.
func TestStreamSignalAndSendLoop(t *testing.T) {
	old := buildEncoder
	buildEncoder = func(codec Codec, w, h, fps int) (VideoEncoder, error) {
		return newTestEncoder(codec), nil
	}
	defer func() { buildEncoder = old }()

	audit, err := NewAudit("")
	if err != nil {
		t.Fatalf("NewAudit: %v", err)
	}
	src := NewTestSource(16, 16, 5*time.Millisecond)
	s := newStream(Token{Value: "tok", Target: "sess-1"}, src, Config{FPS: 15}, audit, time.Now)
	defer s.Close()

	viewer, ch := newViewer(t)
	defer viewer.Close()

	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	gather := webrtc.GatheringCompletePromise(viewer)
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription: %v", err)
	}
	<-gather

	answer, err := s.Signal("viewer-cookie", []byte(viewer.LocalDescription().SDP))
	if err != nil {
		t.Fatalf("Signal: %v", err)
	}
	if err := viewer.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  string(answer),
	}); err != nil {
		t.Fatalf("SetRemoteDescription: %v", err)
	}

	select {
	case pkt := <-ch:
		if len(pkt.Payload) == 0 {
			t.Fatal("received empty RTP payload")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no RTP received within 20s")
	}
}

// newViewer builds a Pion peer that offers VP8 and forwards received RTP
// packets to the returned channel.
func newViewer(t *testing.T) (*webrtc.PeerConnection, chan *rtp.Packet) {
	t.Helper()
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		PayloadType:        96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatalf("RegisterCodec: %v", err)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(m))
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection: %v", err)
	}

	ch := make(chan *rtp.Packet, 16)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		go func() {
			for {
				pkt, _, err := tr.ReadRTP()
				if err != nil {
					return
				}
				select {
				case ch <- pkt:
				default:
				}
			}
		}()
	})
	if _, err := pc.AddTransceiverFromKind(
		webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly},
	); err != nil {
		t.Fatalf("AddTransceiverFromKind: %v", err)
	}
	return pc, ch
}
