package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"

	textunicode "golang.org/x/text/encoding/unicode"

	"dotway.dev/agent/internal/policy"
)

const maxResponseBytes = 256 * 1024
const maxEditBytes = 64 * 1024 * 1024

var fileLocks [64]sync.Mutex

func lockFile(path string) func() {
	abs, _ := filepath.Abs(path)
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(abs))
	m := &fileLocks[h.Sum32()%uint32(len(fileLocks))]
	m.Lock()
	return m.Unlock
}
func scopedPath(path string) (*os.Root, string, error) {
	m, err := policy.Global()
	if err != nil {
		return nil, "", err
	}
	return m.OpenPath(path)
}

// Write a sibling temporary then rename. All failures before rename preserve the
// original bytes; a no-op edit preserves the inode and modification time.
func writeTextFile(ctx context.Context, path, content, mode string) error {
	if mode != "rewrite" && mode != "append" {
		return fmt.Errorf("mode must be rewrite or append")
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		return err
	}
	defer root.Close()
	unlock := lockFile(filepath.Join(root.Name(), rel))
	defer unlock()
	return atomicTextWrite(root, rel, func(w io.Writer) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if mode == "append" {
			f, _, err := openRegular(root, rel)
			if err == nil {
				defer f.Close()
				if _, err = io.Copy(w, f); err != nil {
					return err
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := io.WriteString(w, content)
		return err
	})
}
func textByteRangeOptions(args map[string]any) (offset, length int, enabled bool, err error) {
	raw, ok := args["options"]
	if !ok || raw == nil {
		return 0, 0, false, nil
	}
	options, ok := raw.(map[string]any)
	if !ok {
		return 0, 0, false, fmt.Errorf("options must be an object")
	}
	_, hasOffset := options["byte_offset"]
	_, hasLength := options["byte_length"]
	if !hasOffset && !hasLength {
		return 0, 0, false, nil
	}
	if !hasLength {
		return 0, 0, false, fmt.Errorf("options.byte_length is required for byte-range reads")
	}
	length, err = strictPositiveInt(options, "byte_length", 0)
	if err != nil || length > maxResponseBytes {
		return 0, 0, false, fmt.Errorf("options.byte_length must be an integer between 1 and %d", maxResponseBytes)
	}
	if hasOffset {
		switch value := options["byte_offset"].(type) {
		case int:
			offset = value
		case float64:
			if math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) || value < 0 || value > math.MaxInt32 {
				return 0, 0, false, fmt.Errorf("options.byte_offset must be a non-negative integer")
			}
			offset = int(value)
		case json.Number:
			value64, parseErr := value.Int64()
			if parseErr != nil || value64 < 0 || value64 > math.MaxInt32 {
				return 0, 0, false, fmt.Errorf("options.byte_offset must be a non-negative integer")
			}
			offset = int(value64)
		default:
			return 0, 0, false, fmt.Errorf("options.byte_offset must be a non-negative integer")
		}
	}
	return offset, length, true, nil
}

// decodedTextReader keeps the public text contract UTF-8 while accepting the
// BOM-tagged UTF-16 files that Windows PowerShell and native editors commonly
// produce. Files without a BOM are treated as UTF-8 and validated while they
// are streamed; no locale/code-page guessing is performed.
func decodedTextReader(f *os.File) (io.Reader, error) {
	reader := bufio.NewReaderSize(f, 64*1024)
	prefix, err := reader.Peek(3)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(prefix) >= 3 && bytes.Equal(prefix[:3], []byte{0xef, 0xbb, 0xbf}) {
		_, _ = reader.Discard(3)
		return reader, nil
	}
	if len(prefix) >= 2 && prefix[0] == 0xff && prefix[1] == 0xfe {
		_, _ = reader.Discard(2)
		return textunicode.UTF16(textunicode.LittleEndian, textunicode.IgnoreBOM).NewDecoder().Reader(reader), nil
	}
	if len(prefix) >= 2 && prefix[0] == 0xfe && prefix[1] == 0xff {
		_, _ = reader.Discard(2)
		return textunicode.UTF16(textunicode.BigEndian, textunicode.IgnoreBOM).NewDecoder().Reader(reader), nil
	}
	return reader, nil
}

func streamTextFileBytes(ctx context.Context, path string, offset, length int) (any, error) {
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
	total := st.Size()
	if int64(offset) > total {
		offset = int(total)
	}
	if _, err = f.Seek(int64(offset), io.SeekStart); err != nil {
		return nil, err
	}
	want := min(int64(length), total-int64(offset))
	raw := make([]byte, int(want))
	n, readErr := io.ReadFull(f, raw)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return nil, readErr
	}
	raw = raw[:n]
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("requested byte range is not valid UTF-8 text")
	}
	remaining := total - int64(offset+n)
	summary := fmt.Sprintf("[Reading %d bytes from byte %d (total: %d bytes, %d remaining)]", n, offset, total, remaining)
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": summary}},
		"structuredContent": map[string]any{
			"path": path, "byte_offset": offset, "bytes": n, "total_bytes": total,
			"remaining_bytes": remaining, "text": string(raw),
		},
	}, nil
}

func streamTextFile(ctx context.Context, path string, offset, length int) (any, error) {
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, _, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	decoded, err := decodedTextReader(f)
	if err != nil {
		return nil, err
	}
	length = min(max(length, 1), 1000)
	tail := offset < 0
	if tail {
		length = readLineLimit()
		if offset >= -length {
			length = -offset
		}
	}
	rows := make([]string, 0, min(length, 128))
	total, bytesUsed := 0, 0
	reader := bufio.NewReaderSize(decoded, 64*1024)
	line := make([]byte, 0, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		selected := tail || (total >= offset && len(rows) < length)
		fragment, readErr := reader.ReadSlice('\n')
		if len(fragment) == 0 && readErr == io.EOF && len(line) == 0 {
			break
		}
		if selected {
			part := fragment
			if readErr != bufio.ErrBufferFull && len(part) > 0 && part[len(part)-1] == '\n' {
				part = part[:len(part)-1]
			}
			if len(line)+len(part) > maxResponseBytes {
				return nil, fmt.Errorf("requested page exceeds %d bytes; use options.byte_offset/options.byte_length for long lines or reduce length", maxResponseBytes)
			}
			line = append(line, part...)
		}
		if readErr == bufio.ErrBufferFull {
			continue
		}
		if readErr != nil && readErr != io.EOF {
			return nil, fmt.Errorf("bounded text read: %w", readErr)
		}
		if selected {
			text := strings.TrimSuffix(string(line), "\r")
			if !utf8.ValidString(text) {
				return nil, fmt.Errorf("file is not valid UTF-8 text and has no supported UTF-16 BOM")
			}
			if tail {
				if len(rows) == length {
					bytesUsed -= len(rows[0])
					copy(rows, rows[1:])
					rows = rows[:len(rows)-1]
				}
				if bytesUsed+len(text) > maxResponseBytes {
					return nil, fmt.Errorf("requested page exceeds %d bytes; reduce length", maxResponseBytes)
				}
				rows = append(rows, text)
				bytesUsed += len(text)
			} else {
				if bytesUsed+len(text)+1 > maxResponseBytes {
					return nil, fmt.Errorf("requested page exceeds %d bytes; reduce length", maxResponseBytes)
				}
				rows = append(rows, text)
				bytesUsed += len(text) + 1
			}
			line = line[:0]
		}
		total++
		if readErr == io.EOF {
			break
		}
	}
	start := min(max(offset, 0), total)
	if tail {
		start = total - len(rows)
	}
	origin := fmt.Sprintf("line %d", start)
	if !tail && start == 0 {
		origin = "start"
	}
	header := fmt.Sprintf("[Reading %d lines from %s (total: %d lines, %d remaining)]", len(rows), origin, total, total-start-len(rows))
	if len(rows) > 0 {
		header += "\n\n" + strings.Join(rows, "\n")
	}
	return textResult(header), nil
}

func editTextFile(ctx context.Context, path, old, replacement string, expected int) (any, error) {
	if old == "" || expected < 1 {
		return nil, fmt.Errorf("old_string must be nonempty and expected_replacements must be positive")
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unlock := lockFile(filepath.Join(root.Name(), rel))
	defer unlock()
	f, st, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	if st.Size() > maxEditBytes {
		f.Close()
		return nil, fmt.Errorf("edit requires a regular text file at most %d bytes", maxEditBytes)
	}
	var contents bytes.Buffer
	contents.Grow(int(st.Size()) + bytes.MinRead)
	_, err = contents.ReadFrom(io.LimitReader(f, maxEditBytes+1))
	f.Close()
	if err != nil {
		return nil, err
	}
	raw := contents.Bytes()
	if len(raw) > maxEditBytes {
		return nil, fmt.Errorf("edit file grew past bounded limit")
	}
	needle := []byte(old)
	count := bytes.Count(raw, needle)
	if count != expected {
		return nil, fmt.Errorf("expected %d replacements, found %d; %s", expected, count, mismatchPreview(string(raw), old))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if old != replacement {
		changed := bytes.Replace(raw, needle, []byte(replacement), expected)
		err = atomicTextWrite(root, rel, func(w io.Writer) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			_, err := w.Write(changed)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return textResult(fmt.Sprintf("Successfully edited %s (%d replacement(s))", path, expected)), nil
}
func mismatchPreview(text, want string) string {
	// Bounded diagnostic; never include the whole file in an error.
	prefix := strings.SplitN(want, "\n", 2)[0]
	if len(prefix) > 48 {
		prefix = prefix[:48]
	}
	at := strings.Index(text, prefix)
	if at < 0 {
		at = 0
	}
	got := text[at:min(len(text), at+256)]
	want = want[:min(len(want), 256)]
	common := 0
	for common < min(len(want), len(got)) && want[common] == got[common] {
		common++
	}
	return fmt.Sprintf("nearest preview %q{- %q -}{+ %q +}", got[:common], got[common:], want[common:])
}
