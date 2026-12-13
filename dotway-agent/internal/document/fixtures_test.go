package document

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"fmt"
	"strings"
	"testing"
)

// Neutral synthetic document fixtures built byte-for-byte in tests, so the
// results do not depend on any external generator.

// pdfObjects serializes numbered objects (objs[0] is object 1) with a classic
// cross-reference table. Each xref entry is exactly 20 bytes.
func pdfObjects(objs []string) ([]byte, int) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objs))
	for i, body := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes(), xref
}

func pdfEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(s)
}

type pdfFixtureOptions struct {
	flate bool                               // FlateDecode content streams
	ops   func(page int, text string) string // custom text-showing operators
}

// syntheticPDF builds one page per text with a standard Type 1 font.
func syntheticPDF(texts []string, opt pdfFixtureOptions) []byte {
	n := len(texts)
	objs := make([]string, 3+2*n)
	kids := make([]string, n)
	for i := range texts {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	objs[0] = "<< /Type /Catalog /Pages 2 0 R >>"
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
	objs[2] = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"
	for i, text := range texts {
		show := fmt.Sprintf("(%s) Tj", pdfEscape(text))
		if opt.ops != nil {
			show = opt.ops(i, text)
		}
		content := fmt.Sprintf("BT /F1 12 Tf 72 720 Td %s ET", show)
		objs[3+2*i] = fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", 5+2*i)
		if opt.flate {
			var z bytes.Buffer
			w := zlib.NewWriter(&z)
			_, _ = w.Write([]byte(content))
			_ = w.Close()
			objs[4+2*i] = fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", z.Len(), z.String())
		} else {
			objs[4+2*i] = fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
		}
	}
	raw, _ := pdfObjects(objs)
	return raw
}

// incrementalPDF appends a revision that replaces page 1's content stream,
// with a second xref section linked by /Prev.
func incrementalPDF(texts []string, replacement string) []byte {
	base := syntheticPDF(texts, pdfFixtureOptions{})
	var prevXref int
	_, _ = fmt.Sscanf(string(base[bytes.LastIndex(base, []byte("startxref\n"))+len("startxref\n"):]), "%d", &prevXref)
	n := len(texts)
	size := 3 + 2*n + 1
	var b bytes.Buffer
	b.Write(base)
	pageOff := b.Len()
	fmt.Fprintf(&b, "4 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>\nendobj\n", size)
	content := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", pdfEscape(replacement))
	contentOff := b.Len()
	fmt.Fprintf(&b, "%d 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", size, len(content), content)
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n4 1\n%010d 00000 n \n%d 1\n%010d 00000 n \n", pageOff, size, contentOff)
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", size+1, prevXref, xref)
	return b.Bytes()
}

func zipBytes(t *testing.T, files map[string][]byte, order []string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, name := range order {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// syntheticDOCX returns a minimal valid package whose body repeats paragraph.
func syntheticDOCX(t *testing.T, paragraph string, repeat int, extraParts int) []byte {
	t.Helper()
	var body strings.Builder
	for i := 0; i < repeat; i++ {
		fmt.Fprintf(&body, `<w:p><w:r><w:t>%s</w:t></w:r></w:p>`, paragraph)
	}
	files := map[string][]byte{
		"[Content_Types].xml": []byte(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`),
		"_rels/.rels":         []byte(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`),
		"word/document.xml":   []byte(`<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body.String() + `</w:body></w:document>`),
	}
	order := []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml"}
	for i := 0; i < extraParts; i++ {
		name := fmt.Sprintf("customXml/item%d.xml", i)
		files[name] = []byte("<x/>")
		order = append(order, name)
	}
	return zipBytes(t, files, order)
}
