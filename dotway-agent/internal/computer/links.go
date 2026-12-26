package computer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Opening web links (Spec012 FR-012-021). Nothing calls this yet: T012-027 adds
// "url" to the open action after gate G0.

const MaxLinkBytes = 2048

// ErrLinkRefused marks links that never reach the operating system.
var ErrLinkRefused = errors.New("LINK_REFUSED")

// LinkOpener opens an http or https link in the default browser. The browser is
// resolved first and its application identity must pass allow before anything is
// launched. The link is one argument of the browser or of the OS handler; no
// shell sees it.
type LinkOpener interface {
	OpenLink(ctx context.Context, link string, allow func(string) bool) (scopeID string, err error)
}

func refuseLink(reason string) error { return fmt.Errorf("%w: %s", ErrLinkRefused, reason) }

// NormalizeLink accepts one absolute http or https link and returns it in plain
// ASCII. Characters that have a meaning for some command line are
// percent-encoded, so the result has no space, quote, backslash or control
// character.
func NormalizeLink(raw string) (string, error) {
	switch {
	case raw == "" || len(raw) > MaxLinkBytes:
		return "", refuseLink(fmt.Sprintf("a link has 1 to %d bytes", MaxLinkBytes))
	case !utf8.ValidString(raw):
		return "", refuseLink("the link is not valid UTF-8")
	case strings.ContainsFunc(raw, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return "", refuseLink("the link contains a control character")
	}
	// Browsers read a backslash as a slash, url.Parse does not. The two could
	// disagree about the host.
	if head, _, _ := strings.Cut(raw, "?"); strings.Contains(head, `\`) {
		return "", refuseLink("the link contains a backslash before the query")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", refuseLink("the link cannot be parsed")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", refuseLink("only http and https links are opened")
	}
	if u.Opaque != "" || u.Hostname() == "" {
		return "", refuseLink("the link has no host")
	}
	if u.User != nil {
		return "", refuseLink("the link contains a user name or password")
	}
	for _, r := range u.Host {
		if r > 0x7e || strings.ContainsRune("%\"'`<>{}|^ ", r) {
			return "", refuseLink("write the host name in ASCII")
		}
	}
	link := encodeLink(u.String())
	if len(link) > MaxLinkBytes {
		return "", refuseLink("the encoded link is too long")
	}
	return link, nil
}

func encodeLink(s string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := range len(s) {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("\"'`<>\\^{|}", c) >= 0 {
			out.WriteByte('%')
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

// ---------------------------------------------------------------- Linux

func defaultLinuxMimeLists() []string {
	var files []string
	add := func(base string, sub ...string) {
		if filepath.IsAbs(base) {
			files = append(files, filepath.Join(append(append([]string{base}, sub...), "mimeapps.list")...))
		}
	}
	home, _ := os.UserHomeDir()
	first := func(value, fallback string) string {
		if value != "" {
			return value
		}
		return fallback
	}
	add(first(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config")))
	for _, dir := range strings.Split(first(os.Getenv("XDG_CONFIG_DIRS"), "/etc/xdg"), ":") {
		add(dir)
	}
	add(first(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "applications")
	for _, dir := range strings.Split(first(os.Getenv("XDG_DATA_DIRS"), "/usr/local/share:/usr/share"), ":") {
		add(dir, "applications")
	}
	return files
}

// defaultHandlers returns the desktop file IDs a mimeapps.list names as the
// default for a type.
func defaultHandlers(path, mime string) []string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPlistBytes {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ids []string
	inDefaults := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") {
			inDefaults = line == "[Default Applications]"
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !inDefaults || !ok || strings.TrimSpace(key) != mime {
			continue
		}
		for _, id := range strings.Split(value, ";") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// resolveLinuxLinkHandler binds the default browser of a scheme to one installed
// executable, with the same rules as opening an application by name. The entry
// must accept a link.
func resolveLinuxLinkHandler(ctx context.Context, scheme string, cfg linuxDesktopConfig, lists []string) (resolvedDesktopApp, error) {
	entries, err := scanDesktopEntries(ctx, cfg)
	if err != nil {
		return resolvedDesktopApp{}, err
	}
	byID := make(map[string]desktopEntry, len(entries))
	for _, e := range entries {
		byID[e.id] = e
	}
	for _, list := range lists {
		for _, id := range defaultHandlers(list, "x-scheme-handler/"+scheme) {
			e, installed := byID[id]
			if !installed {
				continue // the specification says to try the next one
			}
			if e.err != nil || e.keys["Type"] != "Application" {
				return resolvedDesktopApp{}, fmt.Errorf("%w: %s", ErrAppUnverifiable, id)
			}
			takesLink := false
			for _, token := range strings.Fields(e.keys["Exec"]) {
				takesLink = takesLink || token == "%u" || token == "%U"
			}
			path, args, err := desktopEntryExecutable(e.keys, cfg.SearchPath)
			if err != nil || !takesLink {
				return resolvedDesktopApp{}, fmt.Errorf("%w: %s", ErrAppUnverifiable, id)
			}
			return resolvedDesktopApp{Path: path, EntryID: id, Identity: ScopeIdentity("x11", filepath.Clean(path)), Args: args}, nil
		}
	}
	return resolvedDesktopApp{}, fmt.Errorf("%w: no default browser is set", ErrAppNotFound)
}
