package computer

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// BadgePrompt is the deliberately small, declarative interaction catalog.
// This is data, never renderer code or permission to operate the desktop.
type BadgePrompt struct {
	Question string         `json:"question"`
	Icon     string         `json:"icon,omitempty"`
	Options  []PromptOption `json:"options"`

	// Only Dotway's own code can set these; they are no tool arguments.
	note   string // explanation below the question
	notice bool   // tells something and offers no choice but X
}

// WithNote adds an explanation in ordinary letters below the question.
func (p BadgePrompt) WithNote(note string) BadgePrompt {
	p.note = note
	return p
}

// LocalNotice is a card without a choice. It tells where things stand; X puts
// it away.
func LocalNotice(headline, icon, note string) BadgePrompt {
	return BadgePrompt{Question: headline, Icon: icon, note: note, notice: true}
}

type PromptOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Icon  string `json:"icon,omitempty"`
}

type PromptStatus string

const (
	PromptSelected  PromptStatus = "selected"
	PromptDeclined  PromptStatus = "declined"
	PromptCancelled PromptStatus = "cancelled"
	PromptExpired   PromptStatus = "expired"
)

type PromptResponse struct {
	Status   PromptStatus `json:"status"`
	OptionID string       `json:"option_id,omitempty"`
}

var promptIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)

func promptText(s string, max int) bool {
	if !utf8.ValidString(s) || s != strings.TrimSpace(s) || s == "" || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			r == '\u061c' || (r >= '\u200e' && r <= '\u200f') ||
			(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			return false
		}
	}
	return true
}

func (p BadgePrompt) Validate() error {
	if p.note != "" && !promptText(p.note, 220) || p.notice && len(p.Options) != 0 {
		return errors.New("invalid badge note")
	}
	if !promptIconAvailable(p.Icon) || !promptText(p.Question, 100) || len(p.Options) < 1 && !p.notice || len(p.Options) > 5 {
		return errors.New("invalid badge prompt: question (1-100 characters), 1-5 options required")
	}
	ids, labels := map[string]bool{}, map[string]bool{}
	for _, o := range p.Options {
		label := strings.ToLower(strings.Join(strings.Fields(o.Label), " "))
		if !promptIconAvailable(o.Icon) || !promptIDPattern.MatchString(o.ID) || !promptText(o.Label, 32) || ids[o.ID] || labels[label] {
			return errors.New("invalid or duplicate badge prompt option")
		}
		ids[o.ID], labels[label] = true, true
	}
	return nil
}

// PromptDecision is the one-shot response latch shared by native renderers.
// The agent can read the result but only the local renderer may select a choice;
// timeout, dismissal, disconnection and Stop are not approval.
type PromptDecision struct {
	mu       sync.Mutex
	prompt   BadgePrompt
	deadline time.Time
	done     chan struct{}
	result   PromptResponse
}

func NewPromptDecision(prompt BadgePrompt, deadline time.Time) (*PromptDecision, error) {
	if err := prompt.Validate(); err != nil {
		return nil, err
	}
	if !deadline.After(time.Now()) || deadline.After(time.Now().Add(5*time.Minute)) {
		return nil, errors.New("badge prompt expiration must be within five minutes")
	}
	prompt.Options = append([]PromptOption(nil), prompt.Options...)
	return &PromptDecision{prompt: prompt, deadline: deadline, done: make(chan struct{})}, nil
}

func (p *PromptDecision) Done() <-chan struct{} { return p.done }
func (p *PromptDecision) Result() (PromptResponse, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.result, p.result.Status != ""
}

func (p *PromptDecision) resolve(status PromptStatus, id string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.result.Status != "" {
		return false
	}
	if !now.Before(p.deadline) {
		status, id = PromptExpired, ""
	}
	if status == PromptSelected {
		valid := false
		for _, o := range p.prompt.Options {
			if o.ID == id {
				valid = true
				break
			}
		}
		if !valid {
			return false
		}
	} else {
		id = ""
	}
	p.result = PromptResponse{Status: status, OptionID: id}
	close(p.done)
	return true
}

// SelectLocal is intentionally not wired to MCP arguments or desktop controls.
func (p *PromptDecision) SelectLocal(index int) bool {
	if index < 0 || index >= len(p.prompt.Options) {
		return false
	}
	return p.resolve(PromptSelected, p.prompt.Options[index].ID, time.Now())
}
func (p *PromptDecision) DeclineLocal() bool { return p.resolve(PromptDeclined, "", time.Now()) }
func (p *PromptDecision) Cancel() bool       { return p.resolve(PromptCancelled, "", time.Now()) }
func (p *PromptDecision) Expire() bool {
	if time.Now().Before(p.deadline) {
		return false
	}
	return p.resolve(PromptExpired, "", time.Now())
}
