package tools

import (
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type waitCloseBackend struct {
	reader     *io.PipeReader
	writer     *io.PipeWriter
	closed     sync.Once
	terminated atomic.Bool
}

func newWaitCloseBackend() *waitCloseBackend {
	r, w := io.Pipe()
	return &waitCloseBackend{reader: r, writer: w}
}

func (b *waitCloseBackend) Read(p []byte) (int, error)  { return b.reader.Read(p) }
func (b *waitCloseBackend) Write(p []byte) (int, error) { return b.writer.Write(p) }
func (b *waitCloseBackend) Wait() error                 { return nil }
func (b *waitCloseBackend) Resize(int, int) error       { return nil }
func (b *waitCloseBackend) Terminate() error {
	b.terminated.Store(true)
	return nil
}
func (b *waitCloseBackend) Close() error {
	b.closed.Do(func() {
		_ = b.writer.Close()
		_ = b.reader.Close()
	})
	return nil
}

func TestNaturalProcessExitClosesTransportWithoutTerminate(t *testing.T) {
	backend := newWaitCloseBackend()
	const pid = 987654
	session := attachSession(pid, backend, "fixture", false)
	t.Cleanup(func() {
		_ = backend.Close()
		procSessions.Lock()
		delete(procSessions.m, pid)
		procSessions.Unlock()
	})
	select {
	case <-session.Done:
	case <-time.After(2 * time.Second):
		t.Fatal("session cleanup did not finish")
	}
	if backend.terminated.Load() {
		t.Fatal("natural process exit called Terminate")
	}
}

func TestReadProcessOutputWaitsForCompleteUTF8(t *testing.T) {
	const pid = 987655
	session := &processSession{PID: pid, Shell: "fixture", Output: newSessionBuffer(), Done: make(chan struct{})}
	procSessions.Lock()
	procSessions.m[pid] = session
	procSessions.Unlock()
	t.Cleanup(func() {
		procSessions.Lock()
		delete(procSessions.m, pid)
		procSessions.Unlock()
	})
	// A pipe read can end in the middle of a rune, before any text is ready.
	payload := append([]byte("€ continuation"), 10)
	if _, err := session.Output.Write(payload[:2]); err != nil {
		t.Fatal(err)
	}
	type result struct {
		value any
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := readProcessOutput(t.Context(), map[string]any{"pid": pid, "offset": 0, "length": 1, "timeout_ms": 1000})
		done <- result{value, err}
	}()
	select {
	case early := <-done:
		t.Fatalf("sequential read returned before the complete rune: %#v (%v)", early.value, early.err)
	case <-time.After(40 * time.Millisecond):
	}
	if _, err := session.Output.Write(payload[2:]); err != nil {
		t.Fatal(err)
	}
	resultPage := <-done
	if resultPage.err != nil {
		t.Fatal(resultPage.err)
	}
	wire := resultPage.value.(map[string]any)
	content := wire["content"].([]any)[0].(map[string]any)["text"].(string)
	structured := wire["structuredContent"].(map[string]any)
	retention := structured["output_retention"].(map[string]any)
	if !strings.Contains(content, "€ continuation") || retention["returned_lines"] != 1 ||
		retention["next_byte_offset"] != int64(len(payload)) || structured["output_contract_version"] != "013.1" {
		t.Fatalf("continuation lost text or cursor metadata: %#v", wire)
	}
}
