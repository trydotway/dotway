package document

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	docxContentTypes = "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>" +
		"<Types xmlns=\"http://schemas.openxmlformats.org/package/2006/content-types\">" +
		"<Default Extension=\"rels\" ContentType=\"application/vnd.openxmlformats-package.relationships+xml\"/>" +
		"<Default Extension=\"xml\" ContentType=\"application/xml\"/>" +
		"<Override PartName=\"/word/document.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml\"/>" +
		"<Override PartName=\"/word/styles.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml\"/>" +
		"</Types>"

	docxRootRels = "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>" +
		"<Relationships xmlns=\"http://schemas.openxmlformats.org/package/2006/relationships\">" +
		"<Relationship Id=\"rId1\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument\" Target=\"word/document.xml\"/>" +
		"</Relationships>"

	docxDocumentRels = "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>" +
		"<Relationships xmlns=\"http://schemas.openxmlformats.org/package/2006/relationships\">" +
		"<Relationship Id=\"rId1\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles\" Target=\"styles.xml\"/>" +
		"</Relationships>"

	docxStyles = "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>" +
		"<w:styles xmlns:w=\"http://schemas.openxmlformats.org/wordprocessingml/2006/main\">" +
		"<w:style w:type=\"paragraph\" w:default=\"1\" w:styleId=\"Normal\"><w:name w:val=\"Normal\"/></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading1\"><w:name w:val=\"heading 1\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/><w:pPr><w:outlineLvl w:val=\"0\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"32\"/></w:rPr></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading2\"><w:name w:val=\"heading 2\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/><w:pPr><w:outlineLvl w:val=\"1\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"28\"/></w:rPr></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading3\"><w:name w:val=\"heading 3\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/><w:pPr><w:outlineLvl w:val=\"2\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"24\"/></w:rPr></w:style>" +
		"</w:styles>"
)

type docxTextPiece struct {
	Text     string
	Preserve bool
}

type docxChild struct {
	Index int
	Type  string
	Style string
	Texts []docxTextPiece
	Cells []string
}

func CreateDOCX(path, markdown string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeDOCXFile(path, func(w io.Writer) error {
		return WriteDOCXTo(w, markdown)
	})
}

func WriteDOCXTo(w io.Writer, markdown string) error {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var body strings.Builder
	for index := 0; index < len(lines); {
		if rows, next, ok := markdownTable(lines, index); ok {
			writeDOCXTable(&body, rows)
			index = next
			continue
		}
		writeDOCXParagraph(&body, lines[index])
		index++
	}
	body.WriteString("<w:sectPr><w:pgSz w:w=\"11906\" w:h=\"16838\"/><w:pgMar w:top=\"1440\" w:right=\"1440\" w:bottom=\"1440\" w:left=\"1440\"/></w:sectPr>")

	documentXML := "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>" +
		"<w:document xmlns:w=\"http://schemas.openxmlformats.org/wordprocessingml/2006/main\" xmlns:r=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships\">" +
		"<w:body>" + body.String() + "</w:body></w:document>"

	parts := map[string][]byte{
		"[Content_Types].xml":          []byte(docxContentTypes),
		"_rels/.rels":                  []byte(docxRootRels),
		"word/document.xml":            []byte(documentXML),
		"word/styles.xml":              []byte(docxStyles),
		"word/_rels/document.xml.rels": []byte(docxDocumentRels),
	}
	return encodeDOCXParts(w, parts)
}

func writeDOCXParagraph(body *strings.Builder, line string) {
	level, text := headingLine(line)
	if line == "" {
		body.WriteString("<w:p/>")
		return
	}
	if level > 0 {
		body.WriteString("<w:p><w:pPr><w:pStyle w:val=\"Heading")
		body.WriteString(strconv.Itoa(level))
		body.WriteString("\"/></w:pPr><w:r><w:t>")
		body.WriteString(escapeXMLText(text))
		body.WriteString("</w:t></w:r></w:p>")
		return
	}
	body.WriteString("<w:p><w:r><w:t xml:space=\"preserve\">")
	body.WriteString(escapeXMLText(line))
	body.WriteString("</w:t></w:r></w:p>")
}

func markdownTable(lines []string, start int) ([][]string, int, bool) {
	if start+1 >= len(lines) {
		return nil, start, false
	}
	header, ok := splitMarkdownTableRow(lines[start])
	if !ok || !isMarkdownTableSeparator(lines[start+1], len(header)) {
		return nil, start, false
	}
	rows := [][]string{header}
	index := start + 2
	for index < len(lines) {
		row, ok := splitMarkdownTableRow(lines[index])
		if !ok {
			break
		}
		for len(row) < len(header) {
			row = append(row, "")
		}
		if len(row) > len(header) {
			row = row[:len(header)]
		}
		rows = append(rows, row)
		index++
	}
	return rows, index, true
}

func splitMarkdownTableRow(line string) ([]string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "|") {
		return nil, false
	}
	trimmed = strings.TrimPrefix(strings.TrimSuffix(trimmed, "|"), "|")
	parts := strings.Split(trimmed, "|")
	if len(parts) < 2 {
		return nil, false
	}
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts, true
}

func isMarkdownTableSeparator(line string, columns int) bool {
	cells, ok := splitMarkdownTableRow(line)
	if !ok || len(cells) != columns {
		return false
	}
	for _, cell := range cells {
		cell = strings.TrimSpace(strings.Trim(cell, ":"))
		if len(cell) < 3 || strings.Trim(cell, "-") != "" {
			return false
		}
	}
	return true
}

func writeDOCXTable(body *strings.Builder, rows [][]string) {
	body.WriteString("<w:tbl><w:tblPr><w:tblW w:w=\"0\" w:type=\"auto\"/></w:tblPr>")
	for rowIndex, row := range rows {
		body.WriteString("<w:tr>")
		for _, cell := range row {
			body.WriteString("<w:tc><w:p><w:r>")
			if rowIndex == 0 {
				body.WriteString("<w:rPr><w:b/></w:rPr>")
			}
			body.WriteString("<w:t xml:space=\"preserve\">")
			body.WriteString(escapeXMLText(cell))
			body.WriteString("</w:t></w:r></w:p></w:tc>")
		}
		body.WriteString("</w:tr>")
	}
	body.WriteString("</w:tbl>")
}

func headingLine(line string) (int, string) {
	for level := 3; level >= 1; level-- {
		prefix := strings.Repeat("#", level) + " "
		if strings.HasPrefix(line, prefix) {
			return level, strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return 0, line
}

func escapeXMLText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func readDOCXParts(path string) (map[string][]byte, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return decodeDOCXParts(r.File)
}

func readDOCXPartsFrom(input io.ReaderAt, size int64) (map[string][]byte, error) {
	r, err := zip.NewReader(input, size)
	if err != nil {
		return nil, err
	}
	return decodeDOCXParts(r.File)
}

// DOCX decompression bounds (T066). A small package can expand to gigabytes,
// so total decompressed bytes and part count are capped. The byte limit
// matches the PDF staging limit. Variables so tests can lower them.
var (
	docxMaxDecompressedBytes int64 = 256 << 20
	docxMaxParts                   = 10000
)

func decodeDOCXParts(files []*zip.File) (map[string][]byte, error) {
	if len(files) > docxMaxParts {
		return nil, fmt.Errorf("DOCX package has too many parts (%d > %d)", len(files), docxMaxParts)
	}
	parts := make(map[string][]byte, len(files))
	remaining := docxMaxDecompressedBytes
	for _, f := range files {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, remaining+1))
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > remaining {
			return nil, fmt.Errorf("DOCX package exceeds the %d-byte decompression limit", docxMaxDecompressedBytes)
		}
		remaining -= int64(len(data))
		parts[f.Name] = data
	}
	return parts, nil
}

func writeDOCXFile(path string, write func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dotway-docx-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func writeDOCXParts(path string, parts map[string][]byte) error {
	return writeDOCXFile(path, func(w io.Writer) error {
		return encodeDOCXParts(w, parts)
	})
}

func encodeDOCXParts(out io.Writer, parts map[string][]byte) error {
	zw := zip.NewWriter(out)
	names := make([]string, 0, len(parts))
	for name := range parts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := w.Write(parts[name]); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func ReadDOCX(path string, offset, length int) (string, error) {
	parts, err := readDOCXParts(path)
	if err != nil {
		return "", err
	}
	return readDOCXText(parts, offset, length)
}

func ReadDOCXFrom(input io.ReaderAt, size int64, offset, length int) (string, error) {
	parts, err := readDOCXPartsFrom(input, size)
	if err != nil {
		return "", err
	}
	return readDOCXText(parts, offset, length)
}

func readDOCXText(parts map[string][]byte, offset, length int) (string, error) {
	raw := parts["word/document.xml"]
	if len(raw) == 0 {
		return "", errors.New("DOCX is missing word/document.xml")
	}
	pretty := prettyXMLPreserve(string(raw))
	if offset != 0 {
		return docxXMLPage(pretty, offset, length), nil
	}
	return docxOutline(parts, pretty)
}

func docxXMLPage(pretty string, offset, length int) string {
	lines := strings.Split(strings.TrimSpace(pretty), "\n")
	if length <= 0 {
		length = 1000
	}
	start := 0
	displayStart := 1
	if offset < 0 {
		start = len(lines) + offset
		if start < 0 {
			start = 0
		}
		displayStart = start + 1
	} else if offset > 0 {
		start = offset - 1
		if start > len(lines) {
			start = len(lines)
		}
		displayStart = start + 1
	}
	end := start + length
	if end > len(lines) {
		end = len(lines)
	}
	remaining := len(lines) - end
	return fmt.Sprintf("[DOCX XML: lines %d-%d of %d (%d remaining)]\n%s",
		displayStart, end, len(lines), remaining, strings.Join(lines[start:end], "\n"))
}

func docxOutline(parts map[string][]byte, pretty string) (string, error) {
	dec := xml.NewDecoder(strings.NewReader(pretty))
	depth := 0
	bodyDepth := -1
	inBody := false
	var current *docxChild
	var children []docxChild
	var inText bool
	var textPreserve bool
	var textBuf strings.Builder
	var currentCell strings.Builder
	var inCell bool
	paragraphs, tables, images := 0, 0, 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "body" {
				inBody = true
				bodyDepth = depth
			} else if inBody && depth == bodyDepth+1 {
				current = &docxChild{Index: len(children), Type: t.Name.Local}
				switch t.Name.Local {
				case "p":
					paragraphs++
				case "tbl":
					tables++
				}
			}
			if current != nil {
				switch t.Name.Local {
				case "pStyle":
					for _, a := range t.Attr {
						if a.Name.Local == "val" {
							current.Style = a.Value
						}
					}
				case "t":
					inText = true
					textPreserve = false
					textBuf.Reset()
					for _, a := range t.Attr {
						if a.Name.Local == "space" && a.Value == "preserve" {
							textPreserve = true
						}
					}
				case "tc":
					inCell = true
					currentCell.Reset()
				case "drawing", "pict":
					images++
				}
			}
			depth++
		case xml.CharData:
			if inText {
				textBuf.Write([]byte(t))
			}
		case xml.EndElement:
			depth--
			if current != nil {
				switch t.Name.Local {
				case "t":
					piece := docxTextPiece{Text: textBuf.String(), Preserve: textPreserve}
					current.Texts = append(current.Texts, piece)
					if inCell {
						if currentCell.Len() > 0 {
							currentCell.WriteByte(' ')
						}
						currentCell.WriteString(piece.Text)
					}
					inText = false
				case "tc":
					current.Cells = append(current.Cells, strings.TrimSpace(currentCell.String()))
					inCell = false
				}
				if inBody && depth == bodyDepth+1 && t.Name.Local == current.Type {
					children = append(children, *current)
					current = nil
				}
			}
			if t.Name.Local == "body" {
				inBody = false
				bodyDepth = -1
			}
		}
	}

	headers := docxPartSummaries(parts, "word/header")
	footers := docxPartSummaries(parts, "word/footer")
	imageRefs := docxImageRelationships(parts)

	var b strings.Builder
	fmt.Fprintf(&b, "DOCX Outline: %d body children, %d paragraphs, %d tables, %d drawings, %d headers, %d footers, %d image relationships\n",
		len(children), paragraphs, tables, images, len(headers), len(footers), len(imageRefs))
	b.WriteString("Edit with: edit_block(file, old_string=\"<w:t>old text</w:t>\", new_string=\"<w:t>new text</w:t>\")\n")
	b.WriteString("Raw XML: use read_file with offset=1 to see pretty-printed XML for advanced edits.\n")
	b.WriteString("----------------------------------------------------------------------\n")
	for _, item := range headers {
		fmt.Fprintf(&b, "[header %s] %s\n", item.Name, item.Text)
	}
	for _, item := range footers {
		fmt.Fprintf(&b, "[footer %s] %s\n", item.Name, item.Text)
	}
	for _, ref := range imageRefs {
		fmt.Fprintf(&b, "[image %s#%s] %s\n", ref.Part, ref.ID, ref.Target)
	}
	for _, child := range children {
		switch child.Type {
		case "p":
			fmt.Fprintf(&b, "[%d] w:p", child.Index)
			if child.Style != "" {
				fmt.Fprintf(&b, " style=\"%s\"", child.Style)
			}
			if len(child.Texts) == 0 {
				b.WriteString(" (empty)\n")
				continue
			}
			b.WriteByte('\n')
			for _, piece := range child.Texts {
				if piece.Preserve {
					fmt.Fprintf(&b, "  <w:t xml:space=\"preserve\">%s</w:t>\n", piece.Text)
				} else {
					fmt.Fprintf(&b, "  <w:t>%s</w:t>\n", piece.Text)
				}
			}
		case "tbl":
			fmt.Fprintf(&b, "[%d] w:tbl\n", child.Index)
			for _, cell := range child.Cells {
				fmt.Fprintf(&b, "  <w:tc>%s</w:tc>\n", cell)
			}
		case "sectPr":
			fmt.Fprintf(&b, "[%d] w:sectPr (section properties)\n", child.Index)
		default:
			fmt.Fprintf(&b, "[%d] w:%s\n", child.Index, child.Type)
		}
	}
	rawLines := strings.Count(strings.TrimSpace(pretty), "\n") + 1
	fmt.Fprintf(&b, "\nRaw XML: %d lines, %.1fKB.\n", rawLines, float64(len(pretty))/1024)
	b.WriteString("For bulk changes (translation, mass find/replace): use start_process with a script that edits <w:t> elements.")
	return strings.TrimSpace(b.String()), nil
}

type docxPartSummary struct {
	Name string
	Text string
}

type docxImageRef struct {
	Part   string
	ID     string
	Target string
}

type docxRelationship struct {
	ID     string `xml:"Id,attr"`
	Type   string `xml:"Type,attr"`
	Target string `xml:"Target,attr"`
}

type docxRelationships struct {
	Items []docxRelationship `xml:"Relationship"`
}

func docxPartSummaries(parts map[string][]byte, prefix string) []docxPartSummary {
	names := make([]string, 0)
	for name := range parts {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, prefix) && strings.HasSuffix(lower, ".xml") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	summaries := make([]docxPartSummary, 0, len(names))
	for _, name := range names {
		summaries = append(summaries, docxPartSummary{Name: name, Text: docxText(parts[name])})
	}
	return summaries
}

func docxText(raw []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var values []string
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ""
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "t" {
			continue
		}
		var value string
		if err := dec.DecodeElement(&value, &start); err != nil {
			return ""
		}
		if value != "" {
			values = append(values, value)
		}
	}
	return strings.Join(values, " ")
}

func docxImageRelationships(parts map[string][]byte) []docxImageRef {
	var refs []docxImageRef
	for name, raw := range parts {
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, "word/_rels/") || !strings.HasSuffix(lower, ".rels") {
			continue
		}
		var relationships docxRelationships
		if err := xml.Unmarshal(raw, &relationships); err != nil {
			continue
		}
		for _, relationship := range relationships.Items {
			if strings.HasSuffix(strings.ToLower(relationship.Type), "/image") {
				refs = append(refs, docxImageRef{Part: name, ID: relationship.ID, Target: relationship.Target})
			}
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Part == refs[j].Part {
			return refs[i].ID < refs[j].ID
		}
		return refs[i].Part < refs[j].Part
	})
	return refs
}

func prettyXMLPreserve(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, "><", ">\n<")
	lines := strings.Split(raw, "\n")
	indent := 0
	var out strings.Builder
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		closing := strings.HasPrefix(line, "</")
		if closing && indent > 0 {
			indent--
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(strings.Repeat("  ", indent))
		out.WriteString(line)
		selfClose := strings.HasSuffix(line, "/>") || strings.HasPrefix(line, "<?") || strings.HasPrefix(line, "<!")
		inlineClosed := !closing && strings.Contains(line, "</")
		if !closing && !selfClose && !inlineClosed {
			indent++
		}
	}
	return out.String()
}

func EditDOCX(path, oldString, newString string, expected int) error {
	parts, err := readDOCXParts(path)
	if err != nil {
		return err
	}
	return writeDOCXFile(path, func(w io.Writer) error {
		return editDOCXParts(w, parts, oldString, newString, expected)
	})
}

func EditDOCXTo(out io.Writer, input io.ReaderAt, size int64, oldString, newString string, expected int) error {
	parts, err := readDOCXPartsFrom(input, size)
	if err != nil {
		return err
	}
	return editDOCXParts(out, parts, oldString, newString, expected)
}

func editDOCXParts(out io.Writer, parts map[string][]byte, oldString, newString string, expected int) error {
	if oldString == "" {
		return errors.New("old_string is required for DOCX edit")
	}
	if expected <= 0 {
		expected = 1
	}

	names := make([]string, 0)
	for name := range parts {
		lower := strings.ToLower(name)
		if lower == "word/document.xml" ||
			(strings.HasPrefix(lower, "word/header") && strings.HasSuffix(lower, ".xml")) ||
			(strings.HasPrefix(lower, "word/footer") && strings.HasSuffix(lower, ".xml")) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	total := 0
	prettyParts := map[string]string{}
	for _, name := range names {
		pretty := prettyXMLPreserve(string(parts[name]))
		prettyParts[name] = pretty
		total += strings.Count(pretty, oldString)
	}
	if total != expected {
		return fmt.Errorf("expected %d replacements, found %d", expected, total)
	}

	left := expected
	for _, name := range names {
		if left == 0 {
			break
		}
		pretty := prettyParts[name]
		count := strings.Count(pretty, oldString)
		if count == 0 {
			continue
		}
		n := count
		if n > left {
			n = left
		}
		pretty = strings.Replace(pretty, oldString, newString, n)
		parts[name] = []byte(pretty)
		left -= n
	}
	return encodeDOCXParts(out, parts)
}
