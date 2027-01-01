module github.com/dolfly/runvm

go 1.27.3

require (
	github.com/ebitengine/purego v0.11.3
	github.com/isesword/golem v0.2.1
	github.com/pion/rtp v1.8.15
	github.com/pion/sdp/v3 v3.0.11
	github.com/pion/webrtc/v4 v4.1.0
	github.com/smallnest/pigo v0.5.47
	golang.org/x/sys v0.48.0
	gopkg.in/yaml.v3 v3.0.1
	tractor.dev/webframe v0.0.0-20261030030822-25c24cb61aad
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/JohannesKaufmann/dom v0.3.1 // indirect
	github.com/JohannesKaufmann/html-to-markdown/v2 v2.5.2 // indirect
	github.com/dolfly/glaze v0.4.0 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/kballard/go-shellquote v0.0.0-20180428030007-95032a82bc51 // indirect
	github.com/mattn/go-isatty v0.0.22 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/openai/openai-go v1.12.0 // indirect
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
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2 // indirect
	github.com/tidwall/gjson v1.14.4 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/net v0.57.0 // indirect
	golang.org/x/term v0.45.0 // indirect
	golang.org/x/text v0.40.0 // indirect
	modernc.org/libc v1.74.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.11.0 // indirect
	modernc.org/sqlite v1.55.0 // indirect
)

// webframe is the one fork runvm carries: it exposes Frame.Snapshot() and
// Frame.PrintPDF(), which reach the WKWebView capture and print routines in
// github.com/dolfly/glaze. That module is required by its own path, so there
// is no glaze replace here.
replace tractor.dev/webframe => github.com/dolfly/webframe v0.2.1-fix.1

// pigo fork adds a proc seam so its internal bash tool can route child
// processes through runvm's reaper (see internal/pi/reaper_proc.go). Tag
// v0.5.47-fix.1 = upstream v0.5.47 + DO-904 reaper seam.
replace github.com/smallnest/pigo => github.com/dolfly/pigo v0.5.47-fix.1
