package resources

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// makeZip builds an in-memory zip. A name ending in "/" is a directory entry;
// any other name is a regular file. Names are written verbatim so a test can
// craft a hostile member (absolute or "..").
func makeZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		fh := &zip.FileHeader{Name: name, Method: zip.Deflate}
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeTarGz builds an in-memory gzip-compressed tar. Typeflag lets a test
// craft symlink or other members.
func makeTarGz(t *testing.T, entries []struct {
	name     string
	content  string
	typeflag byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.content))}
		switch e.typeflag {
		case tar.TypeDir:
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
			hdr.Mode = 0o700
		case tar.TypeSymlink:
			hdr.Typeflag = tar.TypeSymlink
			hdr.Linkname = e.content
			hdr.Size = 0
		default:
			if e.typeflag != 0 {
				hdr.Typeflag = e.typeflag
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typeflag != tar.TypeDir && e.typeflag != tar.TypeSymlink {
			if _, err := tw.Write([]byte(e.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeGz(t *testing.T, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeStore(t *testing.T, s *Store, name string, data []byte) {
	t.Helper()
	if _, err := s.Write(name, data); err != nil {
		t.Fatalf("Write(%q): %v", name, err)
	}
}

func TestArchiveListReadExtractZip(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "bundle.zip", makeZip(t, map[string]string{
		"docs/readme.txt": "hello zip",
		"docs/data.json":  `{"ok":true}`,
		"empty/":          "",
	}))

	list, err := s.ArchiveList("bundle.zip")
	if err != nil {
		t.Fatalf("ArchiveList: %v", err)
	}
	names := map[string]ArchiveEntry{}
	for _, e := range list {
		names[e.Name] = e
	}
	if _, ok := names["docs/readme.txt"]; !ok {
		t.Errorf("list missing docs/readme.txt: %v", list)
	}
	if e := names["empty"]; !e.Dir {
		t.Errorf("empty entry should be a dir: %v", e)
	}
	if e := names["docs/data.json"]; e.Size != 11 {
		t.Errorf("data.json size = %d, want 11", e.Size)
	}

	got, err := s.ArchiveRead("bundle.zip", "docs/readme.txt")
	if err != nil {
		t.Fatalf("ArchiveRead: %v", err)
	}
	if string(got) != "hello zip" {
		t.Errorf("ArchiveRead = %q, want hello zip", got)
	}

	n, err := s.ArchiveExtract("bundle.zip", "out")
	if err != nil {
		t.Fatalf("ArchiveExtract: %v", err)
	}
	if n != 2 {
		t.Errorf("extracted = %d files, want 2", n)
	}
	for _, want := range []string{"out/docs/readme.txt", "out/docs/data.json", "out/empty"} {
		full := filepath.Join(s.root, want)
		if _, err := os.Stat(full); err != nil {
			t.Errorf("missing extracted %s: %v", want, err)
		}
	}
	got, err = s.Read("out/docs/readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello zip" {
		t.Errorf("extracted content = %q", got)
	}
}

func TestArchiveTarGz(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "pkg.tar.gz", makeTarGz(t, []struct {
		name     string
		content  string
		typeflag byte
	}{
		{name: "a.txt", content: "tar hello"},
		{name: "sub/", typeflag: tar.TypeDir},
		{name: "sub/b.txt", content: "nested"},
	}))

	list, err := s.ArchiveList("pkg.tar.gz")
	if err != nil {
		t.Fatalf("ArchiveList: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("list = %v, want 3 entries", list)
	}
	got, err := s.ArchiveRead("pkg.tar.gz", "sub/b.txt")
	if err != nil {
		t.Fatalf("ArchiveRead: %v", err)
	}
	if string(got) != "nested" {
		t.Errorf("ArchiveRead = %q", got)
	}
	n, err := s.ArchiveExtract("pkg.tar.gz", "out")
	if err != nil {
		t.Fatalf("ArchiveExtract: %v", err)
	}
	if n != 2 {
		t.Errorf("extracted = %d, want 2", n)
	}
	got, err = s.Read("out/sub/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "nested" {
		t.Errorf("extracted content = %q", got)
	}
}

func TestArchiveGzSingleFile(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "notes.txt.gz", makeGz(t, "gunzipped"))

	list, err := s.ArchiveList("notes.txt.gz")
	if err != nil {
		t.Fatalf("ArchiveList: %v", err)
	}
	if len(list) != 1 || list[0].Name != "notes.txt" {
		t.Fatalf("list = %v, want single entry notes.txt", list)
	}
	got, err := s.ArchiveRead("notes.txt.gz", "ignored")
	if err != nil {
		t.Fatalf("ArchiveRead: %v", err)
	}
	if string(got) != "gunzipped" {
		t.Errorf("ArchiveRead = %q", got)
	}
	n, err := s.ArchiveExtract("notes.txt.gz", "out")
	if err != nil {
		t.Fatalf("ArchiveExtract: %v", err)
	}
	if n != 1 {
		t.Errorf("extracted = %d, want 1", n)
	}
	got, err = s.Read("out/notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "gunzipped" {
		t.Errorf("extracted content = %q", got)
	}
}

func TestArchiveZipSlipRejected(t *testing.T) {
	s := newStore(t)
	outside := t.TempDir()
	writeStore(t, s, "evil.zip", makeZip(t, map[string]string{
		"../evil.txt": "pwned",
	}))

	if _, err := s.ArchiveList("evil.zip"); !errors.Is(err, ErrTraversal) {
		t.Errorf("ArchiveList err = %v, want ErrTraversal", err)
	}
	if _, err := s.ArchiveRead("evil.zip", "../evil.txt"); !errors.Is(err, ErrTraversal) {
		t.Errorf("ArchiveRead err = %v, want ErrTraversal", err)
	}
	if _, err := s.ArchiveExtract("evil.zip", "out"); !errors.Is(err, ErrTraversal) {
		t.Errorf("ArchiveExtract err = %v, want ErrTraversal", err)
	}
	// Nothing may have landed outside the store root.
	matches, _ := filepath.Glob(filepath.Join(outside, "evil.txt"))
	if len(matches) != 0 {
		t.Errorf("zip-slip wrote outside the root: %v", matches)
	}
	if _, err := os.Stat(filepath.Join(s.root, "out", "evil.txt")); err == nil {
		t.Error("zip-slip entry written inside out/")
	}
}

func TestArchiveTarSymlinkSkipped(t *testing.T) {
	s := newStore(t)
	outside := t.TempDir()
	writeStore(t, s, "link.tar.gz", makeTarGz(t, []struct {
		name     string
		content  string
		typeflag byte
	}{
		{name: "good.txt", content: "ok"},
		{name: "evil", content: outside, typeflag: tar.TypeSymlink},
	}))

	n, err := s.ArchiveExtract("link.tar.gz", "out")
	if err != nil {
		t.Fatalf("ArchiveExtract: %v", err)
	}
	if n != 1 {
		t.Errorf("extracted = %d files, want 1 (symlink skipped)", n)
	}
	if _, err := os.Stat(filepath.Join(s.root, "out", "evil")); err == nil {
		t.Error("symlink member was extracted")
	}
	// The regular file extracted fine.
	if _, err := os.Stat(filepath.Join(s.root, "out", "good.txt")); err != nil {
		t.Errorf("good.txt missing: %v", err)
	}
}

func TestArchiveGzSelfOverwriteRejected(t *testing.T) {
	s := newStore(t)
	// A gzip stream stored under a misleading .zip name: extracting into the
	// same directory must not overwrite the source archive.
	raw := makeGz(t, "gunzipped")
	writeStore(t, s, "foo.zip", raw)

	if _, err := s.ArchiveExtract("foo.zip", "."); err == nil {
		t.Error("ArchiveExtract gzip-as-.zip = nil error, want self-overwrite rejection")
	}
	// The source archive must be untouched (still the raw gzip bytes).
	got, err := s.Read("foo.zip")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Error("source archive was overwritten by extraction")
	}
	// No de-suffixed output file may have been written.
	if _, err := s.Read("foo"); err == nil {
		t.Error("extract wrote an output file despite self-overwrite rejection")
	}
}

func TestArchiveGzCaseInsensitiveSuffix(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "notes.GZ", makeGz(t, "uppercase"))

	list, err := s.ArchiveList("notes.GZ")
	if err != nil {
		t.Fatalf("ArchiveList: %v", err)
	}
	if len(list) != 1 || list[0].Name != "notes" {
		t.Fatalf("list = %v, want single entry notes (case-insensitive .gz strip)", list)
	}
	n, err := s.ArchiveExtract("notes.GZ", ".")
	if err != nil {
		t.Fatalf("ArchiveExtract: %v", err)
	}
	if n != 1 {
		t.Errorf("extracted = %d, want 1", n)
	}
	got, err := s.Read("notes")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "uppercase" {
		t.Errorf("extracted content = %q", got)
	}
}

func TestArchiveUnsupportedFormat(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "plain.txt", []byte("not an archive"))

	if _, err := s.ArchiveList("plain.txt"); err == nil {
		t.Error("ArchiveList on plain text = nil error, want error")
	}
	if _, err := s.ArchiveExtract("plain.txt", "out"); err == nil {
		t.Error("ArchiveExtract on plain text = nil error, want error")
	}
}

func TestArchiveRelValidation(t *testing.T) {
	bad := []string{
		"../evil.txt",
		"a/../../evil.txt",
		"/etc/passwd",
		"..",
		"a\\..\\..\\evil.txt",
	}
	for _, name := range bad {
		if _, err := archiveRel(name); !errors.Is(err, ErrTraversal) {
			t.Errorf("archiveRel(%q) = %v, want ErrTraversal", name, err)
		}
	}
	good := map[string]string{
		"a/b.txt":      "a/b.txt",
		"./a.txt":      "a.txt",
		"a\\b.txt":     "a/b.txt",
		"dir/":         "dir",
		"dir/sub/file": "dir/sub/file",
	}
	for in, want := range good {
		got, err := archiveRel(in)
		if err != nil {
			t.Errorf("archiveRel(%q) err = %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("archiveRel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestArchiveNoTraversalThroughBackslash covers the Windows-style zip-slip
// variant: "..\\..\\x" must be refused exactly like "../..//x".
func TestArchiveNoTraversalThroughBackslash(t *testing.T) {
	s := newStore(t)
	writeStore(t, s, "win.zip", makeZip(t, map[string]string{
		`..\..\evil.txt`: "pwned",
	}))
	if _, err := s.ArchiveList("win.zip"); !errors.Is(err, ErrTraversal) {
		t.Errorf("ArchiveList err = %v, want ErrTraversal", err)
	}
	if _, err := s.ArchiveExtract("win.zip", "out"); !errors.Is(err, ErrTraversal) {
		t.Errorf("ArchiveExtract err = %v, want ErrTraversal", err)
	}
}
