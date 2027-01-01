//go:build unix

package reaper

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
)

// pendingCap bounds the pending map, which only ever holds exit statuses of
// children reaped in the instant between Start and their waiter registration.
// Orphan statuses churn through it quickly; a cap keeps them from growing it.
const pendingCap = 64

// Reaper reaps child processes for one process. Create it with New and Start
// it once; use StartCmd/Wait/Run for every child the process spawns.
type Reaper struct {
	mu      sync.Mutex
	waiters map[int]chan syscall.WaitStatus
	// pending holds the status of a child that exited and was reaped before
	// its waiter was registered. StartCmd checks it, so a child that dies in
	// the instant after Start still has its status collected instead of Wait
	// blocking forever on a waiter that never fires.
	pending map[int]syscall.WaitStatus
	started bool
	ch      chan os.Signal
}

// New returns a fresh Reaper. One Reaper serves a whole process.
func New() *Reaper {
	return &Reaper{
		waiters: map[int]chan syscall.WaitStatus{},
		pending: map[int]syscall.WaitStatus{},
	}
}

// Start begins the background SIGCHLD reaping loop. Idempotent.
func (r *Reaper) Start() {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return
	}
	r.started = true
	r.ch = make(chan os.Signal, 32)
	r.mu.Unlock()

	signal.Notify(r.ch, syscall.SIGCHLD)
	go func() {
		for range r.ch {
			r.reapAll()
		}
	}()
}

// StartCmd starts cmd and registers it for reaping.
func (r *Reaper) StartCmd(cmd *exec.Cmd) (*os.Process, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid
	ch := make(chan syscall.WaitStatus, 1)
	r.mu.Lock()
	if status, ok := r.pending[pid]; ok {
		// The child already exited and was reaped before this registration;
		// hand its status straight to the waiter instead of losing it.
		delete(r.pending, pid)
		ch <- status
	}
	r.waiters[pid] = ch
	r.mu.Unlock()
	return cmd.Process, nil
}

// Wait blocks until cmd (started by StartCmd) is reaped and returns an error
// for a non-zero exit or signal death, nil for a clean exit.
func (r *Reaper) Wait(cmd *exec.Cmd) error {
	status, err := r.waitStatus(cmd.Process.Pid)
	if err != nil {
		return err
	}
	// The child was reaped by wait4, not by cmd.Wait, so close the process
	// handle (the pidfd on Linux) that cmd.Wait would have released.
	_ = cmd.Process.Release()
	return exitError(status)
}

// Run runs cmd to completion: StartCmd followed by Wait.
func (r *Reaper) Run(cmd *exec.Cmd) error {
	if _, err := r.StartCmd(cmd); err != nil {
		return err
	}
	return r.Wait(cmd)
}

func (r *Reaper) waitStatus(pid int) (syscall.WaitStatus, error) {
	r.mu.Lock()
	ch := r.waiters[pid]
	r.mu.Unlock()
	if ch == nil {
		return 0, fmt.Errorf("reaper: pid %d was not started by this reaper", pid)
	}
	status := <-ch
	r.mu.Lock()
	if r.waiters[pid] == ch {
		delete(r.waiters, pid)
	}
	r.mu.Unlock()
	return status, nil
}

// reapAll drains every exited child. SIGCHLD is not queued, so one signal can
// stand for several exits; the loop keeps going until wait4 has nothing left.
func (r *Reaper) reapAll() {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
		if err == syscall.EINTR {
			continue
		}
		if pid <= 0 {
			// 0 means no child has exited yet; -1 (ECHILD) means none remain.
			return
		}
		r.mu.Lock()
		if ch, ok := r.waiters[pid]; ok {
			ch <- status
		} else if len(r.pending) < pendingCap {
			r.pending[pid] = status
		}
		r.mu.Unlock()
	}
}

// exitError turns a wait status into the error os/exec's Wait would return:
// nil for a clean exit, otherwise a typed *ExitError naming the signal or exit
// code so callers can read the code without string matching.
func exitError(status syscall.WaitStatus) error {
	if status.Signaled() {
		return &ExitError{Signal: status.Signal()}
	}
	if code := status.ExitStatus(); code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}
