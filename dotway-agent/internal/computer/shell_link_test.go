package computer

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"unicode/utf16"
)

func le32(v uint32) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, v); return b }
func le16(v uint16) []byte { b := make([]byte, 2); binary.LittleEndian.PutUint16(b, v); return b }

func utf16le(s string) []byte {
	var out []byte
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, le16(u)...)
	}
	return out
}

// buildLink writes a minimal MS-SHLLINK file: optional ID list, LinkInfo with
// an ANSI local base path, Unicode StringData arguments and optional
// EnvironmentVariableDataBlock.
func buildLink(t *testing.T, base, args, env string, idList bool) []byte {
	t.Helper()
	flags := uint32(linkIsUnicode)
	header := make([]byte, 0x4C)
	copy(header, le32(0x4C))
	var body []byte
	if idList {
		flags |= linkHasTargetIDList
		body = append(body, le16(4)...)
		body = append(body, 2, 0, 0, 0)
	}
	if base != "" {
		flags |= linkHasLinkInfo
		path := append([]byte(base), 0)
		suffix := []byte{0}
		size := 0x1C + len(path) + len(suffix)
		info := append(le32(uint32(size)), le32(0x1C)...)
		info = append(info, le32(linkInfoVolumeIDAndLocalBasePath)...)
		info = append(info, le32(0)...)                      // VolumeIDOffset (unused here)
		info = append(info, le32(0x1C)...)                   // LocalBasePathOffset
		info = append(info, le32(0)...)                      // CommonNetworkRelativeLinkOffset
		info = append(info, le32(uint32(0x1C+len(path)))...) // CommonPathSuffixOffset
		info = append(info, path...)
		info = append(info, suffix...)
		body = append(body, info...)
	}
	if args != "" {
		flags |= linkHasArguments
		body = append(body, le16(uint16(len(utf16.Encode([]rune(args)))))...)
		body = append(body, utf16le(args)...)
	}
	if env != "" {
		block := append(le32(0x314), le32(envVariableBlockSignature)...)
		ansi := make([]byte, 260)
		copy(ansi, env)
		uni := make([]byte, 520)
		copy(uni, utf16le(env))
		block = append(block, ansi...)
		block = append(block, uni...)
		body = append(body, block...)
	}
	body = append(body, le32(0)...) // TerminalBlock
	copy(header[0x14:], le32(flags))
	return append(header, body...)
}

func TestParseShellLinkLocalPathAndArguments(t *testing.T) {
	data := buildLink(t, `C:\Program Files (x86)\Microsoft Office\root\Office16\EXCEL.EXE`, "/x", "", true)
	got, err := parseShellLink(data)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != `C:\Program Files (x86)\Microsoft Office\root\Office16\EXCEL.EXE` || got.Arguments != "/x" {
		t.Fatalf("unexpected target %#v", got)
	}
}

func TestParseShellLinkEnvironmentBlockOnly(t *testing.T) {
	data := buildLink(t, "", "", `%ProgramFiles%\App\app.exe`, false)
	got, err := parseShellLink(data)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != "" || got.EnvPath != `%ProgramFiles%\App\app.exe` {
		t.Fatalf("unexpected target %#v", got)
	}
}

func TestParseShellLinkRejectsGarbage(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("not a link"), make([]byte, 0x4C), buildLink(t, "", "", "", false)} {
		if _, err := parseShellLink(data); err == nil {
			t.Fatalf("garbage accepted: %d bytes", len(data))
		}
	}
	// A truncated LinkInfo must not panic.
	full := buildLink(t, `C:\a.exe`, "", "", false)
	for n := 0x4C; n < len(full); n++ {
		_, _ = parseShellLink(full[:n])
	}
}

// DOTWAY_TEST_LNK points at a real shortcut (for example the Office
// Excel.lnk copied from a test machine); the file is not kept in the repo.
func TestParseShellLinkRealFile(t *testing.T) {
	path := os.Getenv("DOTWAY_TEST_LNK")
	if path == "" {
		t.Skip("DOTWAY_TEST_LNK not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseShellLink(data)
	if err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("DOTWAY_TEST_LNK_TARGET"); want != "" && !strings.EqualFold(got.Path, want) {
		t.Fatalf("target %q, want %q (%#v)", got.Path, want, got)
	}
	t.Logf("target=%q env=%q args=%q", got.Path, got.EnvPath, got.Arguments)
}
