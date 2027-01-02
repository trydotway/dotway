//go:build linux && !android && cgo && pipewire

package computer

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// xcursor is one picture of the user's own pointer theme. A Wayland client
// draws the pointer itself while it is over the client's window.
type xcursor struct {
	width, height, hotX, hotY int
	nominal                   int
	pix                       []byte // premultiplied BGRA
}

const xcursorImage = 0xfffd0002

func parseXcursor(raw []byte, size int) (xcursor, error) {
	bad := errors.New("invalid pointer picture")
	u32 := func(at int) (int, bool) {
		if at < 0 || at+4 > len(raw) {
			return 0, false
		}
		return int(binary.LittleEndian.Uint32(raw[at:])), true
	}
	if len(raw) < 16 || string(raw[:4]) != "Xcur" {
		return xcursor{}, bad
	}
	header, _ := u32(4)
	count, _ := u32(12)
	if count <= 0 || count > 4096 {
		return xcursor{}, bad
	}
	best, at := 0, -1
	for i := range count {
		kind, ok := u32(header + 12*i)
		nominal, _ := u32(header + 12*i + 4)
		position, ok2 := u32(header + 12*i + 8)
		if !ok || !ok2 {
			return xcursor{}, bad
		}
		closer := max(nominal-size, size-nominal) < max(best-size, size-best)
		if kind == xcursorImage && (at < 0 || closer) { // the first of an animation
			best, at = nominal, position
		}
	}
	if at < 0 {
		return xcursor{}, bad
	}
	c := xcursor{nominal: best}
	var ok [4]bool
	c.width, ok[0] = u32(at + 16)
	c.height, ok[1] = u32(at + 20)
	c.hotX, ok[2] = u32(at + 24)
	c.hotY, ok[3] = u32(at + 28)
	bytes := c.width * c.height * 4
	if ok != [4]bool{true, true, true, true} || best <= 0 || c.width <= 0 || c.height <= 0 || c.width > 512 || c.height > 512 ||
		c.hotX > c.width || c.hotY > c.height || at+36+bytes > len(raw) {
		return xcursor{}, bad
	}
	c.pix = raw[at+36 : at+36+bytes]
	return c, nil
}

func xcursorDirs() []string {
	dirs := []string{}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".icons"), filepath.Join(home, ".local/share/icons"))
	}
	return append(dirs, "/usr/share/icons", "/usr/share/pixmaps")
}

// loadXcursor looks through the theme and the themes it inherits.
func loadXcursor(dirs []string, theme string, size int, names ...string) (xcursor, error) {
	queue, seen := []string{theme, "Adwaita", "default"}, map[string]bool{}
	for len(queue) > 0 && len(seen) < 16 {
		name := queue[0]
		queue = queue[1:]
		if name == "" || seen[name] || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
			continue
		}
		seen[name] = true
		for _, dir := range dirs {
			for _, cursor := range names {
				if raw, err := readLimited(filepath.Join(dir, name, "cursors", cursor), 8<<20); err == nil {
					if c, err := parseXcursor(raw, size); err == nil {
						return c, nil
					}
				}
			}
			queue = append(xcursorInherits(filepath.Join(dir, name, "index.theme")), queue...)
		}
	}
	return xcursor{}, errors.New("no pointer theme")
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("not a pointer file")
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func xcursorInherits(path string) []string {
	raw, err := readLimited(path, 1<<20)
	if err != nil {
		return nil
	}
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	for scanner.Scan() {
		if key, value, ok := strings.Cut(scanner.Text(), "="); ok && strings.TrimSpace(key) == "Inherits" {
			return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
		}
	}
	return nil
}
