package onlineupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/remote"
	"dotway.dev/agent/internal/updateflow"
)

var errNotNow = errors.New("the question has to wait")

// The badge asks once per release and then leaves the person alone for a while.
// The time survives a restart of the computer.
type reminder struct {
	Version string    `json:"version"`
	Next    time.Time `json:"next"`
}

func (m *Manager) reminderPath() string {
	return filepath.Join(m.store.Home, "updates", "reminder")
}

func (m *Manager) readReminder() reminder {
	var r reminder
	if raw, err := os.ReadFile(m.reminderPath()); err != nil || len(raw) > 1024 || json.Unmarshal(raw, &r) != nil {
		return reminder{}
	}
	return r
}

func (m *Manager) remindAfter(version string, d time.Duration) {
	raw, _ := json.Marshal(reminder{Version: version, Next: time.Now().Add(d).UTC()})
	err := os.MkdirAll(filepath.Dir(m.reminderPath()), 0o700)
	if err == nil {
		err = os.WriteFile(m.reminderPath(), raw, 0o600)
	}
	if err != nil {
		m.log("update reminder not stored: %v", err)
	}
}

// round shows the question when there is one and its time has come. It returns
// how long nothing is to do.
func (m *Manager) round(ctx context.Context) time.Duration {
	m.mu.Lock()
	offer, language := m.offer, m.language
	m.mu.Unlock()
	if offer.Version == "" {
		return time.Hour
	}
	if last, ok := m.latest(); ok && !updateflow.Final(last.State) {
		return m.times.rest
	}
	if r := m.readReminder(); r.Version == offer.Version {
		if wait := time.Until(r.Next); wait > 0 && wait <= m.times.later {
			return wait
		}
	}
	if m.idle() < m.times.quiet {
		return m.times.look
	}
	response, err := m.question(ctx, offer, language)
	switch {
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, errNotNow):
		return m.times.look
	case err != nil:
		return m.times.retry // no desktop, or it is locked
	case response.Status == computer.PromptSelected && response.OptionID == "install":
		// Whatever comes of it, the card does not come back by itself at once.
		m.remindAfter(offer.Version, m.times.later)
		id := make([]byte, 16)
		if _, err = rand.Read(id); err != nil {
			return m.times.retry
		}
		// The card said that running commands stop.
		if _, err = m.Start(ctx, remote.UpdateRequest{ID: hex.EncodeToString(id), UpdateOffer: offer, Source: updateflow.SourceBadge, Interrupt: true}); err != nil {
			m.log("update from the badge: %v", err)
		}
	case response.Status == computer.PromptExpired:
		m.remindAfter(offer.Version, m.times.ignored)
	default:
		m.remindAfter(offer.Version, m.times.later)
	}
	return m.times.rest
}

func say(language *atomic.Bool, vi, en string) string {
	if language != nil && language.Load() {
		return vi
	}
	return en
}

func updateCard(version string, running int, language *atomic.Bool) computer.BadgePrompt {
	note := say(language, "Agent tự khởi động lại trong khoảng một phút. Nếu bản mới lỗi, Dotway tự quay lại bản đang dùng.",
		"The Agent restarts by itself within about a minute. If the new version fails, Dotway goes back to this one.")
	if running > 0 {
		note = say(language, fmt.Sprintf("Agent tự khởi động lại trong khoảng một phút, và %d lệnh AI đang chạy sẽ dừng.", running),
			fmt.Sprintf("The Agent restarts within about a minute. Commands of AI that run now will stop: %d.", running))
	}
	return computer.BadgePrompt{
		Question: say(language, "Có bản Dotway "+version, "Dotway "+version+" is available"), Icon: "refresh",
		Options: []computer.PromptOption{
			{ID: "install", Label: say(language, "Cập nhật ngay", "Update now"), Icon: "download"},
			{ID: "later", Label: say(language, "Để sau", "Not now"), Icon: "clock"},
		},
	}.WithNote(note)
}

func title(language *atomic.Bool) string { return say(language, "Cập nhật", "Update") }

// question shows the card and waits for the answer. It gives way when an AI
// agent needs the screen, and when the offer changes.
func (m *Manager) question(ctx context.Context, offer remote.UpdateOffer, language *atomic.Bool) (computer.PromptResponse, error) {
	var none computer.PromptResponse
	prompt, err := computer.NewPromptDecision(updateCard(offer.Version, m.running(), language), time.Now().Add(m.times.question))
	if err != nil {
		return none, err
	}
	shown, err := m.ask(ctx, title(language), language, prompt)
	if err != nil {
		return none, err
	}
	defer shown.Close()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			prompt.Cancel()
			return none, ctx.Err()
		case <-prompt.Done():
			answer, _ := prompt.Result()
			if answer.Status == computer.PromptSelected {
				_ = shown.CollapsePrompt(ctx)
			}
			return answer, nil
		case <-shown.Stopped():
			if answer, ok := prompt.Result(); ok {
				return answer, nil
			}
			if shown.Failed() {
				return none, computer.ErrUnavailable
			}
			prompt.DeclineLocal()
		case <-ticker.C:
			prompt.Expire()
			m.mu.Lock()
			current := m.offer
			m.mu.Unlock()
			if (current != offer || m.idle() < time.Second) && prompt.Cancel() {
				return none, errNotNow
			}
		}
	}
}

// tellResult ends an update that began on the badge where it began. Updates
// from the Portal or a chat are answered there.
func (m *Manager) tellResult(ctx context.Context) {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
		r, ok := m.latest()
		if !ok || r.Source != updateflow.SourceBadge || time.Since(r.Updated) > 3*time.Minute {
			return
		}
		if updateflow.Final(r.State) {
			m.tell(ctx, r)
			return
		}
		if !m.pause(ctx, m.times.watch) {
			return
		}
	}
}

func (m *Manager) tell(ctx context.Context, r updateflow.Record) {
	m.mu.Lock()
	language := m.language
	m.mu.Unlock()
	card := computer.LocalNotice(say(language, "Đã cập nhật lên "+r.Target, "Updated to "+r.Target), "circle-check",
		say(language, "Máy này đã kết nối lại với Dotway.", "This computer is connected to Dotway again."))
	if r.State != updateflow.StateSucceeded {
		card = computer.LocalNotice(say(language, "Chưa cập nhật được", "The update did not work"), "alert-triangle",
			say(language, "Máy này vẫn dùng bản "+r.Previous+". Bạn có thể thử lại trong Portal.", "This computer still uses "+r.Previous+". You can try again in the Portal."))
	}
	prompt, err := computer.NewPromptDecision(card, time.Now().Add(m.times.news))
	if err != nil {
		return
	}
	shown, err := m.ask(ctx, title(language), language, prompt)
	if err != nil {
		return
	}
	defer shown.Close()
	timer := time.NewTimer(m.times.news)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-shown.Stopped():
	case <-prompt.Done():
	case <-timer.C:
	}
}
