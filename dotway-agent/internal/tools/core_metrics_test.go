package tools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func reportCoreLatencies(t *testing.T, operation string, samples []time.Duration) {
	t.Helper()
	slices.Sort(samples)
	nearestRank := func(percentile int) time.Duration {
		return samples[(len(samples)*percentile+99)/100-1]
	}
	t.Logf("%s n=%d p50=%s p95=%s", operation, len(samples), nearestRank(50), nearestRank(95))
}

func reportCoreRSS(t *testing.T) {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Logf("Harness RSS unavailable: %v", err)
		return
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmRSS:") || strings.HasPrefix(line, "VmHWM:") {
			t.Log("Harness " + strings.Join(strings.Fields(line), " "))
		}
	}
}

func verifyStressRuntimeDrained(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := CloseRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	procSessions.RLock()
	processCount := len(procSessions.m)
	procSessions.RUnlock()
	searches.RLock()
	searchCount := len(searches.m)
	searches.RUnlock()
	if processCount != 0 || searchCount != 0 {
		t.Fatalf("runtime retained %d process and %d search sessions", processCount, searchCount)
	}
	t.Log("runtime drained: 0 process and 0 search sessions")
	reportCoreRSS(t)
}

func TestCheckpointTimings(t *testing.T) {
	if os.Getenv("DOTWAY_CORE_STRESS") != "1" {
		t.Skip("set DOTWAY_CORE_STRESS=1 for checkpoint timings")
	}
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	store := checkpointStore{stateDir: filepath.Join(dir, "state")}
	payload := bytes.Repeat([]byte("a"), 64*1024)
	create, inspect, restore := make([]time.Duration, 50), make([]time.Duration, 50), make([]time.Duration, 50)
	writeCheckpointFixture(t, path, payload)
	for i := range create {
		start := time.Now()
		args := newCheckpoint(t, store, path)
		create[i] = time.Since(start)
		start = time.Now()
		if _, err := store.inspect(ctx, args); err != nil {
			t.Fatal(err)
		}
		inspect[i] = time.Since(start)
		writeCheckpointFixture(t, path, []byte("replaced"))
		start = time.Now()
		if _, err := store.restore(ctx, args); err != nil {
			t.Fatal(err)
		}
		restore[i] = time.Since(start)
		requireCheckpointContents(t, path, payload)
	}
	reportCoreLatencies(t, "checkpoint create (64 KiB)", create)
	reportCoreLatencies(t, "checkpoint inspect", inspect)
	reportCoreLatencies(t, "checkpoint restore (64 KiB)", restore)
	reportCoreRSS(t)
}
