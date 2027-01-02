package agentctl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Diagnostics struct {
	Version string `json:"version"`
	Config  struct {
		State              string     `json:"state"`
		Schema             int        `json:"schema_version"`
		AllowedDirectories int        `json:"allowed_directories"`
		BlockedCommands    int        `json:"blocked_commands"`
		Findings           []struct{} `json:"findings"`
	} `json:"config"`
	Audit struct {
		RetainedFiles   int   `json:"retained_files"`
		MaxBytesPerFile int64 `json:"max_bytes_per_file"`
	} `json:"audit"`
	Attention []string `json:"attention"`
}

var productVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

func (d Diagnostics) ProductVersion() string {
	if len(d.Version) <= 54 && productVersion.MatchString(d.Version) {
		return d.Version
	}
	return "Unavailable"
}

func (d Diagnostics) SettingsSummary() string {
	var state string
	switch d.Config.State {
	case "valid":
		state = "Valid"
	case "missing":
		state = "Using defaults or awaiting recovery. See Core diagnostics."
	case "invalid", "attention", "unreadable", "unsupported_version":
		state = "Needs attention"
	default:
		state = "See Core diagnostics"
	}
	return fmt.Sprintf("Local policy: %s\nSchema version: %d\nAllowed directory entries: %d\nBlocked command entries: %d\nReview the local policy with dotway-agent config check.", state, d.Config.Schema, d.Config.AllowedDirectories, d.Config.BlockedCommands)
}

func (d Diagnostics) Summary() string {
	return fmt.Sprintf("Core version: %s\nDiagnostic items requiring attention: %d\nPolicy findings: %d\nActivity retention: %d files, %d bytes each\nFor details, run dotway-agent diagnostics locally.", d.ProductVersion(), len(d.Attention), len(d.Config.Findings), d.Audit.RetainedFiles, d.Audit.MaxBytesPerFile)
}

func (c *Controller) Diagnostics(ctx context.Context) (Diagnostics, error) {
	raw, err := c.command(ctx, append(c.baseArgs("diagnostics"), "--json")...)
	if err != nil {
		return Diagnostics{}, err
	}
	var result Diagnostics
	if err := json.Unmarshal(raw, &result); err != nil {
		return Diagnostics{}, errors.New("invalid Core diagnostics")
	}
	return result, nil
}

// Activity uses the existing share-safe projection, which excludes file paths,
// captured content and free text. This command uses the current user's audit.
func (c *Controller) Activity(ctx context.Context) (string, error) {
	raw, err := c.command(ctx, "activity", "--export", "--limit", "5")
	if err != nil {
		return "", err
	}
	return activitySummary(raw)
}

func activitySummary(raw []byte) (string, error) {
	scan := bufio.NewScanner(bytes.NewReader(raw))
	var header struct {
		Type    string `json:"type"`
		Schema  int    `json:"schema"`
		Records int    `json:"records"`
	}
	if !scan.Scan() || json.Unmarshal(scan.Bytes(), &header) != nil ||
		header.Type != "dotway-activity-export" || header.Schema != 2 || header.Records < 0 || header.Records > 5 {
		return "", errors.New("invalid Core activity response")
	}
	type activityEntry struct {
		when    string
		event   string
		outcome string
		count   int
	}
	entries := make([]activityEntry, 0, header.Records)
	records := 0
	for scan.Scan() {
		var row struct {
			At      time.Time `json:"at"`
			Event   string    `json:"event"`
			Outcome string    `json:"outcome"`
			Fields  struct {
				Tool      string `json:"tool"`
				Action    string `json:"action"`
				ScopeMode string `json:"scope_mode"`
			} `json:"fields"`
		}
		if records >= header.Records || json.Unmarshal(scan.Bytes(), &row) != nil {
			return "", errors.New("invalid Core activity record")
		}
		records++
		event := "Activity"
		switch row.Event {
		case "tool.call":
			event = "Tool call"
			switch row.Fields.Tool {
			case "screen.capture", "screen.capture_region", "screen.get_latest":
				event = "Screen access"
			case "screen.get_active_window", "screen.get_displays":
				event = "Desktop metadata"
			case "screen.watch_changes":
				event = "Desktop polling preference"
			case "desktop.click", "desktop.type":
				event = "Desktop input"
			case "desktop.use":
				event = "Computer Use batch"
			case "desktop.capabilities":
				event = "Desktop metadata"
			case "desktop.read_clipboard", "desktop.write_clipboard":
				event = "Clipboard access"
			}
		case "desktop.action":
			event = "Computer Use action"
			switch row.Fields.Action {
			case "open", "activate", "key", "click", "type", "move", "scroll", "drag", "wait_for", "observe", "verify", "invoke":
				event += " " + row.Fields.Action
			}
		case "desktop.scope_mode":
			event = DesktopScopeModeLabel(row.Fields.ScopeMode)
		case "path.access", "command.execute", "process.start", "ssh.start":
			event = "Policy check"
		case "config.update", "config.last_good", "config.recover":
			event = "Local configuration"
		case "agent.lifecycle":
			event = "Core lifecycle"
		}
		outcome := "Recorded"
		switch row.Outcome {
		case "success", "allowed", "restored":
			switch event {
			case "Desktop input", "Computer Use batch", "Desktop metadata", "Desktop polling preference", "Screen access", "Clipboard access":
				outcome = "Recorded"
			default:
				outcome = "Completed"
			}
		case "error", "failed":
			outcome = "Failed"
		case "denied", "refused":
			outcome = "Denied"
		}
		if row.Event == "desktop.action" {
			outcome = (DesktopActivity{Phase: row.Outcome}).Label()
		}
		when := "Time unavailable"
		if !row.At.IsZero() {
			when = row.At.UTC().Format("2006-01-02 15:04")
		}
		if len(entries) > 0 {
			last := &entries[len(entries)-1]
			if last.event == event && last.outcome == outcome {
				last.count++
				continue
			}
		}
		entries = append(entries, activityEntry{when: when, event: event, outcome: outcome, count: 1})
	}
	if scan.Err() != nil || records != header.Records {
		return "", errors.New("incomplete Core activity response")
	}
	var summary strings.Builder
	summary.WriteString("Recent activity for this OS user (UTC)\n")
	if len(entries) == 0 {
		summary.WriteString("No recent activity.")
	} else {
		for _, entry := range entries {
			fmt.Fprintf(&summary, "%s   %s   %s", entry.when, entry.event, entry.outcome)
			if entry.count > 1 {
				fmt.Fprintf(&summary, " (%d events)", entry.count)
			}
			summary.WriteByte('\n')
		}
	}
	return strings.TrimSpace(summary.String()), nil
}

func (s Status) ServiceSummary() string {
	if s.InTerminal() {
		return "Agent: running in a terminal"
	}
	if s.Service.Manager == "" {
		return "Background Agent status is unavailable."
	}
	if !s.Service.Installed {
		return "Background Agent: not registered"
	}
	startup := "off"
	if s.Service.Enabled {
		startup = "on"
	}
	running := "stopped"
	if s.Service.Running {
		running = "running"
	}
	return fmt.Sprintf("Background Agent: %s\nAutostart: %s", running, startup)
}

func (s Status) PrivacySummary() string {
	state := "Live screen sharing and control status are unavailable from this Core interface."
	if s.Service.Installed && s.Service.Manager != "" && !s.Service.Running {
		state = "The registered background Agent is stopped. A manually launched Core may still be running."
	}
	return state + "\n\nScreen, mouse, keyboard and clipboard access require local Computer Use opt-in and an interactive user session with OS permission. See Recent activity for recorded access attempts. Stop background Agent stops the registered Dotway connection; a manually launched Core may still be running. Removing autostart removes its registration."
}
