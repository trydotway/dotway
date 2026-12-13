package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"dotway.dev/agent/internal/policy"
)

func configCommand(args []string) error {
	return runConfigCommand(os.Stdout, policy.DefaultConfigPath(), args, time.Now().UTC())
}

// runConfigCommand implements `config check` (read-only) and `config recover`
// (read-only plan unless --apply is given explicitly).
func runConfigCommand(w io.Writer, configPath string, args []string, now time.Time) error {
	if len(args) == 0 {
		return errors.New("config action is required: check or recover")
	}
	action := args[0]
	set := flag.NewFlagSet("config "+action, flag.ContinueOnError)
	asJSON := set.Bool("json", false, "print JSON only")
	apply, planID := false, ""
	if action == "recover" {
		set.BoolVar(&apply, "apply", false, "restore the verified last-known-good configuration")
		set.StringVar(&planID, "plan", "", "plan ID from the reviewed dry run (required with --apply)")
	}
	if err := set.Parse(args[1:]); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	switch action {
	case "check":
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
			ConfigPath: configPath, AuditPath: filepath.Join(filepath.Dir(configPath), "audit.jsonl"), PlanID: planID, Now: now,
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
		return fmt.Errorf("unknown config action %q (use check or recover)", action)
	}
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
