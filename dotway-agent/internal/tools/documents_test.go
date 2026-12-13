package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dotway.dev/agent/internal/document"
	"dotway.dev/agent/internal/policy"
)

func richDocumentFixture(t *testing.T) (string, string) {
	t.Helper()
	allowed, outside := t.TempDir(), t.TempDir()
	manager, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	original := manager.Config().AllowedDirectories
	t.Cleanup(func() {
		if err := manager.Set("allowedDirectories", original); err != nil {
			t.Error(err)
		}
	})
	if err := manager.Set("allowedDirectories", []string{allowed}); err != nil {
		t.Fatal(err)
	}
	return allowed, outside
}

func TestRichDocumentRoundTrip(t *testing.T) {
	allowed, _ := richDocumentFixture(t)
	docx := filepath.Join(allowed, "nested", "example.docx")
	if _, err := writeFile(t.Context(), map[string]any{"path": docx, "content": "original"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(docx, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := editBlock(t.Context(), map[string]any{
		"file_path": docx, "old_string": "original", "new_string": "updated",
	}); err != nil {
		t.Fatal(err)
	}
	result, err := readFile(t.Context(), map[string]any{"path": docx})
	if err != nil || !strings.Contains(extractText(result), "updated") {
		t.Fatalf("DOCX result=%v err=%v", result, err)
	}
	if info, err := os.Stat(docx); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o640) {
		t.Fatalf("DOCX permissions: info=%v error=%v", info, err)
	}

	for _, extension := range []string{".xlsx", ".xlsm", ".xltx", ".xltm"} {
		path := filepath.Join(allowed, "nested", "book"+extension)
		if _, err := writeFile(t.Context(), map[string]any{"path": path, "content": "[[1,\"original\"]]"}); err != nil {
			t.Fatal(err)
		}
		if _, err := writeFile(t.Context(), map[string]any{"path": path, "content": "[[2,\"next\"]]", "mode": "append"}); err != nil {
			t.Fatal(err)
		}
		if _, err := editBlock(t.Context(), map[string]any{
			"file_path": path, "range": "Sheet1!B1", "content": []any{[]any{"updated"}},
		}); err != nil {
			t.Fatal(err)
		}
		result, err := readFile(t.Context(), map[string]any{"path": path, "range": "Sheet1!A1:B2"})
		if err != nil || !strings.Contains(extractText(result), "[[1,\"updated\"],[2,\"next\"]]") ||
			!strings.Contains(extractText(result), path) {
			t.Fatalf("workbook %s result=%v err=%v", extension, result, err)
		}
	}
}

func testRichPDF(text string) []byte {
	var out bytes.Buffer
	stream := "BT /F1 12 Tf 20 170 Td (" + text + ") Tj ET\n"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream),
	}
	fmt.Fprintln(&out, "%PDF-1.4")
	var offsets []int
	for index, object := range objects {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", index+1, object)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return out.Bytes()
}

func TestRichPDFOperationsAndRollback(t *testing.T) {
	allowed, outside := richDocumentFixture(t)
	base := filepath.Join(allowed, "base.pdf")
	insert := filepath.Join(allowed, "insert.pdf")
	output := filepath.Join(allowed, "output.pdf")
	for path, text := range map[string]string{base: "base-page", insert: "inserted-page", output: "old-output"} {
		if err := os.WriteFile(path, testRichPDF(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	op := map[string]any{"type": "insert", "pageIndex": 1, "sourcePdfPath": insert}
	result, err := writePDF(t.Context(), map[string]any{"path": base, "outputPath": output, "content": []any{op}})
	if err != nil || !strings.Contains(extractText(result), output) || op["sourcePdfPath"] != insert {
		t.Fatalf("PDF insert result=%v err=%v", result, err)
	}
	result, err = readFile(t.Context(), map[string]any{"path": output, "offset": 1, "length": 1})
	if err != nil || !strings.Contains(extractText(result), "inserted-page") || strings.Contains(extractText(result), "base-page") {
		t.Fatalf("PDF read result=%v err=%v", result, err)
	}
	prior, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(outside, "outside.pdf")
	if err := os.WriteFile(bad, testRichPDF("outside-marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, request := range []map[string]any{
		{"path": base, "outputPath": output, "content": []any{map[string]any{"type": "insert", "pageIndex": 1, "sourcePdfPath": bad}}},
		{"path": base, "outputPath": output, "content": []any{map[string]any{"type": "delete", "pageIndexes": []any{0}}}},
		{"path": base, "outputPath": base, "content": []any{op}},
	} {
		if _, err := writePDF(t.Context(), request); err == nil {
			t.Fatalf("invalid PDF request accepted: %v", request)
		}
	}
	if current, err := os.ReadFile(output); err != nil || !bytes.Equal(current, prior) {
		t.Fatalf("failed PDF operation changed the destination: %v", err)
	}
}

func TestRichDocumentReadsPinnedInputAfterSwap(t *testing.T) {
	allowed, outside := richDocumentFixture(t)
	for _, format := range []string{".docx", ".xlsx", ".pdf"} {
		t.Run(format, func(t *testing.T) {
			path := filepath.Join(allowed, "input"+format)
			other := filepath.Join(outside, "outside"+format)
			for name, marker := range map[string]string{path: "original-marker", other: "outside-marker"} {
				switch format {
				case ".docx":
					if err := document.CreateDOCX(name, marker); err != nil {
						t.Fatal(err)
					}
				case ".xlsx":
					if err := document.WriteExcel(name, fmt.Sprintf("[[%q]]", marker), "rewrite"); err != nil {
						t.Fatal(err)
					}
				case ".pdf":
					if err := os.WriteFile(name, testRichPDF(marker), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			input, info, err := openDocumentInput(path)
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			if err := os.Rename(path, path+"-saved"); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("OS denied renaming an open fixture: %v", err)
				}
				t.Fatal(err)
			}
			if err := os.Symlink(other, path); err != nil {
				t.Skipf("symlink fixture unavailable: %v", err)
			}
			var text string
			switch format {
			case ".docx":
				text, err = document.ReadDOCXFrom(input, info.Size(), 0, 10)
			case ".xlsx":
				text, err = document.ReadExcelFrom(input, path, "", "", 0, 10)
			case ".pdf":
				var result map[string]any
				result, err = document.ReadPDFFrom(input, info.Size(), path, 0, 1)
				text = extractText(result)
			}
			if err != nil || !strings.Contains(text, "original-marker") || strings.Contains(text, "outside-marker") {
				t.Fatalf("pinned read text=%q err=%v", text, err)
			}
			if _, err := readFile(t.Context(), map[string]any{"path": path}); err == nil {
				t.Fatal("fresh read followed the replacement outside the allowlist")
			}
		})
	}
}

func TestRichDocumentOutputSymlinkSwapAndFailure(t *testing.T) {
	allowed, outside := richDocumentFixture(t)
	path := filepath.Join(allowed, "output.docx")
	other := filepath.Join(outside, "outside.docx")
	for file, contents := range map[string]string{path: "original", other: "outside"} {
		if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	injected := errors.New("failed conversion")
	err := replaceDocument(t.Context(), path, false, func(out io.Writer, _ *os.File, _ os.FileInfo) error {
		_, _ = io.WriteString(out, "partial new bytes")
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "original" {
		t.Fatalf("failed conversion changed destination: %q, %v", got, err)
	}

	if err := os.Symlink(other, filepath.Join(allowed, "probe")); err != nil {
		t.Skipf("symlink fixture unavailable: %v", err)
	}
	saved := path + "-saved"
	swapped := false
	err = replaceDocument(t.Context(), path, false, func(out io.Writer, _ *os.File, _ os.FileInfo) error {
		if err := os.Rename(path, saved); err != nil {
			return err
		}
		if err := os.Symlink(other, path); err != nil {
			return err
		}
		swapped = true
		_, err := io.WriteString(out, "new bytes")
		return err
	})
	if !swapped || err == nil || !strings.Contains(err.Error(), "document destination changed") {
		t.Fatalf("expected to deny replacement after the fixture swap, swapped=%t err=%v", swapped, err)
	}
	if got, err := os.ReadFile(other); err != nil || string(got) != "outside" {
		t.Fatalf("outside destination changed: %q, %v", got, err)
	}
	if got, err := os.ReadFile(saved); err != nil || string(got) != "original" {
		t.Fatalf("original destination changed: %q, %v", got, err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("replacement symlink was overwritten: %v, %v", info, err)
	}
	if entries, err := filepath.Glob(filepath.Join(allowed, ".dotway-*")); err != nil || len(entries) != 0 {
		t.Fatalf("temporary files leaked: %v, %v", entries, err)
	}
}

func TestRichPDFMaterializationSizeAndCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var output bytes.Buffer
	if _, err := copyPDFBounded(t.Context(), &output, input, 3); err == nil || output.Len() != 0 {
		t.Fatalf("oversized input entered staging: bytes=%d err=%v", output.Len(), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := copyPDFBounded(ctx, &output, input, 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled staging returned: %v", err)
	}
}

func TestRichDocumentDestinationPermission(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX non-root write-permission fixture")
	}
	allowed, _ := richDocumentFixture(t)
	path := filepath.Join(allowed, "document.docx")
	if err := os.WriteFile(path, []byte("read-only original"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFile(t.Context(), map[string]any{"path": path, "content": "overwrite"}); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("write permission failure = %v", err)
	}
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "read-only original" {
		t.Fatalf("read-only destination changed: %q, %v", contents, err)
	}
}
