//go:build (linux && !android) || darwin

package computer

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Each native renderer has one owning event loop. Present acknowledges the
// changed pixels, not just a request enqueued to that loop.
type badgeDisplay interface {
	Displays(context.Context) ([]Display, error)
	CheckCaptureSession(context.Context) error
	badgeForeground(context.Context) (Window, error)
}
type badgeUpdate struct {
	mode     ControlMode
	title    *string
	collapse bool // the answered question card goes away
	ack      chan error
}
type nativeBadge struct {
	vietnamese          *atomic.Bool
	prompt              *PromptDecision
	ownQuestion         bool        // asked by Dotway itself, see AskOwnQuestion
	failed              atomic.Bool // the renderer ended without the person's doing
	desktop             badgeDisplay
	target              Window
	displays            []Display
	changes             chan badgeUpdate
	taskTitle           string
	stop, quit, done    chan struct{}
	stopOnce, closeOnce sync.Once
}

func badgeTarget(ctx context.Context, d badgeDisplay) (Window, []Display, error) {
	if e := d.CheckCaptureSession(ctx); e != nil {
		return Window{}, nil, e
	}
	w, e := d.badgeForeground(ctx)
	if e != nil {
		return Window{}, nil, e
	}
	all, e := d.Displays(ctx)
	if e != nil {
		return Window{}, nil, e
	}
	var monitors []Display
	for _, item := range all {
		if badgeBounds(item.Bounds).Overlaps(badgeBounds(w.Bounds)) {
			monitors = append(monitors, item)
		}
	}
	if len(monitors) == 0 {
		return Window{}, nil, ErrUnavailable
	}
	w.Title = ""
	return w, monitors, nil
}
func beginBadge(ctx context.Context, d badgeDisplay, req ControlIndicatorRequest, loop func(*nativeBadge, ControlMode, chan<- error) error) (ControlLease, error) {
	if (req.Prompt != nil && !nativeBadgeQuestions) || (req.Mode != ControlControlling && req.Mode != ControlObserving) {
		return nil, ErrUnavailable
	}
	w, ds, e := badgeTarget(ctx, d)
	if e != nil {
		return nil, e
	}
	l, e := startBadge(ctx, newNativeBadge(d, w, ds, req), req.Mode, loop)
	if e != nil {
		return nil, e
	}
	return l, nil
}
func newNativeBadge(d badgeDisplay, target Window, displays []Display, req ControlIndicatorRequest) *nativeBadge {
	return &nativeBadge{desktop: d, target: target, displays: displays, prompt: req.Prompt, changes: make(chan badgeUpdate), taskTitle: req.TaskTitle, vietnamese: req.Vietnamese, stop: make(chan struct{}), quit: make(chan struct{}), done: make(chan struct{})}
}
func startBadge(ctx context.Context, l *nativeBadge, mode ControlMode, loop func(*nativeBadge, ControlMode, chan<- error) error) (*nativeBadge, error) {
	ready := make(chan error, 1)
	go func() {
		defer close(l.done)
		if err := loop(l, mode, ready); err != nil {
			// The renderer also ends after its Stop button was pressed.
			select {
			case <-l.stop:
			default:
				l.failed.Store(true)
			}
			l.fence()
			select {
			case ready <- err:
			default:
			}
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			_ = l.Close()
			return nil, err
		}
		return l, nil
	case <-ctx.Done():
		_ = l.Close()
		return nil, ctx.Err()
	}
}
func (l *nativeBadge) fence()                   { l.stopOnce.Do(func() { close(l.stop) }) }
func (l *nativeBadge) Stopped() <-chan struct{} { return l.stop }

// Failed is true when the badge was lost without a press on Stop.
func (l *nativeBadge) Failed() bool { return l.failed.Load() }
func (l *nativeBadge) Close() error {
	l.closeOnce.Do(func() { close(l.quit) })
	select {
	case <-l.done:
		return nil
	case <-time.After(2 * time.Second):
		return errors.New("Dotway badge cleanup timed out")
	}
}
func (l *nativeBadge) check(ctx context.Context, follow bool) bool {
	select {
	case <-l.stop:
		return false
	case <-l.done:
		return false
	case <-l.quit:
		return false
	default:
	}
	w, monitors, err := badgeTarget(ctx, l.desktop)
	if err != nil || !slices.Equal(monitors, l.displays) || !sameIndicatorScope(w, w) {
		return false
	}
	if follow {
		l.target = w
	}
	return sameIndicatorScope(l.target, w)
}
func (l *nativeBadge) PresentationCurrent(ctx context.Context) bool { return l.check(ctx, false) }
func (l *nativeBadge) Follow(ctx context.Context) bool              { return l.check(ctx, true) }
func (l *nativeBadge) sendUpdate(ctx context.Context, mode ControlMode, title *string) error {
	if mode != "" && mode != ControlStandby && mode != ControlControlling && mode != ControlObserving {
		return ErrUnavailable
	}
	return l.send(ctx, badgeUpdate{mode: mode, title: title})
}
func (l *nativeBadge) send(ctx context.Context, u badgeUpdate) error {
	u.ack = make(chan error, 1)
	t := time.NewTimer(time.Second)
	defer t.Stop()
	select {
	case l.changes <- u:
	case <-l.stop:
		return ErrLocalStop
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
		return ErrUnavailable
	case <-t.C:
		return ErrUnavailable
	}
	select {
	case err := <-u.ack:
		return err
	case <-l.stop:
		return ErrLocalStop
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
		return ErrUnavailable
	case <-t.C:
		return ErrUnavailable
	}
}

func (l *nativeBadge) Present(ctx context.Context, mode ControlMode) error {
	return l.sendUpdate(ctx, mode, nil)
}

func (l *nativeBadge) UpdateTask(ctx context.Context, title string) error {
	return l.sendUpdate(ctx, "", &title)
}

var _ StandbyIndicator = (*nativeBadge)(nil)
var _ TaskAwareLease = (*nativeBadge)(nil)
