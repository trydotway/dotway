package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// ConfigSchemaVersion is the local configuration schema written by this Agent.
// Files without configVersion are legacy schema 0 and have identical fields;
// they are migrated in memory and stamped only on the next explicit save.
// Files from a newer schema are refused (fail closed) and never rewritten.
const ConfigSchemaVersion = 1

// configMaxBytes bounds every configuration read. A stored policy is a few
// hundred bytes; the bound also keeps any loadable config small enough to fit
// in a last-known-good snapshot (JSON string escaping at most doubles it).
const configMaxBytes = 256 << 10

// Effective line-limit semantics shared by the runtime and the inspector.
const (
	lineLimitMax          = 100000
	defaultReadLineLimit  = 1000
	defaultWriteLineLimit = 50
)

// DefaultConfigPath and DefaultAuditPath expose the per-user locations for
// read-only diagnostics.
func DefaultConfigPath() string { return defaultConfigPath() }
func DefaultAuditPath() string  { return defaultAuditPath() }

// ConfigFinding never carries configured values. Key is either empty or the
// name of a key this Agent owns; extension key names are never echoed.
type ConfigFinding struct {
	Code   string `json:"code"`
	Key    string `json:"key,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ConfigReport describes a configuration file without exposing its values.
// State is one of missing, valid, attention, invalid, unsupported_version or
// unreadable.
type ConfigReport struct {
	Path               string          `json:"path"`
	State              string          `json:"state"`
	SchemaVersion      int             `json:"schema_version"`
	AllowedDirectories int             `json:"allowed_directories"`
	BlockedCommands    int             `json:"blocked_commands"`
	Findings           []ConfigFinding `json:"findings"`
}

var configKeyKinds = map[string]string{
	"configVersion":        "version",
	"blockedCommands":      "restriction",
	"allowedDirectories":   "restriction",
	"defaultShell":         "string",
	"telemetryEnabled":     "bool",
	"computerUseEnabled":   "bool",
	"computerUseBlocked":   "bool",
	"computerUseShowShell": "bool",
	"fileWriteLineLimit":   "limit",
	"fileReadLineLimit":    "limit",
}

// Finding codes that make a configuration unloadable.
var refusingCodes = map[string]bool{
	"invalid_json": true, "duplicate_key": true, "ambiguous_key": true,
	"missing_key": true, "null_value": true, "invalid_type": true,
	"erased_restriction": true,
}

var errConfigNotObject = errors.New("configuration must be a JSON object")

// parsedConfig is the single canonical reading of stored configuration bytes
// (T069-01). The runtime loader, the read-only inspector and last-known-good
// eligibility all use it, so they cannot disagree about what a file means.
type parsedConfig struct {
	cfg      Config
	extra    map[string]json.RawMessage
	version  int
	state    string // valid, attention, invalid or unsupported_version
	findings []ConfigFinding
}

type rawField struct {
	key   string
	value json.RawMessage
}

// readTopLevel tokenizes one JSON object and returns its members in order,
// keeping duplicates visible (encoding/json would silently keep the last).
func readTopLevel(raw []byte) ([]rawField, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errConfigNotObject
	}
	var fields []rawField
	for dec.More() {
		tok, err = dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil {
			return nil, err
		}
		fields = append(fields, rawField{key: key, value: value})
	}
	if _, err = dec.Token(); err != nil {
		return nil, err
	}
	if _, err = dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the configuration object")
	}
	return fields, nil
}

func isJSONNull(value json.RawMessage) bool { return string(bytes.TrimSpace(value)) == "null" }

func decodeStringList(value json.RawMessage) ([]string, bool) {
	var items []any
	if json.Unmarshal(value, &items) != nil || items == nil {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func canonicalKey(key string) (string, bool) {
	for known := range configKeyKinds {
		if strings.EqualFold(known, key) {
			return known, true
		}
	}
	return "", false
}

// effectiveLimit applies the runtime semantics: nonpositive values use the
// default and values above the maximum are clamped.
func effectiveLimit(n, fallback int) int {
	if n <= 0 {
		return fallback
	}
	return min(n, lineLimitMax)
}

func limitDefault(key string) int {
	if key == "fileReadLineLimit" {
		return defaultReadLineLimit
	}
	return defaultWriteLineLimit
}

func parseConfig(raw []byte) parsedConfig {
	p := parsedConfig{extra: map[string]json.RawMessage{}, findings: []ConfigFinding{}}
	add := func(code, key, detail string) {
		p.findings = append(p.findings, ConfigFinding{Code: code, Key: key, Detail: detail})
	}
	fields, err := readTopLevel(raw)
	if err != nil {
		detail := "malformed JSON"
		var syntax *json.SyntaxError
		switch {
		case errors.As(err, &syntax):
			detail = fmt.Sprintf("JSON syntax error at byte %d", syntax.Offset)
		case errors.Is(err, errConfigNotObject):
			detail = errConfigNotObject.Error()
		case err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF):
			detail = "the configuration is empty or truncated"
		}
		add("invalid_json", "", detail)
		p.state = "invalid"
		return p
	}

	// Duplicate and case-variant keys are ambiguous: decoders and editors
	// disagree on which member wins, so the file is refused.
	seen := map[string]int{}
	for _, f := range fields {
		seen[f.key]++
	}
	values := map[string]json.RawMessage{}
	extensions := 0
	reportedDup := map[string]bool{}
	for _, f := range fields {
		_, known := configKeyKinds[f.key]
		if seen[f.key] > 1 {
			name := ""
			if known {
				name = f.key
			}
			if !reportedDup[f.key] {
				reportedDup[f.key] = true
				add("duplicate_key", name, "a key appears more than once; remove the duplicates")
			}
			continue
		}
		if known {
			values[f.key] = f.value
			continue
		}
		if canonical, ok := canonicalKey(f.key); ok {
			add("ambiguous_key", canonical, "a key differs from "+canonical+" only by letter case; use the exact name once")
			continue
		}
		p.extra[f.key] = f.value
		extensions++
	}

	cfg := Config{}
	if value, ok := values["configVersion"]; ok {
		var n int
		switch {
		case isJSONNull(value):
			add("null_value", "configVersion", "must be a non-negative integer, not null")
		case json.Unmarshal(value, &n) != nil || n < 0:
			add("invalid_type", "configVersion", "must be a non-negative integer")
		case n > ConfigSchemaVersion:
			p.version = n
			p.state = "unsupported_version"
			p.findings = []ConfigFinding{{Code: "unsupported_version", Key: "configVersion", Detail: fmt.Sprintf("schema %d is newer than supported schema %d", n, ConfigSchemaVersion)}}
			return p
		default:
			p.version = n
		}
	} else if !reportedDup["configVersion"] {
		add("legacy_unversioned", "configVersion", fmt.Sprintf("legacy schema 0; stamped as schema %d on next save", ConfigSchemaVersion))
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := values[key]
		kind := configKeyKinds[key]
		if kind == "version" {
			continue
		}
		if isJSONNull(value) {
			add("null_value", key, "must not be null")
			continue
		}
		switch kind {
		case "restriction":
			list, ok := decodeStringList(value)
			if !ok {
				add("invalid_type", key, "must be an array of strings")
				continue
			}
			clean := uniqueClean(list)
			// T069-01: [] is the only opt-out. A non-empty list whose entries
			// are all blank would silently lift the restriction, so refuse it.
			if len(list) != 0 && len(clean) == 0 {
				add("erased_restriction", key, "contains only empty or blank entries, which would remove the restriction; use [] to allow everything")
				continue
			}
			if len(clean) != len(list) {
				add("duplicate_entries", key, "empty or duplicate entries are ignored")
			}
			if key == "allowedDirectories" {
				cfg.AllowedDirectories = clean
			} else {
				cfg.BlockedCommands = clean
			}
		case "string":
			if json.Unmarshal(value, &cfg.DefaultShell) != nil {
				add("invalid_type", key, "must be a string")
			}
		case "bool":
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				add("invalid_type", key, "must be a boolean")
				continue
			}
			switch key {
			case "computerUseEnabled":
				cfg.ComputerUseEnabled = enabled
			case "computerUseBlocked":
				cfg.ComputerUseBlocked = enabled
			case "computerUseShowShell":
				cfg.ComputerUseShowShell = enabled
			default:
				cfg.TelemetryEnabled = enabled
			}
		case "limit":
			var n int
			if json.Unmarshal(value, &n) != nil {
				add("invalid_type", key, "must be an integer")
				continue
			}
			switch {
			case n < 1:
				add("out_of_range", key, fmt.Sprintf("values below 1 use the default %d", limitDefault(key)))
			case n > lineLimitMax:
				add("out_of_range", key, fmt.Sprintf("values above %d are clamped to %d", lineLimitMax, lineLimitMax))
			}
			if key == "fileReadLineLimit" {
				cfg.FileReadLineLimit = n
			} else {
				cfg.FileWriteLineLimit = n
			}
		}
	}

	// Restriction lists must be explicit: [] is the documented opt-out, while
	// a missing list is never read as "unrestricted".
	for _, key := range []string{"allowedDirectories", "blockedCommands"} {
		_, present := values[key]
		if !present && !reportedDup[key] && !hasCodeKey(p.findings, "ambiguous_key", key) {
			add("missing_key", key, "must be present; set it to [] explicitly to allow everything")
		}
	}
	if extensions != 0 {
		add("unknown_keys", "", fmt.Sprintf("%d extension keys are preserved but ignored by this Agent", extensions))
	}

	for _, f := range p.findings {
		if refusingCodes[f.Code] {
			p.state = "invalid"
			return p
		}
	}
	normalize(&cfg)
	p.cfg = cfg
	p.state = "valid"
	for _, f := range p.findings {
		if f.Code != "legacy_unversioned" {
			p.state = "attention"
		}
	}
	return p
}

func hasCodeKey(findings []ConfigFinding, code, key string) bool {
	for _, f := range findings {
		if f.Code == code && f.Key == key {
			return true
		}
	}
	return false
}

// parseError summarizes a refused parse with fixed codes and known key names.
func (p parsedConfig) parseError() error {
	if p.state == "unsupported_version" {
		return fmt.Errorf("config schema version %d is newer than supported version %d; upgrade the Agent or restore a compatible backup", p.version, ConfigSchemaVersion)
	}
	parts := []string{}
	for _, f := range p.findings {
		if !refusingCodes[f.Code] {
			continue
		}
		label := f.Code
		if f.Key != "" {
			label += " " + f.Key
		}
		parts = append(parts, label+" ("+f.Detail+")")
	}
	return errors.New("configuration is not valid: " + strings.Join(parts, "; "))
}

// decodeConfig parses and migrates a stored configuration. Extension keys are
// returned separately so that saves preserve user content they do not own.
func decodeConfig(raw []byte) (Config, map[string]json.RawMessage, error) {
	p := parseConfig(raw)
	if p.state == "invalid" || p.state == "unsupported_version" {
		return Config{}, nil, p.parseError()
	}
	return p.cfg, p.extra, nil
}

// readConfigBytes reads a configuration file with a size bound. Like the
// runtime always has, it follows a symlinked config to its target, which must
// be a regular file.
func readConfigBytes(path string) ([]byte, error) {
	// Nonblocking open: a FIFO or device at the path is refused by the check
	// below instead of stalling startup or diagnostics.
	f, err := os.OpenFile(path, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("configuration is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, configMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > configMaxBytes {
		return nil, fmt.Errorf("configuration exceeds the %d-byte limit", configMaxBytes)
	}
	return raw, nil
}

// encodeConfig writes known fields in their stable struct order, followed by
// preserved extension keys in sorted order.
func encodeConfig(cfg Config, extra map[string]json.RawMessage) ([]byte, error) {
	base, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if len(extra) != 0 {
		keys := make([]string, 0, len(extra))
		for key := range extra {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var merged bytes.Buffer
		merged.Write(base[:len(base)-1])
		for _, key := range keys {
			name, _ := json.Marshal(key)
			merged.WriteByte(',')
			merged.Write(name)
			merged.WriteByte(':')
			merged.Write(extra[key])
		}
		merged.WriteByte('}')
		base = merged.Bytes()
	}
	var out bytes.Buffer
	if err = json.Indent(&out, base, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// InspectConfigFile validates a configuration file read-only with the same
// parse the runtime uses. It never creates, repairs or rewrites the file, and
// findings never contain configured values or extension key names.
func InspectConfigFile(path string) ConfigReport {
	raw, err := readConfigBytes(path)
	return reportFromBytes(path, raw, err)
}
