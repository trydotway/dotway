package document

import (
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateDOCXOutlineIncludesHeadingsAndTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "created.docx")
	markdown := "# Report\n\n| Name | Value |\n| --- | --- |\n| Alpha | 1 |\n| Beta | 2 |"
	if err := CreateDOCX(path, markdown); err != nil {
		t.Fatal(err)
	}

	outline, err := ReadDOCX(path, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`w:p style="Heading1"`,
		`<w:t>Report</w:t>`,
		`1 tables`,
		`<w:tc>Name</w:tc>`,
		`<w:tc>Beta</w:tc>`,
	} {
		if !strings.Contains(outline, expected) {
			t.Fatalf("outline missing %q:\n%s", expected, outline)
		}
	}

	raw, err := ReadDOCX(path, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "[DOCX XML: lines 1-") || !strings.Contains(raw, "<w:document") {
		t.Fatalf("unexpected raw XML page:\n%s", raw)
	}
}

func TestDOCXOutlineReportsHeadersFootersAndImages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rich.docx")
	if err := CreateDOCX(path, "Body"); err != nil {
		t.Fatal(err)
	}
	parts, err := readDOCXParts(path)
	if err != nil {
		t.Fatal(err)
	}
	parts["word/header1.xml"] = []byte(`<?xml version="1.0"?><w:hdr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:r><w:t>Header text</w:t></w:r></w:p></w:hdr>`)
	parts["word/footer1.xml"] = []byte(`<?xml version="1.0"?><w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:r><w:t>Footer text</w:t></w:r></w:p></w:ftr>`)
	parts["word/media/image1.png"] = []byte("preserve-image-bytes")
	parts["customXml/item1.xml"] = []byte(`<custom keep="true">untouched</custom>`)
	parts["word/_rels/document.xml.rels"] = []byte(strings.Replace(
		string(parts["word/_rels/document.xml.rels"]),
		"</Relationships>",
		`<Relationship Id="rIdImage1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image1.png"/></Relationships>`,
		1,
	))
	if err := writeDOCXParts(path, parts); err != nil {
		t.Fatal(err)
	}

	outline, err := ReadDOCX(path, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"1 headers",
		"1 footers",
		"1 image relationships",
		"[header word/header1.xml] Header text",
		"[footer word/footer1.xml] Footer text",
		"[image word/_rels/document.xml.rels#rIdImage1] media/image1.png",
	} {
		if !strings.Contains(outline, expected) {
			t.Fatalf("outline missing %q:\n%s", expected, outline)
		}
	}

	beforeImage := append([]byte(nil), parts["word/media/image1.png"]...)
	beforeCustom := append([]byte(nil), parts["customXml/item1.xml"]...)
	if err := EditDOCX(
		path,
		`<w:t xml:space="preserve">Body</w:t>`,
		`<w:t xml:space="preserve">Edited body</w:t>`,
		1,
	); err != nil {
		t.Fatal(err)
	}
	edited, err := readDOCXParts(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(edited["word/media/image1.png"], beforeImage) {
		t.Fatal("image part changed during surgical edit")
	}
	if !bytes.Equal(edited["customXml/item1.xml"], beforeCustom) {
		t.Fatal("custom OOXML part changed during surgical edit")
	}
	for name, raw := range edited {
		if !strings.HasSuffix(strings.ToLower(name), ".xml") && !strings.HasSuffix(strings.ToLower(name), ".rels") {
			continue
		}
		var value any
		if err := xml.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s is invalid XML after repack: %v", name, err)
		}
	}
}

func TestEditDOCXMismatchDoesNotRewritePackage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "atomic.docx")
	if err := CreateDOCX(path, "Original"); err != nil {
		t.Fatal(err)
	}
	before, err := readFileBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := sha256.Sum256(before)

	err = EditDOCX(path, "<w:t>missing</w:t>", "<w:t>new</w:t>", 1)
	if err == nil || !strings.Contains(err.Error(), "found 0") {
		t.Fatalf("error = %v", err)
	}
	after, err := readFileBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	afterHash := sha256.Sum256(after)
	if beforeHash != afterHash {
		t.Fatal("DOCX changed after rejected edit")
	}
}

func readFileBytes(path string) ([]byte, error) {
	parts, err := readDOCXParts(path)
	if err != nil {
		return nil, err
	}
	var combined []byte
	names := []string{"[Content_Types].xml", "word/document.xml", "word/styles.xml"}
	for _, name := range names {
		combined = append(combined, parts[name]...)
	}
	return combined, nil
}
