//go:build linux && !android && cgo && pipewire

package computer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// waylandInputOrigin is replaced only by the native tests, which cannot move a
// real mouse.
var waylandInputOrigin = (*localInputGuard).look

// waylandBadge is the badge of a GNOME Wayland session: the same pictures as on
// Windows, in an ordinary window of the desktop. It is a presentation only. It
// never stands for the consent to a capture or an input: that is given in the
// dialog of the operating system.
type waylandBadge struct {
	vietnamese *atomic.Bool
	prompt     *PromptDecision
	asks       bool // opened for a question, so it stays a Wayland window
	ordinary   atomic.Bool
	mode       ControlMode
	title      string
	reduced    bool   // the person turned motion off
	solid      bool   // the person turned high contrast on
	shellMoves bool   // GNOME animates its windows
	cursors    string // the user's pointer theme
	cursorSize int
	bus        *dbus.Conn
	guard      *localInputGuard

	changes   chan waylandBadgeUpdate
	stop      chan struct{}
	quit      chan struct{}
	done      chan struct{}
	stopOnce  sync.Once
	closeOnce sync.Once
}

type waylandBadgeUpdate struct {
	mode     ControlMode
	title    *string
	collapse bool
	card     *PromptDecision
	aside    bool
	conceal  bool
	reveal   bool
	through  *bool
	ack      chan error
}

var (
	_ StandbyIndicator    = (*waylandBadge)(nil)
	_ TaskAwareLease      = (*waylandBadge)(nil)
	_ PromptCollapseLease = (*waylandBadge)(nil)
	_ PromptCardLease     = (*waylandBadge)(nil)
	_ CaptureCurtain      = (*waylandBadge)(nil)
	_ ClickThrough        = (*waylandBadge)(nil)
)

func beginWaylandBadge(ctx context.Context, req ControlIndicatorRequest) (ControlLease, error) {
	question := req.Prompt != nil && waylandQuestion(ctx) && (req.Mode == ControlObserving || req.Mode == ControlStandby)
	picture := req.Prompt == nil && waylandShareRoute(ctx) && req.Mode == ControlObserving
	control := req.Prompt == nil && waylandInputRoute(ctx) && (req.Mode == ControlObserving || req.Mode == ControlControlling)
	if !question && !picture && !control {
		return nil, fmt.Errorf("%w: the Dotway badge is not available in this Wayland session", ErrUnavailable)
	}
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: the Dotway badge requires the active unprivileged desktop user", ErrUnavailable)
	}
	if err := waylandUnlocked(ctx); err != nil {
		return nil, err
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	return openWaylandBadge(ctx, bus, req)
}

func openWaylandBadge(ctx context.Context, bus *dbus.Conn, req ControlIndicatorRequest) (*waylandBadge, error) {
	if err := ctx.Err(); err != nil {
		_ = bus.Close()
		return nil, err
	}
	var guard *localInputGuard // without it no choice counts; Stop always does
	if req.Prompt != nil {
		var err error
		if guard, err = newLocalInputGuard(ctx, bus); err != nil {
			_ = bus.Close()
			return nil, err
		}
	}
	mode := req.Mode
	if mode == "" {
		mode = ControlObserving
	}
	l := &waylandBadge{
		vietnamese: req.Vietnamese, prompt: req.Prompt, asks: req.Prompt != nil, mode: mode, title: req.TaskTitle, cursorSize: 24, bus: bus, guard: guard,
		changes: make(chan waylandBadgeUpdate), stop: make(chan struct{}), quit: make(chan struct{}), done: make(chan struct{}),
	}
	l.shellMoves = true
	if animations, ok := desktopSetting(ctx, bus, "enable-animations").(bool); ok {
		l.shellMoves = animations
	}
	if animations, ok := userAnimations(ctx); ok {
		l.reduced = !animations
	} else {
		l.reduced = !l.shellMoves
	}
	l.solid = highContrast(ctx, bus)
	l.cursors, _ = desktopSetting(ctx, bus, "cursor-theme").(string)
	if size, ok := desktopSetting(ctx, bus, "cursor-size").(int32); ok && size >= 8 && size <= 256 {
		l.cursorSize = int(size)
	}
	ready := make(chan error, 1)
	go l.run(ready)
	select {
	case err := <-ready:
		if err != nil {
			<-l.done
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = l.Close()
			return nil, err
		}
		return l, nil
	case <-ctx.Done():
		_ = l.Close()
		return nil, ctx.Err()
	}
}

// desktopSetting reads one org.gnome.desktop.interface value of the user.
func desktopSetting(ctx context.Context, bus *dbus.Conn, key string) any {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	var value dbus.Variant
	if err := bus.Object(portalDesktopName, portalDesktopPath).
		CallWithContext(ctx, "org.freedesktop.portal.Settings.ReadOne", 0, "org.gnome.desktop.interface", key).Store(&value); err != nil {
		return nil
	}
	return value.Value()
}

var gsettingsPath = "/usr/bin/gsettings"

// TookFocus: GNOME gives a new Wayland window the keyboard, and the sign above
// all windows never.
func (l *waylandBadge) TookFocus() bool { return l.ordinary.Load() }

// userAnimations reads the person's own choice. The portal also answers no
// when GNOME stops its animations by itself, as it does without a graphics
// card. The small motion of the badge costs little and goes on there.
func userAnimations(ctx context.Context) (on, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, gsettingsPath, "get", "org.gnome.desktop.interface", "enable-animations").Output()
	if err != nil {
		return false, false
	}
	switch strings.TrimSpace(string(out)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

func (l *waylandBadge) run(ready chan<- error) {
	defer close(l.done)
	defer l.bus.Close()
	if !l.asks {
		o, err := openBadgeOverlay(l)
		if err == nil {
			ready <- nil
			ready = nil
			err = o.loop()
			o.close()
			if err == nil {
				return
			}
			l.mode, l.title = o.mode, o.title
		}
		// A sign that other windows can cover is better than none.
		log.Printf("state=badge_in_an_ordinary_window reason=%q", err)
	}
	l.ordinary.Store(true)
	w, err := openBadgeWindow(l)
	if ready != nil {
		ready <- err
	}
	if err != nil {
		if ready == nil {
			l.fence() // the sign of a running call went away
		}
		return
	}
	w.loop()
	w.close()
	// The window is gone without Dotway's doing (the shell ended, or it was
	// closed from the Overview): nobody can answer anymore.
	select {
	case <-l.quit:
	default:
		if w.prompt != nil {
			w.prompt.Cancel()
		}
		if (w.mode == ControlObserving || w.mode == ControlControlling) && w.prompt == nil {
			l.fence() // the sign of a running call went away
		}
	}
}

func (l *waylandBadge) fence()                   { l.stopOnce.Do(func() { close(l.stop) }) }
func (l *waylandBadge) Stopped() <-chan struct{} { return l.stop }

// Close returns when the compositor no longer shows the badge.
func (l *waylandBadge) Close() error {
	l.closeOnce.Do(func() { close(l.quit) })
	select {
	case <-l.done:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("Dotway badge cleanup timed out")
	}
}

func (l *waylandBadge) over() bool {
	select {
	case <-l.stop:
	case <-l.quit:
	case <-l.done:
	default:
		return false
	}
	return true
}

func (l *waylandBadge) PresentationCurrent(ctx context.Context) bool {
	return !l.over() && waylandUnlockedWith(ctx, linuxSessionProtection, linuxUserSessionProtection,
		func(ctx context.Context) (bool, string, bool) { return gnomeShieldOn(ctx, l.bus) }) == nil
}

// Follow is for a finished input operation. The badge belongs to the display,
// not to a window, so it stays where it is.
func (l *waylandBadge) Follow(context.Context) bool { return !l.over() }

// LetThrough makes the badge transparent for the pointer while Dotway clicks,
// and solid again right after. The person cannot press Stop in between.
func (l *waylandBadge) LetThrough(ctx context.Context, on bool) error {
	return l.send(ctx, waylandBadgeUpdate{through: &on})
}

// Present accepts the waiting state, the observing one for a picture that draws
// the curtain first, and the controlling one for input that the person allowed.
// For anything else the caller closes this badge.
func (l *waylandBadge) Present(ctx context.Context, mode ControlMode) error {
	input := waylandInputRoute(ctx)
	if l.asks && mode != ControlStandby && overlayPossible() {
		return ErrUnavailable // the next call opens the sign that stays on top
	}
	if mode != ControlStandby && (mode != ControlObserving || !waylandShareRoute(ctx) && !input) && (mode != ControlControlling || !input) {
		return ErrUnavailable
	}
	return l.send(ctx, waylandBadgeUpdate{mode: mode})
}

// ShowCard replaces an answered card.
func (l *waylandBadge) ShowCard(ctx context.Context, card *PromptDecision, aside bool) error {
	if card == nil {
		return ErrUnavailable
	}
	return l.send(ctx, waylandBadgeUpdate{card: card, aside: aside})
}

// Conceal returns when the compositor has drawn the desktop without the badge.
func (l *waylandBadge) Conceal(ctx context.Context) error {
	return l.send(ctx, waylandBadgeUpdate{conceal: true})
}

func (l *waylandBadge) Reveal() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = l.send(ctx, waylandBadgeUpdate{reveal: true})
}

func (l *waylandBadge) UpdateTask(ctx context.Context, title string) error {
	return l.send(ctx, waylandBadgeUpdate{title: &title})
}

func (l *waylandBadge) CollapsePrompt(ctx context.Context) error {
	return l.send(ctx, waylandBadgeUpdate{collapse: true})
}

func (l *waylandBadge) send(ctx context.Context, u waylandBadgeUpdate) error {
	u.ack = make(chan error, 1)
	limit := time.NewTimer(time.Second)
	defer limit.Stop()
	select {
	case l.changes <- u:
	case <-l.stop:
		return ErrLocalStop
	case <-l.done:
		return ErrUnavailable
	case <-ctx.Done():
		return ctx.Err()
	case <-limit.C:
		return ErrUnavailable
	}
	select {
	case err := <-u.ack:
		return err
	case <-l.done:
		return ErrUnavailable
	}
}
