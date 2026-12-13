package document

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	goldhtml "github.com/yuin/goldmark/renderer/html"
)

type PDFRenderer struct {
	once   sync.Once
	slot   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	err    error
}

var globalPDFRenderer PDFRenderer

func (r *PDFRenderer) init() {
	r.once.Do(func() {
		opts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("headless", true),
			chromedp.Flag("disable-gpu", true),
			chromedp.Flag("no-first-run", true),
			chromedp.Flag("no-default-browser-check", true),
			chromedp.Flag("disable-background-networking", true),
		)
		if p := chromeExecutable(); p != "" {
			opts = append(opts, chromedp.ExecPath(p))
		}
		r.ctx, r.cancel = chromedp.NewExecAllocator(context.Background(), opts...)
		r.slot = make(chan struct{}, 1)
		r.slot <- struct{}{}
	})
}

func chromeExecutable() string {
	for _, key := range []string{"DOTWAY_PDF_CHROME", "DOTWAY_XRAY_EXECUTABLE_PATH", "DOTB_XRAY_EXECUTABLE_PATH"} {
		if p := strings.TrimSpace(os.Getenv(key)); p != "" {
			return p
		}
	}
	return ""
}

func RenderMarkdownPDF(markdown string, options map[string]any) ([]byte, error) {
	return RenderMarkdownPDFContext(context.Background(), markdown, options)
}

func RenderMarkdownPDFContext(ctx context.Context, markdown string, options map[string]any) ([]byte, error) {
	return globalPDFRenderer.render(ctx, markdown, options)
}

func (r *PDFRenderer) render(parent context.Context, markdown string, options map[string]any) ([]byte, error) {
	r.init()
	if r.err != nil {
		return nil, r.err
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	select {
	case <-parent.Done():
		return nil, parent.Err()
	case <-r.slot:
	}
	defer func() { r.slot <- struct{}{} }()

	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithRendererOptions(goldhtml.WithUnsafe()),
	)
	var body bytes.Buffer
	if err := md.Convert([]byte(markdown), &body); err != nil {
		return nil, err
	}

	doc := "<!doctype html><html><head><meta charset=\"utf-8\">" +
		"<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; " +
		"base-uri 'none'; form-action 'none'; img-src data: http: https:; " +
		"style-src 'unsafe-inline' http: https:; font-src data: http: https:\">" +
		"<style>" +
		"@page { size: A4; margin: 16mm; }" +
		"html,body { font-family: Arial, \"Noto Sans\", sans-serif; font-size: 11pt; line-height: 1.45; color:#111; }" +
		"h1,h2,h3,h4,h5,h6 { page-break-after: avoid; }" +
		"table { border-collapse: collapse; width:100%; } th,td { border:1px solid #bbb; padding:5px; }" +
		"pre,code { font-family: \"DejaVu Sans Mono\", monospace; white-space: pre-wrap; }" +
		"img,svg { max-width:100%; }" +
		"</style></head><body>" + body.String() + "</body></html>"

	tabCtx, cancel := chromedp.NewContext(r.ctx)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	ctx, timeoutCancel := context.WithTimeout(tabCtx, 30*time.Second)
	defer timeoutCancel()

	var data []byte
	err := chromedp.Run(ctx,
		network.Enable(),
		network.SetBlockedURLs([]string{"file:*", "filesystem:*"}),
		emulation.SetScriptExecutionDisabled(true),
		chromedp.Navigate("about:blank"),
		chromedp.ActionFunc(func(ctx context.Context) error {
			tree, err := page.GetFrameTree().Do(ctx)
			if err != nil {
				return err
			}
			return page.SetDocumentContent(tree.Frame.ID, doc).Do(ctx)
		}),
		chromedp.WaitReady("body", chromedp.ByQuery),
		chromedp.ActionFunc(func(ctx context.Context) error {
			params := page.PrintToPDF().WithPrintBackground(true).WithPreferCSSPageSize(true)
			if v, ok := options["landscape"].(bool); ok {
				params = params.WithLandscape(v)
			}
			if v, ok := number(options["scale"]); ok && v >= 0.1 && v <= 2 {
				params = params.WithScale(v)
			}
			var err error
			data, _, err = params.Do(ctx)
			return err
		}),
	)
	if err != nil {
		return nil, err
	}
	if len(data) < 8 || string(data[:4]) != "%PDF" {
		return nil, errors.New("Chrome returned invalid PDF data")
	}
	return data, nil
}

func WriteMarkdownPDF(path, markdown string, options map[string]any) error {
	return WriteMarkdownPDFContext(context.Background(), path, markdown, options)
}

func WriteMarkdownPDFContext(ctx context.Context, path, markdown string, options map[string]any) error {
	data, err := RenderMarkdownPDFContext(ctx, markdown, options)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return err
	}
	return ValidatePDF(path)
}

func WriteMarkdownPDFTo(ctx context.Context, out io.Writer, markdown string, options map[string]any) error {
	data, err := RenderMarkdownPDFContext(ctx, markdown, options)
	if err != nil {
		return err
	}
	if err := api.Validate(bytes.NewReader(data), nil); err != nil {
		return err
	}
	_, err = out.Write(data)
	return err
}

func ModifyPDF(inputPath, outputPath string, ops []any) error {
	return ModifyPDFContext(context.Background(), inputPath, outputPath, ops)
}

func ModifyPDFContext(ctx context.Context, inputPath, outputPath string, ops []any) error {
	if inputPath == "" || outputPath == "" {
		return errors.New("path and outputPath are required")
	}
	inAbs, _ := filepath.Abs(inputPath)
	outAbs, _ := filepath.Abs(outputPath)
	if inAbs == outAbs {
		return errors.New("outputPath must differ from the original PDF for modifications")
	}
	if _, err := os.Stat(inputPath); err != nil {
		return err
	}

	work, err := os.MkdirTemp("", "dotway-pdf-pages-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	pages, err := extractSinglePages(inputPath, filepath.Join(work, "base"))
	if err != nil {
		return err
	}

	for opIndex, raw := range ops {
		if err := ctx.Err(); err != nil {
			return err
		}
		obj, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("operation %d is invalid", opIndex)
		}
		typ, _ := obj["type"].(string)
		switch typ {
		case "delete":
			indexes, err := intSlice(obj["pageIndexes"])
			if err != nil {
				return fmt.Errorf("delete operation %d: %w", opIndex, err)
			}
			remove := map[int]bool{}
			for _, idx := range indexes {
				if idx < 0 || idx >= len(pages) {
					return fmt.Errorf("delete page index %d out of range", idx)
				}
				remove[idx] = true
			}
			next := make([]string, 0, len(pages)-len(remove))
			for i, p := range pages {
				if !remove[i] {
					next = append(next, p)
				}
			}
			pages = next

		case "insert":
			idx, ok := intValue(obj["pageIndex"])
			if !ok || idx < 0 || idx > len(pages) {
				return errors.New("insert pageIndex out of range")
			}

			insertDir := filepath.Join(work, fmt.Sprintf("insert-%03d", opIndex))
			var source string
			if markdown, ok := obj["markdown"].(string); ok && markdown != "" {
				source = filepath.Join(work, fmt.Sprintf("insert-%03d.pdf", opIndex))
				opts, _ := obj["pdfOptions"].(map[string]any)
				if err := WriteMarkdownPDFContext(ctx, source, markdown, opts); err != nil {
					return err
				}
			} else if p, ok := obj["sourcePdfPath"].(string); ok && p != "" {
				source = p
			} else {
				return errors.New("insert operation requires markdown or sourcePdfPath")
			}

			insertPages, err := extractSinglePages(source, insertDir)
			if err != nil {
				return err
			}
			next := make([]string, 0, len(pages)+len(insertPages))
			next = append(next, pages[:idx]...)
			next = append(next, insertPages...)
			next = append(next, pages[idx:]...)
			pages = next

		default:
			return fmt.Errorf("unsupported PDF operation %q", typ)
		}
	}

	if len(pages) == 0 {
		return errors.New("PDF must contain at least one page")
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(outputPath)
	if err := api.MergeCreateFile(pages, outputPath, false, nil); err != nil {
		return err
	}
	return ValidatePDF(outputPath)
}

func ValidatePDF(path string) error {
	if err := api.ValidateFile(path, nil); err != nil {
		return fmt.Errorf("invalid PDF %s: %w", path, err)
	}
	return nil
}

func PDFPageCount(path string) (int, error) {
	count, err := api.PageCountFile(path)
	if err != nil {
		return 0, err
	}
	if count < 1 {
		return 0, errors.New("PDF contains no pages")
	}
	return count, nil
}

func MergePDF(paths []string, outputPath string) (err error) {
	if len(paths) == 0 {
		return errors.New("at least one input PDF is required")
	}
	for _, path := range paths {
		if err := ValidatePDF(path); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(outputPath), "."+filepath.Base(outputPath)+".*.tmp.pdf")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Remove(tmpPath)
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = api.MergeCreateFile(paths, tmpPath, false, nil); err != nil {
		return err
	}
	if err = ValidatePDF(tmpPath); err != nil {
		return err
	}
	if err = os.Rename(tmpPath, outputPath); err != nil {
		return err
	}
	return nil
}

func SplitPDF(path, outputDir string, span int) ([]string, error) {
	if span < 1 {
		return nil, errors.New("split span must be at least 1")
	}
	if err := ValidatePDF(path); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, err
	}
	if err := api.SplitFile(path, outputDir, span, nil); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		return nil, err
	}
	outputs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || strings.ToLower(filepath.Ext(entry.Name())) != ".pdf" {
			continue
		}
		output := filepath.Join(outputDir, entry.Name())
		if err := ValidatePDF(output); err != nil {
			return nil, err
		}
		outputs = append(outputs, output)
	}
	sort.Strings(outputs)
	if len(outputs) == 0 {
		return nil, errors.New("PDF split produced no output")
	}
	return outputs, nil
}

var pageFileRE = regexp.MustCompile("_page_([0-9]+)[.]pdf$")

func extractSinglePages(source, dir string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := api.ExtractPagesFile(source, dir, nil, nil); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type item struct {
		n int
		p string
	}
	var items []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".pdf") {
			continue
		}
		m := pageFileRE.FindStringSubmatch(e.Name())
		if len(m) != 2 {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		items = append(items, item{n: n, p: filepath.Join(dir, e.Name())})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].n < items[j].n })
	out := make([]string, len(items))
	for i := range items {
		out[i] = items[i].p
	}
	if len(out) == 0 {
		return nil, errors.New("PDF contains no extractable pages")
	}
	return out, nil
}

func intSlice(v any) ([]int, error) {
	raw, ok := v.([]any)
	if !ok {
		return nil, errors.New("pageIndexes must be an array")
	}
	out := make([]int, 0, len(raw))
	for _, x := range raw {
		n, ok := intValue(x)
		if !ok {
			return nil, errors.New("pageIndexes must contain integers")
		}
		out = append(out, n)
	}
	return out, nil
}

func intValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := strconv.Atoi(string(n))
		return i, err == nil
	}
	return 0, false
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil
	}
	return 0, false
}
