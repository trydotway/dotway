package document

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	pdflib "github.com/ledongthuc/pdf"
)

func ReadPDF(path string, offset, length int) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return ReadPDFFrom(f, info.Size(), path, offset, length)
}

func ReadPDFFrom(input io.ReaderAt, size int64, path string, offset, length int) (map[string]any, error) {
	return ReadPDFFromContext(context.Background(), input, size, path, offset, length)
}

// ReadPDFFromContext stops between pages once ctx is cancelled (T066), so a
// long multi-page extraction does not keep running after the caller gave up.
// Successful output is identical to ReadPDFFrom.
func ReadPDFFromContext(ctx context.Context, input io.ReaderAt, size int64, path string, offset, length int) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r, err := pdflib.NewReader(input, size)
	if err != nil {
		return nil, err
	}
	total := r.NumPage()
	start := offset
	if start < 0 {
		start = total + start
		if start < 0 {
			start = 0
		}
	}
	if start > total {
		start = total
	}
	if length <= 0 {
		length = total
	}
	end := start + length
	if end > total {
		end = total
	}

	content := []any{
		map[string]any{"type": "text", "text": fmt.Sprintf("PDF file: %s (%d pages) \n", path, total)},
	}
	pageNumbers := make([]int, 0, end-start)
	for i := start + 1; i <= end; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := r.Page(i)
		// Resource names such as /F1 are page-scoped: pages from different
		// sources (merge/insert) may bind the same name to different fonts, so
		// each page is decoded with its own font map.
		fonts := make(map[string]*pdflib.Font)
		for _, name := range p.Fonts() {
			font := p.Font(name)
			fonts[name] = &font
		}
		text, err := pageText(p, fonts)
		if err != nil {
			return nil, err
		}
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.TrimSpace(text)
		content = append(content, map[string]any{
			"type": "text",
			"text": fmt.Sprintf("<!-- Page: %d -->\n%s\n", i, text),
		})
		pageNumbers = append(pageNumbers, i)
	}
	return map[string]any{
		"content": content,
		"structuredContent": map[string]any{
			"page_count":     total,
			"page_start":     start,
			"page_end":       end,
			"pages_returned": pageNumbers,
		},
	}, nil
}
