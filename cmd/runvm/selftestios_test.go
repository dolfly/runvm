package main

import (
	"errors"
	"testing"
)

// TestIOSOpenCode pins the mapping that decides whether selftestIOS skips (2)
// or fails (1) on an ios.Open error. It is message-based: golem's no-backend
// sentinel lives in an internal package runvm cannot import, and the error
// reaches us wrapped by emulator.New ("backend: ...") and ios.Open
// ("ios_open: ..."), so an errors.Is check would need the sentinel value.
func TestIOSOpenCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"plain no-backend sentinel", errors.New("emu: no CPU backend compiled in (build with -tags unicorn)"), 2},
		{"wrapped through emulator.New and ios.Open", errors.New("ios_open: /tmp/probe: backend: emu: no CPU backend compiled in (build with -tags unicorn) (run `runvm doctor` if this mentions the engine or libunicorn)"), 2},
		{"missing probe file", errors.New("ios_open: \"/tmp/probe\": stat /tmp/probe: no such file or directory"), 1},
		{"engine name requested but none compiled", errors.New("emu: engine \"unicorn\" requested but none compiled in; build with -tags unicorn"), 1},
		{"unrelated backend failure", errors.New("backend: something else failed"), 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := iosOpenCode(tc.err); got != tc.want {
				t.Errorf("iosOpenCode(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
