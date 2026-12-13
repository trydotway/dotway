package broker

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const maxOutput = 4 * 1024 * 1024

type cappedBuffer struct {
	buf       bytes.Buffer
	total     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.total += len(p)
	remain := maxOutput - b.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func childEnv() []string {
	allowedPOSIX := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
		"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TZ": true, "TMPDIR": true, "TERM": true,
	}
	allowedWindows := map[string]bool{
		"PATH": true, "PATHEXT": true, "SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true,
		"COMSPEC": true, "TEMP": true, "TMP": true, "USERPROFILE": true, "HOMEDRIVE": true,
		"HOMEPATH": true, "PROGRAMDATA": true, "PROGRAMFILES": true, "PROGRAMFILES(X86)": true,
		"PROCESSOR_ARCHITECTURE": true, "OS": true, "LANG": true, "TZ": true,
	}
	allow := allowedPOSIX
	if runtime.GOOS == "windows" {
		allow = allowedWindows
	}
	var out []string
	for _, item := range os.Environ() {
		i := strings.IndexByte(item, '=')
		if i <= 0 {
			continue
		}
		key := item[:i]
		cmp := key
		if runtime.GOOS == "windows" {
			cmp = strings.ToUpper(key)
		}
		if allow[cmp] {
			out = append(out, item)
		}
	}
	return out
}

func invocation(req RunRequest) (*exec.Cmd, error) {
	env := childEnv()
	command := req.Command
	switch runtime.GOOS {
	case "windows":
		switch req.Shell {
		case "", "powershell":
			return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command), nil
		case "pwsh":
			return exec.Command("pwsh.exe", "-NoProfile", "-NonInteractive", "-Command", command), nil
		case "cmd":
			comspec := "cmd.exe"
			for _, item := range env {
				if strings.HasPrefix(strings.ToUpper(item), "COMSPEC=") {
					comspec = strings.SplitN(item, "=", 2)[1]
					break
				}
			}
			return exec.Command(comspec, "/d", "/s", "/c", command), nil
		default:
			return nil, errors.New("unsupported Windows shell")
		}
	default:
		switch req.Shell {
		case "", "bash":
			return exec.Command("/bin/bash", "-lc", command), nil
		case "sh":
			return exec.Command("/bin/sh", "-lc", command), nil
		case "pwsh":
			return exec.Command("pwsh", "-NoProfile", "-NonInteractive", "-Command", command), nil
		default:
			return nil, errors.New("unsupported POSIX shell")
		}
	}
}

func runCommand(parent context.Context, req RunRequest) (RunResult, error) {
	if req.Command == "" || len(req.Command) > 128*1024 {
		return RunResult{}, errors.New("invalid command")
	}
	timeout := req.TimeoutMS
	if timeout == 0 {
		timeout = 60000
	}
	if timeout < 100 || timeout > 600000 {
		return RunResult{}, errors.New("invalid timeout_ms")
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeout)*time.Millisecond)
	defer cancel()
	cmd, err := invocation(req)
	if err != nil {
		return RunResult{}, err
	}
	cmd.Env = childEnv()
	if req.CWD != "" {
		cmd.Dir = req.CWD
	}
	prepareProcess(cmd)
	var stdout, stderr cappedBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return RunResult{}, err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var timedOut bool
	select {
	case err = <-waitCh:
	case <-ctx.Done():
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		killProcessTree(cmd.Process.Pid)
		err = <-waitCh
	}
	var exitCode *int
	var signal *string
	if cmd.ProcessState != nil {
		code := cmd.ProcessState.ExitCode()
		exitCode = &code
		if sig := processSignal(cmd.ProcessState); sig != "" {
			signal = &sig
		}
	}
	if err != nil && !timedOut {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return RunResult{}, err
		}
	}
	return RunResult{
		ExitCode: exitCode, Signal: signal, TimedOut: timedOut,
		Truncated: stdout.truncated || stderr.truncated,
		Stdout:    stdout.buf.String(), Stderr: stderr.buf.String(),
		StdoutBytes: stdout.total, StderrBytes: stderr.total,
	}, nil
}
