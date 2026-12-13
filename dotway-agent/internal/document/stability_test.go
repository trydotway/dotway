package document

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// T066: repeated bounded document workloads must not grow retained heap,
// goroutines, descriptors or temporary files. DOTWAY_QUAL_ITERATIONS raises
// the iteration count for longer local qualification runs.

type resourceSnapshot struct {
	heap       uint64
	goroutines int
	fds        int
	temps      int
}

func countTemps() int {
	entries, _ := os.ReadDir(os.TempDir())
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "dotway-pdf-") || strings.HasPrefix(e.Name(), "excelize-") {
			n++
		}
	}
	return n
}

func takeSnapshot() resourceSnapshot {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	fds := -1
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		fds = len(entries)
	}
	return resourceSnapshot{heap: m.HeapAlloc, goroutines: runtime.NumGoroutine(), fds: fds, temps: countTemps()}
}

func TestRepeatedDocumentWorkloadsDoNotLeak(t *testing.T) {
	iterations := 150
	if v, err := strconv.Atoi(os.Getenv("DOTWAY_QUAL_ITERATIONS")); err == nil && v > 0 {
		iterations = v
	}
	if testing.Short() {
		iterations = 20
	}
	dir := t.TempDir()
	texts := []string{"Page one marker", "Page two marker", "Page three marker", "Page four marker", "Page five marker"}
	pdfPath := filepath.Join(dir, "source.pdf")
	if err := os.WriteFile(pdfPath, syntheticPDF(texts, pdfFixtureOptions{flate: true}), 0o600); err != nil {
		t.Fatal(err)
	}
	docx := syntheticDOCX(t, "Alpha marker", 200, 0)
	book := syntheticWorkbook(t, 200)
	ctx := context.Background()

	run := func(i int) {
		if text, err := ReadDOCXFrom(bytes.NewReader(docx), int64(len(docx)), 0, 50); err != nil || !strings.Contains(text, "Alpha marker") {
			t.Fatalf("docx read %d: %v", i, err)
		}
		if err := EditDOCXTo(io.Discard, bytes.NewReader(docx), int64(len(docx)), "Alpha marker", "Beta marker", 200); err != nil {
			t.Fatalf("docx edit %d: %v", i, err)
		}
		if _, err := ReadExcelFrom(bytes.NewReader(book), "book.xlsx", "Sheet1", "A1:A20", 0, 20); err != nil {
			t.Fatalf("xlsx read %d: %v", i, err)
		}
		if err := EditExcelRangeTo(io.Discard, bytes.NewReader(book), ".xlsx", "Sheet1!B1:B1", []any{[]any{"y"}}); err != nil {
			t.Fatalf("xlsx edit %d: %v", i, err)
		}
		if err := WriteExcelTo(io.Discard, bytes.NewReader(book), ".xlsx", `[["z"]]`, "append"); err != nil {
			t.Fatalf("xlsx append %d: %v", i, err)
		}
		if _, err := ReadPDF(pdfPath, 0, 5); err != nil {
			t.Fatalf("pdf read %d: %v", i, err)
		}
		out := filepath.Join(dir, fmt.Sprintf("out-%d.pdf", i))
		if err := ModifyPDFContext(ctx, pdfPath, out, []any{map[string]any{"type": "delete", "pageIndexes": []any{float64(1)}}}); err != nil {
			t.Fatalf("pdf delete %d: %v", i, err)
		}
		if n, err := PDFPageCount(out); err != nil || n != 4 {
			t.Fatalf("pdf delete %d produced %d pages: %v", i, n, err)
		}
		_ = os.Remove(out)
	}

	for i := 0; i < 10; i++ {
		run(i)
	}
	before := takeSnapshot()
	for i := 0; i < iterations; i++ {
		run(i)
	}
	after := takeSnapshot()
	t.Logf("iterations=%d heap_before=%d heap_after=%d growth=%d goroutines %d->%d fds %d->%d temps %d->%d",
		iterations, before.heap, after.heap, int64(after.heap)-int64(before.heap), before.goroutines, after.goroutines, before.fds, after.fds, before.temps, after.temps)
	if growth := int64(after.heap) - int64(before.heap); growth > 4<<20 {
		t.Fatalf("retained heap grew by %d bytes over %d iterations", growth, iterations)
	}
	if after.goroutines > before.goroutines+2 {
		t.Fatalf("goroutines grew from %d to %d", before.goroutines, after.goroutines)
	}
	if before.fds >= 0 && after.fds > before.fds {
		t.Fatalf("open descriptors grew from %d to %d", before.fds, after.fds)
	}
	if after.temps > before.temps {
		t.Fatalf("temporary work entries grew from %d to %d", before.temps, after.temps)
	}
}
