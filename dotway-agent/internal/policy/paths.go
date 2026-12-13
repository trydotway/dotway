package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type pathRoot struct {
	path string
	root *os.Root
	info os.FileInfo
}

func openPolicyRoots(paths []string) ([]pathRoot, error) {
	var roots []pathRoot
	for _, path := range paths {
		canon, err := canonicalAllowlistRoot(path)
		if err != nil {
			closePathRoots(roots)
			return nil, err
		}
		root, info, err := openCanonicalDirectory(canon)
		if err != nil {
			closePathRoots(roots)
			return nil, fmt.Errorf("allowed directory: %w", err)
		}
		roots = append(roots, pathRoot{canon, root, info})
	}
	return roots, nil
}

func canonicalAllowlistRoot(path string) (string, error) {
	real, err := canonicalForPolicy(path)
	if err != nil {
		return "", err
	}
	absolute, err := absolutePolicyPath(path)
	if err != nil {
		return "", err
	}
	// Saved grants used lexical normalization. Reject an ambiguous grant
	// instead of silently moving it to a different directory on upgrade.
	cleaned := filepath.Clean(absolute)
	if cleaned == absolute {
		return real, nil
	}
	previous, err := canonicalForPolicy(cleaned)
	if err != nil {
		return "", err
	}
	if previous != real {
		return "", errors.New("ambiguous configured directory after symlink parent traversal")
	}
	return real, nil
}

func closePathRoots(roots []pathRoot) {
	for _, r := range roots {
		_ = r.root.Close()
	}
}

func pathVolume(path string) string {
	return filepath.VolumeName(path) + string(filepath.Separator)
}

// Walk the canonical spelling from its volume so a directory replaced with a
// symlink after canonicalization cannot silently become an allowed root.
func openCanonicalDirectory(path string) (*os.Root, os.FileInfo, error) {
	volume := pathVolume(path)
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, volume), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		child, err := openDirectoryComponent(root, part)
		root.Close()
		if err != nil {
			return nil, nil, err
		}
		root = child
	}
	info, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	return root, info, nil
}

func openDirectoryComponent(root *os.Root, name string) (*os.Root, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errors.New("expected a canonical directory component")
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		child.Close()
		return nil, errors.New("allowed directory component changed while opening")
	}
	return child, nil
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	closePathRoots(m.roots)
	m.roots = nil
	if m.auditFile != nil {
		_ = m.auditFile.Close()
		m.auditFile = nil
	}
	return nil
}
func canonicalForPolicy(path string) (string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", errors.New("invalid path")
	}
	if runtime.GOOS == "windows" {
		native := strings.ReplaceAll(path, "/", "\\")
		hasDrive := len(native) >= 2 && native[1] == ':'
		if strings.HasPrefix(native, "\\\\?\\") || strings.HasPrefix(native, "\\\\.\\") ||
			(hasDrive && (len(native) < 3 || native[2] != '\\')) {
			return "", errors.New("unsupported Windows path namespace")
		}
		tail := native
		if hasDrive {
			tail = native[2:]
		}
		if strings.Contains(tail, ":") {
			return "", errors.New("alternate data stream denied")
		}
		for _, part := range strings.FieldsFunc(tail, func(r rune) bool { return r == '\\' }) {
			if part == "." || part == ".." {
				continue
			}
			if reservedWindowsComponent(part) || !filepath.IsLocal(part) {
				return "", errors.New("reserved Windows path component")
			}
			if strings.TrimRight(part, ". ") != part {
				return "", errors.New("ambiguous Windows path component")
			}
		}
	}
	cur, err := absolutePolicyPath(path)
	if err != nil {
		return "", err
	}
	var suffix []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			real, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				real = filepath.Join(real, suffix[i])
			}
			return filepath.Clean(real), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent, leaf := policyParent(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing ancestor for path")
		}
		if leaf == ".." {
			return "", errors.New("parent traversal through a missing path")
		}
		suffix = append(suffix, leaf)
		cur = parent
	}
}

func absolutePolicyPath(path string) (string, error) {
	if runtime.GOOS == "windows" {
		return filepath.Abs(path)
	}
	// POSIX resolves parent components after following symlinks. Preserve
	// the original components until the existing prefix is resolved.
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = cwd + "/" + path
	}
	return trimPosixTrailingSeparators(path), nil
}

func policyParent(path string) (string, string) {
	if runtime.GOOS == "windows" {
		return filepath.Dir(path), filepath.Base(path)
	}
	parent, leaf := filepath.Split(path)
	return trimPosixTrailingSeparators(parent), leaf
}

func trimPosixTrailingSeparators(path string) string {
	if path = strings.TrimRight(path, "/"); path == "" {
		return "/"
	}
	return path
}

// Keep the device namespace denied consistently across Windows versions.
func reservedWindowsComponent(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.ToUpper(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$", "CONIN$", "CONOUT$":
		return true
	}
	if len(stem) < 4 || (!strings.HasPrefix(stem, "COM") && !strings.HasPrefix(stem, "LPT")) {
		return false
	}
	switch stem[3:] {
	case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
		return true
	}
	return false
}

func within(target, root string) bool {
	if runtime.GOOS == "windows" {
		target, root = strings.ToLower(target), strings.ToLower(root)
	}
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

var (
	errOutsideAllowedDirectories = errors.New("access denied by allowedDirectories")
	errAllowedDirectoryChanged   = errors.New("allowed directory changed since it was configured")
)

func pathDenialReason(err error) string {
	switch {
	case errors.Is(err, errOutsideAllowedDirectories):
		return "outside_allowed_directories"
	case errors.Is(err, errAllowedDirectoryChanged):
		return "allowed_directory_changed"
	default:
		return "open_failed"
	}
}

// OpenPath returns a caller-owned pinned root and relative name. Use Root methods
// for traversal-resistant I/O and close the returned handle.
func (m *Manager) OpenPath(path string) (*os.Root, string, error) {
	root, rel, _, err := m.OpenPathWithScope(path)
	return root, rel, err
}

// OpenPathWithScope also reports whether a directory allowlist is active. An
// adapter that reopens paths itself cannot inherit a confined root handle.
func (m *Manager) OpenPathWithScope(path string) (*os.Root, string, bool, error) {
	target, err := canonicalForPolicy(path)
	if err != nil {
		m.Audit("path.access", "denied", map[string]any{"reason": "invalid_path"})
		return nil, "", false, err
	}
	m.mu.RLock()
	confined := len(m.config.AllowedDirectories) != 0
	root, rel, err := m.openTargetLocked(target, confined)
	m.mu.RUnlock()
	if err != nil {
		// T069-04: a fixed reason code, never the raw (possibly private) input.
		m.Audit("path.access", "denied", map[string]any{"reason": pathDenialReason(err)})
		return nil, "", confined, err
	}
	return root, rel, confined, nil
}

func (m *Manager) openTargetLocked(target string, confined bool) (*os.Root, string, error) {
	if !confined {
		volume := pathVolume(target)
		rel, err := filepath.Rel(volume, target)
		if err != nil {
			return nil, "", err
		}
		root, err := os.OpenRoot(volume)
		return root, rel, err
	}
	for _, r := range m.roots {
		if !within(target, r.path) {
			continue
		}
		// A replacement at the configured pathname does not inherit its grant.
		info, err := os.Lstat(r.path)
		if err != nil || !os.SameFile(r.info, info) {
			return nil, "", errAllowedDirectoryChanged
		}
		rel, err := filepath.Rel(r.path, target)
		if err != nil {
			return nil, "", err
		}
		root, err := r.root.OpenRoot(".")
		return root, rel, err
	}
	return nil, "", errOutsideAllowedDirectories
}

func (m *Manager) CheckPath(path string) error {
	root, rel, err := m.OpenPath(path)
	if err != nil {
		return err
	}
	defer root.Close()
	m.Audit("path.access", "allowed", map[string]any{"path": rel})
	return nil
}

// Third-party adapters requiring pathnames must document their TOCTOU boundary.
func (m *Manager) ResolvePath(path string) (string, error) {
	root, rel, err := m.OpenPath(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	m.Audit("path.access", "allowed", map[string]any{"path": rel})
	return filepath.Join(root.Name(), rel), nil
}
