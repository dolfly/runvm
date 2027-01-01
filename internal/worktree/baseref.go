package worktree

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// ResolveBaseRef resolves an unqualified branch name to the full ref a worktree
// should be created from, following Paseo's worktree-base-ref rule: an
// unqualified name resolves origin/<name> before refs/heads/<name>, so a local
// branch that is ahead of its remote (unpushed commits) does not leak those
// commits into the new worktree. A name already under refs/ is treated as
// qualified and returned unchanged once verified to exist.
//
// The result is always a full ref name (refs/remotes/origin/<name> or
// refs/heads/<name>), which the caller can hand straight to `git worktree add`
// without git re-resolving an ambiguous short name.
func ResolveBaseRef(repoDir, name string) (string, error) {
	if strings.HasPrefix(name, "refs/") {
		if refExists(repoDir, name) {
			return name, nil
		}
		return "", fmt.Errorf("worktree: ref %q not found in %s", name, repoDir)
	}

	remote := "refs/remotes/origin/" + name
	if refExists(repoDir, remote) {
		return remote, nil
	}
	local := "refs/heads/" + name
	if refExists(repoDir, local) {
		return local, nil
	}
	return "", fmt.Errorf("worktree: branch %q not found (tried %s, %s)", name, remote, local)
}

// Create adds a detached worktree at dst based on the base ref ResolveBaseRef
// picks for branch. dst must be an absolute path outside the repository. The
// worktree is created with --detach because the base ref is usually a
// remote-tracking ref (origin/<name>), which cannot be checked out as a branch;
// a caller that wants to branch off starts a branch from the detached worktree.
// A caller that passes a fully-qualified ref as branch checks out exactly that
// ref.
func Create(ctx context.Context, repoDir, dst, branch string) error {
	ref, err := ResolveBaseRef(repoDir, branch)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "worktree", "add", "--detach", dst, ref)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("worktree: git worktree add %s: %v: %s", dst, err, strings.TrimSpace(string(out)))
	}
	return nil
}
