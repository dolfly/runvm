package stream_test

// TO (rd_test) live probe harness: measures the server-side RTP production
// rate of a real live stream against a running `runvm http` with a real h5
// session, bypassing any browser rendering path. It is the reproduction for
// the DO-807 viewer-disconnect SIGSEGV (stream Close races the send loop into
// a dlclosed libvpx) and the ≥15fps acceptance measurement rolled into one.
//
// Env-gated — skips unless both are set:
//   QA_LIVE_BASE   e.g. http://127.0.0.1:18767 (console admin/secret123)
//   QA_LIVE_TARGET an existing h5 session id
//
// WARNING: against the unfixed build the server usually dies at the end of
// this probe (viewer close), which is exactly what it demonstrates.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestQALiveProbe(t *testing.T) {
	base := os.Getenv("QA_LIVE_BASE")
	target := os.Getenv("QA_LIVE_TARGET")
	if base == "" || target == "" {
		t.Skip("set QA_LIVE_BASE and QA_LIVE_TARGET")
	}

	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Timeout: 30 * time.Second}

	// Console login.
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": "secret123"})
	resp, err := hc.Post(base+"/api/login", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("login: %v %v", err, resp)
	}
	resp.Body.Close()

	// Create the live link.
	body, _ = json.Marshal(map[string]string{"target": target})
	resp, err = hc.Post(base+"/api/live/create", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		URL string `json:"url"`
	}
	json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.URL == "" {
		t.Fatal("no url in create response")
	}

	// Open the viewer page to consume the token and bind the cookie.
	resp, err = hc.Get(base + created.URL)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("viewer GET: %v %v", err, resp)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	// Build a Pion viewer offering VP8.
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		PayloadType:        96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	pktCh := make(chan *rtp.Packet, 512)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		go func() {
			for {
				pkt, _, err := tr.ReadRTP()
				if err != nil {
					return
				}
				select {
				case pktCh <- pkt:
				default:
				}
			}
		}()
	})
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gather

	body, _ = json.Marshal(map[string]string{"sdp": pc.LocalDescription().SDP})
	resp, err = hc.Post(base+created.URL+"/signal", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("signal = %d: %s", resp.StatusCode, b)
	}
	var answer struct {
		SDP string `json:"sdp"`
	}
	json.NewDecoder(resp.Body).Decode(&answer)
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer, SDP: answer.SDP,
	}); err != nil {
		t.Fatal(err)
	}

	// Count RTP for 6 seconds, report per-second packet and frame rates.
	// VP8 payload descriptor (RFC 7741 §4.2): byte0 = X R N S PartID; S=1
	// marks the first packet of a frame, so counting S-bits yields the true
	// delivered frame rate (multi-packet frames only count once).
	deadline := time.Now().Add(6 * time.Second)
	windowStart := time.Now()
	count, total, frames, totalFrames := 0, 0, 0, 0
	first := time.Time{}
	for time.Now().Before(deadline) {
		select {
		case pkt := <-pktCh:
			if first.IsZero() {
				first = time.Now()
				fmt.Printf("first RTP after %.0f ms (payload %d bytes)\n",
					time.Since(windowStart).Seconds()*1000, len(pkt.Payload))
			}
			count++
			total++
			if len(pkt.Payload) > 0 && pkt.Payload[0]&0x10 != 0 { // VP8 S bit
				frames++
				totalFrames++
			}
			if time.Since(windowStart) >= time.Second {
				fmt.Printf("RTP rate: %d pkt/s, %d frame/s\n", count, frames)
				count, frames = 0, 0
				windowStart = time.Now()
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	fmt.Printf("total RTP packets in 6s: %d (%.1f/s), frames: %d (%.1f fps)\n",
		total, float64(total)/6, totalFrames, float64(totalFrames)/6)
	if total == 0 {
		t.Fatal("no RTP packets received")
	}
}
