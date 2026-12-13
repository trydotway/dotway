package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/contracts"
	"dotway.dev/agent/internal/policy"
)

// activityPrivacy describes the local view (T069-04): it is for the device
// owner, while --export is the share-safe projection.
const activityPrivacy = "Local view: identifiers are masked; file paths appear as recorded (relative to an allowed directory, or full paths when no allowedDirectories are configured); never file contents or command text. Use --export for a share-safe copy."

var activityIdentifierFields = map[string]bool{"actor": true, "device_id": true, "correlation_id": true, "job_id": true, "session": true}

type activityOptions struct {
	limit       int
	since       time.Duration
	asJSON      bool
	desktopJSON bool
	export      bool
	now         time.Time
}

func parseActivityArgs(args []string) (activityOptions, error) {
	set := flag.NewFlagSet("activity", flag.ContinueOnError)
	limit := set.Int("limit", 0, "maximum records to show (default 50, max 1000)")
	since := set.Duration("since", 0, "only show records newer than this duration, e.g. 24h")
	asJSON := set.Bool("json", false, "print the local view as JSON only")
	desktopJSON := set.Bool("desktop-json", false, "print the local Computer Use activity as bounded metadata")
	export := set.Bool("export", false, "print a share-safe pseudonymized JSONL export")
	if err := set.Parse(args); err != nil {
		return activityOptions{}, err
	}
	if *limit < 0 || *since < 0 {
		return activityOptions{}, errors.New("--limit and --since must not be negative")
	}
	return activityOptions{limit: *limit, since: *since, asJSON: *asJSON, desktopJSON: *desktopJSON, export: *export}, nil
}

func activity(args []string) error {
	opts, err := parseActivityArgs(args)
	if err != nil {
		return err
	}
	return writeActivity(os.Stdout, policy.DefaultAuditPath(), opts)
}

// writeActivity is read-only over the local audit log.
func writeActivity(w io.Writer, auditPath string, opts activityOptions) error {
	if opts.asJSON && opts.export || opts.desktopJSON && (opts.asJSON || opts.export) {
		return errors.New("--json, --export and --desktop-json are mutually exclusive")
	}
	now := opts.now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	query := policy.ActivityQuery{Limit: opts.limit}
	if opts.since > 0 {
		query.Since = now.Add(-opts.since)
	}
	if opts.desktopJSON {
		page, err := policy.ReadDesktopActivity(auditPath, query)
		if err != nil {
			return err
		}
		return json.NewEncoder(w).Encode(page)
	}
	page, err := policy.ReadActivity(auditPath, query)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	switch {
	case opts.export:
		return writeActivityExport(w, page, now)
	case opts.asJSON:
		maskActivity(&page)
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			AuditLog string `json:"audit_log"`
			policy.ActivityPage
			Privacy string `json:"privacy"`
		}{redactHome(auditPath, home), page, activityPrivacy})
	default:
		maskActivity(&page)
		renderActivityText(w, redactHome(auditPath, home), page)
		return nil
	}
}

func maskActivity(page *policy.ActivityPage) {
	for i, rec := range page.Records {
		if rec.Details == nil {
			continue
		}
		details := make(map[string]any, len(rec.Details))
		for key, value := range rec.Details {
			if s, ok := value.(string); ok && activityIdentifierFields[key] {
				value = maskIdentifier(s)
			}
			details[key] = value
		}
		page.Records[i].Details = details
	}
}

func renderActivityText(w io.Writer, auditPath string, page policy.ActivityPage) {
	r := page.Retention
	fmt.Fprintf(w, "Dotway activity (oldest first; newest %d)\n", page.Limit)
	fmt.Fprintf(w, "  Audit log: %s; retention %d files x %d bytes, %s rotation; metadata only\n", auditPath, r.RetainedFiles, r.MaxBytesPerFile, r.Rotation)
	if len(page.Records) == 0 {
		fmt.Fprintln(w, "  No activity records.")
	}
	for _, rec := range page.Records {
		fmt.Fprintf(w, "  %s  %-16s %-8s %s\n", rec.At.Format(time.RFC3339), rec.Event, rec.Outcome, formatActivityDetails(rec.Details))
	}
	summary := fmt.Sprintf("%d shown; %d scanned; %d skipped; %d files (%d ignored)", len(page.Records), page.Scanned, page.Skipped, page.Files, page.IgnoredFiles)
	if page.Truncated {
		summary += "; older records not shown"
	}
	if page.Partial {
		summary += "; an oversized audit file was read partially"
	}
	fmt.Fprintln(w, summary)
	fmt.Fprintf(w, "Privacy: %s\n", activityPrivacy)
}

func formatActivityDetails(details map[string]any) string {
	keys := make([]string, 0, len(details))
	for key := range details {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		var value string
		switch v := details[key].(type) {
		case string:
			value = v
		case float64, bool, nil:
			value = fmt.Sprint(v)
		default:
			raw, _ := json.Marshal(v)
			value = string(raw)
		}
		parts = append(parts, key+"="+value)
	}
	return strings.Join(parts, " ")
}

func writeActivityExport(w io.Writer, page policy.ActivityPage, now time.Time) error {
	enc := json.NewEncoder(w)
	// Schema 2 (T069-03): typed codes, validated values, minute timestamps.
	header := map[string]any{
		"type": "dotway-activity-export", "schema": 2, "generated_at": now.UTC().Truncate(time.Minute).Format(time.RFC3339),
		"agent": buildinfo.Agent(), "records": len(page.Records), "skipped": page.Skipped,
		"truncated": page.Truncated, "pseudonymized": true, "paths": "redacted", "timestamps": "minute",
		"free_text": "never", "privacy": policy.ExportPrivacy, "retention": page.Retention,
	}
	if err := enc.Encode(header); err != nil {
		return err
	}
	exporter := policy.NewActivityExporter(contracts.KnownToolNames()...)
	for _, rec := range page.Records {
		if err := enc.Encode(exporter.Export(rec)); err != nil {
			return err
		}
	}
	return nil
}
