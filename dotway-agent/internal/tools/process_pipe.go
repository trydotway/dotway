package tools

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
)

// pipeBackend avoids Windows ConPTY ownership bugs while retaining the
// start/read/interact/terminate session contract. It is intentionally usable
// on every platform for focused tests, but production selects it on Windows.
type pipeBackend struct {
	cmd    *exec.Cmd
	input  *os.File
	output *os.File
	once   sync.Once
	err    error
}

func startPipeBackend(name string, args, env []string) (*pipeBackend, error) {
	output, childOutput, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	childInput, input, err := os.Pipe()
	if err != nil {
		_ = output.Close()
		_ = childOutput.Close()
		return nil, err
	}
	cmd := exec.Command(name, args...)
	cmd.Env = env
	cmd.Stdin = childInput
	cmd.Stdout = childOutput
	cmd.Stderr = childOutput
	configurePipeProcess(cmd)
	if err = cmd.Start(); err != nil {
		_ = output.Close()
		_ = childOutput.Close()
		_ = childInput.Close()
		_ = input.Close()
		return nil, err
	}
	// The child owns duplicated handles after Start. Closing the parent's copies
	// ensures output reaches EOF when the command and its inheriting children exit.
	_ = childOutput.Close()
	_ = childInput.Close()
	return &pipeBackend{cmd: cmd, input: input, output: output}, nil
}

func (b *pipeBackend) Read(p []byte) (int, error)  { return b.output.Read(p) }
func (b *pipeBackend) Write(p []byte) (int, error) { return b.input.Write(p) }
func (b *pipeBackend) Wait() error                 { return b.cmd.Wait() }
func (b *pipeBackend) Resize(int, int) error       { return nil }
func (b *pipeBackend) Terminate() error {
	if b.cmd == nil || b.cmd.Process == nil {
		return errors.New("process is not running")
	}
	return terminateProcessTree(b.cmd.Process.Pid)
}
func (b *pipeBackend) Close() error {
	b.once.Do(func() {
		b.err = errors.Join(b.input.Close(), b.output.Close())
	})
	return b.err
}

var _ sessionBackend = (*pipeBackend)(nil)
var _ io.ReadWriteCloser = (*pipeBackend)(nil)
