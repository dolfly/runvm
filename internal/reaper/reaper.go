// Package reaper owns child-process reaping for runvm.
//
// runvm is the PID 1 of its container. A page host (runvm web-host) is a
// direct child, but when it exits its own children — Xvfb and WebKit's
// network/web helper processes — are reparented here. Go only reaps a child
// whose exec.Cmd is explicitly Wait'ed, so those grandchildren would linger as
// zombies forever, one per session, until the PID table fills. This package
// installs a single SIGCHLD-driven loop that reaps every child with
// wait4(-1, WNOHANG): children runvm started get their exit status delivered
// to a waiter, and everything else (reparented orphans) is simply collected.
//
// Every child process runvm spawns must go through StartCmd and then Wait (or
// Run). Calling os/exec's own Wait on the side would race the reaping loop for
// the same child, so it must not be mixed in.
package reaper

import (
	"fmt"
	"os"
	"os/exec"
)

// defaultReaper serves the whole process: there is exactly one runvm process
// and it needs exactly one reaping loop.
var defaultReaper = New()

// ExitError reports how a reaped child exited, so a caller can read the exit
// code without string-matching Wait's message. Code holds the exit code for a
// normal exit; Signal is non-nil when the child died from a signal (Code is
// then meaningless).
type ExitError struct {
	Code   int
	Signal os.Signal
}

func (e *ExitError) Error() string {
	if e.Signal != nil {
		return fmt.Sprintf("signal: %s", e.Signal)
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// Start begins the background reaping loop. It is idempotent and safe to call
// before spawning the first child; call it at process startup.
func Start() { defaultReaper.Start() }

// StartCmd starts cmd and registers it for reaping, so a later Wait collects
// its exit status. The returned *os.Process is cmd.Process.
func StartCmd(cmd *exec.Cmd) (*os.Process, error) { return defaultReaper.StartCmd(cmd) }

// Wait blocks until cmd (started by StartCmd) is reaped and returns an error
// describing a non-zero exit or a signal death, or nil for a clean exit.
func Wait(cmd *exec.Cmd) error { return defaultReaper.Wait(cmd) }

// Run runs cmd to completion: StartCmd followed by Wait.
func Run(cmd *exec.Cmd) error { return defaultReaper.Run(cmd) }
