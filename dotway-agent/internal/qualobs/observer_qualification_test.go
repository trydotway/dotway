//go:build qualification && linux

package qualobs

// External resource observer for Spec001 T066/T072 (reviewer plan steps 3–5;
// G13, G14). It launches the observed process in a private user and network
// namespace (loopback down; no endpoint is reachable), waits for its readiness
// marker on an inherited pipe, and samples it from outside on a CLOCK_MONOTONIC
// schedule. Thresholds are predeclared in thresholds() and evaluated on the
// whole series and on the approved post-warm-up window.
//
// Environment (the test skips unless DOTWAY_OBS_MODE is set):
//   DOTWAY_OBS_MODE      idle | workload
//   DOTWAY_OBS_OUT       output directory
//   DOTWAY_OBS_BINARY    observed executable
//   DOTWAY_OBS_ARGS      its arguments, space separated
//   DOTWAY_OBS_ENV       extra environment, ';' separated KEY=VALUE pairs
//   DOTWAY_OBS_STARTS    idle mode: startup launches (default 20)
//   DOTWAY_OBS_WARMUP    approved warm-up after readiness (default 600s)
//   DOTWAY_OBS_DURATION  qualified window after warm-up (default 600s)
//   DOTWAY_OBS_INTERVAL  sample interval (default 10s)

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func mono() int64 {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return ts.Nano()
}

func envDuration(name string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(name)); err == nil && d > 0 {
		return d
	}
	return def
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

// Sample is one externally observed resource row.
type Sample struct {
	Seq            int     `json:"seq"`
	ExpectedNs     int64   `json:"expected_mono_ns"`
	ActualNs       int64   `json:"actual_mono_ns"`
	TSinceReadyS   float64 `json:"t_since_ready_s"`
	RSSKB          int64   `json:"rss_kb"`
	AnonKB         int64   `json:"rss_anon_kb"`
	FileKB         int64   `json:"rss_file_kb"`
	ShmemKB        int64   `json:"rss_shmem_kb"`
	HWMKB          int64   `json:"vm_hwm_kb"`
	VmSizeKB       int64   `json:"vm_size_kb"`
	PSSKB          int64   `json:"pss_kb"`
	PSSAnonKB      int64   `json:"pss_anon_kb"`
	PSSFileKB      int64   `json:"pss_file_kb"`
	PSSShmemKB     int64   `json:"pss_shmem_kb"`
	SharedCleanKB  int64   `json:"shared_clean_kb"`
	SharedDirtyKB  int64   `json:"shared_dirty_kb"`
	PrivateCleanKB int64   `json:"private_clean_kb"`
	PrivateDirtyKB int64   `json:"private_dirty_kb"`
	SwapKB         int64   `json:"swap_kb"`
	AnonHugeKB     int64   `json:"anon_huge_pages_kb"`
	Threads        int     `json:"threads"`
	FDs            int     `json:"fds"`
	CPUNs          int64   `json:"cpu_ns"`
	UtimeTicks     int64   `json:"utime_ticks"`
	StimeTicks     int64   `json:"stime_ticks"`
	Children       int     `json:"descendants"`
	ChildrenRSSKB  int64   `json:"descendants_rss_kb"`
	StateBytes     int64   `json:"state_bytes"`
	TempEntries    int     `json:"temp_entries"`
	TempBytes      int64   `json:"temp_bytes"`
}

func kvFile(path, sep string) map[string]int64 {
	out := map[string]int64{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(line, sep)
		if !ok {
			continue
		}
		fields := strings.Fields(v)
		if len(fields) == 0 {
			continue
		}
		if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
			out[strings.TrimSpace(k)] = n
		}
	}
	return out
}

func statFields(pid int) []string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	s := string(raw)
	if i := strings.LastIndexByte(s, ')'); i >= 0 {
		return strings.Fields(s[i+1:]) // fields[0] is state (field 3)
	}
	return nil
}

func taskCPUNanos(pid int) int64 {
	var total int64
	tasks, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
	for _, t := range tasks {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%s/schedstat", pid, t.Name()))
		if err != nil {
			continue
		}
		if f := strings.Fields(string(raw)); len(f) > 0 {
			n, _ := strconv.ParseInt(f[0], 10, 64)
			total += n
		}
	}
	return total
}

func descendants(root int) []int {
	children := map[int][]int{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if f := statFields(pid); len(f) > 1 {
			ppid, _ := strconv.Atoi(f[1])
			children[ppid] = append(children[ppid], pid)
		}
	}
	var out []int
	queue := append([]int(nil), children[root]...)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		out = append(out, p)
		queue = append(queue, children[p]...)
	}
	return out
}

func treeUsage(dir string) (entries int, bytes int64) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return nil
		}
		entries++
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			bytes += info.Size()
		}
		return nil
	})
	return entries, bytes
}

func observe(pid int, stateDir, tmpDir string) Sample {
	st := kvFile(fmt.Sprintf("/proc/%d/status", pid), ":")
	sm := kvFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid), ":")
	s := Sample{
		RSSKB: st["VmRSS"], AnonKB: st["RssAnon"], FileKB: st["RssFile"], ShmemKB: st["RssShmem"], HWMKB: st["VmHWM"], VmSizeKB: st["VmSize"],
		PSSKB: sm["Pss"], PSSAnonKB: sm["Pss_Anon"], PSSFileKB: sm["Pss_File"], PSSShmemKB: sm["Pss_Shmem"],
		SharedCleanKB: sm["Shared_Clean"], SharedDirtyKB: sm["Shared_Dirty"], PrivateCleanKB: sm["Private_Clean"], PrivateDirtyKB: sm["Private_Dirty"], SwapKB: sm["Swap"],
		AnonHugeKB: sm["AnonHugePages"],
		Threads:    int(st["Threads"]), CPUNs: taskCPUNanos(pid),
	}
	if f := statFields(pid); len(f) > 12 {
		s.UtimeTicks, _ = strconv.ParseInt(f[11], 10, 64)
		s.StimeTicks, _ = strconv.ParseInt(f[12], 10, 64)
	}
	if fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
		s.FDs = len(fds)
	}
	for _, child := range descendants(pid) {
		s.Children++
		s.ChildrenRSSKB += kvFile(fmt.Sprintf("/proc/%d/status", child), ":")["VmRSS"]
	}
	_, s.StateBytes = treeUsage(stateDir)
	s.TempEntries, s.TempBytes = treeUsage(tmpDir)
	return s
}

type launch struct {
	cmd      *exec.Cmd
	pid      int
	execNs   int64
	readyNs  int64
	recvNs   int64
	marker   string
	netNS    string
	userNS   string
	exe      string
	hwmKB    int64
	rssKB    int64
	stderr   *os.File
	stateDir string
	tmpDir   string
}

// start launches the observed process with a private HOME, XDG config and
// TMPDIR in its own user and network namespace and waits for its marker.
func start(t *testing.T, bin string, args []string, extraEnv []string, logPath string, timeout time.Duration) *launch {
	t.Helper()
	base := t.TempDir()
	l := &launch{stateDir: filepath.Join(base, "home"), tmpDir: filepath.Join(base, "tmp")}
	for _, d := range []string{l.stateDir, filepath.Join(l.stateDir, ".config"), l.tmpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("unshare", append([]string{"--user", "--map-current-user", "--net", "--", bin}, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + l.stateDir, "XDG_CONFIG_HOME=" + filepath.Join(l.stateDir, ".config"), "TMPDIR=" + l.tmpDir, "TERM=dumb", "DOTWAY_QUAL_READY_FD=3"}, extraEnv...)
	cmd.ExtraFiles = []*os.File{w}
	if l.stderr, err = os.Create(logPath); err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = l.stderr, l.stderr
	l.execNs = mono()
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	l.cmd, l.pid = cmd, cmd.Process.Pid
	line := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(r)
		if s.Scan() {
			line <- s.Text()
		}
		close(line)
	}()
	select {
	case text, ok := <-line:
		l.recvNs = mono()
		if !ok {
			t.Fatalf("observed process exited before its readiness marker (see %s)", logPath)
		}
		l.marker = text
		f := strings.Fields(text)
		if len(f) < 2 {
			t.Fatalf("malformed readiness marker %q", text)
		}
		l.readyNs, _ = strconv.ParseInt(f[1], 10, 64)
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		t.Fatalf("no readiness marker within %v (see %s)", timeout, logPath)
	}
	l.exe, _ = os.Readlink(fmt.Sprintf("/proc/%d/exe", l.pid))
	l.netNS, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/net", l.pid))
	l.userNS, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/user", l.pid))
	st := kvFile(fmt.Sprintf("/proc/%d/status", l.pid), ":")
	l.hwmKB, l.rssKB = st["VmHWM"], st["VmRSS"]
	return l
}

func (l *launch) stop() (exitCode int) {
	_ = l.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- l.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = l.cmd.Process.Kill()
		<-done
	}
	_ = l.stderr.Close()
	return l.cmd.ProcessState.ExitCode()
}

// waitExit lets a workload finish on its own and returns its exit code; it
// terminates the process only after the timeout (-2).
func (l *launch) waitExit(timeout time.Duration) int {
	done := make(chan error, 1)
	go func() { done <- l.cmd.Wait() }()
	select {
	case <-done:
		_ = l.stderr.Close()
		return l.cmd.ProcessState.ExitCode()
	case <-time.After(timeout):
		_ = l.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = l.cmd.Process.Kill()
			<-done
		}
		_ = l.stderr.Close()
		return -2
	}
}

func hostFacts(pid int) map[string]any {
	facts := map[string]any{"observer_go": runtime.Version(), "observer_numcpu": runtime.NumCPU()}
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		facts["kernel"] = unix.ByteSliceToString(uts.Release[:])
		facts["machine"] = unix.ByteSliceToString(uts.Machine[:])
	}
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "model name") {
				facts["cpu_model"] = strings.TrimSpace(strings.SplitN(line, ":", 2)[1])
				break
			}
		}
	}
	facts["online_cpus"] = strings.TrimSpace(readText("/sys/devices/system/cpu/online"))
	facts["observer_cpus_allowed"] = statusText(os.Getpid(), "Cpus_allowed_list")
	facts["observed_cpus_allowed"] = statusText(pid, "Cpus_allowed_list")
	facts["observed_cpus_allowed_count"] = countCPUs(statusText(pid, "Cpus_allowed_list"))
	facts["clk_tck"] = 100
	facts["page_size"] = os.Getpagesize()
	if cg := readText(fmt.Sprintf("/proc/%d/cgroup", pid)); strings.HasPrefix(cg, "0::") {
		path := strings.TrimSpace(strings.TrimPrefix(cg, "0::"))
		facts["cgroup"] = path
		for _, f := range []string{"cpu.max", "memory.max", "memory.high", "cpuset.cpus.effective"} {
			if v := strings.TrimSpace(readText(filepath.Join("/sys/fs/cgroup", path, f))); v != "" {
				facts["cgroup_"+f] = v
			}
		}
	}
	host, _ := os.Readlink("/proc/self/ns/net")
	facts["observer_net_ns"] = host
	if total := kvFile("/proc/meminfo", ":")["MemTotal"]; total > 0 {
		facts["mem_total_kb"] = total
	}
	// Transparent huge pages: khugepaged can raise anonymous RSS by up to one
	// huge page without the process running, so the settings are recorded.
	for key, path := range map[string]string{
		"thp_enabled": "enabled", "thp_defrag": "defrag", "khugepaged_max_ptes_none": "khugepaged/max_ptes_none",
		"khugepaged_pages_to_scan": "khugepaged/pages_to_scan", "khugepaged_scan_sleep_millisecs": "khugepaged/scan_sleep_millisecs",
	} {
		facts[key] = strings.TrimSpace(readText("/sys/kernel/mm/transparent_hugepage/" + path))
	}
	// Filesystem types: a binary on tmpfs is counted as shared memory, not file pages.
	for key, path := range map[string]string{"observed_binary_fs_magic": os.Getenv("DOTWAY_OBS_BINARY"), "tmpdir_fs_magic": os.TempDir()} {
		var st unix.Statfs_t
		if path != "" && unix.Statfs(path, &st) == nil {
			facts[key] = fmt.Sprintf("0x%x", st.Type)
		}
	}
	return facts
}

func readText(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func statusText(pid int, key string) string {
	for _, line := range strings.Split(readText(fmt.Sprintf("/proc/%d/status", pid)), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && k == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func countCPUs(list string) int {
	n := 0
	for _, part := range strings.Split(list, ",") {
		lo, hi, ok := strings.Cut(strings.TrimSpace(part), "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		if !ok {
			n++
			continue
		}
		b, _ := strconv.Atoi(hi)
		n += b - a + 1
	}
	return n
}

// sampleUntil samples on a fixed CLOCK_MONOTONIC schedule anchored at the
// readiness marker until the deadline or until the process exits.
func sampleUntil(l *launch, interval time.Duration, total time.Duration, w *bufio.Writer) ([]Sample, int, int64) {
	var out []Sample
	missed := 0
	var maxGap int64
	step := interval.Nanoseconds()
	end := l.readyNs + total.Nanoseconds()
	var last int64
	for k := 0; ; k++ {
		expected := l.readyNs + int64(k)*step
		if expected > end {
			break
		}
		if now := mono(); now < expected {
			time.Sleep(time.Duration(expected - now))
		} else if now-expected > step {
			missed++ // this deadline passed without a sample
			continue
		}
		if l.cmd.ProcessState != nil || syscall.Kill(l.pid, 0) != nil {
			break
		}
		actual := mono()
		s := observe(l.pid, l.stateDir, l.tmpDir)
		s.Seq, s.ExpectedNs, s.ActualNs, s.TSinceReadyS = len(out), expected, actual, float64(actual-l.readyNs)/1e9
		if last != 0 && actual-last > maxGap {
			maxGap = actual - last
		}
		last = actual
		out = append(out, s)
		raw, _ := json.Marshal(s)
		_, _ = w.Write(append(raw, '\n'))
		_ = w.Flush()
	}
	return out, missed, maxGap
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), values...)
	sort.Float64s(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	return s[max(0, min(i, len(s)-1))]
}

func olsPerMinute(samples []Sample, value func(Sample) float64) float64 {
	n := float64(len(samples))
	if n < 2 {
		return math.NaN()
	}
	var mx, my float64
	for _, s := range samples {
		mx += s.TSinceReadyS / 60
		my += value(s)
	}
	mx, my = mx/n, my/n
	var num, den float64
	for _, s := range samples {
		dx := s.TSinceReadyS/60 - mx
		num += dx * (value(s) - my)
		den += dx * dx
	}
	return num / den
}

// windowStats summarizes one window of the series.
func windowStats(samples []Sample, allowedCPUs int, interval time.Duration) map[string]any {
	if len(samples) < 2 {
		return map[string]any{"samples": len(samples)}
	}
	rss, pss := make([]float64, 0, len(samples)), make([]float64, 0, len(samples))
	maxIntervalCPU := 0.0
	for i, s := range samples {
		rss = append(rss, float64(s.RSSKB*1024))
		pss = append(pss, float64(s.PSSKB*1024))
		if i > 0 {
			wall := float64(s.ActualNs - samples[i-1].ActualNs)
			if pct := 100 * float64(s.CPUNs-samples[i-1].CPUNs) / wall; pct > maxIntervalCPU {
				maxIntervalCPU = pct
			}
		}
	}
	first, last := samples[0], samples[len(samples)-1]
	wall := float64(last.ActualNs - first.ActualNs)
	cpuCore := 100 * float64(last.CPUNs-first.CPUNs) / wall
	return map[string]any{
		"samples": len(samples), "from_s": first.TSinceReadyS, "to_s": last.TSinceReadyS,
		"rss_bytes_p50": percentile(rss, 50), "rss_bytes_p95": percentile(rss, 95), "rss_bytes_max": percentile(rss, 100),
		"pss_bytes_p50": percentile(pss, 50), "pss_bytes_p95": percentile(pss, 95),
		"rss_slope_kib_per_min": olsPerMinute(samples, func(s Sample) float64 { return float64(s.RSSKB) }),
		"pss_slope_kib_per_min": olsPerMinute(samples, func(s Sample) float64 { return float64(s.PSSKB) }),
		"cpu_pct_one_core":      cpuCore, "cpu_pct_capacity": cpuCore / float64(max(1, allowedCPUs)),
		"cpu_max_interval_pct_one_core": maxIntervalCPU,
		"anon_huge_kb_first":            first.AnonHugeKB, "anon_huge_kb_last": last.AnonHugeKB,
		"threads_first": first.Threads, "threads_last": last.Threads, "fds_first": first.FDs, "fds_last": last.FDs,
		"descendants_max":   maxInt(samples, func(s Sample) int { return s.Children }),
		"state_bytes_delta": last.StateBytes - first.StateBytes, "temp_entries_delta": last.TempEntries - first.TempEntries,
		"temp_bytes_delta": last.TempBytes - first.TempBytes,
		"temp_bytes_max":   maxInt64(samples, func(s Sample) int64 { return s.TempBytes }),
		"interval_s":       interval.Seconds(),
	}
}

func maxInt64(samples []Sample, f func(Sample) int64) int64 {
	var m int64
	for _, s := range samples {
		m = max(m, f(s))
	}
	return m
}

func maxInt(samples []Sample, f func(Sample) int) int {
	m := 0
	for _, s := range samples {
		m = max(m, f(s))
	}
	return m
}

// thresholds are the predeclared acceptance rules (methodology document).
func thresholds(mode string, startupP95Ms float64, q map[string]any, missed, expected int, maxGapNs int64, interval time.Duration) map[string]bool {
	num := func(k string) float64 {
		switch v := q[k].(type) {
		case float64:
			return v
		case int:
			return float64(v)
		case int64:
			return float64(v)
		}
		return math.NaN()
	}
	v := map[string]bool{
		"series_integrity":                missed <= max(1, expected/1000) && float64(maxGapNs) <= 3*float64(interval.Nanoseconds()),
		"rss_slope_qualified_lt_1kib_min": num("rss_slope_kib_per_min") < 1,
		"temp_stable":                     num("temp_entries_delta") == 0 && num("temp_bytes_delta") <= 1<<20,
		"state_stable":                    num("state_bytes_delta") <= 1<<20,
	}
	if mode == "idle" {
		v["rss_p95_qualified_lt_30000000_bytes"] = num("rss_bytes_p95") < 30_000_000
		v["cpu_mean_lt_1pct_one_core"] = num("cpu_pct_one_core") < 1
		v["cpu_mean_lt_1pct_capacity"] = num("cpu_pct_capacity") < 1
		v["startup_p95_lt_2s"] = startupP95Ms < 2000
		v["threads_fds_unchanged"] = num("threads_first") == num("threads_last") && num("fds_first") == num("fds_last")
		v["no_descendants"] = num("descendants_max") == 0
	}
	return v
}

func TestResourceObserver(t *testing.T) {
	mode := os.Getenv("DOTWAY_OBS_MODE")
	if mode == "" {
		t.Skip("set DOTWAY_OBS_MODE to run the resource observer")
	}
	out, bin := os.Getenv("DOTWAY_OBS_OUT"), os.Getenv("DOTWAY_OBS_BINARY")
	if out == "" || bin == "" {
		t.Fatal("DOTWAY_OBS_OUT and DOTWAY_OBS_BINARY are required")
	}
	args := strings.Fields(os.Getenv("DOTWAY_OBS_ARGS"))
	var extra []string
	for _, kv := range strings.Split(os.Getenv("DOTWAY_OBS_ENV"), ";") {
		if strings.Contains(kv, "=") {
			extra = append(extra, kv)
		}
	}
	warmup := envDuration("DOTWAY_OBS_WARMUP", 600*time.Second)
	duration := envDuration("DOTWAY_OBS_DURATION", 600*time.Second)
	interval := envDuration("DOTWAY_OBS_INTERVAL", 10*time.Second)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	summary := map[string]any{"mode": mode, "binary": bin, "args": args, "extra_env": extra,
		"warmup_s": warmup.Seconds(), "duration_s": duration.Seconds(), "interval_s": interval.Seconds(), "started_utc": time.Now().UTC().Format(time.RFC3339)}

	var startupMs []float64
	if mode == "idle" {
		starts := envInt("DOTWAY_OBS_STARTS", 20)
		f, err := os.Create(filepath.Join(out, "startup.csv"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, "run,exec_mono_ns,ready_mono_ns,received_mono_ns,startup_ms,net_ns,user_ns,exe,hwm_kb_at_ready,rss_kb_at_ready,exit_code")
		hostNet, _ := os.Readlink("/proc/self/ns/net")
		for i := 1; i <= starts; i++ {
			l := start(t, bin, args, extra, filepath.Join(out, fmt.Sprintf("start-%02d.txt", i)), 30*time.Second)
			if l.netNS == hostNet || l.netNS == "" {
				t.Fatalf("launch %d is not in a private network namespace", i)
			}
			ms := float64(l.readyNs-l.execNs) / 1e6
			startupMs = append(startupMs, ms)
			code := l.stop()
			fmt.Fprintf(f, "%d,%d,%d,%d,%.3f,%s,%s,%s,%d,%d,%d\n", i, l.execNs, l.readyNs, l.recvNs, ms, l.netNS, l.userNS, l.exe, l.hwmKB, l.rssKB, code)
		}
		_ = f.Close()
		summary["startup_runs"] = starts
		summary["startup_profile"] = "warm (repeated launches; no cache dropping)"
		summary["startup_ms_p50"], summary["startup_ms_p95"], summary["startup_ms_max"] = percentile(startupMs, 50), percentile(startupMs, 95), percentile(startupMs, 100)
	}

	l := start(t, bin, args, extra, filepath.Join(out, "observed-process.txt"), 5*time.Minute)
	summary["marker"], summary["observed_pid"], summary["observed_exe"] = l.marker, l.pid, l.exe
	summary["observed_net_ns"], summary["observed_user_ns"] = l.netNS, l.userNS
	summary["host"] = hostFacts(l.pid)
	allowed := countCPUs(statusText(l.pid, "Cpus_allowed_list"))
	sf, err := os.Create(filepath.Join(out, "samples.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(sf)
	samples, missed, maxGap := sampleUntil(l, interval, warmup+duration, w)
	_ = w.Flush()
	_ = sf.Close()
	exited := l.cmd.ProcessState != nil || syscall.Kill(l.pid, 0) != nil
	var exitCode int
	if mode == "workload" {
		// The workload ends by itself and writes its own results; never cut it short.
		exitCode = l.waitExit(envDuration("DOTWAY_OBS_EXIT_TIMEOUT", 30*time.Minute))
	} else {
		exitCode = l.stop()
	}
	expected := int((warmup+duration)/interval) + 1

	var qualified []Sample
	for _, s := range samples {
		if s.TSinceReadyS >= warmup.Seconds() {
			qualified = append(qualified, s)
		}
	}
	whole := windowStats(samples, allowed, interval)
	q := windowStats(qualified, allowed, interval)
	summary["series"] = map[string]any{"expected_rows": expected, "rows": len(samples), "missed_intervals": missed, "max_gap_s": float64(maxGap) / 1e9, "process_exited_early": exited, "exit_code": exitCode}
	summary["whole_window"] = whole
	summary["qualified_window"] = q
	// Early/late halves of the qualified window, for change and trend review.
	if n := len(qualified); n >= 4 {
		summary["qualified_early_half"] = windowStats(qualified[:n/2], allowed, interval)
		summary["qualified_late_half"] = windowStats(qualified[n/2:], allowed, interval)
	}
	p95 := math.NaN()
	if len(startupMs) > 0 {
		p95 = percentile(startupMs, 95)
	}
	verdicts := thresholds(mode, p95, q, missed, expected, maxGap, interval)
	if mode == "workload" {
		// The workload test binary keeps its config and rotating audit log under
		// TMPDIR (tools TestMain), so temp usage must stay bounded rather than
		// unchanged: 4 MiB audit retention + about 1.2 MiB workspace + margin.
		// Core staging leaks are asserted by the harness on its own private TMPDIR.
		delete(verdicts, "state_stable")
		delete(verdicts, "temp_stable")
		if v, ok := q["temp_bytes_max"].(int64); ok {
			verdicts["temp_bounded_le_8mib"] = v <= 8<<20
		}
		verdicts["workload_exit_0"] = exitCode == 0
	}
	summary["verdicts"] = verdicts
	allPass := len(qualified) >= 2
	for _, ok := range verdicts {
		allPass = allPass && ok
	}
	summary["observer_verdict"] = map[bool]string{true: "PASS", false: "FAIL"}[allPass]
	raw, _ := json.MarshalIndent(summary, "", "  ")
	if err = os.WriteFile(filepath.Join(out, "summary.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("observer summary: verdict=%s rows=%d/%d missed=%d qualified=%v", summary["observer_verdict"], len(samples), expected, missed, q)
}
