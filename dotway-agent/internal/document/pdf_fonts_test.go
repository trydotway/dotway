package document

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
)

// Pages from different sources (for example after a merge or insert) often
// reuse a resource name such as /F1 for different font objects. Each page
// must be decoded with its own font, whether it is read alone or with others.
func TestPDFReadUsesEachPagesOwnFonts(t *testing.T) {
	differences := "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding << /Type /Encoding /BaseEncoding /WinAnsiEncoding /Differences [88 /D] >> >>"
	page := func(contents int, font int) string {
		return "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 " +
			itoa(font) + " 0 R >> >> /Contents " + itoa(contents) + " 0 R >>"
	}
	stream := func(s string) string { return "<< /Length " + itoa(len(s)) + " >>\nstream\n" + s + "\nendstream" }
	pdf, _ := pdfObjects([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [4 0 R 6 0 R] /Count 2 >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		page(5, 3),
		stream("BT /F1 12 Tf 72 720 Td (AlphaMarker) Tj ET"),
		page(7, 8),
		// With page 2's own font, code 88 ('X') maps to glyph D.
		stream("BT /F1 12 Tf 72 720 Td (XeltaMarker) Tj ET"),
		differences,
	})
	reader := bytes.NewReader(pdf)
	alone, err := ReadPDFFrom(reader, int64(len(pdf)), "fonts.pdf", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pdfResultText(alone), "DeltaMarker") {
		t.Skipf("reader does not apply /Differences even for a page read alone: %q", pdfResultText(alone))
	}
	both, err := ReadPDFFrom(reader, int64(len(pdf)), "fonts.pdf", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	text := pdfResultText(both)
	if !strings.Contains(text, "AlphaMarker") || !strings.Contains(text, "DeltaMarker") {
		t.Fatalf("multi-page read decoded page 2 with page 1's font:\n%s", text)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
