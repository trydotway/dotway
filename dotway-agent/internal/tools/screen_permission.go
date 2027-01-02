package tools

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
)

// On desktops where the operating system asks the person which screen may be
// seen (GNOME on Wayland), the first picture leads through a badge: it says
// what is asked, the person presses Allow there, and the dialog of the system
// opens. Only that dialog gives the consent. GNOME can remember it; then later
// pictures ask nobody, until Stop, a revoked grant or another screen.
//
// One dialog of GNOME, Remote Desktop, shares the display and lets the person turn
// mouse and keyboard on. So who has allowed nothing yet is asked for both at once.
// The badge offers pictures only as well, and a switch left off in the dialog is an
// answer, not a mistake to go around.
const (
	permissionDialogLimit = 2 * time.Minute  // the dialog waits for the person
	permissionHoldLimit   = 30 * time.Second // a fresh consent waits for its picture
	permissionQuietTime   = time.Minute      // no new card after a refusal
	permissionRetries     = 2                // how often the badge offers the dialog again when a switch in it was off
)

var (
	permissionCardLimit  = 2 * time.Minute         // the badge waits for Allow
	permissionCallWait   = 20 * time.Second        // one tool call waits for the answer
	permissionResultTime = 2500 * time.Millisecond // how long the badge shows the result
)

type permissionState string

// permissionRefusal is where the person said no.
type permissionRefusal string

const (
	refusedLater   permissionRefusal = "not_now"
	refusedBadge   permissionRefusal = "badge_closed"
	refusedDialog  permissionRefusal = "system_dialog_cancelled"
	refusedWaiting permissionRefusal = "badge_closed_during_system_dialog"
	refusedControl permissionRefusal = "system_dialog_without_interaction"
	refusedDisplay permissionRefusal = "system_dialog_without_display"
	refusedInput   permissionRefusal = "pictures_only"
	refusedTopBar  permissionRefusal = "stopped_in_the_top_bar"
)

func (r permissionRefusal) Error() string {
	switch r {
	case refusedLater:
		return "the person at this device chose Not now on the badge"
	case refusedBadge:
		return "the person at this device closed the badge"
	case refusedDialog:
		return "the person at this device cancelled the dialog of the desktop"
	case refusedWaiting:
		return "the person at this device closed the badge while the dialog of the desktop was open"
	case refusedControl:
		return "the person at this device pressed Share, but left Allow Remote Interaction off"
	case refusedDisplay:
		return "the person at this device pressed Share, but chose no display"
	case refusedInput:
		return "the person at this device allowed pictures only, no mouse and no keyboard"
	case refusedTopBar:
		return "the person at this device stopped the control in the top bar of GNOME"
	}
	return "the person at this device said no"
}

const (
	permissionAsking    permissionState = "asking_on_the_badge"
	permissionDialog    permissionState = "waiting_in_the_system_dialog"
	permissionGranted   permissionState = "granted"
	permissionDeclined  permissionState = "declined"
	permissionExpired   permissionState = "expired"
	permissionCancelled permissionState = "cancelled"
	permissionStopped   permissionState = "stopped"
	permissionFailed    permissionState = "failed"
)

// permissionKind is what the person is asked for. Each kind has a dialog, a
// remembered consent and an answer of its own. Only the one for input can carry
// another: its dialog shares the display, see computer.InputGrant.
type permissionKind int

const (
	permitScreen permissionKind = iota // pictures of one display
	permitWindow                       // pictures of one window
	permitInput                        // mouse, keyboard or both on one display
	permissionKinds
)

func (k permissionKind) code() string {
	return [...]string{"SCREEN_PERMISSION", "WINDOW_PERMISSION", "INPUT_PERMISSION"}[k]
}

func (k permissionKind) file() string {
	return [...]string{"screen-share.json", "window-share.json", "input-share.json"}[k]
}

// tool is what an AI calls to go on, and ask what the person can type.
func (k permissionKind) tool() string {
	return [...]string{"screen_capture", "desktop_use", "desktop_use"}[k]
}

func (k permissionKind) ask() string {
	return [...]string{"dotway computer-use screen ask", "", "dotway computer-use input ask"}[k]
}

func (k permissionKind) nothing() string {
	if k == permitInput {
		return "Nothing was clicked or typed"
	}
	return "No picture was taken"
}

func (k permissionKind) again() error {
	if k == permitInput {
		return computer.ErrInputShareAgain
	}
	return computer.ErrScreenShareAgain
}

type screenPermission struct {
	mu   sync.Mutex
	flow *permissionFlow // at most one, of any kind
	kind [permissionKinds]permissionBook
}

type permissionBook struct {
	last permissionEnd

	held      computer.HeldScreenShare
	heldOwner computer.ScreenShareOwner
	heldTimer *time.Timer
}

type permissionEnd struct {
	owner computer.ScreenShareOwner
	state permissionState
	err   error
	at    time.Time
}

type permissionFlow struct {
	kind    permissionKind
	both    bool                  // asked for pictures and input together; kind is what the person chose of it
	shared  bool                  // in the dialog for both the person shared the display and left the input off
	devices computer.InputDevices // what the person chose on the badge, for input
	owner   computer.ScreenShareOwner
	by      string // what led to the request: "ai", "person" or "first_connection"
	state   permissionState
	err     error
	ended   chan struct{} // the answer is known
	cancel  context.CancelFunc
}

func (v *visionRuntime) screenShareOwner(ctx context.Context, kind permissionKind) (computer.ScreenShareOwner, error) {
	meta := engine.ExecutionMetaFromContext(ctx)
	if meta.Actor == "" || meta.DeviceID == "" || meta.SessionID == "" {
		return computer.ScreenShareOwner{}, errors.New("verified device, actor and session required")
	}
	return v.shareOwner(kind, meta.DeviceID, ownerBinding(meta.Actor, meta.DeviceID)), nil
}

// permitted reports the remembered consent of exactly this owner.
func (v *visionRuntime) permitted(kind permissionKind, owner computer.ScreenShareOwner) (computer.InputGrant, bool) {
	if kind == permitInput {
		grant, ok := v.inputConsent(owner)
		return grant, ok && grant.Devices != 0
	}
	if since, ok := v.shares.RememberedScreenShare(owner); ok || kind != permitScreen {
		return computer.InputGrant{Since: since, Pictures: true}, ok
	}
	grant, ok := v.inputConsent(v.of(permitInput, owner))
	return grant, ok && grant.Pictures
}

func (v *visionRuntime) inputConsent(owner computer.ScreenShareOwner) (computer.InputGrant, bool) {
	if v.inputs == nil {
		return computer.InputGrant{}, false
	}
	return v.inputs.RememberedInputShare(owner)
}

// of is the same person with another permission.
func (v *visionRuntime) of(kind permissionKind, owner computer.ScreenShareOwner) computer.ScreenShareOwner {
	return v.shareOwner(kind, owner.Device, owner.Actor)
}

// source is whose consent the work uses. Pictures can come with the one for input.
func (v *visionRuntime) source(kind permissionKind, owner computer.ScreenShareOwner) computer.ScreenShareOwner {
	if kind != permitScreen || v.inputs == nil {
		return owner
	}
	if _, own := v.shares.RememberedScreenShare(owner); own {
		return owner
	}
	input := v.of(permitInput, owner)
	if grant, ok := v.inputConsent(input); ok && grant.Pictures {
		return input
	}
	return owner
}

// asksTogether: this Agent offers mouse and keyboard here, and the person has
// allowed neither pictures nor input yet.
func (v *visionRuntime) asksTogether(ctx context.Context, kind permissionKind, owner computer.ScreenShareOwner) bool {
	if kind == permitWindow || v.inputs == nil || !v.inputs.InputShareRoute(computer.WithPortalInput(ctx)) {
		return false
	}
	_, sees := v.permitted(permitScreen, v.of(permitScreen, owner))
	_, acts := v.permitted(permitInput, v.of(permitInput, owner))
	return !sees && !acts
}

// serves: the answer to this request is one for that permission too.
func (f *permissionFlow) serves(kind permissionKind, owner computer.ScreenShareOwner) bool {
	if !f.both {
		return f.owner == owner
	}
	same := f.owner
	same.File, same.Window = owner.File, owner.Window
	return kind != permitWindow && same == owner
}

// covers is the same for what the person has chosen by now.
func (f *permissionFlow) covers(kind permissionKind) bool {
	return f.kind == kind || f.both && f.kind == permitInput && kind == permitScreen
}

// openSystemDialog waits for the person in the dialog of the desktop.
func (v *visionRuntime) openSystemDialog(ctx context.Context, flow *permissionFlow) (computer.HeldScreenShare, error) {
	if flow.kind != permitInput {
		return v.shares.AskScreenShare(computer.WithPortalDisplayObservation(ctx), flow.owner)
	}
	held, err := v.inputs.AskInputShare(ctx, flow.owner, flow.devices)
	if err != nil {
		return nil, err
	}
	return held, nil
}

// notePermission keeps the course of a request in the local audit log, without
// token, title or picture.
func (v *visionRuntime) notePermission(kind permissionKind, outcome, how, by string) {
	if v.permissionLog == nil {
		return
	}
	details := map[string]any{"by": by}
	if kind != permitScreen {
		details["permission"] = [...]string{"screen", "window", "input"}[kind]
	}
	if how != "" {
		details["how"] = how
	}
	v.permissionLog(outcome, details)
}

func auditScreenPermission(outcome string, details map[string]any) {
	if manager, err := policy.Global(); err == nil {
		manager.Audit("desktop.screen_permission", outcome, details)
	}
}

// withScreenPermission runs one whole-screen picture with the consent of the
// person, and asks for it when there is none.
func (v *visionRuntime) withScreenPermission(ctx context.Context, picture func(context.Context) (any, error)) (any, error) {
	if v.shares == nil || !v.shares.ScreenShareRoute(ctx) {
		return picture(ctx)
	}
	return v.withPermission(ctx, permitScreen, 0, func(ctx context.Context, owner computer.ScreenShareOwner, held computer.HeldScreenShare) (any, error) {
		return picture(computer.WithScreenShare(ctx, owner, held))
	})
}

type consentedWork func(context.Context, computer.ScreenShareOwner, computer.HeldScreenShare) (any, error)

// withPermission runs work with the consent of the person, and asks for it when
// there is none. held is a consent just given; without it the remembered one is
// to be used.
func (v *visionRuntime) withPermission(ctx context.Context, kind permissionKind, devices computer.InputDevices, work consentedWork) (any, error) {
	v.awaitEnded(ctx)
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	owner, err := v.screenShareOwner(ctx, kind)
	if err != nil {
		return nil, err
	}
	wait := time.NewTimer(permissionCallWait)
	defer wait.Stop()
	for attempt := 0; ; attempt++ {
		held, err := v.screenConsent(ctx, kind, owner, devices, wait.C)
		if err != nil {
			return nil, err
		}
		result, err := work(ctx, v.source(kind, owner), held)
		if held != nil {
			_ = held.Close()
		}
		if attempt == 0 && errors.Is(err, kind.again()) {
			continue // GNOME no longer accepts the remembered consent
		}
		return result, err
	}
}

// inputAllowed checks the kinds of input one by one: a person who allowed the
// mouse did not allow the keyboard.
func inputAllowed(got, want computer.InputDevices) error {
	if got.Has(want) {
		return nil
	}
	return fmt.Errorf("%w: INPUT_PERMISSION_PARTIAL: the person allowed %s only. Nothing was clicked or typed. If they want more, they choose it in Dotway under Settings > Permissions or with dotway computer-use input ask",
		computer.ErrConsentRequired, strings.Join(got.Names(), " and "))
}

// screenConsent returns the consent just given, or nil if a remembered one is
// to be used, or an error that says where the request stands.
func (v *visionRuntime) screenConsent(ctx context.Context, kind permissionKind, owner computer.ScreenShareOwner, devices computer.InputDevices, wait <-chan time.Time) (computer.HeldScreenShare, error) {
	p := &v.permission
	p.mu.Lock()
	book := &p.kind[kind]
	if held := v.takeConsentLocked(kind, owner); held != nil {
		p.mu.Unlock()
		if given, ok := held.(computer.HeldInputShare); ok && kind == permitInput {
			if err := inputAllowed(given.Grant().Devices, devices); err != nil {
				_ = held.Close()
				return nil, err
			}
		}
		return held, nil
	}
	flow := p.flow
	if flow == nil {
		if grant, ok := v.permitted(kind, owner); ok {
			p.mu.Unlock()
			if kind == permitInput {
				return nil, inputAllowed(grant.Devices, devices)
			}
			return nil, nil
		}
		if book.last.owner == owner && book.last.state == permissionDeclined {
			if left := permissionQuietTime - time.Since(book.last.at); left > 0 {
				err := permissionPause(kind, book.last.err, left)
				p.mu.Unlock()
				return nil, err
			}
		}
		ask, both := kind, v.asksTogether(ctx, kind, owner)
		if both {
			ask = permitInput
		}
		var err error
		if flow, err = v.beginPermissionLocked(ctx, ask, v.of(ask, owner), both, "ai"); err != nil {
			p.mu.Unlock()
			return nil, err
		}
	}
	p.mu.Unlock()
	if !flow.serves(kind, owner) {
		return nil, permissionError(flow.kind, permissionAsking, nil)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-wait:
		p.mu.Lock()
		defer p.mu.Unlock()
		return nil, permissionError(kind, flow.state, flow.err)
	case <-flow.ended:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if flow.state != permissionGranted {
		return nil, permissionError(kind, flow.state, flow.err)
	}
	if held := v.takeConsentLocked(kind, owner); held != nil {
		if given, ok := held.(computer.HeldInputShare); ok && kind == permitInput {
			if err := inputAllowed(given.Grant().Devices, devices); err != nil {
				_ = held.Close()
				return nil, err
			}
		}
		return held, nil
	}
	if grant, ok := v.permitted(kind, owner); ok && (kind == permitInput || flow.both) {
		if kind == permitInput {
			return nil, inputAllowed(grant.Devices, devices)
		}
		return nil, nil
	}
	if last := book.last; kind == permitInput && last.owner == owner && last.state == permissionDeclined {
		return nil, permissionError(kind, last.state, last.err) // pictures only
	}
	return nil, kind.again()
}

// takeConsentLocked returns a consent that the person has just given and GNOME does
// not remember. One for input is good for the pictures of the same call as well.
func (v *visionRuntime) takeConsentLocked(kind permissionKind, owner computer.ScreenShareOwner) computer.HeldScreenShare {
	p := &v.permission
	if held := p.kind[kind].takeLocked(owner); held != nil || kind != permitScreen {
		return held
	}
	input := &p.kind[permitInput]
	if given, ok := input.held.(computer.HeldInputShare); !ok || !given.Grant().Pictures {
		return nil
	}
	return input.takeLocked(v.of(permitInput, owner))
}

func (p *permissionBook) takeLocked(owner computer.ScreenShareOwner) computer.HeldScreenShare {
	held := p.held
	if held == nil {
		return nil
	}
	p.held = nil
	p.heldTimer.Stop()
	if p.heldOwner != owner {
		_ = held.Close()
		return nil
	}
	return held
}

func permissionError(kind permissionKind, state permissionState, cause error) error {
	switch state {
	case permissionAsking, permissionDialog:
		return fmt.Errorf("%w: %s_PENDING: the person at this device is being asked (%s). Nothing is allowed yet. Call %s again after they have answered; do not ask in another way", computer.ErrConsentRequired, kind.code(), state, kind.tool())
	case permissionDeclined:
		if cause == nil {
			cause = permissionRefusal("")
		}
		return fmt.Errorf("%w: %s_DECLINED: %w. %s. Ask again only if they want it", computer.ErrConsentRequired, kind.code(), cause, kind.nothing())
	case permissionExpired:
		return fmt.Errorf("%w: %s_EXPIRED: nobody answered at the device", computer.ErrConsentRequired, kind.code())
	case permissionStopped:
		return computer.ErrLocalStop
	case permissionCancelled:
		return fmt.Errorf("%w: %s_CANCELLED: the request ended before an answer", computer.ErrConsentRequired, kind.code())
	}
	return errors.Join(fmt.Errorf("%w: %s_FAILED: the system dialog gave no permission", computer.ErrConsentRequired, kind.code()), cause)
}

// permissionPause is the answer right after a refusal. An AI must not ask again
// and again; the person can go on at once, see askByPerson.
func permissionPause(kind permissionKind, cause error, left time.Duration) error {
	if cause == nil {
		cause = permissionRefusal("")
	}
	at := ""
	if kind.ask() != "" {
		at = ", or they allow it at once in Dotway under Settings > Permissions or with " + kind.ask()
	}
	return fmt.Errorf("%w: %s_DECLINED: %w. %s. Do not ask again on your own. If the person wants it after all: you can call %s again in %d seconds%s",
		computer.ErrConsentRequired, kind.code(), cause, kind.nothing(), kind.tool(), int((left+time.Second-1)/time.Second), at)
}

// permissionPending reports a request that is on the screen now. No other
// desktop tool may work then.
func (v *visionRuntime) permissionPending() bool {
	v.permission.mu.Lock()
	defer v.permission.mu.Unlock()
	return v.permission.flow != nil && !signalled(v.permission.flow.ended)
}

func (v *visionRuntime) beginPermissionLocked(ctx context.Context, kind permissionKind, owner computer.ScreenShareOwner, both bool, by string) (*permissionFlow, error) {
	if v.indicator == nil {
		return nil, computer.ErrUnavailable
	}
	// While an input session lives, no click on the badge counts.
	v.permission.kind[permitInput].releaseLocked()
	v.releaseInput()
	meta := engine.ExecutionMetaFromContext(ctx)
	vietnamese := meta.BadgeVietnamese != nil && meta.BadgeVietnamese.Load()
	v.revokePresentation()
	if kind == permitInput {
		ctx = computer.WithPortalInput(ctx)
	}
	first, err := computer.NewPromptDecision(permissionCard(kind, both, vietnamese), time.Now().Add(permissionCardLimit))
	if err != nil {
		return nil, err
	}
	// The request outlives the tool call; the end of the AI's session ends it.
	work, cancel := context.WithTimeout(computer.WithLocalQuestion(context.WithoutCancel(ctx)), (1+permissionRetries)*(permissionCardLimit+permissionDialogLimit)+10*time.Second)
	lease, err := v.indicator.BeginControl(work, computer.ControlIndicatorRequest{Mode: computer.ControlStandby, Vietnamese: meta.BadgeVietnamese, Prompt: first})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("the permission badge is unavailable: %w", err)
	}
	cards, ok := lease.(computer.PromptCardLease)
	if !ok {
		cancel()
		_ = lease.Close()
		return nil, computer.ErrUnavailable
	}
	v.badgeOpened()
	flow := &permissionFlow{kind: kind, both: both, devices: computer.InputPointer | computer.InputKeyboard, owner: owner, by: by, state: permissionAsking, ended: make(chan struct{}), cancel: cancel}
	v.permission.flow = flow
	v.notePermission(kind, "asked", "badge", by)
	go v.runPermission(work, flow, cards, first, vietnamese, meta.SessionDone)
	return flow, nil
}

func (v *visionRuntime) runPermission(ctx context.Context, flow *permissionFlow, lease computer.PromptCardLease, first *computer.PromptDecision, vietnamese bool, sessionDone <-chan struct{}) {
	defer flow.cancel()
	state, cause := v.awaitPermissionCard(ctx, flow, lease, first, sessionDone)
	var held computer.HeldScreenShare
	for try := 0; state == permissionDialog; try++ {
		v.setPermission(flow, permissionDialog)
		v.notePermission(flow.kind, "asked", "system_dialog", flow.by)
		held, state, cause = v.awaitSystemDialog(ctx, flow, lease, vietnamese, sessionDone)
		if cause != refusedControl && cause != refusedDisplay || try == permissionRetries && !flow.shared {
			break
		}
		// Share with the switch off is easily a slip: GNOME starts with it off
		// and says nothing. The person decides whether the dialog opens again, or
		// whether pictures are all that they want to allow.
		v.setPermission(flow, permissionAsking)
		how := refusedControl
		if cause == refusedDisplay {
			how = refusedDisplay
		}
		v.notePermission(flow.kind, "asked", "badge_after_"+string(how), flow.by)
		again, err := computer.NewPromptDecision(permissionSwitchCard(how == refusedDisplay, flow.shared, try < permissionRetries, vietnamese), time.Now().Add(permissionCardLimit))
		if err == nil {
			err = lease.ShowCard(ctx, again, false)
		}
		if err != nil {
			log.Printf("state=permission_card_not_shown card=%q reason=%q", how, err)
			break
		}
		state, cause = v.awaitPermissionCard(ctx, flow, lease, again, sessionDone)
	}
	remembered := held != nil && held.Remembered()
	if flow.shared {
		remembered = state == permissionGranted
		if remembered {
			if err := v.keepPictures(ctx, flow); err != nil {
				state, cause = permissionFailed, err
			}
		}
		if state != permissionGranted {
			v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
		}
	}
	if state == permissionStopped {
		v.stopLocally() // the fence comes before the answer
	}
	if state != permissionGranted {
		v.endPermission(flow, state, cause, nil) // the caller need not wait for the card
	}
	if state != permissionStopped && state != permissionCancelled {
		v.showPermissionResult(ctx, lease, permissionResult(flow.kind, flow.both, flow.devices, state, remembered, vietnamese), sessionDone)
	}
	stopped := signalled(lease.Stopped())
	_ = lease.Close()
	stopped = stopped || signalled(lease.Stopped())
	if stopped && state != permissionStopped {
		if held != nil {
			_ = held.Close()
			held = nil
		}
		v.stopLocally()
		state = permissionStopped
	}
	if state == permissionGranted {
		if v.permissionOver(ctx, lease, sessionDone) != "" {
			if held != nil {
				_ = held.Close()
			}
			v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
			held, state = nil, permissionCancelled
		}
		v.endPermission(flow, state, nil, held)
	}
	v.permission.mu.Lock()
	if stopped && !signalled(flow.ended) {
		flow.state = permissionStopped
		close(flow.ended)
	}
	if v.permission.flow == flow {
		v.permission.flow = nil
	}
	v.permission.mu.Unlock()
}

// keepPictures: the person wants pictures only. What the dialog for both gave
// becomes the permission for pictures, so that they can allow the input later
// without losing it.
func (v *visionRuntime) keepPictures(ctx context.Context, flow *permissionFlow) error {
	screen := v.of(permitScreen, flow.owner)
	if err := v.inputs.PicturesOnly(ctx, flow.owner, screen); err != nil {
		return err
	}
	v.permission.mu.Lock()
	flow.kind, flow.owner = permitScreen, screen
	v.permission.mu.Unlock()
	return nil
}

func (v *visionRuntime) setPermission(flow *permissionFlow, state permissionState) {
	v.permission.mu.Lock()
	flow.state = state
	v.permission.mu.Unlock()
}

func (v *visionRuntime) endPermission(flow *permissionFlow, state permissionState, cause error, held computer.HeldScreenShare) {
	p := &v.permission
	p.mu.Lock()
	defer p.mu.Unlock()
	book := &p.kind[flow.kind]
	flow.state, flow.err = state, cause
	book.last = permissionEnd{owner: flow.owner, state: state, err: cause, at: time.Now()}
	if flow.both {
		// The answer was one for the other permission too.
		other, end := permitScreen, book.last
		if flow.kind == permitScreen {
			if other = permitInput; state == permissionGranted {
				end.state, end.err = permissionDeclined, refusedInput
			}
		}
		end.owner = v.of(other, flow.owner)
		p.kind[other].last = end
	}
	how := ""
	if refusal, ok := cause.(permissionRefusal); ok {
		how = string(refusal)
	} else if held != nil && !held.Remembered() {
		how = "one_picture"
	}
	v.notePermission(flow.kind, string(state), how, flow.by)
	if held != nil && flow.kind == permitInput && held.Remembered() {
		// No open input session without work: the next batch opens its own.
		_ = held.Close()
		held = nil
	}
	if held != nil {
		book.held, book.heldOwner = held, flow.owner
		book.heldTimer = time.AfterFunc(permissionHoldLimit, func() {
			p.mu.Lock()
			unused := book.held == held
			if unused {
				book.held = nil
			}
			p.mu.Unlock()
			if unused {
				_ = held.Close()
			}
		})
	}
	if v.permission.flow == flow && state == permissionGranted {
		v.permission.flow = nil
	}
	close(flow.ended)
}

// permissionOver names the reason why the request may not go on.
func (v *visionRuntime) permissionOver(ctx context.Context, lease computer.ControlLease, sessionDone <-chan struct{}) permissionState {
	switch {
	case signalled(lease.Stopped()):
		return permissionStopped
	case v.computerUseBlocked() || signalled(sessionDone):
		return permissionCancelled
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return permissionExpired
	case ctx.Err() != nil || v.backend.CheckCaptureSession(ctx) != nil: // locked
		return permissionCancelled
	}
	return ""
}

func (v *visionRuntime) awaitPermissionCard(ctx context.Context, flow *permissionFlow, lease computer.ControlLease, card *computer.PromptDecision, sessionDone <-chan struct{}) (permissionState, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-card.Done():
			result, _ := card.Result()
			if over := v.permissionOver(ctx, lease, sessionDone); over != "" {
				return over, nil
			}
			switch {
			case result.Status == computer.PromptSelected && result.OptionID == "allow":
				return permissionDialog, nil
			case result.Status == computer.PromptSelected && result.OptionID == "mouse":
				v.permission.mu.Lock()
				flow.devices = computer.InputPointer
				v.permission.mu.Unlock()
				return permissionDialog, nil
			case result.Status == computer.PromptSelected && result.OptionID == "view":
				if flow.shared {
					return permissionGranted, nil // the dialog gave it already
				}
				v.permission.mu.Lock()
				flow.owner, flow.kind = v.of(permitScreen, flow.owner), permitScreen
				v.permission.mu.Unlock()
				return permissionDialog, nil
			case result.Status == computer.PromptSelected:
				return permissionDeclined, refusedLater
			case result.Status == computer.PromptDeclined:
				return permissionDeclined, refusedBadge
			case result.Status == computer.PromptExpired:
				return permissionExpired, nil
			}
			return permissionCancelled, nil
		case <-lease.Stopped():
			return permissionStopped, nil
		case <-ticker.C:
			card.Expire()
			if over := v.permissionOver(ctx, lease, sessionDone); over != "" {
				card.Cancel()
				return over, nil
			}
		}
	}
}

func (v *visionRuntime) awaitSystemDialog(ctx context.Context, flow *permissionFlow, lease computer.PromptCardLease, vietnamese bool, sessionDone <-chan struct{}) (computer.HeldScreenShare, permissionState, error) {
	if flow.shared { // a new dialog replaces what the last one gave
		v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
		v.permission.mu.Lock()
		flow.shared = false
		v.permission.mu.Unlock()
	}
	waiting, err := computer.NewPromptDecision(permissionWaiting(flow.kind, flow.devices, vietnamese), time.Now().Add(permissionDialogLimit))
	if err != nil {
		return nil, permissionFailed, err
	}
	if err := lease.ShowCard(ctx, waiting, true); err != nil {
		if over := v.permissionOver(ctx, lease, sessionDone); over != "" {
			return nil, over, nil
		}
		return nil, permissionFailed, err
	}
	defer waiting.Cancel() // the badge replaces no open card, so the next one needs this one over
	dialog, cancel := context.WithTimeout(ctx, permissionDialogLimit)
	defer cancel()
	type answer struct {
		held computer.HeldScreenShare
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		held, err := v.openSystemDialog(dialog, flow)
		answers <- answer{held, err}
	}()
	// Every end closes the dialog and waits for that, so that no consent can
	// arrive later without an owner.
	end := func(state permissionState, cause error) (computer.HeldScreenShare, permissionState, error) {
		cancel()
		if late := <-answers; late.held != nil {
			_ = late.held.Close()
			v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
		}
		return nil, state, cause
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case got := <-answers:
			switch {
			case got.err == nil && got.held != nil:
				if over := v.permissionOver(ctx, lease, sessionDone); over != "" {
					_ = got.held.Close()
					v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
					return nil, over, nil
				}
				if given, ok := got.held.(computer.HeldInputShare); ok && given.Grant().Devices == 0 {
					// No choice on the badge counts while this session is open.
					shared := flow.both && given.Remembered()
					_ = given.Close()
					if !shared {
						v.forgetPermission(context.WithoutCancel(ctx), flow.kind, flow.owner)
					}
					v.permission.mu.Lock()
					flow.shared = shared
					v.permission.mu.Unlock()
					return nil, permissionDeclined, refusedControl
				}
				return got.held, permissionGranted, nil
			case errors.Is(got.err, context.DeadlineExceeded):
				return nil, permissionExpired, nil
			case errors.Is(got.err, computer.ErrInteractionOff):
				return nil, permissionDeclined, refusedControl
			case errors.Is(got.err, computer.ErrNoDisplayChosen):
				return nil, permissionDeclined, refusedDisplay
			case errors.Is(got.err, computer.ErrConsentRequired):
				return nil, permissionDeclined, refusedDialog
			case errors.Is(got.err, computer.ErrProtectedSurface):
				return nil, permissionCancelled, nil
			}
			return nil, permissionFailed, got.err
		case <-waiting.Done(): // X on the waiting card
			return end(permissionDeclined, refusedWaiting)
		case <-lease.Stopped():
			return end(permissionStopped, nil)
		case <-ticker.C:
			if over := v.permissionOver(ctx, lease, sessionDone); over != "" {
				return end(over, nil)
			}
		}
	}
}

func (v *visionRuntime) showPermissionResult(ctx context.Context, lease computer.PromptCardLease, card computer.BadgePrompt, sessionDone <-chan struct{}) {
	decision, err := computer.NewPromptDecision(card, time.Now().Add(time.Minute))
	if err == nil {
		err = lease.ShowCard(ctx, decision, false)
	}
	if err != nil {
		log.Printf("state=permission_card_not_shown card=result reason=%q", err)
		return
	}
	timer := time.NewTimer(permissionResultTime)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-decision.Done():
	case <-lease.Stopped():
	case <-sessionDone:
	}
}

// dropScreenPermission ends a request and every consent at once: after Stop, or
// when the owner turned Computer Use off.
func (v *visionRuntime) dropScreenPermission(ctx context.Context) {
	if v.shares == nil {
		return
	}
	for kind := range permissionKinds {
		v.dropPermission(ctx, kind)
	}
	v.forgetPortalView()
}

func (v *visionRuntime) dropPermission(ctx context.Context, kind permissionKind) {
	if kind == permitInput {
		v.releaseInput()
	}
	p := &v.permission
	p.mu.Lock()
	p.kind[kind].releaseLocked()
	p.kind[kind].last = permissionEnd{}
	p.mu.Unlock()
	v.forgetPermission(ctx, kind, v.shareOwner(kind, "", ""))
}

// releaseLocked closes a consent that nobody has used.
func (b *permissionBook) releaseLocked() {
	if b.held == nil {
		return
	}
	b.heldTimer.Stop()
	_ = b.held.Close()
	b.held = nil
}

func (v *visionRuntime) forgetPermission(ctx context.Context, kind permissionKind, owner computer.ScreenShareOwner) {
	switch {
	case kind == permitInput && v.inputs != nil:
		_ = v.inputs.ForgetInputShare(ctx, owner)
	case kind != permitInput && v.shares != nil:
		_ = v.shares.ForgetScreenShare(ctx, owner)
	}
}

// screenPermissionStatus is what the AI may know: never the token.
func (v *visionRuntime) screenPermissionStatus(ctx context.Context) map[string]any {
	if v.shares == nil || !v.shares.ScreenShareRoute(computer.WithPortalDisplayObservation(ctx)) {
		return nil
	}
	return v.permissionStatus(ctx, permitScreen, map[string]any{"scope": "pictures of the one display the person chooses, or a part of it",
		"asks": "screen_capture shows a request on the device when it is needed"})
}

// inputPermissionStatus is apart from the screen: the person can allow pictures
// without it.
func (v *visionRuntime) inputPermissionStatus(ctx context.Context) map[string]any {
	if v.inputs == nil || !v.inputs.InputShareRoute(computer.WithPortalInput(ctx)) {
		return nil
	}
	return v.permissionStatus(ctx, permitInput, map[string]any{"scope": "mouse and keyboard, each if the person allows it, on the one display the person chooses",
		"asks": "desktop_use shows a request on the device when it is needed"})
}

func (v *visionRuntime) permissionStatus(ctx context.Context, kind permissionKind, state map[string]any) map[string]any {
	owner, err := v.screenShareOwner(ctx, kind)
	if err != nil {
		return nil
	}
	state["state"], state["remembered"] = "not_granted", false
	if grant, ok := v.permitted(kind, owner); ok {
		state["state"], state["remembered"], state["since"] = "granted", true, grant.Since.UTC().Format(time.RFC3339)
		if kind == permitInput {
			state["devices"], state["clipboard"] = grant.Devices.Names(), grant.Clipboard
		}
	}
	v.permission.mu.Lock()
	defer v.permission.mu.Unlock()
	last := v.permission.kind[kind].last
	if flow := v.permission.flow; flow != nil && flow.covers(kind) && !signalled(flow.ended) {
		state["state"], state["remembered"] = string(flow.state), false
	} else if state["state"] == "not_granted" && last.owner == owner && last.state != permissionGranted && last.state != "" {
		state["last_request"] = string(last.state)
	}
	return state
}
