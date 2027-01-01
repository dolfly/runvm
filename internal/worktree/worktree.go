// Package worktree implements the Paseo-style worktree lifecycle helpers that
// runvm's pi backend builds on. DO-911 carries over three of Paseo's rules,
// not its 3428-line worktree.ts:
//
//  1. base-ref resolution: an unqualified branch name resolves origin/<name>
//     before refs/heads/<name>, so a local branch with unpushed commits does
//     not leak them into a freshly created worktree (baseref.go);
//  2. .worktreeinclude: carry git-ignored, untracked files (e.g. .env,
//     config/*.local.json) from a source checkout into a new worktree, refusing
//     symlinks and nested repositories (include.go);
//  3. port allocation + probe: hand each service a free OS port (optionally in
//     a range), render the PASEO_* environment variables, and judge health with
//     a periodic TCP dial (port.go).
//
// The package shells out to git for the two things git is authoritative about —
// ref existence and the ignored/untracked file set — and keeps the parts that
// are pure decisions (base-ref ordering, .worktreeinclude matching, port
// probing) in-process so they are unit-testable without a network or a git
// daemon.
package worktree

import (
	"os/exec"
)

// gitCmd runs git with -C dir so the command is rooted at dir regardless of
// the caller's working directory. stdout stays in the command (callers read it
// via Output/CombinedOutput); runvm's own stdout is reserved for MCP JSON, and
// git never writes there through this helper.
func gitCmd(dir string, args ...string) *exec.Cmd {
	a := append([]string{"-C", dir}, args...)
	return exec.Command("git", a...)
}

// refExists reports whether ref (a full ref name such as
// refs/remotes/origin/main or refs/heads/main) resolves in dir's repository.
func refExists(dir, ref string) bool {
	return gitCmd(dir, "rev-parse", "--verify", "--quiet", ref).Run() == nil
}
