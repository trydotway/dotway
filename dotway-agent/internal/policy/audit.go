package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const auditMaxBytes = 1024 * 1024
const auditRecordMaxBytes = 8192
const auditBackups = 3
const redactMaxBytes = 1024

// AuditRetention reports the bounded local audit policy: the maximum size of
// each JSONL file and the number of rotated backups kept beside it.
func AuditRetention() (maxBytesPerFile int64, backups int) {
	return auditMaxBytes, auditBackups
}

var secretKey = regexp.MustCompile(`(?i)(password|passwd|token|secret|authorization|cookie|credential|private.?key|api.?key)`)

// secretValue matches credential-bearing text in command lines, process
// listings and error strings. Alternatives, in order:
//  1. key[:=]value, allowing a quoted key (JSON/dict text) and an
//     authorization scheme word before the value (Authorization: Bearer x).
//  2. a standalone bearer token.
//  3. a long credential flag followed by a separate value (--token x).
//  4. URL userinfo passwords.
var secretValue = regexp.MustCompile(`(?i)(` +
	`(?:password|passwd|token|secret|authorization|api[_-]?key)["']?\s*[:=]\s*(?:(?:bearer|basic|digest|token)\s+)?(?:"[^"]*"|'[^']*'|[^\s,;"'}]+)` +
	`|bearer\s+[^\s"',;]+` +
	`|--(?:password|passwd|token|secret|api[_-]?key)\s+[^\s-]\S*` +
	`|[a-z][a-z0-9+.-]*://[^/\s:@]+:[^@\s]+@` +
	`)`)

// RedactSecrets masks secrets without truncating the caller's data. Use
// Redact for log and audit previews.
func RedactSecrets(value string) string {
	value = secretValue.ReplaceAllString(value, "[REDACTED]")
	if strings.Contains(value, "-----BEGIN ") && strings.Contains(value, "PRIVATE KEY") {
		return "[REDACTED]"
	}
	return value
}

func Redact(value string) string {
	value = RedactSecrets(value)
	if len(value) > redactMaxBytes {
		cut := redactMaxBytes
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		value = value[:cut] + "[bounded]"
	}
	return value
}
func sanitize(value any, depth int) any {
	if depth > 4 {
		return "[bounded]"
	}
	switch v := value.(type) {
	case string:
		return Redact(v)
	case map[string]any:
		// Sorted keys keep bounded records deterministic when a map has more
		// than 32 entries.
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 32 {
			keys = keys[:32]
		}
		out := make(map[string]any, len(keys))
		for _, k := range keys {
			x := v[k]
			if secretKey.MatchString(k) {
				out[Redact(k)] = "[REDACTED]"
			} else {
				out[Redact(k)] = sanitize(x, depth+1)
			}
		}
		return out
	case []any:
		out := make([]any, 0, min(len(v), 32))
		for i, x := range v {
			if i == 32 {
				break
			}
			out = append(out, sanitize(x, depth+1))
		}
		return out
	case nil, bool, int, int64, uint64, float64:
		return value
	default:
		return fmt.Sprintf("[%T]", value)
	}
}
func (m *Manager) Audit(event, outcome string, details map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditLocked(event, outcome, details)
}

// auditRecordBytes builds one sanitized, bounded JSONL record.
func auditRecordBytes(event, outcome string, details map[string]any) ([]byte, error) {
	rec := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "event": Redact(event), "outcome": Redact(outcome), "details": sanitize(details, 0)}
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	if len(raw) > auditRecordMaxBytes {
		rec["details"] = "[bounded]"
		raw, err = json.Marshal(rec)
	}
	return raw, err
}

// AppendAuditRecord appends one record from a process without a loaded
// Manager, such as `config recover` while the primary configuration is
// invalid (T069-06). It never follows a symlinked or swapped audit file. A
// running Agent rotates the log; this single bounded append can exceed the
// per-file size by at most one record.
func AppendAuditRecord(auditPath, event, outcome string, details map[string]any) error {
	raw, err := auditRecordBytes(event, outcome, details)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(auditPath), 0o700); err != nil {
		return err
	}
	before, lstatErr := os.Lstat(auditPath)
	if lstatErr == nil && !before.Mode().IsRegular() {
		return errNotRegular
	}
	f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil {
		return err
	}
	if !after.Mode().IsRegular() || (lstatErr == nil && !os.SameFile(before, after)) {
		return errChangedDuringOpen
	}
	_, err = f.Write(append(raw, '\n'))
	return err
}

func (m *Manager) auditLocked(event, outcome string, details map[string]any) {
	if m.auditPath == "" {
		return
	}
	raw, err := auditRecordBytes(event, outcome, details)
	if err != nil {
		return
	}
	if m.auditFile == nil && !m.openAuditLocked() {
		return
	}
	if m.auditFile != nil {
		info, err := m.auditFile.Stat()
		if err != nil {
			_ = m.auditFile.Close()
			m.auditFile = nil
			return
		}
		if info.Size()+int64(len(raw)+1) > auditMaxBytes {
			_ = m.auditFile.Close()
			m.auditFile = nil
			_ = os.Remove(fmt.Sprintf("%s.%d", m.auditPath, auditBackups))
			for i := auditBackups - 1; i >= 1; i-- {
				_ = os.Rename(fmt.Sprintf("%s.%d", m.auditPath, i), fmt.Sprintf("%s.%d", m.auditPath, i+1))
			}
			if os.Rename(m.auditPath, m.auditPath+".1") != nil {
				return
			}
		}
	}
	if m.auditFile == nil && !m.openAuditLocked() {
		return
	}
	if _, err = m.auditFile.Write(append(raw, '\n')); err != nil {
		_ = m.auditFile.Close()
		m.auditFile = nil
	}
}

// ChildEnv matches the frozen baseline's credential-isolation boundary.
func ChildEnv(environ []string) []string {
	allowed := map[string]bool{}
	for _, name := range []string{
		"PATH", "HOME", "USER", "USERNAME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "TEMP", "TMP", "TMPDIR",
		"SHELL", "TERM", "LANG", "LC_ALL", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "HOMEDRIVE",
		"HOMEPATH", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROCESSOR_ARCHITECTURE", "OS",
		"COLORTERM", "TERMINFO", "NO_COLOR", "VIRTUAL_ENV", "PYTHON_BASIC_REPL",
	} {
		allowed[name] = true
	}
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if allowed[strings.ToUpper(key)] {
			out = append(out, entry)
		}
	}
	return out
}

func (m *Manager) openAuditLocked() bool {
	if err := os.MkdirAll(filepath.Dir(m.auditPath), 0o700); err != nil {
		return false
	}
	if info, err := os.Lstat(m.auditPath); err == nil && !info.Mode().IsRegular() {
		return false
	}
	f, err := os.OpenFile(m.auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	if err = f.Chmod(0o600); err != nil {
		f.Close()
		return false
	}
	m.auditFile = f
	return true
}
