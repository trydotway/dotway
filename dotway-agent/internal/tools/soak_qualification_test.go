//go:build qualification && unix

package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

// T072: in-process synthetic stability workload. Calls go through the Core
// registry (policy, audit, confinement) with no listener or network. The
// workspace is a private temporary directory set as the only allowed root.
//
// The primary series uses natural GC (G14): samples never force a
// collection. Retained heap is measured on a separate, marked series of forced
// GC checkpoints. Process RSS is observed externally by internal/qualobs; the
// in-process RSS column is informational.
//
//	DOTWAY_SOAK_DURATION        timed workload (default 2m)
//	DOTWAY_SOAK_SAMPLE          natural-GC sample interval (default 10s)
//	DOTWAY_SOAK_GC_CHECKPOINT   forced-GC checkpoint interval (default 10m)
//	DOTWAY_SOAK_PACE            delay between cycles (default 0 = stress;
//	                            about 1s for the paced 24 h run)
//	DOTWAY_SOAK_CALL_DEADLINE   per-call deadline (default 60s)
//	DOTWAY_QUAL_OUT             directory for soak.json
//	DOTWAY_QUAL_READY_FD        inherited pipe for "workload-started <mono ns>"
//
// Run: go test -tags qualification -run TestSyntheticStabilitySoak -timeout 0 ./internal/tools/

type soakSample struct {
	ElapsedS     float64 `json:"elapsed_s"`
	Cycles       int     `json:"cycles"`
	Ops          int     `json:"ops"`
	Errors       int     `json:"errors"`
	RSSKB        int     `json:"rss_kb"`
	HeapAlloc    uint64  `json:"heap_alloc"`
	HeapInuse    uint64  `json:"heap_inuse"`
	HeapSys      uint64  `json:"heap_sys"`
	NumGC        uint32  `json:"num_gc"`
	Goroutines   int     `json:"goroutines"`
	FDs          int     `json:"fds"`
	ProcSessions int     `json:"process_sessions"`
	Searches     int     `json:"search_sessions"`
	WorkspaceB   int64   `json:"workspace_bytes"`
	TempEntries  int     `json:"temp_entries"`
}

type gcCheckpoint struct {
	ElapsedS    float64 `json:"elapsed_s"`
	Cycles      int     `json:"cycles"`
	HeapAfterGC uint64  `json:"heap_after_gc"`
	Goroutines  int     `json:"goroutines"`
	FDs         int     `json:"fds"`
}

func soakEnvDuration(name string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(name)); err == nil && d > 0 {
		return d
	}
	return def
}

func selfRSSKB() int {
	raw, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			n, _ := strconv.Atoi(strings.Fields(line)[1])
			return n
		}
	}
	return -1
}

func selfFDs() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(entries)
}

func dirUsage(dir string) (bytes int64, entries int) {
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || path == dir {
			return nil
		}
		entries++
		if info.Mode().IsRegular() {
			bytes += info.Size()
		}
		return nil
	})
	return bytes, entries
}

func structured(result any) map[string]any {
	obj, _ := result.(map[string]any)
	sc, _ := obj["structuredContent"].(map[string]any)
	return sc
}

// resultText concatenates a tool result's text content.
func resultText(result any) string {
	obj, _ := result.(map[string]any)
	items, _ := obj["content"].([]any)
	var b strings.Builder
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			if s, ok := m["text"].(string); ok {
				b.WriteString(s)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// startedSearchID matches the existing start_search response text
// ("Started content search session: <id>"); the tool contract is unchanged.
var startedSearchID = regexp.MustCompile(`search session: (\S+)`)

// searchSessionID reads the session ID from a start_search result.
func searchSessionID(result any) string {
	if id, _ := structured(result)["session_id"].(string); id != "" {
		return id
	}
	if m := startedSearchID.FindStringSubmatch(resultText(result)); m != nil {
		return m[1]
	}
	return ""
}

// neutralPDF builds a minimal single-page PDF with a Helvetica text marker.
func neutralPDF(marker string) []byte {
	content := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", marker)
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

// overPartLimitDOCX builds a DOCX package with more parts than the reader's
// bound, which must be rejected explicitly.
func overPartLimitDOCX(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	add("[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`)
	add("word/document.xml", `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body/></w:document>`)
	for i := 0; i < 10000; i++ {
		add(fmt.Sprintf("x/%05d.xml", i), "")
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func monotonicNanos() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return -1
	}
	return ts.Nano()
}

func signalReady(label string) {
	fd, err := strconv.Atoi(os.Getenv("DOTWAY_QUAL_READY_FD"))
	if err != nil || fd <= 2 {
		return
	}
	pipe := os.NewFile(uintptr(fd), "ready")
	fmt.Fprintf(pipe, "%s %d\n", label, monotonicNanos())
	_ = pipe.Close()
}

func TestSyntheticStabilitySoak(t *testing.T) {
	duration := soakEnvDuration("DOTWAY_SOAK_DURATION", 2*time.Minute)
	interval := soakEnvDuration("DOTWAY_SOAK_SAMPLE", 10*time.Second)
	gcEvery := soakEnvDuration("DOTWAY_SOAK_GC_CHECKPOINT", 10*time.Minute)
	pace := soakEnvDuration("DOTWAY_SOAK_PACE", 0)
	callDeadline := soakEnvDuration("DOTWAY_SOAK_CALL_DEADLINE", 60*time.Second)
	workspace := t.TempDir()
	treeRoot := t.TempDir() // separate allowed root for the search cancellation case
	// A private TMPDIR, so temporary-file accounting sees only what the Core
	// creates (document staging, process buffers), not other host activity.
	privateTmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(privateTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", privateTmp)
	mgr, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	previous := mgr.Config().AllowedDirectories
	if err = mgr.Set("allowedDirectories", []string{workspace, treeRoot}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Set("allowedDirectories", previous) }()

	reg, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err = RegisterCore(reg, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Every invocation attempt is counted, cleanups included; outcomes are
	// recorded per tool, and expected outcomes (cancellations, bounded
	// rejections) are kept separate from errors. Cleanups have no tolerated
	// error class: their outcome is classified from the observed session state.
	ops, errorsSeen, integrity, stalls := 0, 0, 0, 0
	var firstErr, firstIntegrity string
	counts, outcomes := map[string]int{}, map[string]int{}
	fail := func(name string, err error) {
		errorsSeen++
		outcomes[name+":error"]++
		if errors.Is(err, context.DeadlineExceeded) {
			stalls++
		}
		if firstErr == "" {
			firstErr = fmt.Sprintf("%s: %v", name, err)
		}
	}
	invoke := func(callCtx context.Context, name string, args map[string]any) (any, error) {
		ops++
		counts[name]++
		c, cancel := context.WithTimeout(callCtx, callDeadline)
		defer cancel()
		return reg.Call(c, name, args)
	}
	call := func(name string, args map[string]any) any {
		result, err := invoke(ctx, name, args)
		if err != nil {
			fail(name, err)
		} else {
			outcomes[name+":ok"]++
		}
		return result
	}
	cleanup := func(name, label string, args map[string]any) bool {
		if _, err := invoke(ctx, name, args); err != nil {
			fail(name, err)
			return false
		}
		outcomes[name+":"+label]++
		return true
	}
	pageStatus := func(id string) (string, any) {
		page := call("get_more_search_results", map[string]any{"sessionId": id, "offset": 0, "length": 50})
		status, _ := structured(page)["status"].(string)
		return status, page
	}
	expectFailure := func(callCtx context.Context, name, label, want string, args map[string]any) {
		_, err := invoke(callCtx, name, args)
		switch {
		case err != nil && strings.Contains(err.Error(), want):
			outcomes[name+":"+label]++
		case err == nil:
			fail(name, fmt.Errorf("%s case unexpectedly succeeded", label))
		default:
			fail(name, err)
		}
	}
	check := func(ok bool, what string) {
		if !ok {
			integrity++
			if firstIntegrity == "" {
				firstIntegrity = what
			}
		}
	}

	text := filepath.Join(workspace, "notes.txt")
	docx := filepath.Join(workspace, "report.docx")
	xlsx := filepath.Join(workspace, "table.xlsx")
	pdf := filepath.Join(workspace, "neutral.pdf")
	tooMany := filepath.Join(workspace, "over-limit.docx")
	// A separate tree for the explicit search cancellation case: large enough
	// that a search is normally still running when it is stopped.
	tree := filepath.Join(treeRoot, "search-tree")
	for d := 0; d < 40; d++ {
		dir := filepath.Join(tree, fmt.Sprintf("d%02d", d))
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < 75; f++ {
			if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d.txt", f)), []byte("tree line without the pattern\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = os.WriteFile(pdf, neutralPDF("SoakPDFMarker"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(tooMany, overPartLimitDOCX(t), 0o600); err != nil {
		t.Fatal(err)
	}
	cancelled, cancelNow := context.WithCancel(ctx)
	cancelNow()
	body := strings.Repeat("synthetic soak line\n", 200) + "marker-alpha\n"
	cycle := func(i int) {
		call("write_file", map[string]any{"path": text, "content": body, "mode": "rewrite"})
		check(strings.Contains(resultText(call("read_file", map[string]any{"path": text, "offset": 200, "length": 5})), "marker-alpha"), "text read lost the marker")
		call("edit_block", map[string]any{"file_path": text, "old_string": "marker-alpha", "new_string": "marker-beta", "expected_replacements": 1})
		call("edit_block", map[string]any{"file_path": text, "old_string": "marker-beta", "new_string": "marker-alpha", "expected_replacements": 1})
		call("list_directory", map[string]any{"path": workspace})
		call("get_file_info", map[string]any{"path": text})
		sub := filepath.Join(workspace, fmt.Sprintf("dir-%02d", i%20))
		call("create_directory", map[string]any{"path": sub})
		moved := filepath.Join(sub, "moved.txt")
		call("write_file", map[string]any{"path": filepath.Join(workspace, "move.txt"), "content": "m", "mode": "rewrite"})
		call("move_file", map[string]any{"source": filepath.Join(workspace, "move.txt"), "destination": moved})
		check(os.Remove(moved) == nil, "moved file was not where move_file put it")
		// Completed search: page until it completes (bounded), then require the
		// expected match and stop the finished session.
		started := call("start_search", map[string]any{"path": workspace, "pattern": "marker-alpha", "searchType": "content", "timeout_ms": 5000})
		id := searchSessionID(started)
		check(id != "", "start_search returned no session ID")
		if id != "" {
			status, page := pageStatus(id)
			for polls := 1; status == "RUNNING" && polls < 200; polls++ {
				time.Sleep(5 * time.Millisecond)
				status, page = pageStatus(id)
			}
			check(strings.Contains(resultText(page), "Search session: "+id), "search page did not belong to its session")
			check(status == "COMPLETED", "search did not complete: "+status)
			check(strings.Contains(resultText(page), text), "completed search lost the expected match")
			if status == "COMPLETED" {
				cleanup("stop_search", "after_completion", map[string]any{"sessionId": id})
			} else {
				cleanup("stop_search", "unexpected_"+strings.ToLower(status), map[string]any{"sessionId": id})
			}
		}
		call("write_file", map[string]any{"path": docx, "content": fmt.Sprintf("# Soak %d\n\nmarker-alpha paragraph", i), "mode": "rewrite"})
		check(strings.Contains(resultText(call("read_file", map[string]any{"path": docx})), "marker-alpha"), "DOCX read lost the marker")
		call("write_file", map[string]any{"path": xlsx, "content": `[["key","value"],["alpha","1"],["beta","2"]]`, "mode": "rewrite"})
		value := fmt.Sprintf("soak-v%d", i)
		call("edit_block", map[string]any{"file_path": xlsx, "range": "Sheet1!B2:B2", "content": []any{[]any{value}}})
		check(strings.Contains(resultText(call("read_file", map[string]any{"path": xlsx, "sheet": "Sheet1", "range": "A1:B3"})), value), "XLSX range edit not visible on read")
		check(strings.Contains(resultText(call("read_file", map[string]any{"path": pdf})), "SoakPDFMarker"), "neutral PDF read lost the marker")
		if i%5 == 0 {
			marker := fmt.Sprintf("soak-%d", i)
			startedProc := call("start_process", map[string]any{"command": "printf " + marker, "timeout_ms": 3000})
			pid, ok := structured(startedProc)["session_pid"].(int)
			check(ok, "start_process returned no session PID")
			if ok {
				out := resultText(call("read_process_output", map[string]any{"pid": pid, "timeout_ms": 1000}))
				check(strings.Contains(resultText(startedProc)+out, marker), "process output lost its marker")
				label := "terminated_running"
				if strings.Contains(out, fmt.Sprintf("Process %d is finished", pid)) {
					label = "after_exit"
				}
				cleanup("force_terminate", label, map[string]any{"pid": pid})
			}
		}
		if i%10 == 0 {
			call("get_usage_stats", map[string]any{})
			call("get_recent_tool_calls", map[string]any{"maxResults": 10})
			expectFailure(cancelled, "read_file", "expected_cancel", "context canceled", map[string]any{"path": pdf})
			// Explicit search cancellation: stop, then classify from the session.
			sid := searchSessionID(call("start_search", map[string]any{"path": tree, "pattern": "never-present-token", "searchType": "content", "timeout_ms": 30000}))
			check(sid != "", "cancellation start_search returned no session ID")
			if sid != "" && cleanup("stop_search", "requested", map[string]any{"sessionId": sid}) {
				switch status, _ := pageStatus(sid); status {
				case "STOPPED":
					outcomes["start_search:cancelled_running"]++
				case "COMPLETED":
					outcomes["start_search:completed_before_stop"]++
				default:
					check(false, "stopped search reported status "+status)
				}
			}
		}
		if i%50 == 0 {
			expectFailure(ctx, "read_file", "expected_reject", "too many parts", map[string]any{"path": tooMany})
			// A still-running test-owned child, terminated explicitly.
			running := call("start_process", map[string]any{"command": "sleep 30", "timeout_ms": 200})
			pid, ok := structured(running)["session_pid"].(int)
			check(ok, "long-running start_process returned no session PID")
			if ok {
				out := resultText(call("read_process_output", map[string]any{"pid": pid, "timeout_ms": 100}))
				label := "terminated_running"
				if !strings.Contains(out, fmt.Sprintf("Process %d is running", pid)) {
					label = "unexpected_state"
					check(false, "long-running child was not running before termination")
				}
				cleanup("force_terminate", label, map[string]any{"pid": pid})
			}
		}
	}

	sample := func(start time.Time, cycles int) soakSample {
		var m runtime.MemStats
		runtime.ReadMemStats(&m) // no forced collection: natural GC (G14)
		procSessions.RLock()
		procs := len(procSessions.m)
		procSessions.RUnlock()
		searches.RLock()
		srch := len(searches.m)
		searches.RUnlock()
		wsBytes, _ := dirUsage(workspace)
		_, tmpEntries := dirUsage(os.TempDir())
		return soakSample{ElapsedS: time.Since(start).Seconds(), Cycles: cycles, Ops: ops, Errors: errorsSeen, RSSKB: selfRSSKB(),
			HeapAlloc: m.HeapAlloc, HeapInuse: m.HeapInuse, HeapSys: m.HeapSys, NumGC: m.NumGC,
			Goroutines: runtime.NumGoroutine(), FDs: selfFDs(), ProcSessions: procs, Searches: srch, WorkspaceB: wsBytes, TempEntries: tmpEntries}
	}
	checkpoint := func(start time.Time, cycles int) gcCheckpoint {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return gcCheckpoint{ElapsedS: time.Since(start).Seconds(), Cycles: cycles, HeapAfterGC: m.HeapAlloc, Goroutines: runtime.NumGoroutine(), FDs: selfFDs()}
	}

	for i := 0; i < 5; i++ { // warm-up
		cycle(i)
	}
	// Warm-up and timed workloads are counted separately.
	warmOps, warmCounts, warmOutcomes := ops, map[string]int{}, map[string]int{}
	for name, n := range counts {
		warmCounts[name] = n
	}
	for name, n := range outcomes {
		warmOutcomes[name] = n
	}
	start := time.Now()
	checkpoints := []gcCheckpoint{checkpoint(start, 0)}
	signalReady("workload-started")
	samples := []soakSample{sample(start, 0)}
	nextSample, nextGC := start.Add(interval), start.Add(gcEvery)
	cycles := 0
	for time.Since(start) < duration {
		cycle(cycles)
		cycles++
		if pace > 0 {
			time.Sleep(pace)
		}
		if now := time.Now(); now.After(nextSample) {
			samples = append(samples, sample(start, cycles))
			nextSample = nextSample.Add(interval)
		}
		if now := time.Now(); now.After(nextGC) {
			checkpoints = append(checkpoints, checkpoint(start, cycles))
			nextGC = nextGC.Add(gcEvery)
		}
	}
	last := sample(start, cycles)
	samples = append(samples, last)
	checkpoints = append(checkpoints, checkpoint(start, cycles))
	drainCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := CloseRuntime(drainCtx); err != nil {
		t.Fatal(err)
	}
	drained := checkpoint(start, cycles)
	procSessions.RLock()
	drainedProcs := len(procSessions.m)
	procSessions.RUnlock()
	searches.RLock()
	drainedSearches := len(searches.m)
	searches.RUnlock()
	baseline := checkpoints[0]
	heapGrowth := int64(checkpoints[len(checkpoints)-1].HeapAfterGC) - int64(baseline.HeapAfterGC)
	timedCounts, timedOutcomes := map[string]int{}, map[string]int{}
	for name, n := range counts {
		timedCounts[name] = n - warmCounts[name]
	}
	for name, n := range outcomes {
		timedOutcomes[name] = n - warmOutcomes[name]
	}
	summary := map[string]any{
		"duration_s": last.ElapsedS, "cycles": cycles, "ops": ops, "ops_warmup": warmOps, "ops_timed": ops - warmOps,
		"errors": errorsSeen, "stalls": stalls, "first_error": firstErr, "integrity_failures": integrity, "first_integrity_failure": firstIntegrity,
		"warmup_counts": warmCounts, "timed_counts": timedCounts, "warmup_outcomes": warmOutcomes, "timed_outcomes": timedOutcomes, "gc_policy": "natural GC in samples; marked forced-GC checkpoints",
		"gc_checkpoints": len(checkpoints), "gc_checkpoint_interval_s": gcEvery.Seconds(), "call_deadline_s": callDeadline.Seconds(),
		"ops_per_s":              float64(ops-warmOps) / last.ElapsedS,
		"heap_after_gc_baseline": baseline.HeapAfterGC, "heap_after_gc_last_checkpoint": checkpoints[len(checkpoints)-1].HeapAfterGC,
		"heap_growth_bytes": heapGrowth, "heap_after_drain": drained.HeapAfterGC,
		"goroutines_baseline": baseline.Goroutines, "goroutines_after_drain": drained.Goroutines,
		"fds_baseline": baseline.FDs, "fds_after_drain": drained.FDs,
		"process_sessions_after_drain": drainedProcs, "search_sessions_after_drain": drainedSearches,
		"workspace_bytes_end": last.WorkspaceB, "temp_entries_start": samples[0].TempEntries, "temp_entries_end": last.TempEntries,
		"go": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0), "sample_interval_s": interval.Seconds(), "pace_s": pace.Seconds(),
	}
	t.Logf("soak summary: %v", summary)
	if out := os.Getenv("DOTWAY_QUAL_OUT"); out != "" {
		raw, _ := json.MarshalIndent(map[string]any{"summary": summary, "samples": samples, "gc_checkpoints": checkpoints, "drained": drained}, "", "  ")
		if err := os.WriteFile(filepath.Join(out, "soak.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if errorsSeen != 0 {
		t.Fatalf("%d tool errors (%d stalls); first: %s", errorsSeen, stalls, firstErr)
	}
	if integrity != 0 {
		t.Fatalf("%d data-integrity failures; first: %s", integrity, firstIntegrity)
	}
	// Coverage: every planned tool ran in the timed window, each search and
	// process session was paged/read and cleaned up exactly once, and the
	// expected cancellation and bounded-rejection cases occurred.
	for _, name := range []string{"write_file", "read_file", "edit_block", "list_directory", "get_file_info", "create_directory", "move_file",
		"start_search", "get_more_search_results", "stop_search", "start_process", "read_process_output", "force_terminate", "get_usage_stats", "get_recent_tool_calls"} {
		if timedCounts[name] == 0 {
			t.Fatalf("planned tool %s never ran in the timed window: %v", name, timedCounts)
		}
	}
	if s := timedCounts["start_search"]; timedCounts["get_more_search_results"] < s || timedCounts["stop_search"] != s {
		t.Fatalf("search sessions not paged and stopped once each: %v", timedCounts)
	}
	if timedOutcomes["stop_search:after_completion"] == 0 || timedOutcomes["stop_search:requested"] == 0 || timedOutcomes["start_search:cancelled_running"] == 0 {
		t.Fatalf("search completion and explicit cancellation cases did not both occur: %v", timedOutcomes)
	}
	if p := timedCounts["start_process"]; timedCounts["read_process_output"] != p || timedCounts["force_terminate"] != p {
		t.Fatalf("process sessions not read and terminated once each: %v", timedCounts)
	}
	if timedOutcomes["force_terminate:terminated_running"] == 0 || timedOutcomes["force_terminate:after_exit"] == 0 {
		t.Fatalf("running and exited process cleanups did not both occur: %v", timedOutcomes)
	}
	if timedOutcomes["read_file:expected_cancel"] == 0 || timedOutcomes["read_file:expected_reject"] == 0 {
		t.Fatalf("expected cancellation and bounded-rejection cases did not occur: %v", timedOutcomes)
	}
	if heapGrowth > 8<<20 {
		t.Fatalf("retained heap grew by %d bytes between forced-GC checkpoints", heapGrowth)
	}
	if drained.Goroutines > baseline.Goroutines+2 || (baseline.FDs >= 0 && drained.FDs > baseline.FDs+2) {
		t.Fatalf("resources not released: goroutines %d->%d fds %d->%d", baseline.Goroutines, drained.Goroutines, baseline.FDs, drained.FDs)
	}
	if drainedProcs != 0 || drainedSearches != 0 {
		t.Fatalf("sessions retained after drain: %d process, %d search", drainedProcs, drainedSearches)
	}
	if last.TempEntries > samples[0].TempEntries {
		t.Fatalf("temporary entries grew from %d to %d", samples[0].TempEntries, last.TempEntries)
	}
}
