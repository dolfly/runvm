package document

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

const (
	testWML = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	testSML = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	testAML = "http://schemas.openxmlformats.org/drawingml/2006/main"
)

func zipBytes(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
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

// docxFixture builds a minimal docx whose word/document.xml has the given
// paragraphs (plain text), optionally preceded by a table to exercise the
// "non-paragraph content is preserved" path.
func docxFixture(t *testing.T, paragraphs []string) []byte {
	t.Helper()
	var body strings.Builder
	body.WriteString(`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>table cell</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`)
	for _, p := range paragraphs {
		body.WriteString(`<w:p><w:pPr><w:jc w:val="center"/></w:pPr><w:r><w:t>`)
		body.WriteString(xmlEscape(p))
		body.WriteString(`</w:t></w:r></w:p>`)
	}
	doc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="` + testWML + `"><w:body>` + body.String() + `</w:body></w:document>`
	return zipBytes(t, map[string]string{"word/document.xml": doc})
}

func TestKindFromName(t *testing.T) {
	cases := []struct {
		name string
		want Kind
		ok   bool
	}{
		{"report.docx", KindDocx, true},
		{"Sheet.XLSX", KindXlsx, true},
		{"deck.pptx", KindPptx, true},
		{"manual.PDF", KindPdf, true},
		{"a/b/c.docx", KindDocx, true},
		{"note.txt", "", false},
		{"archive.zip", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := KindFromName(c.name)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("KindFromName(%q) = %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestDocxPreviewAndParagraphs(t *testing.T) {
	data := docxFixture(t, []string{"First line", "Second with <angle> & ampersand", "tab\there"})

	got, err := Preview(KindDocx, data)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	for _, want := range []string{"First line", "Second with &lt;angle&gt; &amp; ampersand"} {
		if !strings.Contains(got, want) {
			t.Errorf("preview %q missing %q", got, want)
		}
	}

	paras, err := DocxParagraphs(data)
	if err != nil {
		t.Fatalf("DocxParagraphs: %v", err)
	}
	// The fixture prepends one table paragraph, so the editable list starts
	// with "table cell".
	want := append([]string{"table cell"}, "First line", "Second with <angle> & ampersand", "tab\there")
	if len(paras) != len(want) {
		t.Fatalf("paragraph count = %d, want %d", len(paras), len(want))
	}
	for i := range want {
		if paras[i] != want[i] {
			t.Errorf("paras[%d] = %q, want %q", i, paras[i], want[i])
		}
	}
}

func TestDocxWriteRoundTrip(t *testing.T) {
	data := docxFixture(t, []string{"one", "two", "three"})
	paras, err := DocxParagraphs(data)
	if err != nil {
		t.Fatal(err)
	}
	// Edit paragraph 1 (the table cell) and paragraph 2.
	paras[1] = "edited one"
	paras[2] = "tab\tinjected"

	rewritten, err := DocxWriteParagraphs(data, paras)
	if err != nil {
		t.Fatalf("DocxWriteParagraphs: %v", err)
	}
	// The result must still be a valid ZIP with the document part.
	part, err := readPart(rewritten, documentPart)
	if err != nil {
		t.Fatalf("readPart after write: %v", err)
	}
	if !bytes.Contains(part, []byte("edited one")) {
		t.Errorf("rewritten document.xml missing edited text:\n%s", part)
	}
	if !bytes.Contains(part, []byte("table cell")) {
		t.Errorf("table paragraph text was lost:\n%s", part)
	}
	if !bytes.Contains(part, []byte(`w:val="center"`)) && !bytes.Contains(part, []byte(`val="center"`)) {
		t.Errorf("paragraph property w:jc lost:\n%s", part)
	}

	// Re-parsing the rewritten document must yield the edited paragraphs.
	got, err := DocxParagraphs(rewritten)
	if err != nil {
		t.Fatalf("DocxParagraphs after write: %v", err)
	}
	if strings.Join(got, "|") != strings.Join(paras, "|") {
		t.Errorf("round-trip = %q, want %q", got, paras)
	}
}

func TestDocxWriteCountMismatch(t *testing.T) {
	data := docxFixture(t, []string{"one", "two"})
	if _, err := DocxWriteParagraphs(data, []string{"only one"}); err == nil {
		t.Error("expected error on paragraph count mismatch, got nil")
	}
}

func TestDocxTooLarge(t *testing.T) {
	big := make([]byte, MaxDocSize+1)
	if _, err := Preview(KindDocx, big); err == nil {
		t.Error("expected ErrTooLarge for oversized document, got nil")
	}
}

// TestDocxWriteSingleDeclaration is the regression for the QA defect B9/B14:
// the fixture carries a real XML declaration (as Word/python-docx output
// does), and a rewrite must not emit a second declaration. A second save over
// the rewritten document must also succeed.
func TestDocxWriteSingleDeclaration(t *testing.T) {
	data := docxFixture(t, []string{"one", "two"})
	paras, err := DocxParagraphs(data)
	if err != nil {
		t.Fatal(err)
	}
	paras[0] = "edited"

	first, err := DocxWriteParagraphs(data, paras)
	if err != nil {
		t.Fatalf("first write: %v", err)
	}
	part, err := readPart(first, documentPart)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(part, []byte("<?xml")); n != 1 {
		t.Fatalf("document.xml has %d XML declarations, want exactly 1:\n%s", n, part)
	}

	// A second save over the already-saved document must not fail.
	second, err := DocxWriteParagraphs(first, paras)
	if err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := DocxParagraphs(second)
	if err != nil {
		t.Fatalf("reparse after second write: %v", err)
	}
	if strings.Join(got, "|") != strings.Join(paras, "|") {
		t.Errorf("round-trip = %q, want %q", got, paras)
	}
}

func xlsxFixture(t *testing.T) []byte {
	t.Helper()
	sst := `<sst xmlns="` + testSML + `"><si><t>hello</t></si><si><t>world</t></si></sst>`
	sheet := `<worksheet xmlns="` + testSML + `"><sheetData>` +
		`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>42</v></c><c r="C1" t="b"><v>1</v></c><c r="D1" t="s"><v>1</v></c></row>` +
		`<row r="2"><c r="A2" t="inlineStr"><is><t>inline</t></is></c><c r="B2" t="str"><f>SUM(B1)</f><v>42</v></c></row>` +
		`</sheetData></worksheet>`
	return zipBytes(t, map[string]string{
		"xl/sharedStrings.xml":     sst,
		"xl/worksheets/sheet1.xml": sheet,
		"xl/workbook.xml":          `<workbook xmlns="` + testSML + `"/>`,
		"[Content_Types].xml":      `<Types/>`,
	})
}

func TestXlsxGridAndPreview(t *testing.T) {
	data := xlsxFixture(t)

	grid, err := XlsxGrid(data)
	if err != nil {
		t.Fatalf("XlsxGrid: %v", err)
	}
	// Rows: r=1 and r=2 → 2 rows; cols A..D → 4 cols.
	if len(grid) != 2 || len(grid[0]) != 4 {
		t.Fatalf("grid shape = %dx%d, want 2x4", len(grid), len(grid[0]))
	}
	want := [][]string{
		{"hello", "42", "1", "world"},
		{"inline", "42", "", ""},
	}
	for r := range want {
		for c := range want[r] {
			if grid[r][c] != want[r][c] {
				t.Errorf("grid[%d][%d] = %q, want %q", r, c, grid[r][c], want[r][c])
			}
		}
	}

	html, err := Preview(KindXlsx, data)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	for _, w := range []string{"hello", "world", "42", "inline"} {
		if !strings.Contains(html, w) {
			t.Errorf("xlsx preview missing %q", w)
		}
	}
}

func TestXlsxWriteRoundTrip(t *testing.T) {
	data := xlsxFixture(t)
	grid, err := XlsxGrid(data)
	if err != nil {
		t.Fatal(err)
	}
	grid[0][0] = "edited" // shared string cell → changed → inline string
	grid[0][1] = "99"     // numeric cell → stays numeric
	grid[0][2] = "0"      // bool cell → changed → re-derived (numeric)
	grid[1][1] = "42"     // formula cell unchanged → formula preserved

	rewritten, err := XlsxWriteGrid(data, grid)
	if err != nil {
		t.Fatalf("XlsxWriteGrid: %v", err)
	}
	got, err := XlsxGrid(rewritten)
	if err != nil {
		t.Fatalf("XlsxGrid after write: %v", err)
	}
	if got[0][0] != "edited" || got[0][1] != "99" || got[0][2] != "0" {
		t.Errorf("edited values = %v", got)
	}

	// Formula must survive for the unchanged cell.
	part, _ := readPart(rewritten, "xl/worksheets/sheet1.xml")
	if !bytes.Contains(part, []byte("<f>SUM(B1)</f>")) {
		t.Errorf("formula was lost:\n%s", part)
	}
	// The edited shared-string cell must be an inline string.
	if !bytes.Contains(part, []byte("inlineStr")) || !bytes.Contains(part, []byte("edited")) {
		t.Errorf("edited cell not written as inline string:\n%s", part)
	}
}

// TestXlsxFormulaEmptyCache is the regression for QA defect C9/C14: a formula
// cell with an empty cached value (openpyxl/pandas don't write one) must
// survive an unchanged save, and the preview must show the formula text.
func TestXlsxFormulaEmptyCache(t *testing.T) {
	sheet := `<worksheet xmlns="` + testSML + `"><sheetData>` +
		`<row r="1"><c r="B1"><v>2</v></c><c r="C1"><v>3</v></c></row>` +
		`<row r="2"><c r="D2"><f>B1*C1</f><v></v></c></row>` +
		`</sheetData></worksheet>`
	data := zipBytes(t, map[string]string{
		"xl/worksheets/sheet1.xml": sheet,
	})

	// Preview shows the formula for the empty-cache cell.
	h, err := Preview(KindXlsx, data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h, "=B1*C1") {
		t.Errorf("preview missing formula text: %s", h)
	}

	// Grid has the empty-cache cell as "" (so an unchanged save round-trips).
	grid, err := XlsxGrid(data)
	if err != nil {
		t.Fatal(err)
	}
	if grid[1][3] != "" {
		t.Fatalf("grid[1][3] = %q, want empty", grid[1][3])
	}

	// Unchanged save must keep the formula cell.
	rewritten, err := XlsxWriteGrid(data, grid)
	if err != nil {
		t.Fatalf("XlsxWriteGrid: %v", err)
	}
	part, _ := readPart(rewritten, "xl/worksheets/sheet1.xml")
	if !bytes.Contains(part, []byte("<f>B1*C1</f>")) {
		t.Errorf("empty-cache formula lost after unchanged save:\n%s", part)
	}
	if !bytes.Contains(part, []byte(`r="D2"`)) {
		t.Errorf("formula cell D2 disappeared:\n%s", part)
	}
}

func pptxFixture(t *testing.T) []byte {
	t.Helper()
	return zipBytes(t, map[string]string{
		"ppt/slides/slide1.xml": `<p:sld xmlns:a="` + testAML + `"><a:p><a:r><a:t>First slide text</a:t></a:r></a:p></p:sld>`,
		"ppt/slides/slide2.xml": `<p:sld xmlns:a="` + testAML + `"><a:p><a:r><a:t>Second &amp; slide</a:t></a:r></a:p></p:sld>`,
	})
}

func TestPptxPreview(t *testing.T) {
	html, err := Preview(KindPptx, pptxFixture(t))
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if !strings.Contains(html, "First slide text") {
		t.Errorf("pptx preview missing slide 1: %s", html)
	}
	if !strings.Contains(html, "Second &amp; slide") {
		t.Errorf("pptx preview missing escaped slide 2: %s", html)
	}
	if !strings.Contains(html, "Slide 1") || !strings.Contains(html, "Slide 2") {
		t.Errorf("pptx preview missing slide headings: %s", html)
	}
}

func TestPdfPreviewRejected(t *testing.T) {
	if _, err := Preview(KindPdf, []byte("%PDF-1.4 x")); err == nil {
		t.Error("expected error for server-side pdf conversion, got nil")
	}
}

func TestUnsupportedPreview(t *testing.T) {
	if _, err := Preview("", []byte("x")); err == nil {
		t.Error("expected ErrUnsupported, got nil")
	}
}
