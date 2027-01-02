package tools

import (
	"context"
	"errors"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

const standbyDuration = computer.IndicatorStandby

// No request context, screenshots, grants, handler or input state survive
// in the pool. The connection lifetime channel is a cancellation signal.
type presentationKey struct {
	actor      desktopActor
	sessionID  string
	session    <-chan struct{}
	generation uint64
	epoch      uint64
	work       string // the badge of a background window is not the one of the window in front
}

// sameOwner ignores only the MCP session. Some AI hosts open a new session for
// every tool call; the waiting badge still belongs to the same owner on the
// same connection. Reuse starts a new lease epoch and never carries a title.
func (k presentationKey) sameOwner(other presentationKey) bool {
	k.sessionID, other.sessionID = "", ""
	return k == other
}

type parkedIndicator struct {
	key     presentationKey
	display computer.StandbyIndicator
	until   time.Time
	taken   chan struct{}
}

type standbyPool struct {
	mu    sync.Mutex
	epoch uint64
	idle  *parkedIndicator
}

func signalled(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (v *visionRuntime) presentationKey(ctx context.Context) presentationKey {
	meta := engine.ExecutionMetaFromContext(ctx)
	if !meta.ComputerUse || meta.Actor == "" || meta.DeviceID == "" || meta.SessionDone == nil || v.scopes == nil {
		return presentationKey{}
	}
	v.standby.mu.Lock()
	defer v.standby.mu.Unlock()
	return presentationKey{actor: desktopActor{device: meta.DeviceID, actor: meta.Actor}, sessionID: meta.SessionID, session: meta.SessionDone, generation: v.scopes.Generation(), epoch: v.standby.epoch, work: computer.WorkWindow(ctx)}
}

func (v *visionRuntime) currentPresentation(ctx context.Context, k presentationKey, d computer.StandbyIndicator) bool {
	return k.session != nil && !signalled(k.session) && k.epoch == v.standby.epoch && k.generation == v.scopes.Generation() &&
		(v.blocked == nil || !v.blocked()) && d.PresentationCurrent(ctx)
}

// Called with the pool lock held. A late timer can only retire its own slot.
func (v *visionRuntime) retireLocked(p *parkedIndicator) error {
	if p == nil || v.standby.idle != p {
		return nil
	}
	v.standby.idle = nil
	close(p.taken)
	if v.taskContexts != nil {
		v.taskContexts.RetireLease(p.display, "presentation_retired")
	}
	err := p.display.Close()
	if signalled(p.display.Stopped()) {
		if v.localStop != nil {
			v.localStop()
		}
		v.stopAllWatches()
		v.endSessions("the person pressed Stop")
		go v.dropScreenPermission(context.Background()) // it takes locks of its own
		v.standby.epoch++
		return errors.Join(computer.ErrLocalStop, err)
	}
	return err
}

func (v *visionRuntime) revokePresentation() {
	computer.HideAgentPointers()
	v.standby.mu.Lock()
	defer v.standby.mu.Unlock()
	v.standby.epoch++
	_ = v.retireLocked(v.standby.idle)
	if v.taskContexts != nil {
		v.taskContexts.RetireAll("presentation_revoked")
	}
}

func (v *visionRuntime) beginPresentation(ctx context.Context, k presentationKey, mode computer.ControlMode) (computer.ControlLease, error) {
	pool := &v.standby
	pool.mu.Lock()
	defer pool.mu.Unlock()
	meta := engine.ExecutionMeta{Actor: k.actor.actor, DeviceID: k.actor.device, SessionID: k.sessionID}
	title, label := "", taskLabelFrom(ctx)
	if v.taskContexts != nil {
		meta.TaskTitle = engine.ExecutionMetaFromContext(ctx).TaskTitle
		v.taskContexts.Remember(meta)
		title = v.taskContexts.Title(meta)
	}
	if title == "" {
		title = label
	}
	if p := pool.idle; p != nil {
		if k.sameOwner(p.key) && time.Now().Before(p.until) && v.currentPresentation(ctx, k, p.display) {
			if p.display.Present(ctx, mode) == nil {
				v.portal.shown(p.display, false)
				pool.idle = nil
				close(p.taken)
				if v.taskContexts != nil {
					_, _ = v.taskContexts.Activate(ctx, meta, p.display, label)
				}
				return p.display, nil
			}
			// A frame that cannot show the new mode is replaced, never used.
		}
		if err := v.retireLocked(p); err != nil {
			return nil, err
		}
	}
	if k.session != nil && (signalled(k.session) || k.epoch != pool.epoch || k.generation != v.scopes.Generation() || (v.blocked != nil && v.blocked())) {
		return nil, computer.ErrComputerUseDisabled
	}
	lease, err := v.indicator.BeginControl(ctx, computer.ControlIndicatorRequest{Mode: mode, TaskTitle: title, Vietnamese: engine.ExecutionMetaFromContext(ctx).BadgeVietnamese})
	if err == nil {
		v.portal.shown(lease, true)
		if v.taskContexts != nil {
			_, _ = v.taskContexts.Activate(ctx, meta, lease, label)
		}
	}
	return lease, err
}

// Only a successful controlling operation may move the waiting frame to the
// window it left in front. After an observation, a different foreground means
// the local user switched, so the frame retires.
func (v *visionRuntime) parkPresentation(ctx context.Context, k presentationKey, lease computer.ControlLease, mode computer.ControlMode) bool {
	display, ok := lease.(computer.StandbyIndicator)
	if !ok || k.session == nil {
		return false
	}
	pool := &v.standby
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.idle != nil || mode == computer.ControlControlling && !display.Follow(ctx) ||
		!v.currentPresentation(ctx, k, display) || display.Present(ctx, computer.ControlStandby) != nil {
		return false
	}
	p := &parkedIndicator{key: k, display: display, until: time.Now().Add(standbyDuration), taken: make(chan struct{})}
	pool.idle = p
	go v.watchPresentation(p)
	return true
}

func (v *visionRuntime) watchPresentation(p *parkedIndicator) {
	timer := time.NewTimer(time.Until(p.until))
	defer timer.Stop()
	// Check only foreground identity, interactive session, monitor metadata
	// and local policy. No background capture or dispatch.
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.taken:
			return
		case <-p.key.session:
		case <-p.display.Stopped():
		case <-timer.C:
		case <-ticker.C:
			v.standby.mu.Lock()
			if v.standby.idle != p {
				v.standby.mu.Unlock()
				return
			}
			valid := v.currentPresentation(context.Background(), p.key, p.display)
			v.standby.mu.Unlock()
			if valid {
				continue
			}
		}
		v.standby.mu.Lock()
		_ = v.retireLocked(p)
		v.standby.mu.Unlock()
		return
	}
}
