module github.com/dolfly/runvm

go 1.27.3

require (
	github.com/isesword/golem v0.2.1
	golang.org/x/sys v0.48.0
	gopkg.in/yaml.v3 v3.0.1
	tractor.dev/webframe v0.0.0-20261030030822-25c24cb61aad
)

require (
	github.com/dolfly/glaze v0.4.0 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
)

// webframe is the one fork runvm carries: it exposes Frame.Snapshot() and
// Frame.PrintPDF(), which reach the WKWebView capture and print routines in
// github.com/dolfly/glaze. That module is required by its own path, so there
// is no glaze replace here.
replace tractor.dev/webframe => github.com/dolfly/webframe-fork v0.3.0
