package document

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

// The SpreadsheetML namespace, used to recognise x: elements without depending
// on the prefix the producer chose.
const smlNS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"

const (
	sharedStringsPart = "xl/sharedStrings.xml"
	sheetDir          = "xl/worksheets/"
)

func isS(name xml.Name, local string) bool {
	return name.Space == smlNS && name.Local == local
}

// xlsxCell is one parsed cell of the first worksheet. v is the display value;
// t is the original type hint used to preserve numeric/bool/error cells on
// write-back; f is a formula to preserve for unchanged cells.
type xlsxCell struct {
	row, col int
	t        string
	v        string
	f        string
}

// xlsxPreview converts the first worksheet to an HTML <table>. Formula cells
// with an empty cached value display their formula as "=FORMULA" so they are
// not shown as blank.
func xlsxPreview(data []byte) (string, error) {
	cells, err := firstSheetCells(data)
	if err != nil {
		return "", err
	}
	if len(cells) == 0 {
		return "", nil
	}
	maxRow, maxCol := 0, 0
	for _, c := range cells {
		if c.row > maxRow {
			maxRow = c.row
		}
		if c.col > maxCol {
			maxCol = c.col
		}
	}
	if (maxRow+1)*(maxCol+1) > MaxSheetCells {
		return "", fmt.Errorf("%w: sheet is %dx%d (> %d cells)", ErrTooLarge, maxRow+1, maxCol+1, MaxSheetCells)
	}
	disp := make([][]string, maxRow+1)
	for r := range disp {
		disp[r] = make([]string, maxCol+1)
	}
	for _, c := range cells {
		v := c.v
		if v == "" && c.f != "" {
			v = "=" + c.f
		}
		disp[c.row][c.col] = v
	}
	var b strings.Builder
	b.WriteString(`<table class="doc-table">`)
	for _, row := range disp {
		b.WriteString("<tr>")
		for _, v := range row {
			b.WriteString("<td>")
			b.WriteString(html.EscapeString(v))
			b.WriteString("</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</table>")
	return b.String(), nil
}

// XlsxGrid returns the first worksheet as a rectangular grid of display
// strings (empty cells are ""). It is the edit payload for the console.
func XlsxGrid(data []byte) ([][]string, error) {
	return xlsxGrid(data)
}

// XlsxWriteGrid writes grid back into the first worksheet. It re-reads the
// original sheet so unchanged cells keep their original type (number, bool,
// error) and formula; changed and new cells are re-derived (numbers stay
// numeric, everything else becomes an inline string).
func XlsxWriteGrid(original []byte, grid [][]string) ([]byte, error) {
	name, err := firstSheet(original)
	if err != nil {
		return nil, err
	}
	part, err := readPart(original, name)
	if err != nil {
		return nil, err
	}
	orig, err := parseSheet(part, nil)
	if err != nil {
		return nil, err
	}
	byPos := make(map[[2]int]xlsxCell, len(orig))
	for _, c := range orig {
		byPos[[2]int{c.row, c.col}] = c
	}
	newPart := []byte(buildSheetXML(grid, byPos))
	return replaceZipPart(original, name, newPart)
}

// xlsxGrid reads the first worksheet into a rectangular grid of display
// values (empty cells and empty-cache formula cells are "").
func xlsxGrid(data []byte) ([][]string, error) {
	cells, err := firstSheetCells(data)
	if err != nil {
		return nil, err
	}
	if len(cells) == 0 {
		return [][]string{}, nil
	}
	maxRow, maxCol := 0, 0
	for _, c := range cells {
		if c.row > maxRow {
			maxRow = c.row
		}
		if c.col > maxCol {
			maxCol = c.col
		}
	}
	if (maxRow+1)*(maxCol+1) > MaxSheetCells {
		return nil, fmt.Errorf("%w: sheet is %dx%d (> %d cells)", ErrTooLarge, maxRow+1, maxCol+1, MaxSheetCells)
	}
	grid := make([][]string, maxRow+1)
	for r := range grid {
		grid[r] = make([]string, maxCol+1)
	}
	for _, c := range cells {
		grid[c.row][c.col] = c.v
	}
	return grid, nil
}

// firstSheetCells parses the first worksheet into its cells, resolving shared
// strings along the way.
func firstSheetCells(data []byte) ([]xlsxCell, error) {
	name, err := firstSheet(data)
	if err != nil {
		return nil, err
	}
	part, err := readPart(data, name)
	if err != nil {
		return nil, err
	}
	shared, err := readSharedStrings(data)
	if err != nil {
		return nil, err
	}
	return parseSheet(part, shared)
}

// firstSheet returns the part name of the first worksheet: sheet1.xml when it
// exists, otherwise the numerically-first sheet.
func firstSheet(data []byte) (string, error) {
	parts, err := listParts(data, sheetDir, ".xml")
	if err != nil {
		return "", err
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("document has no worksheets")
	}
	sort.Slice(parts, func(i, j int) bool {
		return sheetNum(parts[i]) < sheetNum(parts[j])
	})
	return parts[0], nil
}

func sheetNum(name string) int {
	base := strings.TrimSuffix(path.Base(name), ".xml")
	n, _ := strconv.Atoi(strings.TrimPrefix(base, "sheet"))
	return n
}

// readSharedStrings returns the shared string table (empty when the part is
// absent, which is valid).
func readSharedStrings(data []byte) ([]string, error) {
	part, err := readPart(data, sharedStringsPart)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return nil, nil
		}
		return nil, err
	}
	return parseSharedStrings(part), nil
}

func parseSharedStrings(part []byte) []string {
	dec := xml.NewDecoder(bytes.NewReader(part))
	var out []string
	var cur *strings.Builder
	inT := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if isS(t.Name, "si") {
				cur = &strings.Builder{}
			} else if cur != nil && isS(t.Name, "t") {
				inT = true
			}
		case xml.EndElement:
			if isS(t.Name, "si") {
				out = append(out, cur.String())
				cur = nil
			} else if isS(t.Name, "t") {
				inT = false
			}
		case xml.CharData:
			if inT && cur != nil {
				cur.Write(t)
			}
		}
	}
	return out
}

// parseSheet parses a worksheet's sheetData into cells. shared is used to
// resolve t="s" cells; nil means "no shared strings" (cells then display "").
func parseSheet(part []byte, shared []string) ([]xlsxCell, error) {
	dec := xml.NewDecoder(bytes.NewReader(part))
	var cells []xlsxCell
	rowIdx := -1
	nextCol := 0
	var cur *xlsxCell
	var sb strings.Builder
	inV, inF, inIs := false, false, false

	flush := func() {
		if cur == nil {
			return
		}
		switch cur.t {
		case "s":
			idx, _ := strconv.Atoi(strings.TrimSpace(cur.v))
			if idx >= 0 && idx < len(shared) {
				cur.v = shared[idx]
			} else {
				cur.v = ""
			}
		case "inlineStr":
			// v already captured from <is>.
		}
		cells = append(cells, *cur)
		cur = nil
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case isS(t.Name, "row"):
				rowIdx++
				if r := attr(t, "r"); r != "" {
					if n, err := strconv.Atoi(r); err == nil {
						rowIdx = n - 1
					}
				}
				nextCol = 0
			case isS(t.Name, "c"):
				cur = &xlsxCell{row: rowIdx, t: attr(t, "t")}
				if ref := attr(t, "r"); ref != "" {
					cur.row = rowFromRef(ref)
					cur.col = colFromRef(ref)
				} else {
					cur.col = nextCol
				}
				nextCol = cur.col + 1
			case isS(t.Name, "v"):
				inV, sb = true, strings.Builder{}
			case isS(t.Name, "f"):
				inF, sb = true, strings.Builder{}
			case isS(t.Name, "is"):
				inIs, sb = true, strings.Builder{}
			}
		case xml.EndElement:
			switch {
			case isS(t.Name, "c"):
				flush()
			case isS(t.Name, "v"):
				if cur != nil {
					cur.v = sb.String()
				}
				inV = false
			case isS(t.Name, "f"):
				if cur != nil {
					cur.f = sb.String()
				}
				inF = false
			case isS(t.Name, "is"):
				if cur != nil {
					cur.v = sb.String()
				}
				inIs = false
			}
		case xml.CharData:
			if inV || inF || inIs {
				sb.Write(t)
			}
		}
	}
	return cells, nil
}

// buildSheetXML serialises a grid back into worksheet XML. The original cell
// types/formulas are consulted by position so untouched cells keep their
// type; changed cells are re-derived.
func buildSheetXML(grid [][]string, orig map[[2]int]xlsxCell) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="` + smlNS + `"><sheetData>`)
	for r, row := range grid {
		b.WriteString(`<row r="` + strconv.Itoa(r+1) + `">`)
		for c, v := range row {
			o := orig[[2]int{r, c}]
			// Skip only genuinely empty cells. A formula cell with an empty
			// cached value (openpyxl/pandas don't write one) still has a
			// formula to preserve, so it must be emitted.
			if v == "" && o.f == "" {
				continue
			}
			ref := colRef(c) + strconv.Itoa(r+1)
			emitCell(&b, ref, v, o)
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return b.String()
}

func emitCell(b *strings.Builder, ref, v string, o xlsxCell) {
	// Unchanged cell: preserve the original type and (for formula cells) the
	// formula.
	if o.v == v {
		if o.f != "" {
			tAttr := ""
			if o.t != "" && o.t != "n" {
				tAttr = ` t="` + o.t + `"`
			}
			b.WriteString(`<c r="` + ref + `"` + tAttr + `><f>` + xmlEscape(o.f) + `</f><v>` + xmlEscape(v) + `</v></c>`)
			return
		}
		switch o.t {
		case "b":
			b.WriteString(`<c r="` + ref + `" t="b"><v>` + xmlEscape(v) + `</v></c>`)
			return
		case "e":
			b.WriteString(`<c r="` + ref + `" t="e"><v>` + xmlEscape(v) + `</v></c>`)
			return
		case "n", "":
			b.WriteString(`<c r="` + ref + `"><v>` + xmlEscape(v) + `</v></c>`)
			return
		default: // s, str, inlineStr → inline string
			emitInlineStr(b, ref, v)
			return
		}
	}
	// Changed or new cell: numbers stay numeric, everything else inline string.
	if isNumber(v) {
		b.WriteString(`<c r="` + ref + `"><v>` + xmlEscape(v) + `</v></c>`)
		return
	}
	emitInlineStr(b, ref, v)
}

func emitInlineStr(b *strings.Builder, ref, v string) {
	b.WriteString(`<c r="` + ref + `" t="inlineStr"><is><t xml:space="preserve">` + xmlEscape(v) + `</t></is></c>`)
}

func isNumber(v string) bool {
	if v == "" {
		return false
	}
	_, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	return err == nil
}

func attr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func colFromRef(ref string) int {
	col := 0
	for _, r := range ref {
		switch {
		case r >= 'A' && r <= 'Z':
			col = col*26 + int(r-'A') + 1
		case r >= 'a' && r <= 'z':
			col = col*26 + int(r-'a') + 1
		default:
			return col - 1
		}
	}
	return col - 1
}

func rowFromRef(ref string) int {
	i := 0
	for i < len(ref) && (ref[i] < '0' || ref[i] > '9') {
		i++
	}
	if i >= len(ref) {
		return 0
	}
	n, _ := strconv.Atoi(ref[i:])
	return n - 1
}

func colRef(col int) string {
	s := ""
	col++
	for col > 0 {
		col--
		s = string(rune('A'+col%26)) + s
		col /= 26
	}
	return s
}
