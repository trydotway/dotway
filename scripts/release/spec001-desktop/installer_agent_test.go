package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestAgentUpgradeRegistration(t *testing.T) {
	desktop := "C:\\Users\\Test User\\AppData\\Local\\Programs\\dotway\\dotway.exe"
	current := strings.TrimSuffix(desktop, "dotway.exe") + "dotway-agent.exe"
	old := strings.Replace(current, "\\dotway\\", "\\dotway-prod\\", 1)
	state := "C:\\Users\\Test User\\AppData\\Roaming\\Dotway\\ProdAgent"
	origin := "https://mcp.trydotway.com"
	reg := func(exe string) installerAgentRegistration {
		return installerAgentRegistration{1, true, exe, state, origin}
	}
	run := func(exe string) string {
		return desktopAutostartCommand(exe, "service-run", "--state-dir", state, "--server", origin)
	}
	other := "C:\\other\\dotway-agent.exe"
	qa := "C:\\Users\\Test User\\AppData\\Local\\Dotway-QA\\Spec009-build786\\dotway-agent-build786.exe"
	helper := "C:\\other\\helper.exe"
	canonical := run(current)
	legacy := run(old)
	runWrite := desktopAutostartRegistryKey + "|" + agentRunName + "|" + canonical
	configWrite := agentConfigKey + "|BinaryPath|" + current
	for _, tc := range []struct {
		name, cmd string
		cfg       installerAgentRegistration
		want      []string
	}{
		{"stale-binary-path", canonical, reg(old), []string{configWrite}},
		{"legacy-run-only", legacy, reg(current), []string{runWrite}},
		{"both-legacy", legacy, reg(old), []string{runWrite, configWrite}},
		{"same-profile-qa-binary", run(qa), reg(qa), []string{runWrite, configWrite}},
		{"case-fold", canonical, reg(strings.ToUpper(old)), []string{configWrite}},
		{"idempotent", canonical, reg(current), nil},
		{"disabled", "", reg(old), nil},
		{"absent-registration", canonical, installerAgentRegistration{}, nil},
		{"custom-run", run(other), reg(old), nil},
		{"custom-agent", canonical, reg(other), nil},
		{"same-custom-outside-profile", run(other), reg(other), nil},
		{"non-agent-custom", run(helper), reg(helper), nil},
		{"different-profile", strings.Replace(legacy, "ProdAgent", "QA", 1), reg(old), nil},
		{"different-origin", strings.Replace(legacy, "mcp.", "mcp-uat.", 1), reg(old), nil},
		{"extra-option", legacy + " --extra", reg(old), nil},
		{"malformed", legacy + "\"", reg(old), nil},
		{"other-command", strings.Replace(legacy, "service-run", "connect", 1), reg(old), nil},
		{"traversal", strings.Replace(legacy, "dotway-prod", "dotway\\..\\dotway-prod", 1), reg(old), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes []string
			err := migrateAgentRegistration(desktop, tc.cmd, tc.cfg, func(k, n, v string) error { writes = append(writes, k+"|"+n+"|"+v); return nil })
			if err != nil || !reflect.DeepEqual(writes, tc.want) {
				t.Fatalf("writes=%q err=%v want=%q", writes, err, tc.want)
			}
		})
	}
	t.Run("retry-after-partial-write", func(t *testing.T) {
		cfg := reg(old)
		command := legacy
		fail := errors.New("write denied")
		writer := func(k, n, v string) error {
			if k == desktopAutostartRegistryKey && n == agentRunName {
				command = v
				return nil
			}
			return fail
		}
		if err := migrateAgentRegistration(desktop, command, cfg, writer); !errors.Is(err, fail) || command != canonical {
			t.Fatalf("write failure not propagated: %v", err)
		}
		if err := migrateAgentRegistration(desktop, command, cfg, func(k, n, v string) error {
			if k != agentConfigKey || n != "BinaryPath" || v != current {
				return fail
			}
			cfg.BinaryPath = v
			return nil
		}); err != nil || cfg.BinaryPath != current {
			t.Fatalf("repair failed: %v", err)
		}
	})
}

func TestAgentRunValue(t *testing.T) {
	good := "\"C:\\Program Files\\Dotway\\dotway-agent.exe\" service-run"
	raw := "HKEY_CURRENT_USER\\...\\Run\r\n    Dotway Agent Old    REG_SZ    ignore\r\n    dotway agent    REG_SZ    " + good + "\r\n"
	if got := installerAgentRunValue(raw); got != good {
		t.Fatalf("got %q", got)
	}
	for _, bad := range []string{"Dotway Agent Helper REG_SZ x", "Dotway Agent REG_EXPAND_SZ x", "Dotway AgentX REG_SZ x", "Dotway REG_SZ x", ""} {
		if installerAgentRunValue(bad) != "" {
			t.Fatal("unexpected value: " + bad)
		}
	}
}
