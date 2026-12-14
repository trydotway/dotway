package tools

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func createDirectory(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = root.MkdirAll(rel, 0o755); err != nil {
		return nil, err
	}
	return textResult("Successfully created directory " + path), nil
}
func listDirectory(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	depth := min(max(intArg(args, "depth", 2), 1), 20)
	var rows []string
	size := 0
	bounded := false
	var walk func(string, int) error
	walk = func(dir string, level int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if bounded {
			return nil
		}
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		limit := 100
		if level == 1 {
			// Preserve complete top-level listings for normal large directories.
			// The response byte budget remains the authoritative safety bound.
			limit = 10000
		}
		entries, err := f.ReadDir(limit + 1)
		f.Close()
		// os.File.ReadDir(n>0) returns io.EOF when an empty directory has no
		// entries. That is a successful empty listing, not an invalid request.
		if err != nil && err != io.EOF && len(entries) == 0 {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		omitted := len(entries) > limit
		if omitted {
			entries = entries[:limit]
		}
		for _, e := range entries {
			full := filepath.Join(dir, e.Name())
			name, _ := filepath.Rel(rel, full)
			prefix := "[FILE] "
			if e.IsDir() {
				prefix = "[DIR] "
			}
			row := prefix + filepath.ToSlash(name)
			if len(rows) >= 10000 || size+len(row) > maxResponseBytes {
				bounded = true
				break
			}
			rows = append(rows, row)
			size += len(row) + 1
			if e.IsDir() && level < depth {
				if err := walk(full, level+1); err != nil {
					rows = append(rows, "[DENIED] "+filepath.ToSlash(name))
				}
			}
		}
		if omitted {
			rows = append(rows, "[WARNING] directory entries bounded; use a narrower path")
		}
		return nil
	}
	if err = walk(rel, 1); err != nil {
		return nil, err
	}
	if bounded {
		rows = append(rows, "[WARNING] output bounded; use a narrower path or depth")
	}
	return textResult(strings.Join(rows, "\n")), nil
}
func moveFile(ctx context.Context, args map[string]any) (any, error) {
	src, err := strArg(args, "source")
	if err != nil {
		return nil, err
	}
	dst, err := strArg(args, "destination")
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	root, from, err := scopedPath(src)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	destRoot, to, err := scopedPath(dst)
	if err != nil {
		return nil, err
	}
	defer destRoot.Close()
	if err = destRoot.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return nil, err
	}
	if err = renameScoped(root, from, destRoot, to); err != nil {
		return nil, err
	}
	return textResult(fmt.Sprintf("Successfully moved %s to %s", src, dst)), nil
}
func getFileInfo(ctx context.Context, args map[string]any) (any, error) {
	path, err := strArg(args, "path")
	if err != nil {
		return nil, err
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, err := root.Stat(rel)
	if err != nil {
		return nil, err
	}
	// Times come from the stat, before the line count below reads the file
	// (a read can move the access time).
	created, accessed := fileTimes(root, rel, st)
	kind := "text"
	lines := -1
	if st.IsDir() {
		kind = "directory"
	} else {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
			kind = "image"
		case ".xls":
			kind = "excel-legacy-unsupported"
		case ".xlsx", ".xlsm", ".xltx", ".xltm":
			kind = "excel"
		case ".docx":
			kind = "docx"
		case ".pdf":
			kind = "pdf"
		default:
			if !st.Mode().IsRegular() {
				kind = "special"
				break
			}
			f, _, err := openRegular(root, rel)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			scanner := bufio.NewScanner(f)
			scanner.Buffer(make([]byte, 64*1024), 1024*1024)
			lines = 0
			for scanner.Scan() {
				if err = ctx.Err(); err != nil {
					return nil, err
				}
				lines++
			}
			if err = scanner.Err(); err != nil {
				lines = -1
				kind = "binary-or-long-line"
			}
		}
	}
	// Millisecond UTC timestamps, as the Desktop Commander baseline reports
	// them; created and accessed are the real birth and access times.
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	var b strings.Builder
	fmt.Fprintf(&b, "size: %d\ncreated: %q\nmodified: %q\naccessed: %q\nisDirectory: %t\nisFile: %t\npermissions: %03o\nfileType: %s", st.Size(), stamp(created), stamp(st.ModTime()), stamp(accessed), st.IsDir(), st.Mode().IsRegular(), st.Mode().Perm(), kind)
	if lines >= 0 {
		fmt.Fprintf(&b, "\nlineCount: %d\nlastLine: %d\nappendPosition: %d", lines, lines-1, lines)
	}
	return textResult(b.String()), nil
}
