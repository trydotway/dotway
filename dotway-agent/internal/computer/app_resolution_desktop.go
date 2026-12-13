package computer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Resolution outcomes that stop before any launch.
var (
	ErrAppAmbiguous    = errors.New("APP_AMBIGUOUS: more than one installed application matches; use a unique bundle ID or desktop file ID")
	ErrAppUnverifiable = errors.New("APP_UNVERIFIABLE: the installed application entry cannot be bound to one approved executable")
)

// AppLauncher launches one installed application resolved from OS metadata and
// returns its approved application identity. Desktop metadata is never passed
// to a shell and metadata arguments are never executed.
type AppLauncher interface {
	LaunchApp(context.Context, string) (string, error)
}

const (
	maxDesktopEntryBytes = 64 << 10
	maxDesktopEntryLine  = 4096
	maxDesktopEntries    = 4096
	maxAppBundles        = 2048
	maxPlistBytes        = 256 << 10
	maxPlistObjects      = 65536
	maxPlistKeys         = 1024
	maxPlistString       = 4096
)

// resolvedDesktopApp is bound to exactly one executable (Linux) or bundle
// (macOS). Identity is the scope identity that a grant must approve. Args are
// fixed option tokens from the same installed Linux desktop entry; they are
// never supplied by the remote caller and are never interpreted by a shell.
type resolvedDesktopApp struct {
	Path           string
	Identity       string
	BundleID       string
	EntryID        string
	StartupWMClass string
	Args           []string
}

func validAppQuery(app string) bool {
	return app != "" && len(app) <= 128 && strings.TrimSpace(app) == app &&
		!strings.ContainsAny(app, "/\\:\x00\n\r\t") && app != "." && app != ".."
}

// launchApprovedApp checks the identity before any OS effect. A nil allow
// function is the unscoped legacy path, which still launches only the one
// resolved executable or bundle. Linux fixed option arguments remain bound to
// the resolved desktop entry and are passed as an argv vector, never a shell.
func launchApprovedApp(ctx context.Context, app resolvedDesktopApp, allow func(string) bool, launch func(context.Context, string, []string) error) (string, error) {
	if app.Path == "" || app.Identity == "" {
		return "", ErrAppUnverifiable
	}
	if allow != nil && !allow(app.Identity) {
		return "", ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := launch(ctx, app.Path, append([]string(nil), app.Args...)); err != nil {
		return "", errors.New("the resolved application could not be launched")
	}
	return app.Identity, nil
}

// ---------------------------------------------------------------- Linux

type linuxDesktopConfig struct {
	Dirs       []string // applications directories, highest precedence first
	SearchPath []string // fixed directories for a relative Exec program
	MaxEntries int
}

func defaultLinuxDesktopConfig() linuxDesktopConfig {
	var dirs []string
	add := func(base string) {
		if filepath.IsAbs(base) {
			dirs = append(dirs, filepath.Join(filepath.Clean(base), "applications"))
		}
	}
	if home := os.Getenv("XDG_DATA_HOME"); home != "" {
		add(home)
	} else if h, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(h, ".local", "share"))
	}
	dataDirs := os.Getenv("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	for _, d := range strings.Split(dataDirs, ":") {
		add(d)
	}
	return linuxDesktopConfig{Dirs: dirs, SearchPath: []string{"/usr/local/bin", "/usr/bin", "/bin"}, MaxEntries: maxDesktopEntries}
}

type desktopEntry struct {
	id, path, name string
	keys           map[string]string
	err            error
}

var execProgram = regexp.MustCompile(`^[A-Za-z0-9._+/-]+$`)
var startupWMClassRE = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,128}$`)

var execFieldCodes = map[string]bool{"%f": true, "%F": true, "%u": true, "%U": true, "%i": true, "%c": true, "%k": true}

// tolerantDesktopName finds the unlocalized Name in the main group of an
// entry that failed strict parsing, so a refused entry still participates in
// name matching instead of disappearing silently.
func tolerantDesktopName(data []byte) string {
	inMain := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			inMain = line == "[Desktop Entry]"
			continue
		}
		if key, value, ok := strings.Cut(line, "="); inMain && ok && strings.TrimSpace(key) == "Name" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func readDesktopEntry(path string) (map[string]string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDesktopEntryBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxDesktopEntryBytes {
		return nil, tolerantDesktopName(data[:maxDesktopEntryBytes]), errors.New("desktop entry exceeds the size limit")
	}
	keys, err := parseDesktopEntry(data)
	if err != nil {
		return nil, tolerantDesktopName(data), err
	}
	return keys, keys["Name"], nil
}

func parseDesktopEntry(data []byte) (map[string]string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 512), maxDesktopEntryLine)
	keys := map[string]string{}
	inMain, sawMain := false, false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inMain = line == "[Desktop Entry]"
			if inMain {
				if sawMain {
					return nil, errors.New("duplicate [Desktop Entry] group")
				}
				sawMain = true
			}
			continue
		}
		if !inMain {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.New("malformed desktop entry line")
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if strings.Contains(key, "[") { // localized values never bind identity
			continue
		}
		if _, dup := keys[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		keys[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if !sawMain {
		return nil, errors.New("missing [Desktop Entry] group")
	}
	return keys, nil
}

// scanDesktopEntries applies XDG precedence: the first file with a desktop
// file ID wins, and a Hidden entry removes that ID from lower directories.
func scanDesktopEntries(ctx context.Context, cfg linuxDesktopConfig) ([]desktopEntry, error) {
	limit := cfg.MaxEntries
	if limit <= 0 || limit > maxDesktopEntries {
		limit = maxDesktopEntries
	}
	seen := map[string]bool{}
	var entries []desktopEntry
	count := 0
	for _, dir := range cfg.Dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		root := filepath.Clean(dir)
		var files []string
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == root {
					return filepath.SkipDir
				}
				return nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			rel, _ := filepath.Rel(root, path)
			if d.IsDir() {
				if rel != "." && strings.Count(rel, string(filepath.Separator)) >= 1 {
					return filepath.SkipDir // applications/<sub>/<file> at most
				}
				return nil
			}
			if strings.HasSuffix(d.Name(), ".desktop") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, path := range files {
			count++
			if count > limit {
				return nil, fmt.Errorf("%w: more than %d desktop entries", ErrAppUnverifiable, limit)
			}
			rel, _ := filepath.Rel(root, path)
			id := strings.ReplaceAll(rel, string(filepath.Separator), "-")
			if seen[id] {
				continue
			}
			seen[id] = true
			keys, name, err := readDesktopEntry(path)
			if err == nil && strings.EqualFold(keys["Hidden"], "true") {
				continue
			}
			entries = append(entries, desktopEntry{id: id, path: path, name: name, keys: keys, err: err})
		}
	}
	return entries, nil
}

// resolveDesktopProgram resolves one Exec/TryExec program without a shell.
func resolveDesktopProgram(program string, search []string) (string, error) {
	if !execProgram.MatchString(program) {
		return "", errors.New("program contains characters outside the approved set")
	}
	var candidate string
	if filepath.IsAbs(program) {
		candidate = filepath.Clean(program)
	} else {
		if strings.Contains(program, "/") {
			return "", errors.New("relative program paths are not authorized")
		}
		for _, dir := range search {
			if !filepath.IsAbs(dir) {
				continue
			}
			p := filepath.Join(dir, program)
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				candidate = p
				break
			}
		}
		if candidate == "" {
			return "", errors.New("program is not installed in an approved directory")
		}
	}
	canonical, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", errors.New("program cannot be resolved")
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("program is not an executable regular file")
	}
	return canonical, nil
}

var execFixedOption = regexp.MustCompile(`^--?[A-Za-z0-9][A-Za-z0-9._:+/=-]*$`)

// desktopEntryExecutable binds an entry to one executable and its fixed option
// tokens. Remote input is never accepted here. Field codes are omitted because
// this launch supplies no files/URLs, while conservative dash-prefixed options
// such as LibreOffice's "--calc" are preserved as argv tokens. Quoting,
// escapes, environment assignments, positional literals and shell syntax are
// refused.
func desktopEntryExecutable(keys map[string]string, search []string) (string, []string, error) {
	for key, refuse := range map[string]string{"Terminal": "terminal applications", "NoDisplay": "hidden helper entries"} {
		if strings.EqualFold(keys[key], "true") {
			return "", nil, fmt.Errorf("%s are not authorized", refuse)
		}
	}
	exec := keys["Exec"]
	if exec == "" {
		return "", nil, errors.New("entry has no Exec program (D-Bus activation is not authorized)")
	}
	if strings.ContainsAny(exec, "\"'\\`$;|&<>(){}*?[]~!#\t") {
		return "", nil, errors.New("Exec uses quoting, escapes or shell syntax")
	}
	tokens := strings.Fields(exec)
	if len(tokens) == 0 {
		return "", nil, errors.New("entry has no Exec program")
	}
	var args []string
	for _, t := range tokens[1:] {
		if execFieldCodes[t] {
			continue
		}
		if !execFixedOption.MatchString(t) {
			return "", nil, errors.New("Exec carries an unsupported fixed argument")
		}
		args = append(args, t)
	}
	path, err := resolveDesktopProgram(tokens[0], search)
	if err != nil {
		return "", nil, err
	}
	if try := keys["TryExec"]; try != "" {
		if _, err := resolveDesktopProgram(try, search); err != nil {
			return "", nil, fmt.Errorf("TryExec: %w", err)
		}
	}
	return path, args, nil
}

// resolveLinuxDesktopApp matches the desktop file ID (with or without
// ".desktop") or the unlocalized Name exactly, ignoring case.
func resolveLinuxDesktopApp(ctx context.Context, app string, cfg linuxDesktopConfig) (resolvedDesktopApp, error) {
	if err := ctx.Err(); err != nil {
		return resolvedDesktopApp{}, err
	}
	if !validAppQuery(app) {
		return resolvedDesktopApp{}, ErrAppNotFound
	}
	entries, err := scanDesktopEntries(ctx, cfg)
	if err != nil {
		return resolvedDesktopApp{}, err
	}
	var found []resolvedDesktopApp
	var refused []string
	for _, e := range entries {
		base := strings.TrimSuffix(e.id, ".desktop")
		nameMatch := e.name != "" && strings.EqualFold(e.name, app)
		if !strings.EqualFold(base, app) && !strings.EqualFold(e.id, app) && !nameMatch {
			continue
		}
		if e.err != nil {
			refused = append(refused, e.id+": "+e.err.Error())
			continue
		}
		if e.keys["Type"] != "Application" {
			continue
		}
		path, args, err := desktopEntryExecutable(e.keys, cfg.SearchPath)
		if err != nil {
			refused = append(refused, e.id+": "+err.Error())
			continue
		}
		startupClass := strings.TrimSpace(e.keys["StartupWMClass"])
		if startupClass != "" && !startupWMClassRE.MatchString(startupClass) {
			refused = append(refused, e.id+": invalid StartupWMClass")
			continue
		}
		found = append(found, resolvedDesktopApp{
			Path: path, EntryID: e.id, Identity: ScopeIdentity("x11", filepath.Clean(path)),
			StartupWMClass: startupClass, Args: args,
		})
	}
	if len(refused) > 0 {
		return resolvedDesktopApp{}, fmt.Errorf("%w: %s", ErrAppUnverifiable, strings.Join(refused, "; "))
	}
	return singleResolved(found)
}

func singleResolved(found []resolvedDesktopApp) (resolvedDesktopApp, error) {
	if len(found) == 0 {
		return resolvedDesktopApp{}, ErrAppNotFound
	}
	for _, f := range found[1:] {
		if f.Path != found[0].Path || f.StartupWMClass != found[0].StartupWMClass ||
			strings.Join(f.Args, "\x00") != strings.Join(found[0].Args, "\x00") {
			return resolvedDesktopApp{}, ErrAppAmbiguous
		}
	}
	return found[0], nil
}

// ---------------------------------------------------------------- macOS

type darwinAppConfig struct {
	Dirs       []string
	MaxBundles int
}

func defaultDarwinAppConfig() darwinAppConfig {
	dirs := []string{"/Applications", "/System/Applications"}
	if h, err := os.UserHomeDir(); err == nil && filepath.IsAbs(h) {
		dirs = append(dirs, filepath.Join(h, "Applications"))
	}
	return darwinAppConfig{Dirs: dirs, MaxBundles: maxAppBundles}
}

// DarwinAppScopeID is the approved identity of a macOS application bundle.
func DarwinAppScopeID(bundleID string) string {
	return ScopeIdentity("darwin", strings.ToLower(bundleID))
}

var bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

type appBundle struct {
	path string
	info map[string]any
	err  error
}

func scanAppBundles(ctx context.Context, cfg darwinAppConfig) ([]appBundle, error) {
	limit := cfg.MaxBundles
	if limit <= 0 || limit > maxAppBundles {
		limit = maxAppBundles
	}
	seen := map[string]bool{}
	var bundles []appBundle
	for _, dir := range cfg.Dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		root := filepath.Clean(dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == root {
					return filepath.SkipDir
				}
				return nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if path == root {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			isApp := strings.HasSuffix(d.Name(), ".app")
			if !isApp {
				if d.IsDir() && strings.Count(rel, string(filepath.Separator)) >= 1 {
					return filepath.SkipDir // <dir>/<group>/<name>.app at most
				}
				return nil
			}
			canonical, err := filepath.EvalSymlinks(path)
			if err != nil {
				return skipIfDir(d)
			}
			if info, err := os.Stat(canonical); err != nil || !info.IsDir() {
				return skipIfDir(d)
			}
			if !seen[canonical] {
				seen[canonical] = true
				if len(bundles) >= limit {
					return fmt.Errorf("%w: more than %d application bundles", ErrAppUnverifiable, limit)
				}
				info, err := readInfoPlist(filepath.Join(canonical, "Contents", "Info.plist"))
				bundles = append(bundles, appBundle{path: canonical, info: info, err: err})
			}
			return skipIfDir(d) // never descend into a bundle
		})
		if err != nil {
			return nil, err
		}
	}
	return bundles, nil
}

func skipIfDir(d fs.DirEntry) error {
	if d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

func plistString(info map[string]any, key string) string {
	s, _ := info[key].(string)
	return s
}

func plistTrue(info map[string]any, key string) bool {
	switch v := info[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true") || strings.EqualFold(v, "yes") || v == "1"
	case int64:
		return v != 0
	}
	return false
}

func bundleExecutable(bundle string, info map[string]any) error {
	if pkg := plistString(info, "CFBundlePackageType"); pkg != "" && pkg != "APPL" {
		return errors.New("bundle is not an application")
	}
	if plistTrue(info, "LSUIElement") || plistTrue(info, "LSBackgroundOnly") {
		return errors.New("agent and background-only applications are not authorized")
	}
	exe := plistString(info, "CFBundleExecutable")
	if exe == "" || exe == "." || exe == ".." || strings.ContainsAny(exe, "/\x00") {
		return errors.New("bundle executable name is invalid")
	}
	macos := filepath.Join(bundle, "Contents", "MacOS")
	resolved, err := filepath.EvalSymlinks(filepath.Join(macos, exe))
	if err != nil {
		return errors.New("bundle executable is missing")
	}
	if rel, err := filepath.Rel(bundle, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("bundle executable escapes the bundle")
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return errors.New("bundle executable is not an executable regular file")
	}
	return nil
}

// resolveDarwinApp matches the bundle identifier, display name, bundle name or
// bundle directory name exactly, ignoring case.
func resolveDarwinApp(ctx context.Context, app string, cfg darwinAppConfig) (resolvedDesktopApp, error) {
	if err := ctx.Err(); err != nil {
		return resolvedDesktopApp{}, err
	}
	if !validAppQuery(app) {
		return resolvedDesktopApp{}, ErrAppNotFound
	}
	bundles, err := scanAppBundles(ctx, cfg)
	if err != nil {
		return resolvedDesktopApp{}, err
	}
	var found []resolvedDesktopApp
	var refused []string
	for _, b := range bundles {
		dirName := strings.TrimSuffix(filepath.Base(b.path), ".app")
		match := strings.EqualFold(dirName, app)
		if b.info != nil {
			for _, key := range []string{"CFBundleIdentifier", "CFBundleDisplayName", "CFBundleName"} {
				if v := plistString(b.info, key); v != "" && strings.EqualFold(v, app) {
					match = true
				}
			}
		}
		if !match {
			continue
		}
		if b.err != nil {
			refused = append(refused, filepath.Base(b.path)+": "+b.err.Error())
			continue
		}
		id := plistString(b.info, "CFBundleIdentifier")
		if len(id) > 255 || !bundleIDPattern.MatchString(id) {
			refused = append(refused, filepath.Base(b.path)+": invalid bundle identifier")
			continue
		}
		if err := bundleExecutable(b.path, b.info); err != nil {
			refused = append(refused, filepath.Base(b.path)+": "+err.Error())
			continue
		}
		found = append(found, resolvedDesktopApp{Path: b.path, BundleID: id, Identity: DarwinAppScopeID(id)})
	}
	if len(refused) > 0 {
		return resolvedDesktopApp{}, fmt.Errorf("%w: %s", ErrAppUnverifiable, strings.Join(refused, "; "))
	}
	return singleResolved(found)
}
