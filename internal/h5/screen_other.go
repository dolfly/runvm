//go:build !linux && !windows

package h5

import (
	"errors"
	"image"
)

// capturePNG is Linux-only: the cross-platform WebView APIs expose no
// snapshot call, so there is nothing honest to return here yet.
func capturePNG(string, uint32) ([]byte, error) {
	return nil, errors.New("screenshot: not supported on this platform yet; on macOS it needs a native WKWebView snapshot (see docs/ROADMAP.md)")
}

// captureFrame is likewise unavailable off the Linux/Windows backends; macOS
// reaches the session-level snapshot() path before this is ever called.
func captureFrame(string, uint32) (image.Image, error) {
	return nil, errors.New("screenshot: not supported on this platform yet")
}

func captureSupported(bool, string) error {
	return errors.New("screenshot: not supported on this platform yet")
}
