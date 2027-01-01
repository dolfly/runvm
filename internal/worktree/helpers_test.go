package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// mustGit runs git -C dir with args, failing the test on a non-zero exit.
func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	a := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", a...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// mustWrite writes content to path (0600-agnostic; used for both tracked and
// ignored files).
func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo returns a fresh git repository with a commit identity configured but
// no commits yet.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustGit(t, dir, "init", "-q")
	mustGit(t, dir, "config", "user.email", "t@example.com")
	mustGit(t, dir, "config", "user.name", "t")
	return dir
}
