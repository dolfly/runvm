module github.com/dolfly/runvm

go 1.27.3

require (
	github.com/ebitengine/purego v0.11.3
	github.com/isesword/golem v0.2.1
	github.com/pion/rtp v1.8.15
	github.com/pion/sdp/v3 v3.0.11
	github.com/pion/webrtc/v4 v4.1.0
	golang.org/x/sys v0.48.0
	gopkg.in/yaml.v3 v3.0.1
	tractor.dev/webframe v0.0.0-20261030030822-25c24cb61aad
)

require (
	github.com/dolfly/glaze v0.4.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/pion/datachannel v1.5.10 // indirect
	github.com/pion/dtls/v3 v3.0.6 // indirect
	github.com/pion/ice/v4 v4.0.10 // indirect
	github.com/pion/interceptor v0.1.37 // indirect
	github.com/pion/logging v0.2.3 // indirect
	github.com/pion/mdns/v2 v2.0.7 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.15 // indirect
	github.com/pion/sctp v1.8.39 // indirect
	github.com/pion/srtp/v3 v3.0.4 // indirect
	github.com/pion/stun/v3 v3.0.0 // indirect
	github.com/pion/transport/v3 v3.0.7 // indirect
	github.com/pion/turn/v4 v4.0.0 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/crypto v0.33.0 // indirect
	golang.org/x/net v0.35.0 // indirect
)

// webframe is the one fork runvm carries: it exposes Frame.Snapshot() and
// Frame.PrintPDF(), which reach the WKWebView capture and print routines in
// github.com/dolfly/glaze. That module is required by its own path, so there
// is no glaze replace here.
replace tractor.dev/webframe => github.com/dolfly/webframe-fork v0.3.0
