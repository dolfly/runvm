package document

import (
	"bytes"
	"encoding/xml"
	"html"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

// The DrawingML namespace, used to recognise a:p / a:t text paragraphs inside
// slide XML without depending on the prefix the producer chose.
const drawingNS = "http://schemas.openxmlformats.org/drawingml/2006/main"

const slidesDir = "ppt/slides/"

func isA(name xml.Name, local string) bool {
	return name.Space == drawingNS && name.Local == local
}

// pptxPreview renders every slide's text as an HTML fragment: one <section>
// per slide, each with its a:p paragraphs. Slides are preview-only (no edit).
func pptxPreview(data []byte) (string, error) {
	parts, err := listParts(data, slidesDir, ".xml")
	if err != nil {
		return "", err
	}
	sort.Slice(parts, func(i, j int) bool { return slideNum(parts[i]) < slideNum(parts[j]) })
	if len(parts) > MaxSlides {
		parts = parts[:MaxSlides]
	}
	var b strings.Builder
	for i, name := range parts {
		part, err := readPart(data, name)
		if err != nil {
			return "", err
		}
		b.WriteString(`<section class="slide">`)
		b.WriteString(`<h3>` + html.EscapeString("Slide "+strconv.Itoa(i+1)) + `</h3>`)
		for _, p := range extractDrawingParas(part) {
			b.WriteString(`<p>` + html.EscapeString(p) + `</p>`)
		}
		b.WriteString(`</section>`)
	}
	return b.String(), nil
}

func slideNum(name string) int {
	base := strings.TrimSuffix(path.Base(name), ".xml")
	n, _ := strconv.Atoi(strings.TrimPrefix(base, "slide"))
	return n
}

// extractDrawingParas returns the concatenated text of each a:p paragraph in a
// slide, in document order.
func extractDrawingParas(part []byte) []string {
	dec := xml.NewDecoder(bytes.NewReader(part))
	var paras []string
	var cur *strings.Builder
	inP, inT := false, false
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
			if isA(t.Name, "p") {
				inP = true
				cur = &strings.Builder{}
			} else if inP && isA(t.Name, "t") {
				inT = true
			}
		case xml.EndElement:
			if isA(t.Name, "p") {
				paras = append(paras, cur.String())
				inP = false
				cur = nil
			} else if isA(t.Name, "t") {
				inT = false
			}
		case xml.CharData:
			if inP && inT {
				cur.Write(t)
			}
		}
	}
	return paras
}
