//go:build !unix

package reaper

import (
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

// Wait collects cmd's exit status.
func (r *Reaper) Wait(cmd *exec.Cmd) error { return cmd.Wait() }

// Run runs cmd to completion.
func (r *Reaper) Run(cmd *exec.Cmd) error { return cmd.Run() }
