// Package document implements read-only preview and lightweight edit of the
// four office-document kinds the runvm console shows in its file browser:
// docx, xlsx and pptx (Office Open XML) plus pdf.
//
// The three OOXML kinds are ZIP containers of XML parts, so preview parses the
// parts directly with archive/zip + encoding/xml — no external conversion
// library. docx and xlsx additionally support lightweight edit (paragraph
// text / cell grid) that rewrites the package in place; pptx and pdf are
// preview-only.
//
// Every entry point enforces a document size cap and a per-part decompression
// cap, so a large or hostile file (a 10 MiB docx can decompress to hundreds of
// MiB of XML) cannot tie up the console handler. This package never touches
// the filesystem: the console reads the bytes from the resource store and
// passes them in, so path safety lives with the store's existing cleanRel
// discipline rather than being re-derived here.
package document

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// Kind identifies a supported document kind.
type Kind string

const (
	KindDocx Kind = "docx"
	KindXlsx Kind = "xlsx"
	KindPptx Kind = "pptx"
	KindPdf  Kind = "pdf"
)

// MaxDocSize caps the compressed size of a document accepted for preview or
// edit. MaxPartSize caps a single decompressed XML part. A zip bomb can turn
// a 10 MiB file into hundreds of MiB of XML, so both caps are enforced before
// any part is fully read into memory.
const (
	MaxDocSize  = 10 << 20
	MaxPartSize = 32 << 20
)

// MaxParagraphs bounds the number of paragraphs a docx preview/edit will
// process, and MaxSheetCells bounds the cells of an xlsx grid. They keep a
// pathological-but-in-limits file from producing a runaway HTML string or an
// unbounded edit grid.
const (
	MaxParagraphs = 20000
	MaxSheetCells = 50000
	MaxSlides     = 200
)

var (
	// ErrTooLarge reports a document over a size/part/cell limit.
	ErrTooLarge = errors.New("document exceeds the size limit")
	// ErrUnsupported reports an extension that is not one of the four kinds.
	ErrUnsupported = errors.New("unsupported document kind")
)

// KindFromName maps a filename (or slash path) to its kind by extension.
func KindFromName(name string) (Kind, bool) {
	switch strings.ToLower(path.Ext(name)) {
	case ".docx":
		return KindDocx, true
	case ".xlsx":
		return KindXlsx, true
	case ".pptx":
		return KindPptx, true
	case ".pdf":
		return KindPdf, true
	}
	return "", false
}

// Editable reports whether the kind supports the lightweight edit endpoints.
func (k Kind) Editable() bool { return k == KindDocx || k == KindXlsx }

// Preview converts data to an HTML fragment (no <html>/<body>) for the given
// kind. pdf is not converted server-side — the console embeds the raw bytes in
// the browser's own viewer — so Preview rejects it with a clear error.
func Preview(kind Kind, data []byte) (string, error) {
	switch kind {
	case KindDocx:
		return docxPreview(data)
	case KindXlsx:
		return xlsxPreview(data)
	case KindPptx:
		return pptxPreview(data)
	case KindPdf:
		return "", fmt.Errorf("pdf is embedded client-side, not converted server-side")
	default:
		return "", ErrUnsupported
	}
}

// readPart returns the decompressed contents of one ZIP part, capped at
// MaxPartSize. OOXML part names may carry a leading "/" or "./", so the lookup
// compares the cleaned relative form.
func readPart(data []byte, name string) ([]byte, error) {
	if len(data) > MaxDocSize {
		return nil, ErrTooLarge
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if !partEq(f.Name, name) {
			continue
		}
		if f.FileInfo().IsDir() {
			return nil, fmt.Errorf("document part %q is a directory", name)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return readCapped(rc, MaxPartSize)
	}
	return nil, fmt.Errorf("document part %q not found", name)
}

// listParts returns the cleaned names of every ZIP part matching a prefix and
// suffix (for enumerating slides and worksheets).
func listParts(data []byte, prefix, suffix string) ([]string, error) {
	if len(data) > MaxDocSize {
		return nil, ErrTooLarge
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range zr.File {
		n := cleanPart(f.Name)
		if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) {
			out = append(out, n)
		}
	}
	return out, nil
}

// replaceZipPart returns a copy of the original ZIP with one part's contents
// replaced. Everything else — headers, compression, ordering — is preserved so
// the package's other parts (styles, rels, media) survive an edit untouched.
func replaceZipPart(original []byte, name string, content []byte) ([]byte, error) {
	if len(original) > MaxDocSize {
		return nil, ErrTooLarge
	}
	zr, err := zip.NewReader(bytes.NewReader(original), int64(len(original)))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	replaced := false
	for _, f := range zr.File {
		hdr := f.FileHeader
		w, err := zw.CreateHeader(&hdr)
		if err != nil {
			return nil, err
		}
		if partEq(f.Name, name) {
			if _, err := w.Write(content); err != nil {
				return nil, err
			}
			replaced = true
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		_, copyErr := io.Copy(w, rc)
		rc.Close()
		if copyErr != nil {
			return nil, copyErr
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if !replaced {
		return nil, fmt.Errorf("document part %q not found", name)
	}
	return buf.Bytes(), nil
}

func partEq(a, b string) bool { return cleanPart(a) == cleanPart(b) }

func cleanPart(p string) string {
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	return path.Clean(p)
}

func readCapped(r io.Reader, max int64) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > max {
		return nil, fmt.Errorf("%w: part exceeds %d bytes", ErrTooLarge, max)
	}
	return out, nil
}

// xmlEscape escapes a plain string for inclusion as XML character data.
func xmlEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
