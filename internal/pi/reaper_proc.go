package pi

import (
	"errors"
	"os/exec"

	"github.com/dolfly/runvm/internal/reaper"
	"github.com/smallnest/pigo/proc"
)

// reaperProc routes pigo's internal bash tool child processes through runvm's
// reaper, the same way the outer pi_bash tool does. runvm installs a SIGCHLD
// loop that reaps every child with wait4(-1); pigo's default os/exec Proc
// would race that loop for the same child and intermittently report
// "waitid: no child processes" under concurrency.
type reaperProc struct{}

func (reaperProc) Start(cmd *exec.Cmd) error {
	// Idempotent: no-op when main already started the loop, and makes the
	// injected Proc correct in a test process (which never calls Start).
	reaper.Start()
	_, err := reaper.StartCmd(cmd)
	return err
}

func (reaperProc) Wait(cmd *exec.Cmd) error {
	err := reaper.Wait(cmd)
	if err == nil {
		return nil
	}
	var ee *reaper.ExitError
	if errors.As(err, &ee) {
		if ee.Signal != nil {
			// Signal death is not a normal non-zero exit: pigo's bash tool
			// reports it as a failure (code -1), matching its os/exec behavior.
			return &proc.ExitError{Code: -1}
		}
		return &proc.ExitError{Code: ee.Code}
	}
	return err
}

// Install pigo's default child-process executor once at package init: every
// pigo session opened in this process then runs its bash tool through the
// reaper. Must happen before any session is created.
func init() {
	proc.Default = reaperProc{}
}
