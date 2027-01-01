package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupIncludeRepo builds a source checkout with tracked, ignored, and plain
// untracked files, and returns the repo root and a fresh destination worktree.
func setupIncludeRepo(t *testing.T) (src, dst string) {
	t.Helper()
	src = newRepo(t)
	mustWrite(t, filepath.Join(src, "tracked.txt"), "tracked\n")
	mustWrite(t, filepath.Join(src, ".gitignore"), ".env\nconfig/\n")
	mustWrite(t, filepath.Join(src, ".worktreeinclude"), ".env\nconfig/\n")
	mustGit(t, src, "add", ".")
	mustGit(t, src, "commit", "-qm", "init")

	// ignored + untracked
	mustWrite(t, filepath.Join(src, ".env"), "SECRET=1\n")
	mustWrite(t, filepath.Join(src, "config", "a.local.json"), "{\"k\":\"v\"}\n")
	// untracked but NOT ignored -> must never be copied
	mustWrite(t, filepath.Join(src, "untracked.txt"), "untracked\n")

	dst = filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	return src, dst
}

func TestCopyIncludeCopiesOnlyIgnoredMatchedFiles(t *testing.T) {
	src, dst := setupIncludeRepo(t)

	copied, err := CopyInclude(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != 2 {
		t.Fatalf("copied %d files, want 2: %v", len(copied), copied)
	}

	for _, rel := range []string{".env", filepath.Join("config", "a.local.json")} {
		b, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil {
			t.Fatalf("expected %s to be copied: %v", rel, err)
		}
		if len(b) == 0 {
			t.Fatalf("%s copied empty", rel)
		}
	}

	// tracked and untracked-but-not-ignored files stay out.
	for _, rel := range []string{"tracked.txt", "untracked.txt"} {
		if _, err := os.Stat(filepath.Join(dst, rel)); !os.IsNotExist(err) {
			t.Fatalf("%s must not be copied (stat err = %v)", rel, err)
		}
	}
}

func TestCopyIncludeRejectsNestedRepoAndReclaims(t *testing.T) {
	src := newRepo(t)
	mustWrite(t, filepath.Join(src, ".gitignore"), "nested/\n")
	mustWrite(t, filepath.Join(src, ".worktreeinclude"), "nested/\n")
	mustGit(t, src, "add", ".")
	mustGit(t, src, "commit", "-qm", "init")

	nested := filepath.Join(src, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, nested, "init", "-q")
	mustWrite(t, filepath.Join(nested, "f.txt"), "n\n")

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := CopyInclude(src, dst)
	if err == nil {
		t.Fatal("expected error: a nested git repository must be rejected")
	}
	if !strings.Contains(err.Error(), "nested") {
		t.Fatalf("error should name the nested repo, got: %v", err)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Fatalf("dst must be reclaimed after failure, stat err = %v", statErr)
	}
}

func TestCopyIncludeSkipsExistingTarget(t *testing.T) {
	src, dst := setupIncludeRepo(t)

	pre := "pre-existing\n"
	mustWrite(t, filepath.Join(dst, ".env"), pre)

	copied, err := CopyInclude(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	// .env was skipped; only config/a.local.json was copied.
	if len(copied) != 1 {
		t.Fatalf("copied %d files, want 1 (existing .env skipped): %v", len(copied), copied)
	}
	got, err := os.ReadFile(filepath.Join(dst, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != pre {
		t.Fatalf(".env was overwritten: got %q, want %q", got, pre)
	}
}

func TestCopyIncludeRejectsSymlink(t *testing.T) {
	src := newRepo(t)
	mustWrite(t, filepath.Join(src, ".gitignore"), "link\n")
	mustWrite(t, filepath.Join(src, ".worktreeinclude"), "link\n")
	mustGit(t, src, "add", ".")
	mustGit(t, src, "commit", "-qm", "init")

	mustWrite(t, filepath.Join(src, "real"), "x\n")
	if err := os.Symlink("real", filepath.Join(src, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := CopyInclude(src, dst); err == nil {
		t.Fatal("expected error: a symlink must be rejected")
	}
}

func TestCopyIncludeMissingFileCopiesNothing(t *testing.T) {
	src := newRepo(t)
	mustWrite(t, filepath.Join(src, "tracked.txt"), "t\n")
	mustGit(t, src, "add", ".")
	mustGit(t, src, "commit", "-qm", "init")

	dst := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	copied, err := CopyInclude(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != 0 {
		t.Fatalf("copied %d files without a .worktreeinclude, want 0: %v", len(copied), copied)
	}
}

func TestIncludeMatcher(t *testing.T) {
	m, err := parseIncludeMatcher(strings.NewReader(".env\nconfig/\n!config/keep.local.json\n*.tmp\n"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		want bool
	}{
		{".env", true},
		{"config/a.local.json", true},     // dir pattern covers descendants
		{"config/keep.local.json", false}, // negation wins last
		{"x.tmp", true},                   // basename pattern, any depth
		{"a/b/x.tmp", true},
		{"tracked.txt", false},
		{"config.tmp", true}, // basename *.tmp
	}
	for _, c := range cases {
		if got := m.matchesEntry(c.path, false); got != c.want {
			t.Errorf("matchesEntry(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}
