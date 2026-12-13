package tools

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

// TestNativeExcelQAContract2 drives the real Windows backend through
// desktop_use contract 2 with the Spec006 Excel QA data. It sends real input
// to the interactive desktop, so it only runs when explicitly enabled:
//
//	DOTWAY_NATIVE_EXCEL_QA=1 DOTWAY_EVIDENCE_DIR=<dir> go test -run TestNativeExcelQAContract2 ./internal/tools/
//
// Every keystroke is scope-checked against the Excel process before dispatch.
// A new workbook is created with Ctrl+N; existing workbooks are not edited,
// saved or closed. The workbook is left open and unsaved.
func TestNativeExcelQAContract2(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_EXCEL_QA") != "1" {
		t.Skip("set DOTWAY_NATIVE_EXCEL_QA=1 on an interactive Windows desktop with Excel open")
	}
	dir := os.Getenv("DOTWAY_EVIDENCE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	backend := computer.New()
	if backend == nil {
		t.Skip("no native backend")
	}
	v := &visionRuntime{backend: backend}
	type stepRecord struct {
		Name       string           `json:"name"`
		Status     any              `json:"status"`
		IsError    bool             `json:"is_error"`
		DurationMS int64            `json:"duration_ms"`
		Receipts   []map[string]any `json:"receipts"`
		Window     any              `json:"window_scope,omitempty"`
		Image      string           `json:"image,omitempty"`
		ImageSHA   string           `json:"image_sha256,omitempty"`
		ImageBytes int              `json:"image_bytes,omitempty"`
		Geometry   any              `json:"coordinate_space,omitempty"`
		Code       any              `json:"code,omitempty"`
	}
	var records []stepRecord
	var scope string
	run := func(name string, args map[string]any, wantError bool) map[string]any {
		t.Helper()
		args["contract"] = 2
		if scope != "" {
			if _, set := args["expected_scope"]; !set {
				args["expected_scope"] = scope
			}
		}
		started := time.Now()
		result, err := v.desktopUse(t.Context(), args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp := result.(map[string]any)
		state := resp["structuredContent"].(map[string]any)
		rec := stepRecord{Name: name, Status: state["status"], IsError: resp["isError"] == true, DurationMS: time.Since(started).Milliseconds(),
			Receipts: state["receipts"].([]map[string]any), Window: state["window_scope"], Geometry: state["coordinate_space"], Code: state["code"]}
		for _, block := range resp["content"].([]any) {
			b := block.(map[string]any)
			if b["type"] != "image" {
				continue
			}
			raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
			sum := sha256.Sum256(raw)
			rec.Image = fmt.Sprintf("%02d-%s.jpg", len(records)+1, name)
			rec.ImageSHA, rec.ImageBytes = hex.EncodeToString(sum[:]), len(raw)
			if err := os.WriteFile(filepath.Join(dir, rec.Image), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		records = append(records, rec)
		if rec.IsError != wantError {
			t.Fatalf("%s: isError=%v want %v state=%#v", name, rec.IsError, wantError, state)
		}
		if ws, ok := state["window_scope"].(map[string]any); ok && ws["scope_id"] != nil && scope == "" {
			scope = ws["scope_id"].(string)
		}
		return state
	}
	defer func() {
		raw, _ := json.MarshalIndent(map[string]any{"test": t.Name(), "finished_at": time.Now().UTC().Format(time.RFC3339Nano), "steps": records}, "", "  ")
		_ = os.WriteFile(filepath.Join(dir, "receipts.json"), raw, 0o644)
	}()

	settle := map[string]any{"min_ms": 60, "stable_ms": 200, "timeout_ms": 2500}
	window := map[string]any{"mode": "window", "max_edge": 1456}

	// 1. Open Excel by name: activates an existing window, otherwise launches it
	// from App Paths/Start Menu (D1/D2), without a taskbar click or raw input.
	opened := run("open-excel", map[string]any{"actions": []any{map[string]any{"type": "open", "app": "Excel", "expect_title": "Excel"}},
		"settle": settle, "observe": window, "timeout_ms": 30000}, false)
	title, _ := opened["window_scope"].(map[string]any)["title"].(string)
	// 2. Scope guard: a wrong expected scope stops before any input.
	blocked := run("guard-wrong-scope", map[string]any{"expected_scope": "00000000000000000000000000000000",
		"actions": []any{map[string]any{"type": "key", "keys": "ctrl+n"}}, "observe": map[string]any{"mode": "none"}}, true)
	if blocked["retryable"] != true || blocked["input_dispatched"] != false {
		t.Fatalf("guard did not block before send: %#v", blocked)
	}
	// 3. New blank workbook in the same Excel scope. With open workbooks Ctrl+N
	// opens a new window; on the fresh Start screen it fills the same window.
	// On the Excel Start screen (title exactly "Excel") Ctrl+N does nothing and
	// Escape opens the selected Blank workbook tile.
	newActions := []any{
		map[string]any{"type": "key", "keys": "ctrl+n"},
		map[string]any{"type": "wait_for", "condition": map[string]any{"region_stable": true}, "timeout_ms": 8000},
	}
	if title == "Excel" {
		newActions = []any{
			map[string]any{"type": "key", "keys": "escape"},
			map[string]any{"type": "wait_for", "condition": map[string]any{"title_contains": "Book"}, "timeout_ms": 8000},
		}
	}
	created := run("new-workbook", map[string]any{"actions": append(newActions,
		map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "Book"}},
	), "settle": settle, "observe": window}, false)
	newTitle, _ := created["window_scope"].(map[string]any)["title"].(string)
	if newTitle == title && strings.Contains(title, " - Excel") {
		t.Fatalf("Ctrl+N did not open a new workbook (title still %q); stopping before typing into an existing workbook", title)
	}
	// 4. QA data with real Tab/Enter keys (D4/D5).
	rows := []string{"Fitness QA - Sessions by Week\n\n", "Week\tMembers\tSessions\n", "W1\t12\t42\n", "W2\t18\t51\n", "W3\t15\t48\n", "W4\t21\t57\n", "W5\t24\t65\n", "W6\t27\t73\n"}
	var typing []any
	for _, r := range rows {
		typing = append(typing, map[string]any{"type": "type", "text": r})
	}
	run("enter-qa-data", map[string]any{"actions": typing, "settle": map[string]any{"min_ms": 30, "stable_ms": 120, "timeout_ms": 1500}, "observe": window}, false)
	// 5. Excel Table from A3 with Ctrl+T; the Create Table dialog is in scope.
	run("create-table", map[string]any{"actions": []any{
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "key", "keys": "down", "repeat": 2},
		map[string]any{"type": "key", "keys": "ctrl+t"},
		map[string]any{"type": "wait_for", "condition": map[string]any{"title_contains": "Create Table"}, "timeout_ms": 5000},
		map[string]any{"type": "key", "keys": "enter"},
		map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "Book"}},
	}, "settle": settle, "observe": window}, false)
	// 6. Total row (Ctrl+Shift+T) and explicit SUM formulas committed with Enter.
	run("total-row-sum", map[string]any{"actions": []any{
		map[string]any{"type": "key", "keys": "ctrl+shift+t"},
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "key", "keys": "down", "repeat": 9},
		map[string]any{"type": "key", "keys": "right"},
		map[string]any{"type": "type", "text": "=SUM(Table1[Members])", "commit": "enter"},
		map[string]any{"type": "key", "keys": "up"},
		map[string]any{"type": "key", "keys": "right"},
		map[string]any{"type": "type", "text": "=SUM(Table1[Sessions])", "commit": "enter"},
	}, "settle": settle, "observe": window}, false)
	// 7. Chart of Week + Sessions: select A3:A9, add C3:C9 with Shift+F8, Alt+F1.
	run("sessions-chart", map[string]any{"actions": []any{
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "key", "keys": "down", "repeat": 2},
		map[string]any{"type": "key", "keys": "shift+down", "repeat": 6},
		map[string]any{"type": "key", "keys": "shift+f8"},
		map[string]any{"type": "key", "keys": "right", "repeat": 2},
		map[string]any{"type": "key", "keys": "shift+down", "repeat": 6},
		map[string]any{"type": "key", "keys": "alt+f1"},
	}, "settle": settle, "observe": window}, false)
	// 8. Readable full-window frame at the default size for the evidence report.
	run("final-frame", map[string]any{"actions": []any{map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}}},
		"observe": map[string]any{"mode": "window", "max_edge": 1456, "format": "jpeg"}}, false)
	inspectTotals(t, run, settle, window)
}

// inspectTotals navigates (no edits) to B10 and C10 so the formula bar shows
// the SUM formulas in the evidence frames.
func inspectTotals(t *testing.T, run func(string, map[string]any, bool) map[string]any, settle, window map[string]any) {
	t.Helper()
	run("inspect-b10-formula", map[string]any{"actions": []any{
		map[string]any{"type": "key", "keys": "escape"},
		map[string]any{"type": "key", "keys": "ctrl+home"},
		map[string]any{"type": "key", "keys": "down", "repeat": 9},
		map[string]any{"type": "key", "keys": "right"},
	}, "settle": settle, "observe": window}, false)
	run("inspect-c10-formula", map[string]any{"actions": []any{map[string]any{"type": "key", "keys": "right"}}, "settle": settle, "observe": window}, false)
}

// TestNativeExcelQAInspectTotals re-runs only the read-only navigation check
// against an existing QA workbook in front (title must contain "Book").
func TestNativeExcelQAInspectTotals(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_EXCEL_QA") != "1" {
		t.Skip("set DOTWAY_NATIVE_EXCEL_QA=1 on an interactive Windows desktop with the QA workbook open")
	}
	dir := os.Getenv("DOTWAY_EVIDENCE_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	v := &visionRuntime{backend: computer.New()}
	n := 0
	run := func(name string, args map[string]any, wantError bool) map[string]any {
		t.Helper()
		args["contract"] = 2
		result, err := v.desktopUse(t.Context(), args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp := result.(map[string]any)
		state := resp["structuredContent"].(map[string]any)
		if (resp["isError"] == true) != wantError {
			t.Fatalf("%s: state=%#v", name, state)
		}
		for _, block := range resp["content"].([]any) {
			if b := block.(map[string]any); b["type"] == "image" {
				n++
				raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
				_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("inspect-%02d-%s.jpg", n, name)), raw, 0o644)
			}
		}
		return state
	}
	run("activate-qa-workbook", map[string]any{"actions": []any{
		map[string]any{"type": "activate", "app": "Excel"},
		map[string]any{"type": "verify", "condition": map[string]any{"title_contains": "Book"}},
	}, "observe": map[string]any{"mode": "none"}}, false)
	inspectTotals(t, run, map[string]any{"min_ms": 60, "stable_ms": 200, "timeout_ms": 2500}, map[string]any{"mode": "window", "max_edge": 1456})
}
