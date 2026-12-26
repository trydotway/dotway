package cliui

import (
	"fmt"
	"io"
	"sync"
	"time"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
var spinnerASCII = []string{"|", "/", "-", "\\"}

// Progress shows one running step at a time. Without a colour terminal it
// prints each result on its own line and never moves the cursor.
type Progress struct {
	t *Terminal

	mu      sync.Mutex
	text    string
	stop    chan struct{}
	stopped chan struct{}
}

func NewProgress(t *Terminal) *Progress { return &Progress{t: t} }

func (p *Progress) animated() bool { return p.t.Interactive && p.t.Color != ColorNone }

// Start begins a step, finishing any step still shown as running.
func (p *Progress) Start(text string) {
	p.clear()
	if !p.animated() {
		p.t.Println(p.t.Symbol("·", "-") + " " + text)
		return
	}
	p.mu.Lock()
	p.text, p.stop, p.stopped = text, make(chan struct{}), make(chan struct{})
	stop, stopped := p.stop, p.stopped
	p.mu.Unlock()
	go p.spin(stop, stopped)
}

func (p *Progress) spin(stop, stopped chan struct{}) {
	defer close(stopped)
	frames := spinnerFrames
	if !p.t.Unicode {
		frames = spinnerASCII
	}
	_, _ = io.WriteString(p.t.Out, "\x1b[?25l")
	ticker := time.NewTicker(90 * time.Millisecond)
	defer ticker.Stop()
	for i := 0; ; i++ {
		p.mu.Lock()
		line := "  " + p.t.Paint(Brand, frames[i%len(frames)]) + " " + clip(p.text, p.t.Width-6)
		p.mu.Unlock()
		_, _ = fmt.Fprint(p.t.Out, "\r\x1b[2K"+line)
		select {
		case <-stop:
			_, _ = io.WriteString(p.t.Out, "\r\x1b[2K\x1b[?25h")
			return
		case <-ticker.C:
		}
	}
}

func (p *Progress) clear() {
	p.mu.Lock()
	stop, stopped := p.stop, p.stopped
	p.stop, p.stopped = nil, nil
	p.mu.Unlock()
	if stop != nil {
		close(stop)
		<-stopped
	}
}

// Update changes the text of the running step. It does nothing when no step
// runs, and in a log, where every change would be a new line.
func (p *Progress) Update(text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stop != nil {
		p.text = text
	}
}

// Done replaces the running step with a success line.
func (p *Progress) Done(text string) { p.finish(Good, "✓", "+", text) }

// Fail replaces the running step with a failure line.
func (p *Progress) Fail(text string) { p.finish(Bad, "✗", "x", text) }

// Note replaces the running step with a line that needs attention.
func (p *Progress) Note(text string) { p.finish(Warn, "!", "!", text) }

func (p *Progress) finish(tone Tone, unicode, ascii, text string) {
	p.clear()
	p.t.Println(p.t.Paint(tone, p.t.Symbol(unicode, ascii)) + " " + text)
}

// Close removes a running step and restores the cursor. It is safe to call
// more than once.
func (p *Progress) Close() { p.clear() }

func clip(text string, width int) string {
	runes := []rune(text)
	if width < 4 || len(runes) <= width {
		return text
	}
	return string(runes[:width-1]) + "…"
}
