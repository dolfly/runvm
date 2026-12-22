// Archive support for the writable store: list the members of a zip, tar.gz
// or gz file, read one member's decompressed bytes, and extract the whole
// archive into a directory under the root.
//
// Every member path is validated before it is read or written. The rules are
// deliberately strict (no absolute paths, no "..", no backslashes or NUL
// bytes, no symlink/hardlink/device members), so a hostile archive can neither
// escape the resources root (zip-slip) nor replace a file through a symlink.
// The same cleanRel/inside discipline as Upload and Write is reused here, so
// the safety property lives in one place.
package resources

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ArchiveEntry describes one member of an archive, as surfaced to the
// console's two-column preview.
type ArchiveEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Dir  bool   `json:"dir,omitempty"`
}

// archiveFormat identifies how an archive file is decoded.
type archiveFormat int

const (
	formatZip archiveFormat = iota
	formatTarGz
	formatGz
)

// ArchiveList returns the members of the archive stored at name, in archive
// order. A plain gz yields one entry whose name is the archive base name with
// its .gz suffix removed.
func (s *Store) ArchiveList(name string) ([]ArchiveEntry, error) {
	full, format, err := s.openArchive(name)
	if err != nil {
		return nil, err
	}
	switch format {
	case formatZip:
		return s.listZip(full)
	case formatTarGz:
		return s.listTarGz(full)
	case formatGz:
		base := gzBase(name)
		if base == "" {
			return nil, fmt.Errorf("cannot derive an output name from %q", name)
		}
		n, err := s.gzSize(full)
		if err != nil {
			return nil, err
		}
		return []ArchiveEntry{{Name: base, Size: n}}, nil
	}
	return nil, fmt.Errorf("unsupported archive format")
}

// ArchiveRead returns the decompressed contents of one archive member. For a
// plain gz archive, entry is ignored (there is exactly one member). The read
// is capped at the store's per-file limit, so a decompression bomb cannot
// exhaust memory.
func (s *Store) ArchiveRead(name, entry string) ([]byte, error) {
	full, format, err := s.openArchive(name)
	if err != nil {
		return nil, err
	}
	switch format {
	case formatZip:
		rel, err := archiveRel(entry)
		if err != nil {
			return nil, err
		}
		return s.readZip(full, rel)
	case formatTarGz:
		rel, err := archiveRel(entry)
		if err != nil {
			return nil, err
		}
		return s.readTarGz(full, rel)
	case formatGz:
		return s.readGz(full)
	}
	return nil, fmt.Errorf("unsupported archive format")
}

// ArchiveExtract unpacks the archive stored at name into destDir (a directory
// path relative to the store root; "" means the root itself). It returns the
// number of regular files extracted. Symlink, hardlink and device members are
// skipped; every other member is validated before it is written.
func (s *Store) ArchiveExtract(name, destDir string) (int, error) {
	if destDir == "" {
		destDir = "."
	}
	dest, err := cleanRel(destDir)
	if err != nil {
		return 0, err
	}
	full, format, err := s.openArchive(name)
	if err != nil {
		return 0, err
	}
	switch format {
	case formatZip:
		return s.extractZip(full, dest)
	case formatTarGz:
		return s.extractTarGz(full, dest)
	case formatGz:
		return s.extractGz(name, full, dest)
	}
	return 0, fmt.Errorf("unsupported archive format")
}

// openArchive resolves an archive file inside the root and identifies its
// format from its magic bytes, never from the extension (which a client
// controls). zip is recognised by its "PK" signature; gzip by 0x1f 0x8b, and
// the .tar.gz/.tgz suffix alone decides between tar.gz and a bare gz member.
func (s *Store) openArchive(name string) (string, archiveFormat, error) {
	clean, err := cleanRel(name)
	if err != nil {
		return "", 0, err
	}
	full := filepath.Join(s.root, clean)
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", 0, err
	}
	if !s.inside(real) {
		return "", 0, fmt.Errorf("%w: %q resolves outside the resources root", ErrTraversal, name)
	}
	f, err := os.Open(real)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	var head [4]byte
	n, _ := io.ReadFull(f, head[:])
	switch {
	case n >= 4 && head[0] == 'P' && head[1] == 'K' && ((head[2] == 0x03 && head[3] == 0x04) ||
		(head[2] == 0x05 && head[3] == 0x06) || (head[2] == 0x07 && head[3] == 0x08)):
		return real, formatZip, nil
	case n >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		lower := strings.ToLower(clean)
		if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
			return real, formatTarGz, nil
		}
		return real, formatGz, nil
	default:
		return "", 0, fmt.Errorf("not a supported archive (zip, tar.gz or gz): %q", name)
	}
}

// archiveRel validates one archive member path: it normalises Windows-style
// separators, rejects NUL bytes and rejects anything that cleans to an
// absolute path or a ".." escape. It returns the slash-cleaned relative form.
func archiveRel(name string) (string, error) {
	if name == "" {
		return "", errors.New("archive has an empty entry name")
	}
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("%w: archive entry %q contains a NUL byte", ErrTraversal, name)
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("%w: archive entry %q escapes its directory", ErrTraversal, name)
	}
	return clean, nil
}

// gzBase derives the single output name of a bare gz archive: the archive base
// name with a case-insensitive .gz suffix removed. It returns "" when nothing
// usable is left.
func gzBase(name string) string {
	base := path.Base(filepath.ToSlash(name))
	if !strings.HasSuffix(strings.ToLower(base), ".gz") {
		return base
	}
	base = base[:len(base)-3]
	if base == "" || base == "." || base == ".." {
		return ""
	}
	return base
}

func (s *Store) listZip(full string) ([]ArchiveEntry, error) {
	zr, err := zip.OpenReader(full)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make([]ArchiveEntry, 0, len(zr.File))
	for _, f := range zr.File {
		rel, err := archiveRel(f.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, ArchiveEntry{
			Name: rel,
			Size: int64(f.UncompressedSize64),
			Dir:  f.FileInfo().IsDir(),
		})
	}
	return out, nil
}

func (s *Store) listTarGz(full string) ([]ArchiveEntry, error) {
	tr, closeFn, err := openTarGz(full)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	out := make([]ArchiveEntry, 0)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		rel, err := archiveRel(hdr.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, ArchiveEntry{Name: rel, Size: hdr.Size, Dir: hdr.Typeflag == tar.TypeDir})
	}
	return out, nil
}

func (s *Store) readZip(full, entry string) ([]byte, error) {
	zr, err := zip.OpenReader(full)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		rel, err := archiveRel(f.Name)
		if err != nil {
			return nil, err
		}
		if rel != entry {
			continue
		}
		if f.FileInfo().IsDir() {
			return nil, fmt.Errorf("archive member %q is a directory", entry)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return readCapped(rc, s.maxSize)
	}
	return nil, fmt.Errorf("archive member %q not found", entry)
}

func (s *Store) readTarGz(full, entry string) ([]byte, error) {
	tr, closeFn, err := openTarGz(full)
	if err != nil {
		return nil, err
	}
	defer closeFn()
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		rel, err := archiveRel(hdr.Name)
		if err != nil {
			return nil, err
		}
		if rel != entry {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			return nil, fmt.Errorf("archive member %q is a directory", entry)
		}
		return readCapped(tr, s.maxSize)
	}
	return nil, fmt.Errorf("archive member %q not found", entry)
}

func (s *Store) readGz(full string) ([]byte, error) {
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return readCapped(zr, s.maxSize)
}

func (s *Store) extractZip(full, dest string) (int, error) {
	zr, err := zip.OpenReader(full)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	count := 0
	for _, f := range zr.File {
		rel, err := archiveRel(f.Name)
		if err != nil {
			return count, err
		}
		if f.FileInfo().IsDir() {
			if err := s.Mkdir(filepath.Join(dest, rel)); err != nil {
				return count, err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return count, err
		}
		_, werr := s.extractFile(filepath.Join(dest, rel), rc)
		rc.Close()
		if werr != nil {
			return count, werr
		}
		count++
	}
	return count, nil
}

func (s *Store) extractTarGz(full, dest string) (int, error) {
	tr, closeFn, err := openTarGz(full)
	if err != nil {
		return 0, err
	}
	defer closeFn()
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		rel, err := archiveRel(hdr.Name)
		if err != nil {
			return count, err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := s.Mkdir(filepath.Join(dest, rel)); err != nil {
				return count, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if _, err := s.extractFile(filepath.Join(dest, rel), tr); err != nil {
				return count, err
			}
			count++
		default:
			// symlink, hardlink, fifo, char/block device, etc.: skipped. They
			// can escape the root and are never created by upload/write.
			continue
		}
	}
	return count, nil
}

func (s *Store) extractGz(name, full, dest string) (int, error) {
	base := gzBase(name)
	if base == "" {
		return 0, fmt.Errorf("cannot derive an output name from %q", name)
	}
	rel, err := archiveRel(base)
	if err != nil {
		return 0, err
	}
	// Refuse to overwrite the archive itself: a gzip stream stored under a
	// misleading name (foo.zip, foo.GZ) de-suffixes to a name that can collide
	// with the source when extracting into its own directory.
	cleanName, err := cleanRel(name)
	if err != nil {
		return 0, err
	}
	if filepath.Clean(filepath.Join(dest, rel)) == filepath.Clean(cleanName) {
		return 0, fmt.Errorf("archive output %q would overwrite the archive itself", filepath.ToSlash(filepath.Join(dest, rel)))
	}
	f, err := os.Open(full)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	if _, err := s.extractFile(filepath.Join(dest, rel), zr); err != nil {
		return 0, err
	}
	return 1, nil
}

// extractFile streams r into the store at rel, reusing the Upload discipline:
// a temp file in the destination directory, chmod, then an atomic rename, so
// a failed or oversized member never leaves a half-written file behind.
func (s *Store) extractFile(rel string, r io.Reader) (int64, error) {
	full, err := s.prepareWrite(rel)
	if err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), tempPrefix+"*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	n, err := io.Copy(tmp, io.LimitReader(r, s.maxSize+1))
	if err != nil {
		tmp.Close()
		return n, err
	}
	if n > s.maxSize {
		tmp.Close()
		return n, fmt.Errorf("%w: %d bytes exceeds limit %d bytes", ErrTooLarge, n, s.maxSize)
	}
	if err := tmp.Close(); err != nil {
		return n, err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return n, err
	}
	if err := os.Rename(tmpName, full); err != nil {
		return n, err
	}
	return n, nil
}

// gzSize returns the decompressed size of a bare gz member, capped at the
// per-file limit so a decompression bomb cannot tie up a list call.
func (s *Store) gzSize(full string) (int64, error) {
	f, err := os.Open(full)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	return io.Copy(io.Discard, io.LimitReader(zr, s.maxSize+1))
}

// openTarGz opens full as a gzip stream and returns a tar.Reader plus a close
// function that releases both the gzip reader and the underlying file.
func openTarGz(full string) (*tar.Reader, func(), error) {
	f, err := os.Open(full)
	if err != nil {
		return nil, nil, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	closeFn := func() {
		zr.Close()
		f.Close()
	}
	return tar.NewReader(zr), closeFn, nil
}

// readCapped reads an archive member, refusing anything over the per-file
// limit. It keeps memory bounded no matter how large the declared member is.
func readCapped(r io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%w: archive member exceeds limit %d bytes", ErrTooLarge, max)
	}
	return data, nil
}
