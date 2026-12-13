package tools

import (
	"bytes"
	"context"
	"sync"
	"unicode/utf8"
)

const maxProcessBufferBytes = 1024 * 1024

type sessionBuffer struct {
	mu           sync.RWMutex
	data         []byte
	base         int64
	evictedLines int
	version      uint64
	signal       chan struct{}
}

func newSessionBuffer() *sessionBuffer { return &sessionBuffer{signal: make(chan struct{})} }
func (b *sessionBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n := len(p)
	over := len(b.data) + n - maxProcessBufferBytes
	if over > 0 {
		fromOld := min(over, len(b.data))
		b.evictedLines += bytes.Count(b.data[:fromOld], []byte{'\n'})
		b.data = append(b.data[:0], b.data[fromOld:]...)
		if over > fromOld {
			b.evictedLines += bytes.Count(p[:over-fromOld], []byte{'\n'})
			p = p[over-fromOld:]
		}
		b.base += int64(over)
	}
	b.data = append(b.data, p...)
	b.version++
	close(b.signal)
	b.signal = make(chan struct{})
	b.mu.Unlock()
	return n, nil
}
func (b *sessionBuffer) tail() (string, uint64) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return string(b.data[max(0, len(b.data)-2048):]), b.version
}
func (b *sessionBuffer) end() int64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.base + int64(len(b.data))
}

type outputPage struct {
	Text                                                               string
	StartLine, TotalLines, ReturnedLines, RemainingLines, EvictedLines int
	NextByte                                                           int64
	Evicted, Fragment                                                  bool
}

func (b *sessionBuffer) page(cursor int64, offset, length int) outputPage {
	b.mu.RLock()
	defer b.mu.RUnlock()
	data := b.data
	lines := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	page := outputPage{TotalLines: b.evictedLines + lines, EvictedLines: b.evictedLines}
	start := 0
	if offset == 0 {
		if cursor < b.base {
			page.Evicted = true
			cursor = b.base
		}
		start = int(min(int64(len(data)), max(int64(0), cursor-b.base)))
	} else {
		want := offset - b.evictedLines
		if offset < 0 {
			want = max(0, lines+offset)
		}
		if want < 0 {
			want = 0
			page.Evicted = true
		}
		for i := 0; i < want && start < len(data); i++ {
			at := bytes.IndexByte(data[start:], '\n')
			if at < 0 {
				start = len(data)
				break
			}
			start += at + 1
		}
	}
	// An evicted byte prefix can begin in the middle of a UTF-8 rune.
	for start < len(data) && !utf8.RuneStart(data[start]) {
		start++
		page.Evicted = true
	}
	page.StartLine = b.evictedLines + bytes.Count(data[:start], []byte{'\n'})
	end := start
	for count := 0; end < len(data) && count < length; count++ {
		at := bytes.IndexByte(data[end:], '\n')
		if at < 0 {
			end = len(data)
			break
		}
		end += at + 1
		if end-start >= maxResponseBytes {
			break
		}
	}
	if end-start > maxResponseBytes {
		end = start + maxResponseBytes
	}
	// Never split a valid UTF-8 rune at the response cap or a read boundary.
	if end < len(data) {
		for end > start && !utf8.RuneStart(data[end]) {
			end--
		}
	}
	if end > start {
		last := end - 1
		for last > start && !utf8.RuneStart(data[last]) {
			last--
		}
		if !utf8.FullRune(data[last:end]) {
			end = last
		}
	}
	page.Fragment = (start > 0 && data[start-1] != '\n') || (end < len(data) && end > 0 && data[end-1] != '\n')
	page.NextByte = b.base + int64(end)
	page.Text = string(data[start:end])
	page.ReturnedLines = bytes.Count(data[start:end], []byte{'\n'})
	if end > start && data[end-1] != '\n' {
		page.ReturnedLines++
	}
	page.RemainingLines = max(0, page.TotalLines-page.StartLine-page.ReturnedLines)
	return page
}

func (b *sessionBuffer) tailAfter(cursor int64) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	start := int(min(int64(len(b.data)), max(int64(0), cursor-b.base)))
	start = max(start, len(b.data)-2048)
	return string(b.data[start:])
}

// A queued call must observe cancellation while another call owns session I/O.
type contextGate struct {
	once  sync.Once
	token chan struct{}
}

func (g *contextGate) LockContext(ctx context.Context) error {
	g.once.Do(func() { g.token = make(chan struct{}, 1) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case g.token <- struct{}{}:
		return nil
	}
}
func (g *contextGate) Lock()   { _ = g.LockContext(context.Background()) }
func (g *contextGate) Unlock() { <-g.token }

func (b *sessionBuffer) notification() <-chan struct{} {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.signal
}
