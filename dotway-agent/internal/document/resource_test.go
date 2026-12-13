package document

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

// T066: bounded local document processing and predictable cancellation.

func TestDOCXDecompressionIsBounded(t *testing.T) {
	saved := docxMaxDecompressedBytes
	docxMaxDecompressedBytes = 1 << 20
	defer func() { docxMaxDecompressedBytes = saved }()

	// ~4 MiB of XML that deflates to a few KiB: a small decompression bomb.
	bomb := syntheticDOCX(t, strings.Repeat("a", 64), 40000, 0)
	if len(bomb) > 256<<10 {
		t.Fatalf("fixture is not small when compressed: %d bytes", len(bomb))
	}
	if _, err := ReadDOCXFrom(bytes.NewReader(bomb), int64(len(bomb)), 0, 100); err == nil || !strings.Contains(err.Error(), "decompression limit") {
		t.Fatalf("read accepted an oversized package: %v", err)
	}
	if err := EditDOCXTo(io.Discard, bytes.NewReader(bomb), int64(len(bomb)), "aaaa", "b", 1); err == nil || !strings.Contains(err.Error(), "decompression limit") {
		t.Fatalf("edit accepted an oversized package: %v", err)
	}
	small := syntheticDOCX(t, "Alpha marker", 50, 0)
	text, err := ReadDOCXFrom(bytes.NewReader(small), int64(len(small)), 0, 100)
	if err != nil || !strings.Contains(text, "Alpha marker") {
		t.Fatalf("normal package rejected: %v", err)
	}
}

func TestDOCXPartCountIsBounded(t *testing.T) {
	saved := docxMaxParts
	docxMaxParts = 16
	defer func() { docxMaxParts = saved }()
	many := syntheticDOCX(t, "Alpha", 1, 40)
	if _, err := ReadDOCXFrom(bytes.NewReader(many), int64(len(many)), 0, 10); err == nil || !strings.Contains(err.Error(), "too many parts") {
		t.Fatalf("package with excessive parts accepted: %v", err)
	}
}

func syntheticWorkbook(t *testing.T, rows int) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	for r := 1; r <= rows; r++ {
		if err := f.SetCellValue("Sheet1", fmt.Sprintf("A%d", r), strings.Repeat("x", 40)); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	if err := f.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestXLSXUnzipIsBounded(t *testing.T) {
	book := syntheticWorkbook(t, 20000)
	saved := excelUnzipSizeLimit
	excelUnzipSizeLimit = 256 << 10
	defer func() { excelUnzipSizeLimit = saved }()
	isLimit := func(err error) bool { return err != nil && strings.Contains(err.Error(), "unzip size") }
	if _, err := ReadExcelFrom(bytes.NewReader(book), "book.xlsx", "Sheet1", "", 0, 10); !isLimit(err) {
		t.Fatalf("read accepted a workbook beyond the unzip limit: %v", err)
	}
	if err := EditExcelRangeTo(io.Discard, bytes.NewReader(book), ".xlsx", "Sheet1!B1:B1", []any{[]any{"y"}}); !isLimit(err) {
		t.Fatalf("edit accepted a workbook beyond the unzip limit: %v", err)
	}
	if err := WriteExcelTo(io.Discard, bytes.NewReader(book), ".xlsx", `[["y"]]`, "append"); !isLimit(err) {
		t.Fatalf("append accepted a workbook beyond the unzip limit: %v", err)
	}
	excelUnzipSizeLimit = saved
	if text, err := ReadExcelFrom(bytes.NewReader(book), "book.xlsx", "Sheet1", "", 0, 2); err != nil || !strings.Contains(text, "xxxx") {
		t.Fatalf("workbook within the production limit rejected: %v", err)
	}
}

// countdownContext reports cancellation after a fixed number of Err calls.
type countdownContext struct {
	context.Context
	remaining int
}

func (c *countdownContext) Err() error {
	if c.remaining <= 0 {
		return context.Canceled
	}
	c.remaining--
	return nil
}

func TestReadPDFHonorsCancellation(t *testing.T) {
	texts := make([]string, 40)
	for i := range texts {
		texts[i] = fmt.Sprintf("Page %d marker", i+1)
	}
	pdf := syntheticPDF(texts, pdfFixtureOptions{})
	reader := bytes.NewReader(pdf)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadPDFFromContext(cancelled, reader, int64(len(pdf)), "synthetic.pdf", 0, 40); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled read returned %v", err)
	}
	mid := &countdownContext{Context: context.Background(), remaining: 3}
	if _, err := ReadPDFFromContext(mid, reader, int64(len(pdf)), "synthetic.pdf", 0, 40); !errors.Is(err, context.Canceled) {
		t.Fatalf("read did not stop when cancelled between pages: %v", err)
	}
	want, err := ReadPDFFrom(reader, int64(len(pdf)), "synthetic.pdf", 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadPDFFromContext(context.Background(), reader, int64(len(pdf)), "synthetic.pdf", 0, 40)
	if err != nil || !reflect.DeepEqual(want, got) {
		t.Fatalf("context-aware read changed successful output: %v", err)
	}
}
