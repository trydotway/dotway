//go:build linux

package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProgrammingToolsDirectBehaviorMatrix exercises the 19 file/search/process
// primitives that the Gateway's Coding profile publishes directly. The test
// calls the real Agent handlers, so registration alone cannot satisfy it.
func TestProgrammingToolsDirectBehaviorMatrix(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "src")
	if _, err := createDirectory(ctx, map[string]any{"path": dir}); err != nil {
		t.Fatalf("create_directory: %v", err)
	}

	a := filepath.Join(dir, "a.txt")
	if _, err := writeFile(ctx, map[string]any{"path": a, "content": "alpha\nneedle\n", "mode": "rewrite"}); err != nil {
		t.Fatalf("write_file: %v", err)
	}
	if out, err := readFile(ctx, map[string]any{"path": a}); err != nil || !strings.Contains(extractText(out), "needle") {
		t.Fatalf("read_file: %v %q", err, extractText(out))
	}
	if out, err := readMultipleFiles(ctx, map[string]any{"paths": []any{a}}); err != nil || !strings.Contains(extractText(out), "--- "+a+" ---") {
		t.Fatalf("read_multiple_files: %v %q", err, extractText(out))
	}
	if out, err := listDirectory(ctx, map[string]any{"path": root, "depth": 2}); err != nil || !strings.Contains(extractText(out), "[FILE] src/a.txt") {
		t.Fatalf("list_directory: %v %q", err, extractText(out))
	}
	if out, err := getFileInfo(ctx, map[string]any{"path": a}); err != nil || !strings.Contains(extractText(out), "lineCount: 2") {
		t.Fatalf("get_file_info: %v %q", err, extractText(out))
	}
	if out, err := editBlock(ctx, map[string]any{"file_path": a, "old_string": "alpha", "new_string": "beta", "expected_replacements": 1}); err != nil || !strings.Contains(extractText(out), "Successfully") {
		t.Fatalf("edit_block: %v %q", err, extractText(out))
	}
	b := filepath.Join(dir, "b.txt")
	if _, err := moveFile(ctx, map[string]any{"source": a, "destination": b}); err != nil {
		t.Fatalf("move_file: %v", err)
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Fatalf("move_file left source behind: %v", err)
	}
	if raw, err := os.ReadFile(b); err != nil || !strings.Contains(string(raw), "beta") {
		t.Fatalf("move_file destination: %v %q", err, raw)
	}

	started, err := startSearch(ctx, map[string]any{
		"path": root, "pattern": "needle", "searchType": "content",
		"contextLines": 0, "maxResults": 100, "timeout_ms": 0,
	})
	if err != nil {
		t.Fatalf("start_search: %v", err)
	}
	sid := searchID(t, started)
	deadline := time.Now().Add(2 * time.Second)
	var page any
	for {
		page, err = getMoreSearchResults(ctx, map[string]any{"sessionId": sid, "offset": 0, "length": 100})
		if err != nil {
			t.Fatalf("get_more_search_results: %v", err)
		}
		structured := page.(map[string]any)["structuredContent"].(map[string]any)
		if structured["status"] != "RUNNING" || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(extractText(page), "b.txt") {
		t.Fatalf("search result missing moved file: %q", extractText(page))
	}
	if out, err := listSearches(ctx, nil); err != nil || !strings.Contains(extractText(out), sid) {
		t.Fatalf("list_searches: %v %q", err, extractText(out))
	}
	if out, err := stopSearch(ctx, map[string]any{"sessionId": sid}); err != nil || !strings.Contains(extractText(out), sid) {
		t.Fatalf("stop_search: %v %q", err, extractText(out))
	}

	proc, err := startProcess(ctx, map[string]any{"command": "cat", "timeout_ms": 50})
	if err != nil {
		t.Fatalf("start_process: %v", err)
	}
	pid := resultPID(t, proc)
	t.Cleanup(func() { closeSession(t, pid) })
	if out, err := listSessions(ctx, nil); err != nil || !strings.Contains(extractText(out), "PID:") {
		t.Fatalf("list_sessions: %v %q", err, extractText(out))
	}
	if _, err := interactWithProcess(ctx, map[string]any{
		"pid": pid, "input": "DIRECT-MATRIX", "timeout_ms": 200, "wait_for_prompt": false,
	}); err != nil {
		t.Fatalf("interact_with_process: %v", err)
	}
	if out, err := readProcessOutput(ctx, map[string]any{"pid": pid, "offset": -20, "length": 20}); err != nil || !strings.Contains(extractText(out), "DIRECT-MATRIX") {
		t.Fatalf("read_process_output: %v %q", err, extractText(out))
	}
	if out, err := listProcesses(ctx, nil); err != nil || !strings.Contains(strings.ToUpper(extractText(out)), "PID") {
		t.Fatalf("list_processes: %v %q", err, extractText(out))
	}
	if _, err := forceTerminate(ctx, map[string]any{"pid": pid}); err != nil {
		t.Fatalf("force_terminate: %v", err)
	}
	waitDone(t, getSession(pid))

	owned := exec.Command("sleep", "60")
	if err := owned.Start(); err != nil {
		t.Fatalf("spawn kill_process fixture: %v", err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed && owned.Process != nil {
			_ = owned.Process.Kill()
			_, _ = owned.Process.Wait()
		}
	})
	if _, err := killProcess(ctx, map[string]any{"pid": owned.Process.Pid}); err != nil {
		t.Fatalf("kill_process: %v", err)
	}
	_, _ = owned.Process.Wait()
	killed = true
}
