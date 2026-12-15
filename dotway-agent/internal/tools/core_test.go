package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/policy"
)

func TestMain(m *testing.M) {
	// A separate real server process keeps this fixture independent of the
	// system Python installation and reverse DNS on hosted macOS runners.
	if len(os.Args) == 2 && os.Args[1] == "serve-loopback-fixture" {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		defer ln.Close()
		fmt.Printf("PORT %d READY\n", ln.Addr().(*net.TCPAddr).Port)
		server := &http.Server{
			ReadHeaderTimeout: 5 * time.Second,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "fixture", http.StatusNotImplemented)
			}),
		}
		time.AfterFunc(time.Minute, func() { _ = server.Close() })
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			panic(err)
		}
		return
	}
	dir, err := os.MkdirTemp("", "dotway-core-tests-")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("APPDATA", dir)
	// The macOS default policy path derives from the home of this process.
	if runtime.GOOS == "darwin" {
		if err := os.Setenv("HOME", dir); err != nil {
			panic(err)
		}
	}
	p, err := policy.Global()
	if err != nil {
		panic(err)
	}
	code := m.Run()
	p.Close()
	os.RemoveAll(dir)
	os.Exit(code)
}
func resultPID(t *testing.T, result any) int {
	t.Helper()
	obj, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("%T", result)
	}
	return obj["structuredContent"].(map[string]any)["session_pid"].(int)
}
func waitDone(t *testing.T, s *processSession) {
	t.Helper()
	select {
	case <-s.Done:
	case <-time.After(5 * time.Second):
		t.Fatal("session leaked", s.PID)
	}
}
func closeSession(t *testing.T, pid int) {
	t.Helper()
	s := getSession(pid)
	if s == nil {
		return
	}
	if err := s.terminate(); err != nil {
		t.Log("terminate:", err)
	}
	waitDone(t, s)
}
func TestAtomicEditAndRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "code.go")
	original := "alpha\nbeta\nalpha\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o660); err != nil {
			t.Fatal(err)
		}
	}
	_, err := editBlock(context.Background(), map[string]any{"file_path": path, "old_string": "alpha", "new_string": "new"})
	if err == nil {
		t.Fatal("duplicate replacement accepted")
	}
	data, _ := os.ReadFile(path)
	if string(data) != original {
		t.Fatal("failed edit mutated file")
	}
	_, err = editBlock(context.Background(), map[string]any{"file_path": path, "old_string": "beta", "new_string": "gamma"})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o660 {
		t.Fatal("permissions changed")
	}
	root, rel, err := scopedPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	sentinel := errors.New("injected write failure")
	err = atomicTextWrite(root, rel, func(w io.Writer) error { _, _ = io.WriteString(w, "PARTIAL"); return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if string(data) != "alpha\ngamma\nalpha\n" {
		t.Fatalf("rollback lost original: %q", data)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatal("temporary file leak")
	}
	for _, expected := range []int{0, -1, 2} {
		if _, err = editBlock(context.Background(), map[string]any{"file_path": path, "old_string": "gamma", "new_string": "new", "expected_replacements": expected}); err == nil {
			t.Fatal("bad expected accepted", expected)
		}
	}
}
func TestStreamingReadAndConcurrentAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "text.txt")
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := writeTextFile(context.Background(), path, "record\n", "append"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	result, err := readFile(context.Background(), map[string]any{"path": path, "offset": 10, "length": 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(extractText(result), "total: 40 lines") || strings.Count(extractText(result), "record") != 3 {
		t.Fatal(result)
	}
	result, err = readFile(context.Background(), map[string]any{"path": path, "offset": -5, "length": 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(extractText(result), "record") != 5 {
		t.Fatal(result)
	}
	if err = os.WriteFile(path, []byte(strings.Repeat("x", 2*1024*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = readFile(context.Background(), map[string]any{"path": path}); err == nil {
		t.Fatal("unbounded line accepted")
	}
}
func TestBufferFragmentPagingAndEviction(t *testing.T) {
	b := newSessionBuffer()
	b.Write([]byte("par"))
	p := b.page(0, 0, 10)
	if p.Text != "par" {
		t.Fatal(p)
	}
	b.Write([]byte("tial\nnext\n"))
	p = b.page(p.NextByte, 0, 10)
	if p.Text != "tial\nnext\n" {
		t.Fatal("partial line lost", p)
	}
	b.Write([]byte(strings.Repeat("a", maxProcessBufferBytes*3) + "\n"))
	if len(b.data) > maxProcessBufferBytes {
		t.Fatal("unbounded buffer")
	}
	p = b.page(0, 0, 1000)
	if !p.Evicted || len(p.Text) > maxResponseBytes {
		t.Fatal(p)
	}
}
func TestPersistentPythonAndResize(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux/macOS fixture; Windows runtime pending")
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "python3 -q -i", "timeout_ms": 2000})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	if !strings.Contains(extractText(result), ">>>") {
		t.Fatal(result)
	}
	if err = ResizeSession(pid, 90, 30); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		result, err = interactWithProcess(context.Background(), map[string]any{"pid": pid, "input": fmt.Sprintf("print(1000+%d)", i), "timeout_ms": 2000})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(extractText(result), fmt.Sprint(1000+i)) {
			t.Fatal(result)
		}
	}
	if ResizeSession(pid, -1, 0) == nil {
		t.Fatal("invalid resize accepted")
	}
}
func TestConcurrentSessionCallsAndCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell fixture")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "cat", "timeout_ms": 1})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := readProcessOutput(ctx, map[string]any{"pid": pid, "timeout_ms": 1000}); err == nil {
				t.Error("cancellation ignored")
			}
		}()
	}
	wg.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = startProcess(ctx, map[string]any{"command": "cat"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestCoreStress1000(t *testing.T) {
	if os.Getenv("DOTWAY_CORE_STRESS") != "1" {
		t.Skip("set DOTWAY_CORE_STRESS=1 for 1000-cycle runtime suite")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Unix fixture; ConPTY native runner pending")
	}
	manager, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	manager.Audit("test.stress", "allowed", nil)
	before := runtime.NumGoroutine()
	fdsBefore, _ := os.ReadDir("/proc/self/fd")
	const cycles = 1000
	startTimes, interactTimes, pageTimes, stopTimes := make([]time.Duration, cycles), make([]time.Duration, cycles), make([]time.Duration, cycles), make([]time.Duration, cycles)
	for i := range cycles {
		start := time.Now()
		result, err := startProcess(context.Background(), map[string]any{"command": "cat", "timeout_ms": 0})
		if err != nil {
			t.Fatal(i, err)
		}
		startTimes[i] = time.Since(start)
		pid := resultPID(t, result)
		marker := fmt.Sprintf("cycle-%d", i)
		start = time.Now()
		interaction, err := interactWithProcess(context.Background(), map[string]any{"pid": pid, "input": marker, "timeout_ms": 2000, "wait_for_prompt": false})
		interactTimes[i] = time.Since(start)
		if err != nil {
			closeSession(t, pid)
			t.Fatal(i, err)
		}
		start = time.Now()
		page, err := readProcessOutput(context.Background(), map[string]any{"pid": pid, "length": 10})
		pageTimes[i] = time.Since(start)
		if err != nil || !strings.Contains(extractText(interaction)+extractText(page), marker) {
			closeSession(t, pid)
			t.Fatalf("cycle %d did not return %q: interaction=%v page=%v err=%v", i, marker, interaction, page, err)
		}
		start = time.Now()
		closeSession(t, pid)
		stopTimes[i] = time.Since(start)
		if i%100 == 0 {
			t.Logf("PTY lifecycle %d/1000", i)
		}
	}
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	fdsAfter, _ := os.ReadDir("/proc/self/fd")
	if len(fdsAfter) > len(fdsBefore)+3 {
		t.Fatalf("fd leak: %d -> %d", len(fdsBefore), len(fdsAfter))
	}
	if runtime.NumGoroutine() > before+3 {
		t.Fatalf("goroutine leak: %d -> %d", before, runtime.NumGoroutine())
	}
	procSessions.RLock()
	count := len(procSessions.m)
	procSessions.RUnlock()
	if count > maxRetainedSessions {
		t.Fatal("unbounded session registry", count)
	}
	t.Logf("1000 PTY cycles PASS: fds %d->%d goroutines %d->%d retained=%d", len(fdsBefore), len(fdsAfter), before, runtime.NumGoroutine(), count)
	verifyStressRuntimeDrained(t)
	reportCoreLatencies(t, "PTY start", startTimes)
	reportCoreLatencies(t, "PTY interact", interactTimes)
	reportCoreLatencies(t, "PTY read page", pageTimes)
	reportCoreLatencies(t, "PTY terminate and wait", stopTimes)
}

func TestInstalledREPLFixtures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows fixtures pending")
	}
	for _, fixture := range []struct{ name, command, input, want string }{
		{"node", "node --interactive", "console.log(7000+1)", "7001"},
		{"sqlite3", "sqlite3 :memory:", "SELECT 8000+1;", "8001"},
		{"bash", "bash --noprofile --norc -i", "printf 'VALUE:%s\\n' 9001", "VALUE:9001"},
		{"R", "R --vanilla --quiet", "print(9003)", "9003"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if _, err := exec.LookPath(fixture.name); err != nil {
				t.Skip("not installed")
			}
			result, err := startProcess(context.Background(), map[string]any{"command": fixture.command, "timeout_ms": 2000})
			if err != nil {
				t.Fatal(err)
			}
			pid := resultPID(t, result)
			defer closeSession(t, pid)
			for i := 0; i < 5; i++ {
				result, err = interactWithProcess(context.Background(), map[string]any{"pid": pid, "input": fixture.input, "timeout_ms": 2000})
				if err != nil {
					t.Fatal(result, err)
				}
				// PTY transports may split terminal echo/prompt from the evaluated
				// result. The public contract exposes continuation paging for exactly
				// this case, so verify the result across the initial response plus a
				// short bounded stream drain instead of assuming one read is complete.
				text := extractText(result)
				deadline := time.Now().Add(5 * time.Second)
				for !strings.Contains(text, fixture.want) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
					page, readErr := readProcessOutput(context.Background(), map[string]any{"pid": pid, "length": 50})
					if readErr != nil {
						t.Fatal(page, readErr)
					}
					text += "\n" + extractText(page)
				}
				if !strings.Contains(text, fixture.want) {
					t.Fatalf("fixture %s did not emit %q across continuation output: %s", fixture.name, fixture.want, text)
				}
			}
		})
	}
}
func TestLongRunningDevServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix PTY fixture")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := "exec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' serve-loopback-fixture"
	result, err := startProcess(context.Background(), map[string]any{"command": command, "timeout_ms": 2000})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	// A cold runner may still be starting the HTTP process when the initial
	// response returns. Use the same bounded continuation contract as a client.
	port := regexp.MustCompile(`PORT ([0-9]+) READY`)
	text := extractText(result)
	match := port.FindStringSubmatch(text)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for len(match) != 2 {
		page, readErr := readProcessOutput(ctx, map[string]any{"pid": pid, "timeout_ms": 1000})
		if readErr != nil {
			t.Fatalf("HTTP fixture did not become ready: %v, output: %s", readErr, text)
		}
		output := extractText(page)
		text += "\n" + output
		match = port.FindStringSubmatch(text)
		if len(match) != 2 && strings.Contains(output, "is finished") {
			t.Fatalf("HTTP fixture exited before reporting its port: %s", text)
		}
	}
	client := &http.Client{Timeout: time.Second}
	for i := 0; i < 3; i++ {
		response, err := client.Get("http://127.0.0.1:" + match[1] + "/")
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != 501 {
			t.Fatal(response.Status)
		}
	}
}

func TestUTF8OutputBoundary(t *testing.T) {
	b := newSessionBuffer()
	prefix := strings.Repeat("a", maxResponseBytes-1)
	b.Write([]byte(prefix + "ếnext"))
	first := b.page(0, 0, 1000)
	second := b.page(first.NextByte, 0, 1000)
	if !utf8.ValidString(first.Text) || !utf8.ValidString(second.Text) || first.Text+second.Text != prefix+"ếnext" {
		t.Fatal("UTF-8 lost at page cap")
	}
	b = newSessionBuffer()
	encoded := []byte("ế")
	b.Write(encoded[:2])
	first = b.page(0, 0, 1000)
	if first.Text != "" {
		t.Fatal("incomplete rune was emitted")
	}
	b.Write(encoded[2:])
	second = b.page(first.NextByte, 0, 1000)
	if second.Text != "ế" {
		t.Fatal(second.Text)
	}
}
func TestQueuedCallCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix cat fixture")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "cat", "timeout_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	s := getSession(pid)
	for _, gate := range []*contextGate{&s.inputMu, &s.readMu} {
		gate.Lock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		done := make(chan error, 1)
		go func() {
			var err error
			if gate == &s.inputMu {
				_, err = interactWithProcess(ctx, map[string]any{"pid": pid, "input": "queued"})
			} else {
				_, err = readProcessOutput(ctx, map[string]any{"pid": pid})
			}
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
		case <-time.After(100 * time.Millisecond):
			t.Error("queued call ignored cancellation")
		}
		cancel()
		gate.Unlock()
	}
}
func TestConcurrentPythonInteractions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix Python fixture")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "python3 -q -i", "timeout_ms": 2000})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			result, err := interactWithProcess(ctx, map[string]any{"pid": pid, "input": fmt.Sprintf("print(10000+%d)", i), "timeout_ms": 2000})
			if err != nil || !strings.Contains(extractText(result), fmt.Sprint(10000+i)) {
				t.Errorf("interaction %d: %v %v", i, result, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestCancelBlockedTerminalInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ConPTY runtime runner offline")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "sleep 60", "timeout_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := interactWithProcess(ctx, map[string]any{"pid": pid, "input": strings.Repeat("blocked\n", 30000), "timeout_ms": 2000})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked input ignored cancellation")
	}
}

func TestCloseRuntimeReleasesOwnedResources(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process fixture")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "sleep 60", "timeout_ms": 0})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	session := getSession(pid)
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(strings.Repeat("needle\n", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = startSearch(context.Background(), map[string]any{"path": dir, "pattern": "needle", "searchType": "content"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err = CloseRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.Done:
	default:
		t.Fatal("terminal remains")
	}
	procSessions.RLock()
	count := len(procSessions.m)
	procSessions.RUnlock()
	searches.RLock()
	searchCount := len(searches.m)
	searches.RUnlock()
	if count != 0 || searchCount != 0 {
		t.Fatalf("runtime resources retained: %d/%d", count, searchCount)
	}
}

func TestConcurrentReadAndInteractionWakeAll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix Python fixture")
	}
	result, err := startProcess(context.Background(), map[string]any{"command": "python3 -q -i", "timeout_ms": 2000})
	if err != nil {
		t.Fatal(err)
	}
	pid := resultPID(t, result)
	defer closeSession(t, pid)
	s := getSession(pid)
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		type response struct {
			value any
			err   error
		}
		read := make(chan response, 1)
		go func() {
			value, err := readProcessOutput(ctx, map[string]any{"pid": pid, "timeout_ms": 1000})
			read <- response{value, err}
		}()
		deadline := time.Now().Add(100 * time.Millisecond)
		for len(s.readMu.token) == 0 && time.Now().Before(deadline) {
			runtime.Gosched()
		}
		value, err := interactWithProcess(ctx, map[string]any{"pid": pid, "input": fmt.Sprintf("print(11000+%d)", i), "timeout_ms": 1000})
		other := <-read
		cancel()
		if err != nil || other.err != nil {
			t.Fatalf("read/interaction notification lost: %v %v", err, other.err)
		}
		if !strings.Contains(extractText(value)+extractText(other.value), fmt.Sprint(11000+i)) {
			t.Fatal("output lost across readers")
		}
	}
}
func TestWriteFileOneMiBBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one-mib.txt")
	content := strings.Repeat("a", maxWriteContentBytes)
	if _, err := writeFile(context.Background(), map[string]any{"path": path, "content": content, "mode": "rewrite"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() != int64(maxWriteContentBytes) {
		t.Fatalf("size=%v err=%v", info, err)
	}
	if _, err = writeFile(context.Background(), map[string]any{"path": path, "content": content + "x", "mode": "rewrite"}); err == nil {
		t.Fatal("oversized write content accepted")
	}
	info, err = os.Stat(path)
	if err != nil || info.Size() != int64(maxWriteContentBytes) {
		t.Fatalf("oversized failure damaged original: size=%v err=%v", info, err)
	}
}

func TestReadFileLinePaginationSkipsOversizeUnselectedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oversize-first-line.txt")
	raw := []byte(strings.Repeat("X", 1<<20) + "\nsmall-line\n")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := readFile(context.Background(), map[string]any{"path": path, "offset": 1, "length": 1})
	if err != nil {
		t.Fatalf("offset pagination should drain an unselected long line without Scanner failure: %v", err)
	}
	text := extractText(result)
	if !strings.Contains(text, "small-line") || strings.Contains(text, "token too long") {
		t.Fatalf("unexpected paged read: %q", text)
	}
}

func TestReadFileByteRangeSupportsLargeSingleLineText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one-line-1m.txt")
	raw := []byte(strings.Repeat("A", 1<<20))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(context.Background(), map[string]any{"path": path}); err == nil || !strings.Contains(err.Error(), "options.byte_offset/options.byte_length") {
		t.Fatalf("default line read should fail closed with byte-range guidance, got: %v", err)
	}

	readChunk := func(offset int) map[string]any {
		t.Helper()
		result, err := readFile(context.Background(), map[string]any{
			"path":    path,
			"options": map[string]any{"byte_offset": offset, "byte_length": maxResponseBytes},
		})
		if err != nil {
			t.Fatal(err)
		}
		envelope, ok := result.(map[string]any)
		if !ok {
			t.Fatalf("result=%T", result)
		}
		structured, ok := envelope["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("structuredContent=%T %#v", envelope["structuredContent"], envelope["structuredContent"])
		}
		return structured
	}

	first := readChunk(0)
	if first["bytes"] != maxResponseBytes || first["total_bytes"] != int64(1<<20) ||
		first["remaining_bytes"] != int64((1<<20)-maxResponseBytes) || len(first["text"].(string)) != maxResponseBytes {
		t.Fatalf("first chunk=%#v", first)
	}
	last := readChunk(3 * maxResponseBytes)
	if last["byte_offset"] != 3*maxResponseBytes || last["bytes"] != maxResponseBytes ||
		last["remaining_bytes"] != int64(0) || len(last["text"].(string)) != maxResponseBytes {
		t.Fatalf("last chunk=%#v", last)
	}
	if _, err := readFile(context.Background(), map[string]any{
		"path":    path,
		"options": map[string]any{"byte_offset": 0, "byte_length": maxResponseBytes + 1},
	}); err == nil || !strings.Contains(err.Error(), "byte_length") {
		t.Fatalf("oversize byte range accepted: %v", err)
	}
}
