package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/release"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

// diagnosticsPrivacy describes the shareable projection (T069-04). The local
// operational views (`config check`, `config recover`, `activity`) may show
// more, such as plan IDs and recorded paths, and are not meant for sharing.
const diagnosticsPrivacy = "Shareable report: no credentials, tokens, binding values, configuration values, activity contents, snapshot fingerprints, recovery plan IDs or file system paths. Locations are fixed role labels. Actual paths and recovery details stay in the local `dotway-agent config check` and `dotway-agent activity`."

// diagnosticsRecovery is the minimal recovery summary: the decision and its
// reason code, without paths, fingerprints, plan IDs or snapshot times.
type diagnosticsRecovery struct {
	Action     string              `json:"action"`
	ReasonCode string              `json:"reason_code"`
	LastGood   diagnosticsLastGood `json:"last_good"`
}

type diagnosticsLastGood struct {
	Present bool `json:"present"`
	Valid   bool `json:"valid"`
	Stale   bool `json:"stale"`
}

type serviceSummary struct {
	Manager   string `json:"manager"`
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
}

type auditSummary struct {
	Path            string `json:"path"`
	Present         bool   `json:"present"`
	Bytes           int64  `json:"bytes"`
	Backups         int    `json:"backups"`
	MaxBytesPerFile int64  `json:"max_bytes_per_file"`
	RetainedFiles   int    `json:"retained_files"`
	MetadataOnly    bool   `json:"metadata_only"`
}

type diagnosticsReport struct {
	Product         string              `json:"product"`
	Component       string              `json:"component"`
	Version         string              `json:"version"`
	Channel         string              `json:"channel"`
	Build           *release.Build      `json:"build,omitempty"`
	Installed       *release.Installed  `json:"installed,omitempty"`
	GoVersion       string              `json:"go_version"`
	OS              string              `json:"os"`
	Arch            string              `json:"arch"`
	CPUs            int                 `json:"cpus"`
	StateDir        string              `json:"state_dir"`
	StatePresent    bool                `json:"state_present"`
	IdentityPresent bool                `json:"identity_present"`
	Enrolled        bool                `json:"enrolled"`
	DeviceID        string              `json:"device_id,omitempty"`
	Gateway         string              `json:"gateway,omitempty"`
	Lifecycle       string              `json:"lifecycle,omitempty"`
	Config          policy.ConfigReport `json:"config"`
	Recovery        diagnosticsRecovery `json:"recovery"`
	Audit           auditSummary        `json:"audit"`
	Service         *serviceSummary     `json:"service,omitempty"`
	Attention       []string            `json:"attention"`
	Privacy         string              `json:"privacy"`
}

// diagnosticsInput isolates every location and OS query so the collector can
// be exercised against synthetic fixtures.
type diagnosticsInput struct {
	stateDir, configPath, auditPath, home string
	service                               func() (platformservice.Status, error)
	// installed reports the verified package next to this binary; nil means
	// none (synthetic fixtures).
	installed func() (release.Installed, error)
}

func diagnostics(args []string) error {
	set := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	stateFlag := set.String("state-dir", "", "Dotway state directory")
	asJSON := set.Bool("json", false, "print machine-readable JSON only")
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(*stateFlag)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	return writeDiagnostics(os.Stdout, *asJSON, diagnosticsInput{
		stateDir: stateDir, configPath: policy.DefaultConfigPath(), auditPath: policy.DefaultAuditPath(),
		home: home, service: currentServiceStatus, installed: installedPackage,
	})
}

func installedPackage() (release.Installed, error) {
	executable, err := os.Executable()
	if err != nil {
		return release.Installed{}, err
	}
	return release.NewDetector(executable).Current()
}

// releaseChannel classifies the running version; unparsable versions are
// development builds.
func releaseChannel(version string) string {
	parsed, err := release.Parse(version)
	if err != nil {
		return release.ChannelDevelopment
	}
	return parsed.Channel()
}

func writeDiagnostics(w io.Writer, asJSON bool, in diagnosticsInput) error {
	rep := collectDiagnostics(in)
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	renderDiagnosticsText(w, rep)
	return nil
}

// collectDiagnostics is read-only: it never creates, repairs or rewrites state,
// configuration or audit files, and it does not read identity key material.
func collectDiagnostics(in diagnosticsInput) diagnosticsReport {
	maxBytes, backups := policy.AuditRetention()
	rep := diagnosticsReport{
		Product: buildinfo.Product, Component: buildinfo.Component, Version: buildinfo.Version,
		Channel:   releaseChannel(buildinfo.Version),
		GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(),
		StateDir: shareableRole(roleStateDir, in.stateDir), Attention: []string{}, Privacy: diagnosticsPrivacy,
	}
	attend := func(message string) { rep.Attention = append(rep.Attention, message) }
	if buildinfo.BuildNumber != "" || buildinfo.Revision != "" || buildinfo.BuiltAt != "" {
		rep.Build = &release.Build{Number: buildinfo.BuildNumber, Revision: buildinfo.Revision, BuiltAt: buildinfo.BuiltAt}
	}
	if in.installed != nil {
		if installed, err := in.installed(); err == nil {
			rep.Installed = &installed
		}
	}

	if info, err := os.Stat(in.stateDir); err == nil && info.IsDir() {
		rep.StatePresent = true
	}
	if _, err := os.Lstat(filepath.Join(in.stateDir, "identity.pem")); err == nil {
		rep.IdentityPresent = true
	}
	if pairing, err := remote.LoadPairing(in.stateDir); err == nil {
		rep.Enrolled = true
		rep.DeviceID = maskIdentifier(pairing.DeviceID)
		rep.Gateway = gatewayOrigin(pairing.Server)
	} else if !errors.Is(err, os.ErrNotExist) {
		attend("The local enrollment cache is invalid; check it with `dotway-agent status` and re-enroll with `dotway-agent enroll` if needed.")
	} else {
		attend("This device is not enrolled; run `dotway-agent enroll` to pair it with your Dotway account.")
	}
	if lifecycle, err := remote.ReadLifecycle(in.stateDir); err == nil {
		rep.Lifecycle = lifecycle.State
		switch lifecycle.State {
		case "suspended":
			attend("The plan of the account does not cover this computer; in the Portal under Plan & Billing, upgrade if needed and restore it.")
		case "degraded", "failed", "revoked":
			attend(fmt.Sprintf("The Agent last reported lifecycle state %q; check `dotway-agent status`.", lifecycle.State))
		}
	}

	rep.Config = policy.InspectConfigFile(in.configPath)
	rep.Config.Path = shareableRole(roleConfigFile, in.configPath)
	switch rep.Config.State {
	case "invalid":
		attend("Configuration is invalid; tools will not start until it is fixed (see `dotway-agent config check`). Security policy is never reset automatically.")
	case "unsupported_version":
		attend("Configuration was written by a newer Dotway; upgrade the Agent or restore a compatible backup.")
	case "unreadable":
		attend("Configuration cannot be read; check its file permissions (see `dotway-agent config check`).")
	case "attention":
		attend("Configuration loads with warnings; see the configuration findings.")
	}
	plan := policy.PlanConfigRecovery(in.configPath)
	rep.Recovery = diagnosticsRecovery{Action: plan.Action, ReasonCode: plan.ReasonCode, LastGood: diagnosticsLastGood{Present: plan.LastGood.Present, Valid: plan.LastGood.Valid, Stale: plan.LastGood.Stale}}
	switch {
	case rep.Config.State == "missing" && rep.Recovery.LastGood.Present:
		attend("Configuration is missing but a last-known-good copy exists, so tools will not start until you review `dotway-agent config recover`.")
	case rep.Recovery.Action == "restore_last_good":
		attend("A verified last-known-good configuration is available; review it with `dotway-agent config recover` (nothing is restored automatically).")
	}

	rep.Audit = auditSummary{Path: shareableRole(roleAuditLog, in.auditPath), MaxBytesPerFile: maxBytes, RetainedFiles: backups + 1, MetadataOnly: true}
	if info, err := os.Lstat(in.auditPath); err == nil {
		if info.Mode().IsRegular() {
			rep.Audit.Present = true
			rep.Audit.Bytes = info.Size()
		} else {
			attend("The audit log path is not a regular file, so audit records are not being written.")
		}
	}
	for i := 1; i <= backups; i++ {
		if info, err := os.Lstat(fmt.Sprintf("%s.%d", in.auditPath, i)); err == nil && info.Mode().IsRegular() {
			rep.Audit.Backups++
		}
	}

	if in.service != nil {
		if status, err := in.service(); err == nil {
			rep.Service = &serviceSummary{Manager: status.Manager, Installed: status.Installed, Enabled: status.Enabled, Running: status.Running}
			if status.Installed && !status.Running {
				attend("The background Agent service is installed but not running; start it with `dotway-agent service start`.")
			}
		}
	}
	return rep
}

func renderDiagnosticsText(w io.Writer, rep diagnosticsReport) {
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	fmt.Fprintln(w, "Dotway diagnostics")
	fmt.Fprintf(w, "  Agent:       %s %s (%s, %s/%s, %d CPUs)\n", rep.Component, rep.Version, rep.GoVersion, rep.OS, rep.Arch, rep.CPUs)
	fmt.Fprintf(w, "  Release:     %s channel\n", rep.Channel)
	if rep.Build != nil {
		fmt.Fprintf(w, "  Build:       %s\n", buildDetails(*rep.Build))
	}
	if rep.Installed != nil {
		desktop := "unverified"
		if rep.Installed.Desktop != nil {
			desktop = rep.Installed.Desktop.Version
		}
		fmt.Fprintf(w, "  Package:     %s (%s); Desktop %s\n", rep.Installed.Package.Version, buildDetails(rep.Installed.Package), desktop)
	}
	fmt.Fprintf(w, "  State:       %s (present %s; identity %s)\n", rep.StateDir, yes(rep.StatePresent), yes(rep.IdentityPresent))
	if rep.Enrolled {
		fmt.Fprintf(w, "  Enrollment:  enrolled; device %s; gateway %s\n", rep.DeviceID, rep.Gateway)
	} else {
		fmt.Fprintln(w, "  Enrollment:  not enrolled")
	}
	if rep.Lifecycle != "" {
		fmt.Fprintf(w, "  Lifecycle:   %s\n", rep.Lifecycle)
	}
	if rep.Config.State == "missing" && rep.Recovery.LastGood.Present {
		fmt.Fprintf(w, "  Config:      missing; a last-known-good copy exists, so defaults are not created; %s\n", rep.Config.Path)
	} else if rep.Config.State == "missing" {
		fmt.Fprintf(w, "  Config:      missing; defaults are written on first tool use; %s\n", rep.Config.Path)
	} else {
		fmt.Fprintf(w, "  Config:      %s; schema %d; %s; %d allowed directories; %d blocked commands\n",
			rep.Config.State, rep.Config.SchemaVersion, rep.Config.Path, rep.Config.AllowedDirectories, rep.Config.BlockedCommands)
	}
	for _, f := range rep.Config.Findings {
		label := f.Code
		if f.Key != "" {
			label += " " + f.Key
		}
		fmt.Fprintf(w, "    - %s: %s\n", label, f.Detail)
	}
	if rep.Recovery.LastGood.Present {
		fmt.Fprintf(w, "  Last-good:   valid %s; stale %s; recovery %s (%s)\n", yes(rep.Recovery.LastGood.Valid), yes(rep.Recovery.LastGood.Stale), rep.Recovery.Action, rep.Recovery.ReasonCode)
	}
	fmt.Fprintf(w, "  Audit log:   %s; present %s; %d bytes; %d backups; retention %d files x %d bytes; metadata only\n",
		rep.Audit.Path, yes(rep.Audit.Present), rep.Audit.Bytes, rep.Audit.Backups, rep.Audit.RetainedFiles, rep.Audit.MaxBytesPerFile)
	if rep.Service != nil {
		fmt.Fprintf(w, "  Service:     %s; installed %s; enabled %s; running %s\n", rep.Service.Manager, yes(rep.Service.Installed), yes(rep.Service.Enabled), yes(rep.Service.Running))
	} else {
		fmt.Fprintln(w, "  Service:     status unavailable")
	}
	if len(rep.Attention) == 0 {
		fmt.Fprintln(w, "Attention: none")
	} else {
		fmt.Fprintln(w, "Attention:")
		for _, item := range rep.Attention {
			fmt.Fprintf(w, "  - %s\n", item)
		}
	}
	fmt.Fprintf(w, "Privacy: %s\n", rep.Privacy)
}

// Shareable diagnostics name each location by a fixed role label (T069-04):
// operator-chosen folder and file names, inside or outside the home
// directory, never appear. The local views keep the actionable paths.
const (
	roleStateDir   = "[Dotway state directory]"
	roleConfigFile = "[Dotway configuration file]"
	roleAuditLog   = "[Dotway audit log]"
)

func shareableRole(role, path string) string {
	if path == "" {
		return ""
	}
	return role
}

// redactHome replaces the user's home directory prefix with "~".
func redactHome(path, home string) string {
	if path == "" || home == "" {
		return path
	}
	rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if rel == "." {
		return "~"
	}
	return "~" + string(filepath.Separator) + rel
}

func maskIdentifier(value string) string {
	if len(value) <= 8 {
		return "****"
	}
	return value[:4] + "..." + value[len(value)-4:]
}

// gatewayOrigin keeps only scheme and host, dropping userinfo, path and query.
func gatewayOrigin(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "(invalid)"
	}
	return parsed.Scheme + "://" + parsed.Host
}

// buildDetails renders build metadata beside, never inside, a version.
func buildDetails(b release.Build) string {
	parts := []string{}
	if b.Number != "" {
		parts = append(parts, "build "+b.Number)
	}
	if len(b.Revision) >= 12 {
		parts = append(parts, b.Revision[:12])
	}
	if b.BuiltAt != "" {
		parts = append(parts, b.BuiltAt)
	}
	if len(parts) == 0 {
		return "no build metadata"
	}
	return strings.Join(parts, " · ")
}
