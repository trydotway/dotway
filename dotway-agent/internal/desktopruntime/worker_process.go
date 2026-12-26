package desktopruntime

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	HiddenCaptureWorkerCommand = "__capture-worker"
	CaptureWorkerSessionEnv    = "DOTWAY_CAPTURE_WORKER_SESSION_GENERATION"
)

// CaptureWorkerProcess owns one same-binary, inherited-pipe capture worker.
// It never listens on a network or filesystem socket.
type CaptureWorkerProcess struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	client *WorkerClient
	done   chan error

	abortOnce sync.Once
}

// workerPipeBuffer holds a good part of one raw frame. The default pipe buffer
// (4 KiB on Windows) needs thousands of process switches per screenshot.
const workerPipeBuffer = 1 << 20

func trustedCurrentExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(exe)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("current capture-worker executable is not a regular file")
	}
	return exe, nil
}

// StartCaptureWorkerProcess starts only the current executable. There is no
// caller-provided executable/library path and no shell interpretation.
func StartCaptureWorkerProcess(ctx context.Context, build string, sessionGen uint64) (*CaptureWorkerProcess, error) {
	if ctx == nil {
		return nil, invalid("context is nil")
	}
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	if build == "" || sessionGen == 0 {
		return nil, invalid("capture-worker build/session identity is required")
	}
	exe, err := trustedCurrentExecutable()
	if err != nil {
		return nil, backendFailed("resolve current capture-worker executable", err)
	}
	cmd := exec.Command(exe, HiddenCaptureWorkerCommand)
	cmd.Env = append(os.Environ(), CaptureWorkerSessionEnv+"="+strconv.FormatUint(sessionGen, 10))
	// Protocol owns stdout; stderr is intentionally discarded here so native
	// worker diagnostics cannot corrupt the framing channel or leak by default.
	cmd.Stderr = io.Discard

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, backendFailed("create capture-worker stdin", err)
	}
	stdout, childStdout, err := workerFramePipe()
	if err != nil {
		_ = stdin.Close()
		return nil, backendFailed("create capture-worker stdout", err)
	}
	cmd.Stdout = childStdout
	err = cmd.Start()
	// The child has its own handle. Keeping this one open would hide its exit.
	_ = childStdout.Close()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, backendFailed("start capture worker", err)
	}

	p := &CaptureWorkerProcess{
		cmd: cmd, stdin: stdin, stdout: stdout, done: make(chan error, 1),
	}
	go func() { p.done <- cmd.Wait() }()
	p.client = NewWorkerClient(stdout, stdin, p.abort)

	if _, err := p.client.Hello(ctx, build, sessionGen); err != nil {
		p.abort()
		_ = p.waitBounded(2 * time.Second)
		return nil, err
	}
	return p, nil
}

func (p *CaptureWorkerProcess) Client() *WorkerClient {
	if p == nil {
		return nil
	}
	return p.client
}

func (p *CaptureWorkerProcess) abort() {
	if p == nil {
		return
	}
	p.abortOnce.Do(func() {
		p.mu.Lock()
		cmd, stdin, stdout := p.cmd, p.stdin, p.stdout
		p.mu.Unlock()
		if stdin != nil {
			_ = stdin.Close()
		}
		if stdout != nil {
			_ = stdout.Close()
		}
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
}

func (p *CaptureWorkerProcess) waitBounded(timeout time.Duration) error {
	if p == nil || p.done == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	select {
	case err := <-p.done:
		return err
	case <-time.After(timeout):
		p.abort()
		select {
		case err := <-p.done:
			return err
		case <-time.After(time.Second):
			return errors.New("capture worker did not exit after termination")
		}
	}
}

func (p *CaptureWorkerProcess) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var protocolErr error
	if p.client != nil {
		protocolErr = p.client.Close(ctx)
	}
	_ = p.stdin.Close()
	_ = p.stdout.Close()
	waitErr := p.waitBounded(2 * time.Second)
	if protocolErr != nil {
		return protocolErr
	}
	// Normal CLOSE should exit zero. A process that was already aborted may
	// report an ExitError; preserve it for diagnostics rather than hiding it.
	return waitErr
}
