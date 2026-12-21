package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/policy"
)

func TestDesktopActivationThenBlockedCannotBeReplayed(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.activateWin = f.window
	f.hit = computer.Window{ScopeID: "foreign", Controllable: true}
	_, state, receipts := runV2(t, v, v2Args(
		map[string]any{"type": "activate", "scope_id": f.window.ScopeID},
		map[string]any{"type": "click", "x": 2, "y": 2},
	))
	if receipts[0]["phase"] != phaseDispatched || receipts[0]["input_dispatched"] != false ||
		receipts[0]["effect_dispatched"] != true || state["effect_dispatched"] != true ||
		state["retryable"] != false || state["verified"] != 0 || f.clicks != 0 {
		t.Fatalf("unexpected batch: %#v", state)
	}
}

func TestDesktopUnverifiedNativeActivationRecordsEffect(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	f.activateWin = f.window
	v.backend = unverifiedActivationFixture{f}
	_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "activate", "scope_id": f.window.ScopeID}))
	if state["code"] != "ACTIVATION_UNVERIFIED" || state["retryable"] != false ||
		receipts[0]["phase"] != phaseUnknown || receipts[0]["input_dispatched"] != false ||
		receipts[0]["effect_dispatched"] != true {
		t.Fatalf("unexpected activation receipt: %#v", state)
	}
}

type unverifiedActivationFixture struct{ *scopedFixture }

func (unverifiedActivationFixture) ActivateScoped(_ context.Context, _ computer.AppTarget, _ func(computer.Window) error) (computer.Window, error) {
	return computer.Window{}, errors.Join(computer.ErrActivationEffect, computer.ErrActivationDenied)
}

func TestDesktopOnlySuccessfulVerificationIncrementsVerified(t *testing.T) {
	v, f, grants := newScopedFixture()
	grants.granted[f.window.ScopeID] = true
	args := v2Args(
		map[string]any{"type": "key", "keys": "enter"},
		map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}},
		map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "missing fixture"}},
	)
	_, state, receipts := runV2(t, v, args)
	if state["verified"] != 1 || receipts[0]["phase"] != phaseDispatched ||
		receipts[1]["phase"] != phaseVerified || receipts[2]["phase"] != phaseVerifyFail {
		t.Fatalf("unexpected verification count or receipts: %#v", state)
	}
}

func TestDesktopConsoleDispatchIsNotAcceptance(t *testing.T) {
	for _, text := range []string{"echo DotwayQA772", strings.Repeat("QA", 256)} {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		f.window.ProcessName = "powershell.exe"
		args := v2Args(map[string]any{"type": "type", "text": text})
		args["settle"] = fastSettle
		_, state, recs := runV2(t, v, args)
		if len(f.events) != 1 || f.events[0] != "type:"+text || recs[0]["text_delivery"] != "unverified" || recs[0]["input_dispatched"] != true || state["verified"] != 0 || state["retryable"] != false {
			t.Fatalf("console delivery misreported: %+v", state)
		}
	}
}

func TestDesktopPinnedSiblingBlockedBeforeTyping(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	f.window.RootOwnerID = f.window.WindowID
	args := v2Args(map[string]any{"type": "type", "text": "QA"})
	args["expected_scope"] = f.window.ScopeID
	args["expected_window"] = map[string]any{"window_id": strings.Repeat("2", 32), "x": 0, "y": 0, "width": 600, "height": 400, "title": f.window.Title}
	_, state, _ := runV2(t, v, args)
	if state["code"] != "FOCUS_CHANGED" || len(f.events) != 0 {
		t.Fatalf("typed into same-title sibling: %+v", state)
	}
}

func TestDesktopSaveChecksDialogAndStopsOnSibling(t *testing.T) {
	for _, scenario := range []string{"dialog", "missing", "sibling"} {
		v, f, g := newScopedFixture()
		f.window.RootOwnerID = f.window.WindowID
		g.granted[f.window.ScopeID] = true
		f.onKey = func() {
			if scenario == "missing" {
				return
			}
			f.window.Title = "QA wants to save"
			f.window.WindowID = strings.Repeat("2", 32)
			if scenario == "sibling" {
				f.window.RootOwnerID = f.window.WindowID
			}
		}
		_, state, receipts := runV2(t, v, v2Args(
			map[string]any{"type": "key", "keys": "ctrl+s"},
			map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "wants to save"}},
		))
		if f.keys != 1 || state["retryable"] != false {
			t.Fatalf("save replay: %+v", state)
		}
		want := map[string]string{"dialog": phaseVerified, "missing": phaseVerifyFail, "sibling": phaseSkipped}[scenario]
		if receipts[1]["phase"] != want {
			t.Fatalf("%s: %+v", scenario, state)
		}
	}
}

func TestDesktopUseV2DrawRejectedBeforeInput(t *testing.T) {
	v, f, _ := newScopedFixture()
	_, err := v.desktopUse(t.Context(), v2Args(map[string]any{"type": "draw", "points": []any{[]any{10, 10}, []any{11, 11}, []any{12, 15}}}))
	if err == nil || !strings.Contains(err.Error(), "contract 1") || len(f.events) != 0 {
		t.Fatalf("error=%v events=%v", err, f.events)
	}
}

// The raw typing tool and contract 1 reach the same native call, so they must
// not claim that a console took the text either.
func TestDesktopTypingToolsDoNotClaimConsoleAcceptance(t *testing.T) {
	for process, console := range map[string]bool{"PowerShell.exe": true, "pwsh.exe": true, "cmd.exe": true, "WindowsTerminal.exe": true, "notepad.exe": false} {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		f.window.ProcessName = process
		raw, err := v.desktopType(t.Context(), map[string]any{"text": "echo DotwayQA"})
		if err != nil {
			t.Fatal(err)
		}
		result := raw.(map[string]any)
		text := result["content"].([]any)[0].(map[string]any)["text"].(string)
		delivery := result["structuredContent"].(map[string]any)["text_delivery"]
		if len(f.events) != 1 || (delivery == "unverified") != console || (text == "Text entered") == console {
			t.Fatalf("desktop.type in %s: %q delivery=%v events=%v", process, text, delivery, f.events)
		}
		raw, err = v.desktopUse(t.Context(), map[string]any{"contract": 1, "actions": []any{map[string]any{"type": "type", "text": "echo DotwayQA"}}})
		if err != nil {
			t.Fatal(err)
		}
		receipts := raw.(map[string]any)["structuredContent"].(map[string]any)["receipts"].([]map[string]any)
		if delivery := receipts[0]["text_delivery"]; (delivery == "unverified") != console {
			t.Fatalf("contract 1 in %s: %+v", process, receipts)
		}
	}
}

// A dispatched Ctrl+S is never a saved file. Only the file on disk is, and a
// missing one must not replay the keystroke.
func TestDesktopSaveNeedsFileOnDisk(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated Linux policy")
	}
	const child = "DOTWAY_TEST_SAVE_FILE_CHILD"
	if os.Getenv(child) != "1" {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDesktopSaveNeedsFileOnDisk$")
		c.Env = append(os.Environ(), child+"=1", "XDG_CONFIG_HOME="+t.TempDir())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	dir := t.TempDir()
	manager, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Set("allowedDirectories", []string{dir}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "qa.txt")
	for _, tc := range []struct {
		written string
		code    any
		phase   string
	}{
		{"", "FILE_NOT_FOUND", phaseVerifyFail},
		{"x", "FILE_TOO_SMALL", phaseVerifyFail},
		{"synthetic QA text", nil, phaseVerified},
	} {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		f.onKey = func() {
			if tc.written != "" {
				if err := os.WriteFile(path, []byte(tc.written), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, state, receipts := runV2(t, v, v2Args(
			map[string]any{"type": "key", "keys": "ctrl+s"},
			map[string]any{"type": "verify", "condition": map[string]any{"file_exists": map[string]any{"path": path, "min_bytes": 10}}},
		))
		if state["code"] != tc.code || receipts[1]["phase"] != tc.phase || f.keys != 1 || state["retryable"] != false {
			t.Fatalf("written=%q: %+v", tc.written, state)
		}
	}
}
