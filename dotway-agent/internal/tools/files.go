package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dotway.dev/agent/internal/document"
	"dotway.dev/agent/internal/policy"
)

const maxWriteContentBytes = 1 << 20

func enforcePath(path string) error {
	m, err := policy.Global()
	if err != nil {
		return err
	}
	return m.CheckPath(path)
}

func readFile(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	if isURL, _ := args["isUrl"].(bool); isURL {
		return readURL(ctx, path)
	}
	if err := enforcePath(path); err != nil {
		return nil, err
	}

	offset := intArg(args, "offset", 0)
	mgr, _ := policy.Global()
	readLimit := 1000
	if mgr != nil {
		readLimit = mgr.Config().FileReadLineLimit
	}
	length := intArg(args, "length", readLimit)
	if length <= 0 || length > readLimit {
		length = readLimit
	}

	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".xls":
		return nil, fmt.Errorf("legacy XLS workbooks are not supported; convert the file to XLSX")
	case ".xlsx", ".xlsm", ".xltx", ".xltm":
		return readExcelFile(path, args, offset, length)
	case ".docx", ".pdf":
		input, info, err := openDocumentInput(path)
		if err != nil {
			return nil, err
		}
		defer input.Close()
		if ext == ".pdf" {
			return document.ReadPDFFromContext(ctx, input, info.Size(), path, offset, length)
		}
		text, err := document.ReadDOCXFrom(input, info.Size(), offset, length)
		if err != nil {
			return nil, err
		}
		return textResult(text), nil
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		const maxImageBytes = 10 * 1024 * 1024
		root, rel, err := scopedPath(path)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		f, st, err := openRegular(root, rel)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if st.Size() > maxImageBytes {
			return nil, fmt.Errorf("image must be a regular file at most 10 MiB")
		}
		raw, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
		if err != nil {
			return nil, err
		}
		if len(raw) > maxImageBytes {
			return nil, fmt.Errorf("image grew past the 10 MiB limit")
		}
		mt := mime.TypeByExtension(ext)
		if mt == "" {
			mt = "application/octet-stream"
		}
		return map[string]any{
			"content": []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("Image file: %s (%s)\n", path, mt)},
				map[string]any{"type": "image", "mimeType": mt, "data": base64.StdEncoding.EncodeToString(raw)},
			},
		}, nil
	default:
		byteOffset, byteLength, byteRange, rangeErr := textByteRangeOptions(args)
		if rangeErr != nil {
			return nil, rangeErr
		}
		if byteRange {
			return streamTextFileBytes(ctx, path, byteOffset, byteLength)
		}
		return streamTextFile(ctx, path, offset, length)
	}
}

func readURL(ctx context.Context, rawURL string) (any, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return nil, fmt.Errorf("URL must be HTTP/HTTPS without embedded credentials")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Dotway/0.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("URL returned HTTP %d", resp.StatusCode)
	}
	const maxURLBytes = 20 * 1024 * 1024
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxURLBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxURLBytes {
		return nil, fmt.Errorf("URL response exceeds %d bytes", maxURLBytes)
	}
	ct := resp.Header.Get("Content-Type")
	return textResult(fmt.Sprintf("[URL: %s]\n[Content-Type: %s]\n\n%s", u.String(), ct, string(raw))), nil
}

func readExcelFile(path string, args map[string]any, offset, length int) (any, error) {
	sheet := optString(args, "sheet", "")
	cellRange := optString(args, "range", "")
	input, _, err := openDocumentInput(path)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	text, err := document.ReadExcelFrom(input, path, sheet, cellRange, offset, length)
	if err != nil {
		return nil, err
	}
	return textResult(text), nil
}

func readMultipleFiles(ctx context.Context, args map[string]any) (any, error) {
	raw, ok := args["paths"].([]any)
	if !ok {
		if ss, ok := args["paths"].([]string); ok {
			raw = make([]any, len(ss))
			for i := range ss {
				raw[i] = ss[i]
			}
		} else {
			return nil, fmt.Errorf("invalid paths")
		}
	}
	if len(raw) > 100 {
		return nil, fmt.Errorf("at most 100 paths per call")
	}
	var b strings.Builder
	for i, v := range raw {
		if b.Len() > maxResponseBytes {
			return nil, fmt.Errorf("combined result exceeds response budget; request fewer files")
		}
		path, ok := v.(string)
		if !ok || path == "" {
			continue
		}
		res, err := readFile(ctx, map[string]any{"path": path})
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("--- ")
		b.WriteString(path)
		b.WriteString(" ---\n")
		if err != nil {
			b.WriteString("Error: ")
			b.WriteString(err.Error())
			continue
		}
		b.WriteString(extractText(res))
	}
	return textResult(b.String()), nil
}

func writeFile(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	if err := enforcePath(path); err != nil {
		return nil, err
	}
	content, ok := args["content"].(string)
	if !ok {
		return nil, fmt.Errorf("content must be a string")
	}
	if len(content) > maxWriteContentBytes {
		return nil, fmt.Errorf("write_file content exceeds the %d byte per-call limit", maxWriteContentBytes)
	}
	mode := optString(args, "mode", "rewrite")
	if mode != "rewrite" && mode != "append" {
		return nil, fmt.Errorf("mode must be rewrite or append")
	}
	ext := strings.ToLower(filepath.Ext(path))

	switch ext {
	case ".xls":
		return nil, fmt.Errorf("legacy XLS workbooks are not supported; use an XLSX output path")
	case ".xlsx", ".xlsm", ".xltx", ".xltm":
		if err := replaceDocument(ctx, path, mode == "append", func(out io.Writer, input *os.File, _ os.FileInfo) error {
			return document.WriteExcelTo(out, input, ext, content, mode)
		}); err != nil {
			return nil, err
		}
	case ".docx":
		if mode == "append" {
			return nil, fmt.Errorf("DOCX append is not supported; use edit_block for existing DOCX")
		}
		if err := replaceDocument(ctx, path, false, func(out io.Writer, _ *os.File, _ os.FileInfo) error {
			return document.WriteDOCXTo(out, content)
		}); err != nil {
			return nil, err
		}
	case ".pdf":
		return nil, fmt.Errorf("PDF creation is handled by write_pdf")
	default:
		if err := writeTextFile(ctx, path, content, mode); err != nil {
			return nil, err
		}
	}

	lines := 0
	if content != "" {
		lines = strings.Count(content, "\n")
		if !strings.HasSuffix(content, "\n") {
			lines++
		}
	}
	return textResult(fmt.Sprintf("Successfully wrote to %s (%d lines) ", path, lines)), nil
}

func editBlock(ctx context.Context, args map[string]any) (any, error) {
	path := optString(args, "file_path", "")
	if path == "" {
		path = optString(args, "path", "")
	}
	if path == "" {
		return nil, fmt.Errorf("missing file_path")
	}
	if err := enforcePath(path); err != nil {
		return nil, err
	}

	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".xls" {
		return nil, fmt.Errorf("legacy XLS workbooks are not supported; convert the file to XLSX")
	}
	if ext == ".xlsx" || ext == ".xlsm" || ext == ".xltx" || ext == ".xltm" {
		rangeSpec := optString(args, "range", "")
		content, ok := args["content"]
		if !ok {
			return nil, fmt.Errorf("content is required for Excel edit_block")
		}
		if err := replaceDocument(ctx, path, true, func(out io.Writer, input *os.File, _ os.FileInfo) error {
			return document.EditExcelRangeTo(out, input, ext, rangeSpec, content)
		}); err != nil {
			return nil, err
		}
		return textResult(fmt.Sprintf("Successfully updated range %s in %s", rangeSpec, path)), nil
	}

	old, oldOK := args["old_string"].(string)
	newValue, newOK := args["new_string"].(string)
	if !oldOK || !newOK || old == "" {
		return nil, fmt.Errorf("old_string and new_string must be strings; old_string must be nonempty")
	}
	expected, err := strictPositiveInt(args, "expected_replacements", 1)
	if err != nil {
		return nil, err
	}
	if ext == ".docx" {
		if err := replaceDocument(ctx, path, true, func(out io.Writer, input *os.File, info os.FileInfo) error {
			return document.EditDOCXTo(out, input, info.Size(), old, newValue, expected)
		}); err != nil {
			return nil, err
		}
		return textResult(fmt.Sprintf("Successfully applied %d edit(s) to %s", expected, path)), nil
	}

	return editTextFile(ctx, path, old, newValue, expected)
}

func extractText(v any) string {
	m, _ := v.(map[string]any)
	items, _ := m["content"].([]any)
	var parts []string
	for _, item := range items {
		obj, _ := item.(map[string]any)
		if obj["type"] == "text" {
			if s, ok := obj["text"].(string); ok {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "\n")
}
