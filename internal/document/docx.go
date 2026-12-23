package document

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"strings"
)

// The WordprocessingML namespace, used to recognise w:p/w:r/w:t and friends
// without depending on the prefix the producer chose.
const wmlNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"

const documentPart = "word/document.xml"

// inline is one rendered piece of a paragraph: a text run (with its
// formatting), a tab, or a line break.
type inline struct {
	text      string
	tab       bool
	br        bool
	bold      bool
	italic    bool
	underline bool
}

// para is one w:p element, flattened to its display inlines.
type para struct {
	inlines []inline
}

func isW(name xml.Name, local string) bool {
	return name.Space == wmlNS && name.Local == local
}

// docxPreview converts word/document.xml to an HTML fragment: one <p> per
// paragraph, with basic run formatting (bold/italic/underline) and line
// breaks preserved. Tables, images, headers and other non-paragraph content
// are not rendered — this is a text-fidelity preview, not a WYSIWYG export.
func docxPreview(data []byte) (string, error) {
	part, err := readPart(data, documentPart)
	if err != nil {
		return "", err
	}
	paras, err := parseDocxParas(part)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range paras {
		b.WriteString("<p>")
		for _, in := range p.inlines {
			switch {
			case in.br:
				b.WriteString("<br>")
			case in.tab:
				b.WriteString("&emsp;")
			default:
				s := html.EscapeString(in.text)
				if in.bold {
					s = "<strong>" + s + "</strong>"
				}
				if in.italic {
					s = "<em>" + s + "</em>"
				}
				if in.underline {
					s = "<u>" + s + "</u>"
				}
				b.WriteString(s)
			}
		}
		b.WriteString("</p>")
	}
	return b.String(), nil
}

// DocxParagraphs extracts one editable string per w:p element (in document
// order, at any depth — including paragraphs inside tables). Tabs become \t;
// line breaks are collapsed to a space, because "one paragraph = one line" is
// the edit model and a break has no unambiguous representation there.
func DocxParagraphs(data []byte) ([]string, error) {
	part, err := readPart(data, documentPart)
	if err != nil {
		return nil, err
	}
	paras, err := parseDocxParas(part)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(paras))
	for i, p := range paras {
		var sb strings.Builder
		for _, in := range p.inlines {
			switch {
			case in.br:
				sb.WriteByte(' ')
			case in.tab:
				sb.WriteByte('\t')
			default:
				sb.WriteString(in.text)
			}
		}
		out[i] = sb.String()
	}
	return out, nil
}

// DocxWriteParagraphs rewrites word/document.xml so each w:p carries a single
// run with the supplied text, then repacks the ZIP. Paragraph properties
// (w:pPr) and every non-run block (tables, headers, hyperlinks, ...) are
// preserved verbatim; run-level formatting is dropped — the boundary of
// "lightweight paragraph editing".
func DocxWriteParagraphs(original []byte, paragraphs []string) ([]byte, error) {
	part, err := readPart(original, documentPart)
	if err != nil {
		return nil, err
	}
	newPart, err := rewriteDocxParas(part, paragraphs)
	if err != nil {
		return nil, err
	}
	return replaceZipPart(original, documentPart, newPart)
}

// parseDocxParas flattens word/document.xml into its paragraphs. It walks the
// token stream in document order, so the Nth returned paragraph is the Nth
// w:p element — the same order rewriteDocxParas operates on.
func parseDocxParas(part []byte) ([]para, error) {
	dec := xml.NewDecoder(bytes.NewReader(part))
	var paras []para
	var cur *para
	var curInline *inline
	inP, inR, inRPr, inT := false, false, false, false
	bold, italic, underline := false, false, false

	flush := func() {
		if curInline != nil && (curInline.text != "" || curInline.tab || curInline.br) {
			cur.inlines = append(cur.inlines, *curInline)
		}
		curInline = nil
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
			case isW(t.Name, "p"):
				paras = append(paras, para{})
				if len(paras) > MaxParagraphs {
					return nil, fmt.Errorf("%w: too many paragraphs (> %d)", ErrTooLarge, MaxParagraphs)
				}
				cur = &paras[len(paras)-1]
				inP, inR, inRPr, inT = true, false, false, false
				curInline = nil
			case inP && isW(t.Name, "r"):
				flush()
				inR, inRPr, inT = true, false, false
				bold, italic, underline = false, false, false
			case inR && isW(t.Name, "rPr"):
				inRPr = true
			case inRPr && isW(t.Name, "b"):
				bold = true
			case inRPr && isW(t.Name, "i"):
				italic = true
			case inRPr && isW(t.Name, "u"):
				underline = !attrVal(t, "val", "none")
			case inR && isW(t.Name, "t"):
				flush()
				inT = true
				curInline = &inline{bold: bold, italic: italic, underline: underline}
			case inR && isW(t.Name, "tab"):
				flush()
				cur.inlines = append(cur.inlines, inline{tab: true, bold: bold, italic: italic, underline: underline})
			case inR && isW(t.Name, "br"):
				flush()
				cur.inlines = append(cur.inlines, inline{br: true, bold: bold, italic: italic, underline: underline})
			}
		case xml.EndElement:
			switch {
			case isW(t.Name, "p"):
				flush()
				inP, inR, inRPr, inT = false, false, false, false
				cur = nil
				curInline = nil
			case inRPr && isW(t.Name, "rPr"):
				inRPr = false
			case inR && isW(t.Name, "r"):
				flush()
				inR, inRPr, inT = false, false, false
				bold, italic, underline = false, false, false
			case inT && isW(t.Name, "t"):
				inT = false
			}
		case xml.CharData:
			if inT && curInline != nil {
				curInline.text += string(t)
			}
		}
	}
	return paras, nil
}

// rewriteDocxParas re-serialises word/document.xml, replacing every w:p's runs
// with a single run carrying paragraphs[i]. The token stream is copied through
// an encoder (which resolves and re-emits namespaces), so the result is
// valid XML even though prefixes may change.
func rewriteDocxParas(part []byte, paragraphs []string) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(part))
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)

	pIdx := -1
	depth := 0
	inPara := false
	paraDepth := 0
	runDepth := 0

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
			elDepth := depth
			if runDepth > 0 {
				depth++
				continue
			}
			if isW(t.Name, "p") {
				if err := enc.EncodeToken(stripNS(t)); err != nil {
					return nil, err
				}
				pIdx++
				inPara = true
				paraDepth = elDepth
				depth++
				continue
			}
			if inPara && isW(t.Name, "r") {
				runDepth = elDepth
				depth++
				continue
			}
			if err := enc.EncodeToken(stripNS(t)); err != nil {
				return nil, err
			}
			depth++
		case xml.EndElement:
			depth--
			elDepth := depth
			if runDepth > 0 {
				if elDepth == runDepth {
					runDepth = 0
				}
				continue
			}
			if inPara && elDepth == paraDepth {
				if pIdx >= len(paragraphs) {
					return nil, fmt.Errorf("paragraph count changed: document has more paragraphs than supplied")
				}
				if err := emitReplacementRun(enc, paragraphs[pIdx]); err != nil {
					return nil, err
				}
				inPara = false
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}
		default:
			if runDepth > 0 {
				continue
			}
			// The XML declaration is re-added once at the end (below); copying
			// the original one through the encoder would emit a second
			// declaration and corrupt the part.
			if pi, ok := tok.(xml.ProcInst); ok && pi.Target == "xml" {
				continue
			}
			if err := enc.EncodeToken(tok); err != nil {
				return nil, err
			}
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	if pIdx+1 != len(paragraphs) {
		return nil, fmt.Errorf("paragraph count changed: document has %d paragraphs, %d supplied", pIdx+1, len(paragraphs))
	}
	decl := []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	return append(decl, out.Bytes()...), nil
}

// emitReplacementRun writes one w:r holding the paragraph text. It splits on
// \t and emits each piece as its own w:t, with w:tab elements between them
// (they are siblings of w:t, not children), so tabs survive the edit
// round-trip.
func emitReplacementRun(enc *xml.Encoder, text string) error {
	r := xml.StartElement{Name: xml.Name{Space: wmlNS, Local: "r"}}
	if err := enc.EncodeToken(r); err != nil {
		return err
	}
	tStart := func() error {
		t := xml.StartElement{
			Name: xml.Name{Space: wmlNS, Local: "t"},
			Attr: []xml.Attr{{Name: xml.Name{Space: "xml", Local: "space"}, Value: "preserve"}},
		}
		return enc.EncodeToken(t)
	}
	tEnd := func() error {
		return enc.EncodeToken(xml.EndElement{Name: xml.Name{Space: wmlNS, Local: "t"}})
	}
	tab := func() error {
		s := xml.StartElement{Name: xml.Name{Space: wmlNS, Local: "tab"}}
		if err := enc.EncodeToken(s); err != nil {
			return err
		}
		return enc.EncodeToken(s.End())
	}
	parts := strings.Split(text, "\t")
	for i, part := range parts {
		if i > 0 {
			if err := tab(); err != nil {
				return err
			}
		}
		if err := tStart(); err != nil {
			return err
		}
		if part != "" {
			if err := enc.EncodeToken(xml.CharData(part)); err != nil {
				return err
			}
		}
		if err := tEnd(); err != nil {
			return err
		}
	}
	return enc.EncodeToken(r.End())
}

// stripNS drops namespace-declaration attributes before re-encoding. The
// decoder has already resolved every name/attribute to its URI, so the
// encoder re-derives whatever declarations the output needs; keeping the
// declarations would emit the invalid xmlns:_xmlns artifact.
func stripNS(se xml.StartElement) xml.StartElement {
	attrs := make([]xml.Attr, 0, len(se.Attr))
	for _, a := range se.Attr {
		if a.Name.Space == "xmlns" || a.Name.Local == "xmlns" {
			continue
		}
		attrs = append(attrs, a)
	}
	se.Attr = attrs
	return se
}

func attrVal(se xml.StartElement, local, val string) bool {
	for _, a := range se.Attr {
		if a.Name.Local == local && a.Value == val {
			return true
		}
	}
	return false
}
