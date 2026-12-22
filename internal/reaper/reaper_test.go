//go:build linux

package reaper

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// sharedReaper hands every test in this file the same Reaper: several reapers
// each running wait4(-1) would steal one another's children.
var sharedReaperOnce sync.Once
var shared = New()

func testReaper() *Reaper {
	sharedReaperOnce.Do(shared.Start)
	return shared
}

// procExists reports whether /proc/pid still names a process. A live process
// and a zombie both keep the entry; only a reaped process loses it.
func procExists(pid int) bool {
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// TestWaitReportsExitStatus checks that Wait surfaces a clean exit as nil and
// a non-zero exit as an error, matching what os/exec's Wait would report.
func TestWaitReportsExitStatus(t *testing.T) {
	r := testReaper()

	cmd := exec.Command("sh", "-c", "exit 0")
	if _, err := r.StartCmd(cmd); err != nil {
		t.Fatalf("StartCmd(exit 0): %v", err)
	}
	if err := r.Wait(cmd); err != nil {
		t.Fatalf("Wait(exit 0): %v", err)
	}

	cmd = exec.Command("sh", "-c", "exit 3")
	if _, err := r.StartCmd(cmd); err != nil {
		t.Fatalf("StartCmd(exit 3): %v", err)
	}
	if err := r.Wait(cmd); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("Wait(exit 3) = %v, want exit status 3", err)
	}
}

// TestRun checks the StartCmd+Wait convenience wrapper.
func TestRun(t *testing.T) {
	r := testReaper()

	if err := r.Run(exec.Command("sh", "-c", "exit 0")); err != nil {
		t.Fatalf("Run(exit 0): %v", err)
	}
	if err := r.Run(exec.Command("sh", "-c", "exit 7")); err == nil {
		t.Fatal("Run(exit 7): want an error, got nil")
	}
}

// TestReapOrphanGrandchild reproduces the DO-711 leak in miniature: a child
// spawns a grandchild and exits without waiting, so the grandchild reparents
// to us (via PR_SET_CHILD_SUBREAPER, standing in for runvm being PID 1). The
// reaper must collect it so it does not linger as a zombie.
func TestReapOrphanGrandchild(t *testing.T) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Skipf("PR_SET_CHILD_SUBREAPER unavailable: %v", err)
	}
	r := testReaper()

	// sh backgrounds "sleep 1", prints its pid, then exits immediately: the
	// sleep becomes an orphan reparented to the subreaper.
	cmd := exec.Command("sh", "-c", "sleep 1 & echo $!")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe(sh): %v", err)
	}
	if _, err := r.StartCmd(cmd); err != nil {
		t.Fatalf("StartCmd(sh): %v", err)
	}
	data, _ := io.ReadAll(stdout) // blocks until sh exits and closes stdout
	if err := r.Wait(cmd); err != nil {
		t.Fatalf("Wait(sh): %v", err)
	}
	gpid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse grandchild pid from %q: %v", data, err)
	}
	if gpid <= 0 {
		t.Fatalf("grandchild pid %d is invalid", gpid)
	}

	// The grandchild sleeps ~1s, then exits and must be reaped so its /proc
	// entry disappears. A zombie would keep the entry (state Z) forever.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if !procExists(gpid) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d was not reaped: still present in /proc after 10s", gpid)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
