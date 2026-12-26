package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/desktopruntime"
	"golang.org/x/sys/windows"
)

// End-to-end Spec011 capture through the real worker process on Windows. The
// test binary contains the same main package, so it can take the worker role
// of the shipped binary. The visible fixture is the focus-free window of the
// internal/computer test binary.
//
//	DOTWAY_UDR_NATIVE=1 DOTWAY_UDR_FIXTURE_EXE=<computer.test.exe> \
//	  <binary> -test.v -test.run '^TestUDRNativeWorker'
func init() {
	if len(os.Args) > 1 && os.Args[1] == desktopruntime.HiddenCaptureWorkerCommand {
		if err := captureWorkerCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

type workerFixture struct {
	t   *testing.T
	in  interface{ Write([]byte) (int, error) }
	out *bufio.Reader
	at  image.Rectangle
}

var workerFixtureShade = map[byte]uint8{'G': 0x60, 'M': 0xc8, 'K': 0}

func startWorkerFixture(t *testing.T) *workerFixture {
	t.Helper()
	exe := os.Getenv("DOTWAY_UDR_FIXTURE_EXE")
	if os.Getenv("DOTWAY_UDR_NATIVE") != "1" || exe == "" {
		t.Skip("set DOTWAY_UDR_NATIVE=1 and DOTWAY_UDR_FIXTURE_EXE on the authorized Windows fixture")
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "DOTWAY_UDR_FIXTURE_CHILD=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	f := &workerFixture{t: t, in: in, out: bufio.NewReader(out)}
	f.await()
	return f
}

func (f *workerFixture) await() {
	f.t.Helper()
	line, err := f.out.ReadString('\n')
	var x, y, w, h int
	if err == nil {
		_, err = fmt.Sscanf(strings.TrimSpace(line), "ok %d %d %d %d", &x, &y, &w, &h)
	}
	if err != nil {
		f.t.Fatalf("fixture reply %q: %v", line, err)
	}
	f.at = image.Rect(x, y, x+w, y+h)
}

func (f *workerFixture) send(command byte) {
	f.t.Helper()
	if _, err := f.in.Write([]byte{command}); err != nil {
		f.t.Fatal(err)
	}
	f.await()
}

func workerEvidence(t *testing.T, name string, fields map[string]any) {
	t.Helper()
	fields["case"] = name
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("DOTWAY_NATIVE_EVIDENCE " + string(line))
}

func workerStats(samples []time.Duration) map[string]any {
	sorted := slices.Sorted(slices.Values(samples))
	at := func(p int) int64 { return sorted[min((p*len(sorted)+99)/100, len(sorted))-1].Microseconds() }
	return map[string]any{"n": len(sorted), "p50_us": at(50), "p95_us": at(95), "p99_us": at(99)}
}

func childProcesses(t *testing.T) map[uint32]string {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	out := map[uint32]string{}
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID == uint32(os.Getpid()) {
			out[entry.ProcessID] = windows.UTF16ToString(entry.ExeFile[:])
		}
	}
	return out
}

func integrityLevel(t *testing.T, pid uint32) string {
	t.Helper()
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	var size uint32
	_ = windows.GetTokenInformation(token, windows.TokenIntegrityLevel, nil, 0, &size)
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], size, &size); err != nil {
		t.Fatal(err)
	}
	return (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid.String()
}

type workerRuntime struct {
	*desktopruntime.Runtime
	pid     uint32
	display desktopruntime.Target
}

func startWorkerRuntime(t *testing.T, at image.Rectangle) *workerRuntime {
	t.Helper()
	before := childProcesses(t)
	worker, err := desktopruntime.StartCaptureWorkerProcess(t.Context(), buildinfo.Agent(), 1)
	if err != nil {
		t.Fatal(err)
	}
	r := &workerRuntime{}
	for pid := range childProcesses(t) {
		if _, existed := before[pid]; !existed {
			r.pid = pid
		}
	}
	r.Runtime, err = desktopruntime.Open(t.Context(), desktopruntime.Config{
		Mode: "auto", DefaultTimeout: 2 * time.Second, MaxPixels: computer.MaxCapturePixels, CaptureClient: worker.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	targets, err := r.Targets(t.Context(), desktopruntime.TargetQuery{Kinds: []string{"display"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		b := target.Bounds
		if at.In(image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)) {
			r.display = target
		}
	}
	if r.display.ID == "" || r.pid == 0 {
		t.Fatalf("no worker display contains the fixture: targets=%+v pid=%d", targets, r.pid)
	}
	return r
}

func runtimeRectangle(r image.Rectangle) *desktopruntime.Rect {
	return &desktopruntime.Rect{X: r.Min.X, Y: r.Min.Y, Width: r.Dx(), Height: r.Dy()}
}

// fixtureShade reads the fixture's center from an image of area.
func fixtureShade(img image.Image, area, fixture image.Rectangle) uint8 {
	b := img.Bounds()
	center := fixture.Min.Add(fixture.Size().Div(2)).Sub(area.Min)
	c := color.RGBAModel.Convert(img.At(b.Min.X+center.X*b.Dx()/area.Dx(), b.Min.Y+center.Y*b.Dy()/area.Dy())).(color.RGBA)
	return c.G
}

func shadeMatches(got, want uint8) bool { return max(got, want)-min(got, want) <= 4 }

// T011-085: the same states through the previous path and the worker runtime.
func TestUDRNativeWorkerMatchesLegacyBenchmark(t *testing.T) {
	f := startWorkerFixture(t)
	r := startWorkerRuntime(t, f.at)
	b := r.display.Bounds
	display := image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)
	fullHD := image.Rectangle{Min: display.Max.Sub(image.Pt(1920, 1080)), Max: display.Max}.Intersect(display)
	native := computer.New().(computer.NativeCapturer)
	const warmups, samples = 5, 40
	for _, tc := range []struct {
		name   string
		area   image.Rectangle
		format string
	}{
		{"region_raw", f.at, "raw_rgba8"}, {"1080p_raw", fullHD, "raw_rgba8"}, {"1080p_jpeg", fullHD, "jpeg"},
		{"display_raw", display, "raw_rgba8"}, {"display_jpeg", display, "jpeg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacyTimes, udrTimes := []time.Duration{}, []time.Duration{}
			routes := map[string]int{}
			var legacyBytes, udrBytes int
			for i := 0; i < warmups+samples; i++ {
				key := []byte{'G', 'M'}[i%2]
				f.send(key)
				started := time.Now()
				legacy, err := native.CaptureNative(t.Context(), &tc.area)
				if err != nil {
					t.Fatal(err)
				}
				if tc.format == "jpeg" {
					var encoded bytes.Buffer
					if err := jpeg.Encode(&encoded, legacy, &jpeg.Options{Quality: 85}); err != nil {
						t.Fatal(err)
					}
					legacyBytes = encoded.Len()
				}
				legacyTime := time.Since(started)

				started = time.Now()
				frame, err := r.Capture(t.Context(), desktopruntime.CaptureRequest{
					TargetID: r.display.ID, Region: runtimeRectangle(tc.area), Output: desktopruntime.Output{Format: tc.format},
				})
				udrTime := time.Since(started)
				if err != nil {
					t.Fatalf("sample %d: %v", i, err)
				}
				udrBytes = len(frame.Bytes)
				var got image.Image = &image.RGBA{Pix: frame.Bytes, Stride: frame.Stride, Rect: image.Rect(0, 0, frame.OutputWidth, frame.OutputHeight)}
				if tc.format == "jpeg" {
					if got, err = jpeg.Decode(bytes.NewReader(frame.Bytes)); err != nil {
						t.Fatal(err)
					}
				}
				for name, img := range map[string]image.Image{"legacy": legacy, "udr": got} {
					if shade := fixtureShade(img, tc.area, f.at); !shadeMatches(shade, workerFixtureShade[key]) {
						t.Errorf("sample %d %s shows %d, want %d", i, name, shade, workerFixtureShade[key])
					}
				}
				routes[frame.Backend+frame.FallbackReason]++
				if i >= warmups {
					legacyTimes, udrTimes = append(legacyTimes, legacyTime), append(udrTimes, udrTime)
				}
			}
			workerEvidence(t, "legacy_vs_udr", map[string]any{
				"what": tc.name, "size": tc.area.Size(), "legacy": workerStats(legacyTimes), "udr": workerStats(udrTimes),
				"routes": routes, "legacy_bytes": legacyBytes, "udr_bytes": udrBytes,
			})
		})
	}
	children := childProcesses(t)
	external := 0
	for pid, name := range children {
		if pid != r.pid && !strings.HasPrefix(name, "computer") {
			external++
		}
	}
	workerEvidence(t, "capture_processes", map[string]any{"children": len(children), "external_capture_processes": external})
	if external != 0 {
		t.Errorf("unexpected child processes: %v", children)
	}
	// T011-038/094: the worker runs with the integrity level of its parent.
	own, workers := integrityLevel(t, uint32(os.Getpid())), integrityLevel(t, r.pid)
	workerEvidence(t, "worker_privilege", map[string]any{"parent_integrity": own, "worker_integrity": workers})
	if own != workers {
		t.Errorf("worker integrity %s differs from parent %s", workers, own)
	}
}

// T011-086/089: a worker that dies during a request fails that request only.
func TestUDRNativeWorkerCrashRecovery(t *testing.T) {
	f := startWorkerFixture(t)
	recovery := []time.Duration{}
	categories := map[string]int{}
	const cycles = 20
	for i := 0; i < cycles; i++ {
		key := []byte{'G', 'M'}[i%2]
		f.send(key)
		r := startWorkerRuntime(t, f.at)
		capture := func(ctx context.Context) (desktopruntime.CaptureResult, error) {
			return r.Capture(ctx, desktopruntime.CaptureRequest{
				TargetID: r.display.ID, Region: runtimeRectangle(f.at), Output: desktopruntime.Output{Format: "raw_rgba8"},
			})
		}
		if _, err := capture(t.Context()); err != nil {
			t.Fatalf("cycle %d before the fault: %v", i, err)
		}
		process, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, r.pid)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			for {
				if _, err := capture(context.Background()); err != nil {
					done <- err
					return
				}
			}
		}()
		time.Sleep(time.Duration(i%7) * time.Millisecond)
		if err := windows.TerminateProcess(process, 9); err != nil {
			t.Fatal(err)
		}
		windows.CloseHandle(process)
		failed := time.Now()
		select {
		case err := <-done:
			var typed *desktopruntime.Error
			if !errors.As(err, &typed) {
				t.Fatalf("cycle %d: untyped failure %v", i, err)
			}
			categories[typed.Category]++
		case <-time.After(3 * time.Second):
			t.Fatalf("cycle %d: request hung after the worker died", i)
		}
		if _, err := capture(t.Context()); err == nil {
			t.Fatalf("cycle %d: dead worker produced a late frame", i)
		}
		_ = r.Close()

		r = startWorkerRuntime(t, f.at)
		frame, err := capture(t.Context())
		if err != nil {
			t.Fatalf("cycle %d after restart: %v", i, err)
		}
		recovery = append(recovery, time.Since(failed))
		img := &image.RGBA{Pix: frame.Bytes, Stride: frame.Stride, Rect: image.Rect(0, 0, frame.OutputWidth, frame.OutputHeight)}
		if shade := fixtureShade(img, f.at, f.at); !shadeMatches(shade, workerFixtureShade[key]) {
			t.Errorf("cycle %d recovered with shade %d", i, shade)
		}
		_ = r.Close()
	}
	leftover := 0
	for _, name := range childProcesses(t) {
		if !strings.HasPrefix(name, "computer") {
			leftover++
		}
	}
	stats := workerStats(recovery)
	workerEvidence(t, "worker_crash_recovery", map[string]any{
		"cycles": cycles, "failures": categories, "recovery": stats, "target_ms": 3000, "leftover_workers": leftover,
	})
	if stats["p99_us"].(int64) > 3_000_000 || leftover != 0 {
		t.Errorf("recovery=%v leftover=%d", stats, leftover)
	}
}

// T011-084/086: 10,000 requests through the worker process.
func TestUDRNativeWorkerSoak(t *testing.T) {
	if os.Getenv("DOTWAY_UDR_NATIVE_SOAK") != "1" {
		t.Skip("set DOTWAY_UDR_NATIVE_SOAK=1 for the 10,000-call run")
	}
	f := startWorkerFixture(t)
	r := startWorkerRuntime(t, f.at)
	usage := func(pid uint32) map[string]uint64 {
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, pid)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(process)
		var handles uint32
		kernel := windows.NewLazySystemDLL("kernel32.dll")
		kernel.NewProc("GetProcessHandleCount").Call(uintptr(process), uintptr(unsafe.Pointer(&handles)))
		memory := struct {
			size, faults uint32
			counters     [9]uintptr
		}{}
		memory.size = uint32(unsafe.Sizeof(memory))
		kernel.NewProc("K32GetProcessMemoryInfo").Call(uintptr(process), uintptr(unsafe.Pointer(&memory)), uintptr(memory.size))
		return map[string]uint64{"handles": uint64(handles), "private_kb": uint64(memory.counters[8]) >> 10, "working_kb": uint64(memory.counters[1]) >> 10}
	}
	key := byte('G')
	failures := 0
	routes := map[string]int{}
	times := []time.Duration{}
	run := func(calls int, record bool) {
		for i := 0; i < calls; i++ {
			if i%25 == 0 {
				key = map[byte]byte{'G': 'M', 'M': 'G'}[key]
				f.send(key)
			}
			started := time.Now()
			frame, err := r.Capture(t.Context(), desktopruntime.CaptureRequest{
				TargetID: r.display.ID, Region: runtimeRectangle(f.at), Output: desktopruntime.Output{Format: "raw_rgba8"},
			})
			elapsed := time.Since(started)
			if err == nil {
				img := &image.RGBA{Pix: frame.Bytes, Stride: frame.Stride, Rect: image.Rect(0, 0, frame.OutputWidth, frame.OutputHeight)}
				if shade := fixtureShade(img, f.at, f.at); !shadeMatches(shade, workerFixtureShade[key]) {
					err = fmt.Errorf("shade %d, want %d", shade, workerFixtureShade[key])
				}
			}
			if err != nil {
				failures++
				t.Errorf("call %d: %v", i, err)
				if failures > 10 {
					t.FailNow()
				}
			}
			if record {
				routes[frame.Backend+frame.FallbackReason]++
				times = append(times, elapsed)
			}
		}
	}
	run(500, false)
	warm := usage(r.pid)
	started := time.Now()
	run(10000, true)
	elapsed := time.Since(started)
	after := usage(r.pid)
	stats := workerStats(times)
	workerEvidence(t, "worker_soak", map[string]any{
		"calls": 10000, "failures": failures, "routes": routes, "latency": stats, "total_ms": elapsed.Milliseconds(),
		"worker_warm": warm, "worker_after": after, "captures": r.Stats().Captures,
	})
	if after["handles"] > warm["handles"]+16 || after["private_kb"] > warm["private_kb"]+32<<10 {
		t.Errorf("worker resources grew: warm=%v after=%v", warm, after)
	}
}
