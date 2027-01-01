//go:build !unix

package reaper

import (
	"errors"
	"os"
	"os/exec"
)

// Reaper is a no-op off Unix: Windows has no SIGCHLD/wait4 zombie model, and
// os/exec's own Wait reaps children there.
type Reaper struct{ started bool }

// New returns a fresh Reaper.
func New() *Reaper { return &Reaper{} }

// Start records that reaping is on; there is nothing to run.
func (r *Reaper) Start() { r.started = true }

// StartCmd starts cmd and returns its process.
func (r *Reaper) StartCmd(cmd *exec.Cmd) (*os.Process, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd.Process, nil
}

// Wait collects cmd's exit status, normalizing os/exec's *exec.ExitError to
// the cross-platform *ExitError so callers read the code the same way on
// every OS.
func (r *Reaper) Wait(cmd *exec.Cmd) error {
	err := cmd.Wait()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Code: ee.ExitCode()}
	}
	return err
}

// Run runs cmd to completion.
func (r *Reaper) Run(cmd *exec.Cmd) error { return cmd.Run() }
