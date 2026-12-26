package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
)

func searchID(t *testing.T, result any) string {
	t.Helper()
	text := extractText(result)
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Started ") {
			_, id, _ := strings.Cut(line, ": ")
			return id
		}
	}
	t.Fatal(result)
	return ""
}
func finishSearch(t *testing.T, id string) *searchSession {
	t.Helper()
	searches.RLock()
	s := searches.m[id]
	searches.RUnlock()
	if s == nil {
		t.Fatal("missing search")
	}
	select {
	case <-s.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("search leaked")
	}
	return s
}
func TestSearchParityAndFallback(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"Alpha.txt": "before\nneedle ONE\nafter\n", ".hidden.txt": "needle secret\n", "other.go": "needle two\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, fallback := range []bool{false, true} {
		if fallback {
			t.Setenv("PATH", t.TempDir())
		}
		for _, fixture := range []struct {
			kind, pattern string
			hidden        bool
			glob          string
			want          int
		}{
			{"files", "*.txt", false, "", 1}, {"files", "*.txt", true, "", 2}, {"content", "needle", false, "*.txt", 3}, {"content", "NEEDLE", true, "*.go", 1},
		} {
			args := map[string]any{"path": dir, "pattern": fixture.pattern, "searchType": fixture.kind, "includeHidden": fixture.hidden, "filePattern": fixture.glob, "contextLines": 1}
			result, err := startSearch(context.Background(), args)
			if err != nil {
				t.Fatal(err)
			}
			id := searchID(t, result)
			s := finishSearch(t, id)
			status, results, errText := s.snapshot()
			if status != "COMPLETED" || errText != "" || len(results) != fixture.want {
				t.Fatalf("fallback=%t fixture=%+v status=%s results=%v err=%s", fallback, fixture, status, results, errText)
			}
			result, err = getMoreSearchResults(context.Background(), map[string]any{"sessionId": id, "offset": -1, "length": 1})
			if err != nil || !strings.Contains(extractText(result), "Results") {
				t.Fatal(result, err)
			}
		}
	}
}
func TestSearchResultCapAndConcurrentCancel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "many.txt"), []byte(strings.Repeat("needle\n", 10000)), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := startSearch(context.Background(), map[string]any{"path": dir, "pattern": "needle", "searchType": "content", "maxResults": 3, "contextLines": 0})
	if err != nil {
		t.Fatal(err)
	}
	id := searchID(t, result)
	s := finishSearch(t, id)
	_, results, _ := s.snapshot()
	if len(results) != 3 {
		t.Fatal(len(results))
	}
	result, err = startSearch(context.Background(), map[string]any{"path": dir, "pattern": "needle", "searchType": "content"})
	if err != nil {
		t.Fatal(err)
	}
	id = searchID(t, result)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = stopSearch(context.Background(), map[string]any{"sessionId": id})
			_, _ = getMoreSearchResults(context.Background(), map[string]any{"sessionId": id, "length": 1})
		}()
	}
	wg.Wait()
	finishSearch(t, id)
}
func TestSearchStress1000(t *testing.T) {
	if os.Getenv("DOTWAY_CORE_STRESS") != "1" {
		t.Skip("set DOTWAY_CORE_STRESS=1")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte(strings.Repeat("needle\n", 2000)), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	m.Audit("test.stress", "allowed", nil)
	if os.Getenv("DOTWAY_STRESS_CONFINED") == "1" {
		original := m.Config().AllowedDirectories
		t.Cleanup(func() {
			if err := m.Set("allowedDirectories", original); err != nil {
				t.Error(err)
			}
		})
		if err := m.Set("allowedDirectories", []string{dir}); err != nil {
			t.Fatal(err)
		}
	}
	before := runtime.NumGoroutine()
	fdsBefore, _ := os.ReadDir("/proc/self/fd")
	const cycles = 1000
	startTimes, pageTimes, cancelTimes := make([]time.Duration, cycles), make([]time.Duration, cycles), make([]time.Duration, cycles)
	var backend string
	for i := range cycles {
		start := time.Now()
		result, err := startSearch(context.Background(), map[string]any{"path": dir, "pattern": "needle", "searchType": "content", "maxResults": 1000})
		if err != nil {
			t.Fatal(i, err)
		}
		startTimes[i] = time.Since(start)
		id := searchID(t, result)
		start = time.Now()
		if _, err = getMoreSearchResults(context.Background(), map[string]any{"sessionId": id, "offset": 0, "length": 5}); err != nil {
			t.Fatal(i, err)
		}
		pageTimes[i] = time.Since(start)
		start = time.Now()
		for j := 0; j < 3; j++ {
			if _, err = stopSearch(context.Background(), map[string]any{"sessionId": id}); err != nil {
				t.Fatal(i, err)
			}
		}
		session := finishSearch(t, id)
		cancelTimes[i] = time.Since(start)
		backend = session.Backend
		status, _, errText := session.snapshot()
		if status != "COMPLETED" && status != "STOPPED" {
			t.Fatalf("cycle %d left search in %s: %s", i, status, errText)
		}
		if i%100 == 0 {
			t.Logf("search lifecycle %d/1000", i)
		}
	}
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	fdsAfter, _ := os.ReadDir("/proc/self/fd")
	if runtime.NumGoroutine() > before+3 || len(fdsAfter) > len(fdsBefore)+3 {
		t.Fatalf("leak fds=%d->%d goroutines=%d->%d", len(fdsBefore), len(fdsAfter), before, runtime.NumGoroutine())
	}
	searches.RLock()
	count := len(searches.m)
	searches.RUnlock()
	if count > 32 {
		t.Fatal("unbounded search registry", count)
	}
	t.Logf("1000 search cycles PASS backend=%s fds=%d->%d goroutines=%d->%d retained=%d", backend, len(fdsBefore), len(fdsAfter), before, runtime.NumGoroutine(), count)
	verifyStressRuntimeDrained(t)
	reportCoreLatencies(t, "search start", startTimes)
	reportCoreLatencies(t, "search read page", pageTimes)
	reportCoreLatencies(t, "search cancel and wait (three calls)", cancelTimes)
}

func TestFilenameRegexAndEarlyTermination(t *testing.T) {
	matcher, err := filenameMatcher("^item[0-9]+\\.go$", false, false)
	if err != nil || !matcher("item123.go") || matcher("wrong.go") {
		t.Fatal("filename regex", err)
	}
	if _, err = filenameMatcher("[", false, false); err == nil {
		t.Fatal("invalid glob accepted")
	}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "exact.txt"), []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := startSearch(context.Background(), map[string]any{"path": dir, "pattern": "exact.txt", "searchType": "files", "earlyTermination": true})
	if err != nil {
		t.Fatal(err)
	}
	s := finishSearch(t, searchID(t, result))
	s.mu.RLock()
	done := s.EarlyDone
	s.mu.RUnlock()
	if !done {
		t.Fatal("early termination did not mark exact hit")
	}
}

func TestSearchZeroMeansUnlimitedAndNoTimeout(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte(strings.Repeat("needle\n", 1505)), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := startSearch(context.Background(), map[string]any{
		"path": dir, "pattern": "needle", "searchType": "content",
		"literalSearch": true, "ignoreCase": false, "contextLines": 0,
		"maxResults": 0, "timeout_ms": 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := searchID(t, result)
	s := finishSearch(t, id)
	status, results, errText := s.snapshot()
	if status != "COMPLETED" || errText != "" || len(results) != 1505 {
		t.Fatalf("status=%s results=%d err=%s", status, len(results), errText)
	}
	page, err := getMoreSearchResults(context.Background(), map[string]any{"sessionId": id, "offset": 0, "length": 2500})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(extractText(page), "needle"); got != 1505 {
		t.Fatalf("paged results=%d/1505", got)
	}
}

func TestSearchEarlyTerminationZeroTimeoutSemantics(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 40; i++ {
		sub := filepath.Join(dir, fmt.Sprintf("d-%02d", i))
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "target.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := map[string]any{
		"path": dir, "pattern": "target.txt", "searchType": "files",
		"literalSearch": true, "ignoreCase": false, "maxResults": 0, "timeout_ms": 0,
	}
	first, err := startSearch(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	_, firstResults, _ := finishSearch(t, searchID(t, first)).snapshot()
	if len(firstResults) != 1 {
		t.Fatalf("default early termination returned %d/1", len(firstResults))
	}

	allArgs := map[string]any{}
	for k, v := range base {
		allArgs[k] = v
	}
	allArgs["earlyTermination"] = false
	all, err := startSearch(context.Background(), allArgs)
	if err != nil {
		t.Fatal(err)
	}
	_, allResults, _ := finishSearch(t, searchID(t, all)).snapshot()
	if len(allResults) != 40 {
		t.Fatalf("earlyTermination=false returned %d/40", len(allResults))
	}
}

func TestShortSearchIsAnsweredInOneCall(t *testing.T) {
	dir := t.TempDir()
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%03d.txt", i)), []byte("hay\nneedle here\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	result, err := startSearch(t.Context(), map[string]any{"path": dir, "pattern": "needle", "searchType": "content", "contextLines": 0})
	if err != nil {
		t.Fatal(err)
	}
	if text := extractText(result); !strings.Contains(text, "Status: COMPLETED") || !strings.Contains(text, "needle here") {
		t.Fatalf("after %v: %.300s", time.Since(started), text)
	}
}
