package document

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// T070 preparation: PDF read interoperability over neutral synthetic fixtures.
// Historical finding (4ee041f): a Chrome/Node-generated PDF was not read back
// correctly by the Go reader. Each case records whether the expected marker is
// recovered exactly, only after whitespace normalization, not at all, or with
// an error. DOTWAY_QUAL_OUT, when set, receives the matrix as JSON.

type interopCase struct {
	Name      string `json:"name"`
	Generator string `json:"generator"`
	Marker    string `json:"marker"`
	Expect    string `json:"expect"` // "read" or "documented-gap"
	Outcome   string `json:"outcome"`
	Valid     string `json:"pdfcpu_validation"`
	Detail    string `json:"detail,omitempty"`
	data      []byte
}

func pdfcpuRewrite(t *testing.T, in []byte, mutate func(*model.Configuration), op func(*bytes.Reader, *bytes.Buffer, *model.Configuration) error) []byte {
	t.Helper()
	conf := model.NewDefaultConfiguration()
	if mutate != nil {
		mutate(conf)
	}
	var out bytes.Buffer
	if err := op(bytes.NewReader(in), &out, conf); err != nil {
		t.Fatalf("pdfcpu rewrite: %v", err)
	}
	return out.Bytes()
}

func chromePrintPDF(t *testing.T, html string) ([]byte, string) {
	t.Helper()
	chrome, err := exec.LookPath("google-chrome")
	if err != nil {
		return nil, "google-chrome not installed"
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		return nil, "unshare not available"
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.html"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	// Chrome runs in a private network namespace with no network access.
	cmd := exec.CommandContext(ctx, "unshare", "--user", "--map-current-user", "--net", chrome,
		"--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-background-networking", "--user-data-dir="+filepath.Join(dir, "profile"),
		"--no-pdf-header-footer", "--print-to-pdf="+out, "file://"+in)
	cmd.Env = append(os.Environ(), "HOME="+dir)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Sprintf("chrome print failed: %v %s", err, strings.TrimSpace(string(msg)))
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		return nil, err.Error()
	}
	return raw, ""
}

func classifyPDFRead(c *interopCase) {
	result, err := ReadPDFFrom(bytes.NewReader(c.data), int64(len(c.data)), c.Name+".pdf", 0, 100)
	if err != nil {
		c.Outcome, c.Detail = "ERROR", err.Error()
		return
	}
	text := pdfResultText(result)
	compact := strings.Join(strings.Fields(text), "")
	switch {
	case strings.Contains(text, c.Marker):
		c.Outcome = "EXACT"
	case strings.Contains(compact, strings.Join(strings.Fields(c.Marker), "")):
		c.Outcome, c.Detail = "NORMALIZED", "marker recovered only after removing whitespace"
	default:
		snippet := text
		if len(snippet) > 160 {
			snippet = snippet[:160]
		}
		c.Outcome, c.Detail = "MISSING", fmt.Sprintf("extracted %q", snippet)
	}
}

func TestPDFReadInteroperabilityMatrix(t *testing.T) {
	marker := "AlphaMarker"
	base := syntheticPDF([]string{marker + " one", "BetaMarker two"}, pdfFixtureOptions{})
	cases := []*interopCase{
		{Name: "classic-xref", Generator: "handwritten PDF 1.4, classic xref, Helvetica", Marker: marker, Expect: "read", data: base},
		{Name: "flate-content", Generator: "handwritten, FlateDecode content stream", Marker: marker, Expect: "read",
			data: syntheticPDF([]string{marker + " one"}, pdfFixtureOptions{flate: true})},
		{Name: "kerned-tj", Generator: "handwritten, TJ array with small kerning adjustments", Marker: marker, Expect: "read",
			data: syntheticPDF([]string{marker}, pdfFixtureOptions{ops: func(int, string) string { return "[(Alpha) 15 (Mark) 10 (er)] TJ" }})},
		{Name: "per-glyph-positioned", Generator: "handwritten, one positioned Tj per glyph (typical of layout engines)", Marker: marker, Expect: "read",
			data: syntheticPDF([]string{marker}, pdfFixtureOptions{ops: func(_ int, text string) string {
				var b strings.Builder
				for i, r := range text {
					fmt.Fprintf(&b, "1 0 0 1 %d 720 Tm (%s) Tj ", 72+7*i, pdfEscape(string(r)))
				}
				return b.String()
			}})},
		{Name: "winansi-accent", Generator: "handwritten, WinAnsi accented character", Marker: "Café" + "Marker", Expect: "read",
			data: syntheticPDF([]string{"x"}, pdfFixtureOptions{ops: func(int, string) string { return `(Caf\351Marker) Tj` }})},
		{Name: "incremental-update", Generator: "handwritten base plus appended revision (/Prev)", Marker: "GammaMarker", Expect: "read",
			data: incrementalPDF([]string{"stale text", "BetaMarker two"}, "GammaMarker revised")},
		{Name: "xref-and-object-streams", Generator: "pdfcpu rewrite (object streams + xref stream; what Dotway write_pdf modifications emit)", Marker: marker, Expect: "read",
			data: pdfcpuRewrite(t, base, nil, func(r *bytes.Reader, w *bytes.Buffer, c *model.Configuration) error { return api.Optimize(r, w, c) })},
		{Name: "encrypted-aes256-empty-user-password", Generator: "pdfcpu AES-256 encryption, empty user password", Marker: marker, Expect: "documented-gap",
			data: pdfcpuRewrite(t, base, func(c *model.Configuration) {
				c.UserPW, c.OwnerPW, c.EncryptUsingAES, c.EncryptKeyLength = "", "synthetic-owner", true, 256
			}, func(r *bytes.Reader, w *bytes.Buffer, c *model.Configuration) error { return api.Encrypt(r, w, c) })},
	}
	html := `<!doctype html><html><head><meta charset="utf-8"></head><body><p>` + marker + ` page one</p><p style="break-before: page">BetaMarker page two</p></body></html>`
	if raw, skip := chromePrintPDF(t, html); skip == "" {
		cases = append(cases, &interopCase{Name: "chrome-print", Generator: "google-chrome --print-to-pdf (same engine family as the Node baseline's md-to-pdf)", Marker: marker, Expect: "read", data: raw})
	} else {
		cases = append(cases, &interopCase{Name: "chrome-print", Generator: "google-chrome --print-to-pdf", Marker: marker, Expect: "read", Outcome: "SKIPPED", Detail: skip})
	}
	if path, err := exec.LookPath("google-chrome"); err == nil {
		t.Setenv("DOTWAY_PDF_CHROME", path)
		out := filepath.Join(t.TempDir(), "dotway.pdf")
		if err := WriteMarkdownPDF(out, "# "+marker+"\n\nGo write_pdf body", nil); err == nil {
			raw, _ := os.ReadFile(out)
			cases = append(cases, &interopCase{Name: "dotway-write-pdf", Generator: "Dotway write_pdf (chromedp)", Marker: marker, Expect: "read", data: raw})
		}
	}

	for _, c := range cases {
		if c.Outcome == "SKIPPED" {
			continue
		}
		path := filepath.Join(t.TempDir(), c.Name+".pdf")
		if err := os.WriteFile(path, c.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ValidatePDF(path); err != nil {
			c.Valid = "invalid: " + err.Error()
		} else {
			c.Valid = "valid"
		}
		classifyPDFRead(c)
		t.Logf("%-38s %-10s pdfcpu=%-6s %s", c.Name, c.Outcome, strings.SplitN(c.Valid, ":", 2)[0], c.Detail)
	}
	if out := os.Getenv("DOTWAY_QUAL_OUT"); out != "" {
		raw, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.WriteFile(filepath.Join(out, "pdf-interop.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cases {
		if c.Expect == "read" && c.Outcome != "SKIPPED" && c.Outcome != "EXACT" && c.Outcome != "NORMALIZED" {
			t.Errorf("%s: expected marker %q to be recovered, got %s (%s)", c.Name, c.Marker, c.Outcome, c.Detail)
		}
		if c.Expect == "documented-gap" && c.Outcome == "MISSING" {
			t.Errorf("%s: unsupported input returned success without the content; it must fail explicitly", c.Name)
		}
	}
}
