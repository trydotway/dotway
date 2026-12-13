package document

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireChrome(t *testing.T) {
	t.Helper()
	path, err := exec.LookPath("google-chrome")
	if err != nil {
		path, err = exec.LookPath("chromium")
	}
	if err != nil {
		t.Skip("Chrome is required for PDF rendering tests")
	}
	t.Setenv("DOTWAY_PDF_CHROME", path)
}

// requirePDFTestChrome permits an explicit QA dependency for these integration
// fixtures without changing production executable discovery.
func requirePDFTestChrome(t *testing.T) {
	t.Helper()
	path := os.Getenv("DOTWAY_TEST_CHROME")
	if path == "" {
		requireChrome(t)
		return
	}
	if !filepath.IsAbs(path) {
		t.Fatal("DOTWAY_TEST_CHROME must name an absolute executable path")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("DOTWAY_TEST_CHROME must name a regular file: %q: %v", path, err)
	}
	path, err = exec.LookPath(path)
	if err != nil {
		t.Fatalf("DOTWAY_TEST_CHROME is not executable: %v", err)
	}
	t.Setenv("DOTWAY_PDF_CHROME", path)
}

func TestPDFCreateReadModifyMergeSplit(t *testing.T) {
	requirePDFTestChrome(t)
	dir := t.TempDir()
	twoPages := filepath.Join(dir, "two-pages.pdf")
	markdown := "# First Page\n\nAlpha\n\n<div style=\"page-break-before: always;\"></div>\n\n# Second Page\n\nBeta"
	if err := WriteMarkdownPDF(twoPages, markdown, nil); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePDF(twoPages); err != nil {
		t.Fatal(err)
	}
	count, err := PDFPageCount(twoPages)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("page count = %d, want 2", count)
	}

	first, err := ReadPDF(twoPages, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	firstText := pdfResultText(first)
	if !strings.Contains(firstText, "First Page") || strings.Contains(firstText, "Second Page") {
		t.Fatalf("unexpected first page text:\n%s", firstText)
	}
	second, err := ReadPDF(twoPages, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	secondText := pdfResultText(second)
	if !strings.Contains(secondText, "Second Page") {
		t.Fatalf("unexpected second page text:\n%s", secondText)
	}

	deleted := filepath.Join(dir, "deleted.pdf")
	if err := ModifyPDF(twoPages, deleted, []any{
		map[string]any{"type": "delete", "pageIndexes": []any{0}},
	}); err != nil {
		t.Fatal(err)
	}
	if count, err := PDFPageCount(deleted); err != nil || count != 1 {
		t.Fatalf("deleted page count = %d, err = %v", count, err)
	}

	insertSource := filepath.Join(dir, "insert.pdf")
	if err := WriteMarkdownPDF(insertSource, "# Inserted", nil); err != nil {
		t.Fatal(err)
	}
	inserted := filepath.Join(dir, "inserted.pdf")
	if err := ModifyPDF(deleted, inserted, []any{
		map[string]any{"type": "insert", "pageIndex": 1, "sourcePdfPath": insertSource},
	}); err != nil {
		t.Fatal(err)
	}
	if count, err := PDFPageCount(inserted); err != nil || count != 2 {
		t.Fatalf("inserted page count = %d, err = %v", count, err)
	}

	merged := filepath.Join(dir, "merged.pdf")
	if err := MergePDF([]string{insertSource, deleted}, merged); err != nil {
		t.Fatal(err)
	}
	if count, err := PDFPageCount(merged); err != nil || count != 2 {
		t.Fatalf("merged page count = %d, err = %v", count, err)
	}

	splitDir := filepath.Join(dir, "split")
	outputs, err := SplitPDF(merged, splitDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 2 {
		t.Fatalf("split outputs = %v", outputs)
	}
	for _, output := range outputs {
		if err := ValidatePDF(output); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(output); err != nil || info.Size() == 0 {
			t.Fatalf("invalid split output %s: info=%v err=%v", output, info, err)
		}
	}
}

func TestPDFRenderingHonorsCancellation(t *testing.T) {
	requireChrome(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := RenderMarkdownPDFContext(ctx, "# canceled", nil)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) && !strings.Contains(strings.ToLower(err.Error()), "cancel") {
		t.Fatalf("unexpected cancellation error: %v", err)
	}
}

func TestValidatePDFRejectsCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.pdf")
	if err := os.WriteFile(path, []byte("%PDF-not-a-real-document"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidatePDF(path); err == nil {
		t.Fatal("expected corrupt PDF validation to fail")
	}
}

func pdfResultText(result map[string]any) string {
	content, _ := result["content"].([]any)
	var text strings.Builder
	for _, item := range content {
		entry, _ := item.(map[string]any)
		if entry["type"] == "text" {
			text.WriteString(entry["text"].(string))
			text.WriteByte('\n')
		}
	}
	return text.String()
}
