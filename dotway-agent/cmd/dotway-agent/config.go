package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dotway.dev/agent/internal/policy"
)

func configCommand(args []string) error {
	return runConfigCommand(os.Stdout, policy.DefaultConfigPath(), args, time.Now().UTC())
}

// runConfigCommand implements read/write configuration management plus the
// existing fail-closed inspection and reviewed recovery flow. `config set`
// optionally uses the revision returned by `config get`, so concurrent agents
// cannot silently overwrite a newer policy generation.
func runConfigCommand(w io.Writer, configPath string, args []string, now time.Time) error {
	if len(args) == 0 {
		return errors.New("config action is required: get, set, check or recover")
	}
	action := args[0]
	set := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	asJSON := set.Bool("json", false, "print JSON only")
	apply, planID, expectedRevision := false, "", ""
	if action == "recover" {
		set.BoolVar(&apply, "apply", false, "restore the verified last-known-good configuration")
		set.StringVar(&planID, "plan", "", "plan ID from the reviewed dry run (required with --apply)")
	}
	if action == "set" {
		set.StringVar(&expectedRevision, "expected-revision", "", "revision from config get; stale revisions are rejected")
	}
	if err := set.Parse(args[1:]); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	auditPath := filepath.Join(filepath.Dir(configPath), "audit.jsonl")
	switch action {
	case "get":
		if len(set.Args()) > 1 {
			return errors.New("config get accepts at most one key")
		}
		manager, err := policy.Open(configPath, auditPath)
		if err != nil {
			return err
		}
		defer manager.Close()
		snapshot := manager.SnapshotMap()
		if len(set.Args()) == 0 {
			if *asJSON {
				return writeIndentedJSON(w, snapshot)
			}
			return renderConfigSnapshot(w, snapshot)
		}
		key := set.Args()[0]
		value, ok := snapshot[key]
		if !ok {
			return fmt.Errorf("unsupported config key %q", key)
		}
		result := map[string]any{"key": key, "value": value, "revision": snapshot["configRevision"]}
		if *asJSON {
			return writeIndentedJSON(w, result)
		}
		fmt.Fprintf(w, "%s: %v\nRevision: %v\n", key, value, snapshot["configRevision"])
		return nil
	case "set":
		if len(set.Args()) != 2 {
			return errors.New("config set requires KEY VALUE; VALUE may be JSON or a plain string")
		}
		value, err := parseConfigCLIValue(set.Args()[1])
		if err != nil {
			return err
		}
		manager, err := policy.Open(configPath, auditPath)
		if err != nil {
			return err
		}
		defer manager.Close()
		revision, err := manager.SetIfRevision(set.Args()[0], value, expectedRevision)
		if err != nil {
			return err
		}
		result := map[string]any{"key": set.Args()[0], "revision": revision, "updated": true}
		if *asJSON {
			return writeIndentedJSON(w, result)
		}
		fmt.Fprintf(w, "Updated %s.\nRevision: %s\n", set.Args()[0], revision)
		return nil
	case "check":
		if len(set.Args()) != 0 {
			return errors.New("config check does not take positional arguments")
		}
		report := policy.InspectConfigFile(configPath)
		report.Path = redactHome(report.Path, home)
		plan := redactPlan(policy.PlanConfigRecovery(configPath), home)
		if *asJSON {
			return writeIndentedJSON(w, map[string]any{"config": report, "recovery": plan})
		}
		renderConfigReport(w, report)
		renderRecoveryPlan(w, plan)
		return nil
	case "recover":
		if len(set.Args()) != 0 {
			return errors.New("config recover does not take positional arguments")
		}
		if !apply {
			plan := redactPlan(policy.PlanConfigRecovery(configPath), home)
			if *asJSON {
				return writeIndentedJSON(w, plan)
			}
			renderRecoveryPlan(w, plan)
			if plan.Action == "restore_last_good" {
				fmt.Fprintf(w, "Nothing was changed. Review the access notes, then run `dotway-agent config recover --apply --plan %s` to restore exactly this plan.\n", plan.ID)
			} else {
				fmt.Fprintln(w, "Nothing was changed.")
			}
			return nil
		}
		// The audit log beside the config records the outcome even though the
		// primary configuration cannot be loaded (T069-06).
		result, err := policy.ApplyConfigRecovery(policy.RecoveryRequest{
			ConfigPath: configPath, AuditPath: auditPath, PlanID: planID, Now: now,
		})
		result.Plan = redactPlan(result.Plan, home)
		if *asJSON {
			if encErr := writeIndentedJSON(w, result); encErr != nil {
				return encErr
			}
		} else if err == nil {
			fmt.Fprintf(w, "Restored the last-known-good configuration (sha256 %s).\n", result.SHA256)
			if result.QuarantinedAs != "" {
				fmt.Fprintf(w, "A copy of the previous file was preserved as %s.\n", result.QuarantinedAs)
			}
			if !result.DirectorySynced {
				fmt.Fprintln(w, "Note: the directory was not flushed to disk (unsupported on this platform, or the flush failed); the restore relies on the filesystem's own durability.")
			}
			fmt.Fprintln(w, "Restart the Dotway Agent so it loads the restored policy (for example `dotway-agent service restart`).")
		}
		return err
	default:
		return fmt.Errorf("unknown config action %q (use get, set, check or recover)", action)
	}
}

func parseConfigCLIValue(raw string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		// Shell paths and other ordinary string settings should not require the
		// caller to add JSON quotes. Arrays, booleans and numbers remain typed.
		return raw, nil
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("config value must be one JSON value or a plain string")
	}
	return value, nil
}

func renderConfigSnapshot(w io.Writer, snapshot map[string]any) error {
	for _, key := range []string{
		"configRevision", "defaultShell", "allowedDirectories", "blockedCommands",
		"fileReadLineLimit", "fileWriteLineLimit", "telemetryEnabled", "computerUseEnabled",
	} {
		if value, ok := snapshot[key]; ok {
			fmt.Fprintf(w, "%s: %v\n", key, value)
		}
	}
	return nil
}

func redactPlan(plan policy.RecoveryPlan, home string) policy.RecoveryPlan {
	plan.ConfigPath = redactHome(plan.ConfigPath, home)
	plan.LastGood.Path = redactHome(plan.LastGood.Path, home)
	return plan
}

func writeIndentedJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func renderConfigReport(w io.Writer, report policy.ConfigReport) {
	fmt.Fprintf(w, "Configuration: %s; schema %d; %s\n", report.State, report.SchemaVersion, report.Path)
	for _, f := range report.Findings {
		label := f.Code
		if f.Key != "" {
			label += " " + f.Key
		}
		fmt.Fprintf(w, "  - %s: %s\n", label, f.Detail)
	}
}

func renderRecoveryPlan(w io.Writer, plan policy.RecoveryPlan) {
	lg := plan.LastGood
	switch {
	case !lg.Present:
		fmt.Fprintf(w, "Last-known-good: none (%s)\n", lg.Path)
	case lg.Valid:
		fmt.Fprintf(w, "Last-known-good: verified; saved %s; %d allowed directories; %d blocked commands (%s)\n", lg.SavedAt, lg.AllowedDirectories, lg.BlockedCommands, lg.Path)
	default:
		fmt.Fprintf(w, "Last-known-good: present but not usable: %s (%s)\n", lg.Problem, lg.Path)
	}
	fmt.Fprintf(w, "Recovery: %s: %s\n", plan.Action, plan.Reason)
	fmt.Fprintf(w, "Plan: %s\n", plan.ID)
	for _, note := range plan.AccessNotes {
		fmt.Fprintf(w, "  - %s\n", note)
	}
}
