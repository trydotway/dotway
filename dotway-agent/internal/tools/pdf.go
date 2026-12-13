package tools

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"dotway.dev/agent/internal/document"
	"dotway.dev/agent/internal/engine"
)

func registerPDF(r *engine.Registry) {
	_ = r.Register("write_pdf", writePDF)
}

func writePDF(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	output := optString(args, "outputPath", path)
	if filepath.Ext(output) == "" {
		output += ".pdf"
	}
	if err := enforcePath(path); err != nil {
		return nil, err
	}
	if err := enforcePath(output); err != nil {
		return nil, err
	}

	switch content := args["content"].(type) {
	case string:
		opts, _ := args["options"].(map[string]any)
		if err := replaceDocument(ctx, output, false, func(out io.Writer, _ *os.File, _ os.FileInfo) error {
			return document.WriteMarkdownPDFTo(ctx, out, content, opts)
		}); err != nil {
			return nil, err
		}
	case []any:
		for _, raw := range content {
			operation, _ := raw.(map[string]any)
			if source, _ := operation["sourcePdfPath"].(string); source != "" {
				if err := enforcePath(source); err != nil {
					return nil, err
				}
			}
		}
		if err := replaceDocument(ctx, output, false, func(out io.Writer, _ *os.File, prior os.FileInfo) error {
			return modifyDocumentPDF(ctx, out, path, prior, content)
		}); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("content must be markdown text or an array of PDF operations")
	}

	return textResult(fmt.Sprintf("Successfully wrote PDF to %s\nOriginal file: %s", output, path)), nil
}

// The PDF page tools still need filenames. Give them a private working set
// seeded exclusively from already authorized, pinned input files.
const maxPDFStagingBytes int64 = 256 << 20

func modifyDocumentPDF(ctx context.Context, out io.Writer, path string, prior os.FileInfo, operations []any) error {
	input, info, err := openDocumentInput(path)
	if err != nil {
		return err
	}
	defer input.Close()
	if prior != nil && os.SameFile(info, prior) {
		return fmt.Errorf("outputPath must differ from the original PDF for modifications")
	}

	work, err := os.MkdirTemp("", "dotway-pdf-work-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	base := filepath.Join(work, "input.pdf")
	remaining := maxPDFStagingBytes
	if err := materializePDF(ctx, base, input, &remaining); err != nil {
		return err
	}

	staged := make([]any, len(operations))
	for i, item := range operations {
		staged[i] = item
		operation, ok := item.(map[string]any)
		if !ok || operation["type"] != "insert" {
			continue
		}
		source, _ := operation["sourcePdfPath"].(string)
		markdown, _ := operation["markdown"].(string)
		if source == "" || markdown != "" {
			continue
		}
		sourceFile, _, err := openDocumentInput(source)
		if err != nil {
			return err
		}
		stagedPath := filepath.Join(work, fmt.Sprintf("insert-%d.pdf", i))
		err = materializePDF(ctx, stagedPath, sourceFile, &remaining)
		sourceFile.Close()
		if err != nil {
			return err
		}
		copy := maps.Clone(operation)
		copy["sourcePdfPath"] = stagedPath
		staged[i] = copy
	}

	stagedOutput := filepath.Join(work, "output.pdf")
	if err := document.ModifyPDFContext(ctx, base, stagedOutput, staged); err != nil {
		return err
	}
	rendered, err := os.Open(stagedOutput)
	if err != nil {
		return err
	}
	defer rendered.Close()
	_, err = copyPDFBounded(ctx, out, rendered, maxPDFStagingBytes)
	return err
}

func materializePDF(ctx context.Context, path string, input *os.File, remaining *int64) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := copyPDFBounded(ctx, out, input, *remaining)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	*remaining -= n
	return err
}

func copyPDFBounded(ctx context.Context, out io.Writer, input *os.File, limit int64) (int64, error) {
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return 0, fmt.Errorf("PDF exceeds staging byte limit")
	}
	n, err := io.Copy(out, io.LimitReader(checkpointReader{ctx, input}, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("PDF exceeds staging byte limit")
	}
	return n, err
}
