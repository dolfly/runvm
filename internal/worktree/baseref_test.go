package worktree

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveBaseRefPrefersOriginOverLocal(t *testing.T) {
	repo := newRepo(t)
	mustWrite(t, filepath.Join(repo, "a.txt"), "a\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "init")

	// Simulate a pushed state: origin/main points at the first commit.
	base := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))
	mustGit(t, repo, "update-ref", "refs/remotes/origin/main", base)

	// The local branch then gains an unpushed commit.
	mustWrite(t, filepath.Join(repo, "b.txt"), "b\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "unpushed")

	got, err := ResolveBaseRef(repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got != "refs/remotes/origin/main" {
		t.Fatalf("ResolveBaseRef = %q, want refs/remotes/origin/main", got)
	}
}

func TestResolveBaseRefFallsBackToLocalBranch(t *testing.T) {
	repo := newRepo(t)
	mustWrite(t, filepath.Join(repo, "a.txt"), "a\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "init")
	mustGit(t, repo, "branch", "local-only")

	got, err := ResolveBaseRef(repo, "local-only")
	if err != nil {
		t.Fatal(err)
	}
	if got != "refs/heads/local-only" {
		t.Fatalf("ResolveBaseRef = %q, want refs/heads/local-only", got)
	}
}

func TestResolveBaseRefQualifiedVerified(t *testing.T) {
	repo := newRepo(t)
	mustWrite(t, filepath.Join(repo, "a.txt"), "a\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "init")
	mustGit(t, repo, "branch", "known")

	got, err := ResolveBaseRef(repo, "refs/heads/known")
	if err != nil {
		t.Fatal(err)
	}
	if got != "refs/heads/known" {
		t.Fatalf("ResolveBaseRef = %q, want refs/heads/known", got)
	}

	if _, err := ResolveBaseRef(repo, "refs/heads/does-not-exist"); err == nil {
		t.Fatal("expected error for a missing qualified ref")
	}
}

func TestResolveBaseRefMissingBranch(t *testing.T) {
	repo := newRepo(t)
	mustWrite(t, filepath.Join(repo, "a.txt"), "a\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "init")

	if _, err := ResolveBaseRef(repo, "nope"); err == nil {
		t.Fatal("expected error for a missing branch")
	}
}

func TestCreateLandsOnOriginNotLocal(t *testing.T) {
	repo := newRepo(t)
	mustWrite(t, filepath.Join(repo, "a.txt"), "a\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "init")
	base := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))
	mustGit(t, repo, "update-ref", "refs/remotes/origin/main", base)

	mustWrite(t, filepath.Join(repo, "b.txt"), "b\n")
	mustGit(t, repo, "add", ".")
	mustGit(t, repo, "commit", "-qm", "unpushed")
	local := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))

	wt := filepath.Join(t.TempDir(), "wt")
	if err := Create(context.Background(), repo, wt, "main"); err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(mustGit(t, wt, "rev-parse", "HEAD"))
	if got != base {
		t.Fatalf("worktree HEAD = %s, want origin/main %s (local is %s)", got, base, local)
	}
}
