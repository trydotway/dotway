package tools

import (
	"context"
	"time"

	"dotway.dev/agent/internal/computer"
)

// While an AI works, its input session stays open between two calls, at most
// for the time that the badge waits. GNOME shows its own sign with a Stop
// button in the top bar for exactly that long. Pictures of the same consent come
// out of it too.
const portalSessionWait = computer.IndicatorStandby

type parkedInput struct {
	session computer.InputSession
	owner   computer.ScreenShareOwner
	over    chan struct{}
}

// takeInput returns the waiting session of this owner, if it still lives.
func (v *visionRuntime) takeInput(ctx context.Context, owner computer.ScreenShareOwner) computer.InputSession {
	v.awaitEnded(ctx)
	v.portal.mu.Lock()
	p := v.portal.parked
	v.portal.parked = nil
	v.portal.mu.Unlock()
	if p == nil {
		return nil
	}
	close(p.over)
	if p.owner != owner || signalled(p.session.Ended()) {
		_ = p.session.Close()
		return nil
	}
	return p.session
}

func (v *visionRuntime) parkInput(owner computer.ScreenShareOwner, session computer.InputSession) {
	v.releaseInput()
	p := &parkedInput{session: session, owner: owner, over: make(chan struct{})}
	v.portal.mu.Lock()
	v.portal.parked = p
	v.portal.mu.Unlock()
	go func() {
		timer := time.NewTimer(portalSessionWait)
		defer timer.Stop()
		select {
		case <-p.over:
			return
		case <-timer.C:
		case <-session.Ended():
			<-v.noteEnded(owner)
		}
		v.portal.mu.Lock()
		mine := v.portal.parked == p
		if mine {
			v.portal.parked = nil
		}
		v.portal.mu.Unlock()
		if mine {
			_ = session.Close()
		}
	}()
}

// releaseInput ends the waiting session now: for a question on the badge, where
// no choice counts while a session lives, and for everything that takes the
// permission away.
func (v *visionRuntime) releaseInput() {
	v.portal.mu.Lock()
	p := v.portal.parked
	v.portal.parked = nil
	v.portal.mu.Unlock()
	if p != nil {
		close(p.over)
		_ = p.session.Close()
	}
}

// noteEnded settles what the end of a session means. Until then no other one may
// open: the permission is still there, and the person may just have pressed Stop.
func (v *visionRuntime) noteEnded(owner computer.ScreenShareOwner) <-chan struct{} {
	v.portal.mu.Lock()
	defer v.portal.mu.Unlock()
	if v.portal.ending != nil && !signalled(v.portal.ending) {
		return v.portal.ending
	}
	done := make(chan struct{})
	v.portal.ending = done
	go func() {
		defer close(done)
		v.inputEnded(owner)
	}()
	return done
}

func (v *visionRuntime) awaitEnded(ctx context.Context) {
	v.portal.mu.Lock()
	p, ending := v.portal.parked, (<-chan struct{})(v.portal.ending)
	v.portal.mu.Unlock()
	if p != nil && signalled(p.session.Ended()) {
		ending = v.noteEnded(p.owner)
	}
	if ending == nil {
		return
	}
	select {
	case <-ending:
	case <-ctx.Done():
	}
}

// inputEnded is for a session that Dotway did not end. In the top bar of GNOME
// the person takes the permission back, not only this session. A lock ends it
// too, and then the permission stays.
func (v *visionRuntime) inputEnded(owner computer.ScreenShareOwner) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	time.Sleep(portalLockSettles)
	if v.backend.CheckCaptureSession(computer.WithPortalInput(ctx)) != nil {
		return
	}
	screen := v.of(permitScreen, owner)
	pictures := v.source(permitScreen, screen) == owner // they end with it
	v.forgetPermission(ctx, permitInput, owner)
	v.permission.mu.Lock()
	end := permissionEnd{owner: owner, state: permissionDeclined, err: refusedTopBar, at: time.Now()}
	v.permission.kind[permitInput].last = end
	if pictures {
		end.owner = screen
		v.permission.kind[permitScreen].last = end
	}
	v.permission.mu.Unlock()
	v.notePermission(permitInput, string(permissionDeclined), string(refusedTopBar), "person")
}

// portalLockSettles is the time until a lock that ended the session is visible.
var portalLockSettles = 1200 * time.Millisecond
