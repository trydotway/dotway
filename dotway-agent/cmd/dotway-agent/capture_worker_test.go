package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/desktopruntime"
)

func TestCaptureWorkerCommandRejectsArgumentsAndMissingSession(t *testing.T) {
	if err := captureWorkerCommandIO([]string{"unexpected"}, bytes.NewReader(nil), io.Discard, func(string) string { return "9" }); err == nil {
		t.Fatal("unexpected worker argument accepted")
	}
	if err := captureWorkerCommandIO(nil, bytes.NewReader(nil), io.Discard, func(string) string { return "" }); err == nil {
		t.Fatal("missing worker session accepted")
	}
}

func TestCaptureWorkerCommandInheritedPipeHandshake(t *testing.T) {
	workerIn, parentWrite := io.Pipe()
	parentRead, workerOut := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- captureWorkerCommandIO(nil, workerIn, workerOut, func(name string) string {
			if name == desktopruntime.CaptureWorkerSessionEnv {
				return "9"
			}
			return ""
		})
		_ = workerOut.Close()
		_ = workerIn.Close()
	}()
	client := desktopruntime.NewWorkerClient(parentRead, parentWrite, func() {
		_ = parentRead.Close()
		_ = parentWrite.Close()
	})
	if _, err := client.Hello(t.Context(), buildinfo.Agent(), 9); err != nil {
		t.Fatalf("hello: %v", err)
	}
	probe, err := client.Probe(t.Context())
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if probe.Ready && runtime.GOOS == "linux" {
		t.Fatalf("a worker without a session advertised capture: %#v", probe)
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("worker command exit: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker command did not exit")
	}
}

func TestCaptureWorkerHiddenFromUsage(t *testing.T) {
	var out bytes.Buffer
	usage(&out, false)
	if strings.Contains(out.String(), desktopruntime.HiddenCaptureWorkerCommand) {
		t.Fatal("internal capture-worker command leaked into public usage")
	}
}

func TestBuiltAgentCaptureWorkerSameBinarySmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("same-binary integration build skipped in short mode")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "dotway-agent-test")
	if os.PathSeparator == '\\' {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=auto")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build same binary: %v\n%s", err, out)
	}

	type child struct {
		cmd    *exec.Cmd
		stdin  io.WriteCloser
		stdout io.ReadCloser
		client *desktopruntime.WorkerClient
	}
	start := func() *child {
		cmd := exec.Command(binary, desktopruntime.HiddenCaptureWorkerCommand)
		cmd.Env = append(os.Environ(), desktopruntime.CaptureWorkerSessionEnv+"="+strconv.FormatUint(9, 10))
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		c := &child{cmd: cmd, stdin: stdin, stdout: stdout}
		c.client = desktopruntime.NewWorkerClient(stdout, stdin, func() {
			_ = stdin.Close()
			_ = stdout.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := c.client.Hello(ctx, buildinfo.Agent(), 9); err != nil {
			_ = cmd.Process.Kill()
			t.Fatalf("same-binary hello: %v", err)
		}
		return c
	}
	closeClean := func(c *child) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := c.client.Close(ctx); err != nil {
			_ = c.cmd.Process.Kill()
			t.Fatalf("same-binary close: %v", err)
		}
		if err := c.cmd.Wait(); err != nil {
			t.Fatalf("same-binary exit: %v", err)
		}
	}

	first := start()
	probe, err := first.client.Probe(t.Context())
	if err != nil {
		_ = first.cmd.Process.Kill()
		t.Fatalf("same-binary probe=%#v err=%v", probe, err)
	}
	if os.Getenv("UDR_NATIVE_CAPTURE") == "1" {
		if !probe.Ready {
			_ = first.cmd.Process.Kill()
			t.Fatalf("native capture requested but worker is not ready: %#v", probe)
		}
		enum, err := first.client.Enumerate(t.Context(), desktopruntime.WorkerEnumerateRequest{
			Kinds: []string{"display"},
		})
		if err != nil || len(enum.Targets) == 0 {
			_ = first.cmd.Process.Kill()
			t.Fatalf("native enumerate targets=%#v err=%v", enum.Targets, err)
		}
		target := enum.Targets[0]
		for _, candidate := range enum.Targets {
			if candidate.Primary {
				target = candidate
				break
			}
		}
		width, height := min(target.Bounds.Width, 320), min(target.Bounds.Height, 240)
		if width <= 0 || height <= 0 {
			_ = first.cmd.Process.Kill()
			t.Fatalf("native display has invalid bounds: %#v", target)
		}
		region := desktopruntime.Rect{
			X: target.Bounds.X, Y: target.Bounds.Y, Width: width, Height: height,
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		frame, err := first.client.Capture(ctx, desktopruntime.WorkerCaptureRequest{
			Token:               target.Token,
			ExpectedWorkerGen:   enum.WorkerGeneration,
			ExpectedSessionGen:  enum.SessionGeneration,
			ExpectedTopologyGen: target.TopologyGeneration,
			Region:              &region,
		})
		cancel()
		if err != nil {
			_ = first.cmd.Process.Kill()
			t.Fatalf("native capture: %v", err)
		}
		if !frame.Initialized || frame.Width != width || frame.Height != height ||
			frame.Stride < width*4 || len(frame.Pixels) != frame.Stride*frame.Height {
			_ = first.cmd.Process.Kill()
			t.Fatalf("native capture metadata invalid: %dx%d stride=%d bytes=%d initialized=%v",
				frame.Width, frame.Height, frame.Stride, len(frame.Pixels), frame.Initialized)
		}
		clear(frame.Pixels)
	}
	closeClean(first)

	// A worker crash must not terminate the parent test process. Once the
	// process is reaped, the inherited pipes are closed and the next request
	// maps to a bounded backend failure.
	crashed := start()
	if err := crashed.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = crashed.cmd.Wait()
	_, err = crashed.client.Probe(t.Context())
	if err == nil {
		t.Fatal("probe after worker crash unexpectedly succeeded")
	}
	var workerErr *desktopruntime.Error
	if !errors.As(err, &workerErr) || workerErr.Category != "BACKEND_FAILED" {
		t.Fatalf("crash err=%#v", err)
	}

	// Later work can create a fresh worker and handshake again.
	recovered := start()
	probe, err = recovered.client.Probe(t.Context())
	if err != nil {
		_ = recovered.cmd.Process.Kill()
		t.Fatalf("recovered probe=%#v err=%v", probe, err)
	}
	if os.Getenv("UDR_NATIVE_CAPTURE") == "1" && !probe.Ready {
		_ = recovered.cmd.Process.Kill()
		t.Fatalf("recovered native worker is not ready: %#v", probe)
	}
	closeClean(recovered)
}
