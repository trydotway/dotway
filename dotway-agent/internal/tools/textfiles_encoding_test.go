package tools

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func utf16Fixture(text string, order binary.ByteOrder, bom []byte) []byte {
	runes := utf16.Encode([]rune(text))
	out := append([]byte(nil), bom...)
	for _, r := range runes {
		var pair [2]byte
		order.PutUint16(pair[:], r)
		out = append(out, pair[:]...)
	}
	return out
}

func TestReadFileNormalizesWindowsUnicodeText(t *testing.T) {
	const content = "Việt Nam · 日本語 · 😀\r\nsecond line\r\n"
	cases := map[string][]byte{
		"utf8":     []byte(content),
		"utf8-bom": append([]byte{0xef, 0xbb, 0xbf}, []byte(content)...),
		"utf16-le": utf16Fixture(content, binary.LittleEndian, []byte{0xff, 0xfe}),
		"utf16-be": utf16Fixture(content, binary.BigEndian, []byte{0xfe, 0xff}),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "unicode.txt")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := readFile(context.Background(), map[string]any{"path": path, "offset": 0, "length": 2})
			if err != nil {
				t.Fatal(err)
			}
			text := extractText(result)
			if !strings.Contains(text, "Việt Nam · 日本語 · 😀") || !strings.Contains(text, "second line") ||
				strings.ContainsRune(text, '\u0000') || strings.ContainsRune(text, '\ufffd') {
				t.Fatalf("Unicode text was not preserved: %q", text)
			}
		})
	}
}

func TestReadFileRejectsInvalidUnmarkedText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.txt")
	if err := os.WriteFile(path, []byte{0xff, 0x00, 0xfe, '\n'}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(context.Background(), map[string]any{"path": path}); err == nil ||
		!strings.Contains(err.Error(), "not valid UTF-8") {
		t.Fatalf("invalid unmarked text was not rejected: %v", err)
	}
}
