package worktree

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// includePattern is one compiled line of a .worktreeinclude file (gitignore
// syntax). dirOnly patterns end in "/" and match directories only; negated
// patterns start with "!" and take a path back out of the copy set.
type includePattern struct {
	negated bool
	dirOnly bool
	re      *regexp.Regexp
}

// includeMatcher matches slash-separated repository-relative paths against an
// ordered pattern list, last match wins.
type includeMatcher struct {
	patterns []*includePattern
}

// compileIncludePattern parses one .worktreeinclude line. ok is false for blank
// lines and comments, which carry no pattern.
func compileIncludePattern(line string) (p *includePattern, ok bool) {
	line = strings.TrimSuffix(line, "\r")
	if line == "" || strings.HasPrefix(line, "#") {
		return nil, false
	}
	p = &includePattern{}
	if strings.HasPrefix(line, "!") {
		p.negated = true
		line = line[1:]
		if line == "" {
			return nil, false
		}
	}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimSuffix(line, "/")
		if line == "" {
			return nil, false
		}
	}
	anchored := strings.HasPrefix(line, "/")
	if anchored {
		line = line[1:]
	}
	p.re = regexp.MustCompile(translateIncludeGlob(line, anchored))
	return p, true
}

// parseIncludeMatcher reads a .worktreeinclude body and compiles its patterns.
func parseIncludeMatcher(r io.Reader) (*includeMatcher, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	m := &includeMatcher{}
	for _, line := range strings.Split(string(data), "\n") {
		if p, ok := compileIncludePattern(line); ok {
			m.patterns = append(m.patterns, p)
		}
	}
	return m, nil
}

// translateIncludeGlob converts a gitignore glob to an anchored regexp over a
// single slash-separated path. It covers the syntax .worktreeinclude relies on:
// "*" (any run without "/"), "?" (one char without "/"), "**/" (zero or more
// directories), "**" (anything, including "/"), "[" ... "]" character classes
// ("[!" negates), and a leading "/" to anchor to the file's directory. A
// pattern with no slash matches a basename in any directory.
func translateIncludeGlob(pattern string, anchored bool) string {
	var b strings.Builder
	b.WriteString("^")
	if !anchored && !strings.Contains(pattern, "/") {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				if i+2 < len(pattern) && pattern[i+2] == '/' {
					b.WriteString("(?:.*/)?")
					i += 3
				} else {
					b.WriteString(".*")
					i += 2
				}
				continue
			}
			b.WriteString("[^/]*")
			i++
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			j := i + 1
			for j < len(pattern) && pattern[j] != ']' {
				j++
			}
			if j < len(pattern) {
				class := pattern[i+1 : j]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[")
				b.WriteString(class)
				b.WriteString("]")
				i = j + 1
			} else {
				b.WriteString(regexp.QuoteMeta("["))
				i++
			}
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
			i++
		}
	}
	b.WriteString("$")
	return b.String()
}

// matches reports whether one path (file or directory) matches the pattern.
func (p *includePattern) matches(path string, isDir bool) bool {
	if p.dirOnly && !isDir {
		return false
	}
	return p.re.MatchString(path)
}

// matchesEntry reports whether the entry (file or directory) at rel is in the
// copy set. A pattern that matches the entry itself, or an ancestor directory,
// covers it — mirroring gitignore; last pattern wins.
func (m *includeMatcher) matchesEntry(rel string, isDir bool) bool {
	included := false
	for _, p := range m.patterns {
		if p.matches(rel, isDir) {
			included = !p.negated
			continue
		}
		for _, dir := range ancestorDirs(rel) {
			if p.matches(dir, true) {
				included = !p.negated
				break
			}
		}
	}
	return included
}

// ancestorDirs returns the slash-separated directory prefixes of rel, deepest
// first. "a/b/c.txt" -> ["a/b", "a"].
func ancestorDirs(rel string) []string {
	var out []string
	for {
		i := strings.LastIndexByte(rel, '/')
		if i < 0 {
			return out
		}
		rel = rel[:i]
		out = append(out, rel)
	}
}

// CopyInclude carries git-ignored, untracked files from a source checkout into
// a freshly created worktree, following Paseo's .worktreeinclude contract:
//
//   - read <src>/.worktreeinclude (gitignore syntax); a missing file copies
//     nothing and is not an error;
//   - candidates are exactly the files git reports as ignored and untracked
//     (git ls-files --others --ignored --exclude-standard);
//   - a candidate is copied only if it also matches .worktreeinclude;
//   - a target that already exists is skipped;
//   - a symlink or a nested git repository aborts the copy, and dst (the
//     partially built worktree) is removed so nothing half-populated survives.
//
// It returns the relative paths it copied, in git's stable output order.
func CopyInclude(src, dst string) ([]string, error) {
	f, err := os.Open(filepath.Join(src, ".worktreeinclude"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	m, err := parseIncludeMatcher(f)
	if err != nil {
		return nil, fmt.Errorf("worktree: parse %s: %w", filepath.Join(src, ".worktreeinclude"), err)
	}

	candidates, err := ignoredUntracked(src)
	if err != nil {
		return nil, err
	}

	var copied []string
	for _, rel := range candidates {
		srcPath := filepath.Join(src, rel)
		fi, err := os.Lstat(srcPath)
		if err != nil {
			return nil, reclaim(dst, err)
		}
		if !m.matchesEntry(rel, fi.IsDir()) {
			continue
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			return nil, reclaim(dst, fmt.Errorf("worktree: %s is a symlink; refusing to copy it into a worktree", rel))
		case fi.IsDir():
			if isNestedRepo(srcPath) {
				return nil, reclaim(dst, fmt.Errorf("worktree: %s is a nested git repository; refusing to copy it into a worktree", rel))
			}
			// git lists a directory entry only when it cannot descend (a nested
			// repo) or the directory is empty; either way there is no file to copy.
			continue
		}
		ok, err := copyFileSkipExisting(srcPath, filepath.Join(dst, rel))
		if err != nil {
			return nil, reclaim(dst, err)
		}
		if ok {
			copied = append(copied, rel)
		}
	}
	return copied, nil
}

// ignoredUntracked returns git's list of files that are both ignored and
// untracked, relative to repoDir. Git descends into ignored directories but not
// into nested repositories, which appear as a single directory entry with a
// trailing slash; the slash is stripped here and the directory handled by the
// caller.
func ignoredUntracked(repoDir string) ([]string, error) {
	cmd := gitCmd(repoDir, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("worktree: git ls-files --ignored: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("worktree: git ls-files --ignored: %w", err)
	}
	var rels []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			rels = append(rels, strings.TrimSuffix(p, "/"))
		}
	}
	return rels, nil
}

// isNestedRepo reports whether dir is the root of its own git repository (a
// worktree or a submodule both carry a .git entry, which may be a file).
func isNestedRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// copyFileSkipExisting copies one regular file, preserving its permission bits.
// It returns ok=false when dstPath already exists (skip, not overwrite).
func copyFileSkipExisting(srcPath, dstPath string) (ok bool, err error) {
	if _, err := os.Lstat(dstPath); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return false, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return false, err
	}
	out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		if os.IsExist(err) {
			return false, nil // lost a race: the target appeared, skip it
		}
		return false, err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	return true, nil
}

// reclaim removes dst (the partially built worktree) and returns the cause, so
// an aborted include never leaves a half-populated worktree behind.
func reclaim(dst string, cause error) error {
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("%v (and failed to reclaim %s: %v)", cause, dst, err)
	}
	return cause
}
