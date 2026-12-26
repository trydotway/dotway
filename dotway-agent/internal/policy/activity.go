package policy

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultActivityLimit = 50
	maxActivityLimit     = 1000
	// A rotated file normally stays below auditMaxBytes; reading is capped at
	// twice that so an externally grown file cannot make the reader unbounded.
	activityFileReadLimit = 2 * auditMaxBytes
	activityLineLimit     = 2 * auditRecordMaxBytes
)

// ActivityRecord is one local audit record after read-time re-sanitization.
type ActivityRecord struct {
	At      time.Time      `json:"at"`
	Event   string         `json:"event"`
	Outcome string         `json:"outcome"`
	Details map[string]any `json:"details,omitempty"`
}

type ActivityQuery struct {
	Limit int       // 0 means the default; values are clamped to maxActivityLimit
	Since time.Time // zero means no lower bound
	Event string    // empty includes all event types
}

// ActivityRetention describes the bounded local audit policy.
type ActivityRetention struct {
	Rotation        string `json:"rotation"`
	MaxBytesPerFile int64  `json:"max_bytes_per_file"`
	RetainedFiles   int    `json:"retained_files"`
	MetadataOnly    bool   `json:"metadata_only"`
}

type ActivityPage struct {
	Limit        int               `json:"limit"`
	Records      []ActivityRecord  `json:"records"`
	Scanned      int               `json:"scanned"`
	Skipped      int               `json:"skipped"`
	Files        int               `json:"files"`
	IgnoredFiles int               `json:"ignored_files"`
	Partial      bool              `json:"partial"`
	Truncated    bool              `json:"truncated"`
	Retention    ActivityRetention `json:"retention"`
}

func activityRetention() ActivityRetention {
	return ActivityRetention{Rotation: "size", MaxBytesPerFile: auditMaxBytes, RetainedFiles: auditBackups + 1, MetadataOnly: true}
}

func normalizeActivityLimit(limit int) int {
	if limit <= 0 {
		return defaultActivityLimit
	}
	if limit > maxActivityLimit {
		return maxActivityLimit
	}
	return limit
}

// ReadActivity returns the newest matching audit records, oldest first. It is
// read-only, never follows symlinked audit files, bounds every read, skips
// malformed or oversized lines, and re-applies redaction so records written
// by older Agents are presented with current rules.
func ReadActivity(auditPath string, q ActivityQuery) (ActivityPage, error) {
	limit := normalizeActivityLimit(q.Limit)
	page := ActivityPage{Limit: limit, Records: []ActivityRecord{}, Retention: activityRetention()}
	files := make([]string, 0, auditBackups+1)
	for i := auditBackups; i >= 1; i-- {
		files = append(files, fmt.Sprintf("%s.%d", auditPath, i))
	}
	files = append(files, auditPath)
	for _, name := range files {
		// T069-05: the inspected name and the opened handle must be the same
		// regular file; the read bound applies to that handle.
		f, _, err := openVerifiedRegular(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, errNotRegular), errors.Is(err, errChangedDuringOpen):
			page.IgnoredFiles++
			continue
		case err != nil:
			return page, fmt.Errorf("open audit file %s: %w", filepath.Base(name), err)
		}
		err = readActivityFile(f, name, q, limit, &page)
		f.Close()
		if err != nil {
			return page, err
		}
		page.Files++
	}
	return page, nil
}

func readActivityFile(f *os.File, name string, query ActivityQuery, limit int, page *ActivityPage) error {
	limited := &io.LimitedReader{R: f, N: activityFileReadLimit + 1}
	reader := bufio.NewReaderSize(limited, 64*1024)
	for {
		line, tooLong, readErr := readBoundedLine(reader, activityLineLimit)
		if len(line) != 0 || tooLong {
			if tooLong {
				page.Skipped++
			} else if rec, ok := parseActivityLine(line); !ok {
				page.Skipped++
			} else {
				page.Scanned++
				if (query.Event == "" || rec.Event == query.Event) && (query.Since.IsZero() || !rec.At.Before(query.Since)) {
					page.Records = append(page.Records, rec)
					if len(page.Records) > limit {
						page.Records = page.Records[len(page.Records)-limit:]
						page.Truncated = true
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("read audit file %s: %w", filepath.Base(name), readErr)
		}
	}
	if limited.N <= 0 {
		page.Partial = true
	}
	return nil
}

// readBoundedLine returns one line without its newline. Lines longer than max
// are discarded up to the next newline and reported with tooLong.
func readBoundedLine(r *bufio.Reader, max int) ([]byte, bool, error) {
	var line []byte
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > max+1 {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		line = []byte(strings.TrimRight(string(line), "\r\n"))
		return line, tooLong, err
	}
}

func parseActivityLine(line []byte) (ActivityRecord, bool) {
	var raw struct {
		At      string          `json:"at"`
		Event   string          `json:"event"`
		Outcome string          `json:"outcome"`
		Details json.RawMessage `json:"details"`
	}
	if json.Unmarshal(line, &raw) != nil || strings.TrimSpace(raw.Event) == "" {
		return ActivityRecord{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw.At)
	if err != nil {
		return ActivityRecord{}, false
	}
	rec := ActivityRecord{At: at.UTC(), Event: Redact(raw.Event), Outcome: Redact(raw.Outcome)}
	var details any
	if len(raw.Details) != 0 && json.Unmarshal(raw.Details, &details) == nil {
		switch v := sanitize(details, 0).(type) {
		case map[string]any:
			if len(v) != 0 {
				rec.Details = v
			}
		case nil:
		default:
			rec.Details = map[string]any{"bounded": true}
		}
	}
	return rec, true
}

// ExportedActivity is an allow-listed, pseudonymized record intended for
// sharing outside the device (for example in a support request).
type ExportedActivity struct {
	At            time.Time      `json:"at"`
	Event         string         `json:"event"`
	Outcome       string         `json:"outcome"`
	Fields        map[string]any `json:"fields,omitempty"`
	DroppedFields int            `json:"dropped_fields,omitempty"`
}

// ActivityExporter pseudonymizes identifiers with a random per-export key, so
// references are stable inside one export but not linkable across exports.
type ActivityExporter struct {
	key   []byte
	tools map[string]bool
}

// NewActivityExporter takes the closed set of tool names that may appear in
// an export (the registered catalog); any other tool name becomes "other".
func NewActivityExporter(toolNames ...string) *ActivityExporter {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("dotway: crypto/rand unavailable: " + err.Error())
	}
	return &ActivityExporter{key: key, tools: codeSet(toolNames...)}
}

// ExportPrivacy is the promise the share-safe export makes (T069-03).
const ExportPrivacy = "Share-safe export: events, outcomes, reasons and tool names come from closed sets of fixed codes and registered tool names (unknown values become \"other\"; non-text values are dropped); owned configuration keys, lifecycle states and shell names are validated; identifiers are pseudonymized with a key unique to this export; paths are replaced by a marker; free text, process IDs and unrecognized fields are never exported; times are truncated to the minute. Event timing and counts can still correlate an export with other records."

func codeSet(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

var (
	exportIdentifierFields = codeSet("actor", "device_id", "correlation_id", "job_id", "session")
	exportEvents           = codeSet("tool.call", "path.access", "command.execute", "process.start", "ssh.start", "config.update", "config.last_good", "config.recover", "agent.lifecycle", DesktopActionEvent, DesktopModeEvent, TaskContextEvent)
	exportOutcomes         = codeSet("success", "error", "allowed", "denied", "skipped", "stale", "restored", "refused", "conflict", "failed")
	exportShells           = codeSet("bash", "sh", "dash", "ksh", "zsh", "fish", "powershell", "powershell.exe", "pwsh", "pwsh.exe", "cmd", "cmd.exe")
	exportLifecycleStates  = codeSet("not_enrolled", "logged_out", "stopped", "enrolled_offline", "offline", "connecting", "stopping", "reconnecting", "initializing_tools", "ready", "healthy", "degraded", "updating", "expected_reboot", "expected_shutdown", "auth_required", "revoked", "failed", "suspended")
	// exportReasons is the closed set of reason codes this Agent writes
	// (T069-03); TestExportReasonsCoverWrittenCodes guards it against drift.
	exportReasons = codeSet(
		// policy decisions and configuration upkeep
		"invalid_path", "outside_allowed_directories", "allowed_directory_changed", "open_failed", "unsupported_shell",
		"config_changed", "directory_sync_failed", "lock_unavailable", "snapshot_write_failed", "stale_record_failed", "recovery_state_unavailable", "revision_conflict", "local_stop",
		// Agent lifecycle
		"agent_stopped", "awaiting_approval", "explicit_stop", "explicit_logout", "explicit_unenroll",
		"connection_intent_stopped", "enrollment_required", "gateway_revoked", "transport_disconnected", "remote_agent_disconnect",
		"gateway_unavailable", "plan_limit", "agent_starting", "identity_pairing_mismatch", "agent_start_failed",
		"awaiting_routed_tools_proof", "routed_tools_verified", "legacy_transport_authenticated",
		// task title retirement
		"presentation_retired", "presentation_revoked", "call_cleanup", "call_finished", "computer_use_disabled", "agent_session_disconnected", "unused_title_expired",
		// configuration recovery outcomes and plan reasons
		"plan_required", "lock_failed", "writer_busy", "interrupted", "plan_mismatch", "quarantine_failed", "stage_failed", "commit_failed", "commit_unverified",
		"config_loads", "newer_schema", "unreadable_config", "config_is_symlink", "no_last_good", "last_good_unverified", "last_good_stale", "invalid_config", "missing_config",
	)
	// Free-text reasons written by older Agents, mapped to their codes.
	legacyReasonCodes = map[string]string{"invalid path": "invalid_path", "unsupported restricted shell": "unsupported_shell", "snapshot write failed": "snapshot_write_failed"}
)

func exportCode(value string, allowed map[string]bool) string {
	if allowed[value] {
		return value
	}
	return "other"
}

// Export projects one local record onto the share-safe contract. Only typed
// codes and validated values survive; everything else is counted as dropped.
func (e *ActivityExporter) Export(rec ActivityRecord) ExportedActivity {
	out := ExportedActivity{At: rec.At.UTC().Truncate(time.Minute), Event: exportCode(rec.Event, exportEvents), Outcome: exportCode(rec.Outcome, exportOutcomes)}
	if rec.Event == DesktopActionEvent {
		out.Outcome = exportCode(rec.Outcome, desktopActionPhases)
	}
	fields := map[string]any{}
	for key, value := range rec.Details {
		s, isString := value.(string)
		kept := true
		switch {
		case exportIdentifierFields[key]:
			if kept = isString && s != ""; kept {
				fields[key] = e.pseudonym(s)
			}
		case key == "path":
			fields[key] = "[path]"
		case key == "shell":
			if kept = isString; kept {
				fields[key] = exportCode(programName(s), exportShells)
			}
		case key == "tool":
			if kept = isString; kept {
				fields[key] = exportCode(s, e.tools)
			}
		case key == "reason":
			if code, legacy := legacyReasonCodes[s]; legacy {
				s = code
			}
			if kept = isString; kept {
				fields[key] = exportCode(s, exportReasons)
			}
		case key == "key":
			if kept = isString && configKeyKinds[s] != ""; kept {
				fields[key] = s
			}
		case key == "state":
			if kept = isString && exportLifecycleStates[s]; kept {
				fields[key] = s
			}
		case key == "action" && rec.Event == DesktopActionEvent:
			if kept = isString && desktopActionKinds[s]; kept {
				fields[key] = s
			}
		case key == "scope_mode" && (rec.Event == DesktopActionEvent || rec.Event == DesktopModeEvent):
			if kept = isString && desktopScopeModes[s]; kept {
				fields[key] = s
			}
		case key == "duration_ms" || rec.Event == TaskContextEvent && taskContextCounters[key]:
			n, ok := value.(float64)
			if kept = ok && n >= 0 && !math.IsInf(n, 0) && !math.IsNaN(n); kept {
				fields[key] = math.Round(n)
			}
		default:
			kept = false
		}
		if !kept {
			out.DroppedFields++
		}
	}
	if len(fields) != 0 {
		out.Fields = fields
	}
	return out
}

func (e *ActivityExporter) pseudonym(value string) string {
	mac := hmac.New(sha256.New, e.key)
	mac.Write([]byte(value))
	return "ref-" + hex.EncodeToString(mac.Sum(nil))[:12]
}
