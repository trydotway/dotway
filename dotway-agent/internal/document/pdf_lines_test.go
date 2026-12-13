package document

import (
	"bytes"
	"strings"
	"testing"
)

// Text on different baselines must not be concatenated (connector stability:
// a heading and its body came back as "Dotway UAT QASynthetic sample only.").
// Text on the same baseline keeps its existing concatenation.
func TestPDFReadSeparatesLinesOnDifferentBaselines(t *testing.T) {
	cases := []struct {
		name, ops, want string
	}{
		{"relative Td move (heading then body)", `(Dotway UAT QA) Tj /F1 10 Tf 0 -30 Td (Synthetic sample only.) Tj`,
			"Dotway UAT QA\nSynthetic sample only."},
		{"separate text objects positioned with Tm", `(Heading Line) Tj ET BT /F1 10 Tf 1 0 0 1 72 690 Tm (Body line.) Tj`,
			"Heading Line\nBody line."},
		{"scaled text matrix with small Td", `ET BT /F1 1 Tf 12 0 0 12 72 720 Tm (Scaled one) Tj 0 -1.2 Td (Scaled two) Tj`,
			"Scaled one\nScaled two"},
		{"quote operator moves to the next line", `14 TL (Quote one) Tj (Quote two) '`,
			"Quote one\nQuote two"},
		{"double-quote operator moves to the next line", `14 TL (Dq one) Tj 0 0 (Dq two) "`,
			"Dq one\nDq two"},
		{"same baseline across text objects stays joined", `(Same) Tj ET BT /F1 12 Tf 1 0 0 1 110 720 Tm (Line) Tj`,
			"SameLine"},
		{"horizontal Td on the same baseline stays joined", `(Left) Tj 40 0 Td (Right) Tj`,
			"LeftRight"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := tc.ops
			raw := syntheticPDF([]string{"x"}, pdfFixtureOptions{ops: func(int, string) string { return ops }})
			result, err := ReadPDFFrom(bytes.NewReader(raw), int64(len(raw)), "lines.pdf", 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			text := pdfResultText(result)
			if !strings.Contains(text, "<!-- Page: 1 -->\n"+tc.want+"\n") {
				t.Fatalf("got %q, want page text %q", text, tc.want)
			}
		})
	}
}
