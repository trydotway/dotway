package document

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPDFRenderKeepsMarkupAndDeniesLocalResource(t *testing.T) {
	requirePDFTestChrome(t)
	path := filepath.Join(t.TempDir(), "fixture.html")
	if err := os.WriteFile(path, []byte("<p>local-resource-marker</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := (url.URL{Scheme: "file", Path: filepath.ToSlash(path)})
	markdown := "# First authorised page\n\n<div style=\"page-break-before: always;\"></div>\n\n" +
		"# Second authorised page\n\n<iframe src=\"" + local.String() + "\"></iframe>"
	var output bytes.Buffer
	if err := WriteMarkdownPDFTo(t.Context(), &output, markdown, nil); err != nil {
		t.Fatal(err)
	}
	result, err := ReadPDFFrom(bytes.NewReader(output.Bytes()), int64(output.Len()), "fixture.pdf", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := pdfResultText(result)
	if !strings.Contains(text, "First authorised page") || !strings.Contains(text, "Second authorised page") ||
		!strings.Contains(text, "2 pages") || strings.Contains(text, "local-resource-marker") {
		t.Fatalf("unexpected rendered fixture: %q", text)
	}
}
