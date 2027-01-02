package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/ospermissions"
	"dotway.dev/agent/internal/policy"
)

// ScreenPermissionDesk is where the person at this computer manages the screen
// permission without an AI: Settings > Permissions in the App and the command
// line. It leads to the same badge and the same dialog of the system as a
// picture does, and never gives a permission by itself.
type ScreenPermissionDesk struct {
	StateDir, Version string
	Device            string
	Owner             string // binding of the enrolled owner, as the Gateway wrote it
	Enrollment        string // a new sign-in of this device has a new one

	language atomic.Pointer[atomic.Bool]
	ready    atomic.Bool
}

// Connected is called on every connection. The flag is the owner's language.
func (d *ScreenPermissionDesk) Connected(vietnamese *atomic.Bool) {
	d.language.Store(vietnamese)
	d.ready.Store(true)
}

type screenPermissionDeskKey struct{}

func WithScreenPermissionDesk(ctx context.Context, d *ScreenPermissionDesk) context.Context {
	return context.WithValue(ctx, screenPermissionDeskKey{}, d)
}

func screenPermissionDesk(ctx context.Context) *ScreenPermissionDesk {
	if ctx == nil {
		return nil
	}
	d, _ := ctx.Value(screenPermissionDeskKey{}).(*ScreenPermissionDesk)
	return d
}

// ownerBinding is enrollmentOwnerBinding of the Gateway: the name of a Dotway
// user on one device. With it a permission that the person gave in Settings
// belongs to the owner before any AI has called. If the two ever differ the
// person is asked again.
func ownerBinding(actor, device string) string {
	actor, device = strings.TrimSpace(actor), strings.TrimSpace(device)
	if actor == "" || device == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(actor + "\n" + device))
	return "own-" + hex.EncodeToString(sum[:16])
}

func (v *visionRuntime) shareOwner(kind permissionKind, device, binding string) computer.ScreenShareOwner {
	// The revision changes with every turn of the owner's switch: a consent from
	// before a Stop or a revocation is not used after it.
	owner := computer.ScreenShareOwner{File: policy.PrivateStatePath(kind.file()), Window: kind == permitWindow, Device: device, Actor: binding, ComputerUse: v.computerUseRevision()}
	if v.desk != nil {
		owner.File, owner.Enrollment = filepath.Join(v.desk.StateDir, kind.file()), v.desk.Enrollment
	}
	return owner
}

// ScreenShareFile is the private file of the remembered permission.
func ScreenShareFile(stateDir string) string { return filepath.Join(stateDir, permitScreen.file()) }

// InputShareFile is the one for mouse and keyboard, WindowShareFile the one for
// a single window.
func InputShareFile(stateDir string) string  { return filepath.Join(stateDir, permitInput.file()) }
func WindowShareFile(stateDir string) string { return filepath.Join(stateDir, permitWindow.file()) }

var (
	permissionGuideRetry  = 5 * time.Second
	permissionDeskTick    = 500 * time.Millisecond
	permissionGuideSettle = 1500 * time.Millisecond // between connected and the first question
	permissionSlotWait    = 3 * time.Second         // a picture or a question that runs now ends first
)

// followPermissionDesk lives as long as the connection of the Agent.
func (v *visionRuntime) followPermissionDesk(ctx context.Context) {
	desk := ospermissions.NewDesk(v.desk.StateDir, ospermissions.SystemGNOME, v.desk.Version)
	route := computer.WithPortalDisplayObservation(ctx)
	shown, dropped := false, false
	defer func() {
		v.releaseInput()
		if shown {
			desk.Leave()
		}
	}()
	var guide permissionGuide
	var leftovers time.Time
	ticker := time.NewTicker(permissionDeskTick)
	defer ticker.Stop()
	for {
		if v.shares.ScreenShareRoute(route) {
			shown = true
			// The owner can turn Computer Use off while nothing runs. Then the
			// permission ends here and in GNOME at once, not with the next call.
			off := v.computerUseBlocked()
			if off && !dropped {
				v.dropScreenPermission(ctx)
			}
			dropped = off
			if id, permission, forget, ok := desk.Next(); ok {
				code, kind := "", permitScreen
				if permission == computer.PermissionRemoteInput {
					kind = permitInput
				}
				if forget {
					v.forgetByPerson(ctx, kind)
				} else {
					code = v.askByPerson(ctx, kind, "person")
				}
				_ = desk.Answer(id, code, v.permissionItems(ctx)...)
			} else {
				v.followGuide(ctx, desk, &guide)
				if time.Now().After(leftovers) {
					leftovers = time.Now().Add(permissionGuideRetry)
					v.forgetLeftovers(route)
				}
				_ = desk.Publish(v.permissionItems(ctx)...)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// permissionGuide asks the person once per profile, after the first connection with
// Computer Use on, so that the first picture and the first click need nobody at the
// computer: for both in one dialog. It is done when the person has answered, whatever
// they said. If nobody was there the next start of the Agent asks again.
type permissionGuide struct {
	at    time.Time
	flow  *permissionFlow
	quiet bool // nobody answered
}

func (v *visionRuntime) followGuide(ctx context.Context, desk *ospermissions.Desk, g *permissionGuide) {
	if !v.desk.ready.Load() || desk.Guided(permissionIDs(v.permissionItems(ctx))...) {
		return
	}
	done := func() { _ = desk.GuideDone(v.permissionItems(ctx)...) }
	switch {
	case g.flow != nil:
		if !signalled(g.flow.ended) {
			return
		}
		v.permission.mu.Lock()
		state := g.flow.state
		v.permission.mu.Unlock()
		switch g.flow = nil; state {
		case permissionGranted, permissionDeclined, permissionStopped:
			done()
		case permissionCancelled: // locked meanwhile, or Computer Use went off
			g.at = time.Now().Add(permissionGuideRetry)
		default:
			g.quiet = true
		}
	case v.personAnswered():
		done() // a picture or a click led to the same question
	case g.quiet:
	case g.at.IsZero():
		g.at = time.Now().Add(permissionGuideSettle)
	case time.Now().After(g.at):
		g.at = time.Now().Add(permissionGuideRetry)
		var settled bool
		if g.flow, settled = v.guidePermission(ctx, desk.Guided(computer.PermissionScreenRecording)); settled {
			done()
		}
	}
}

func (v *visionRuntime) personAnswered() bool {
	p := &v.permission
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, kind := range []permissionKind{permitScreen, permitInput} {
		switch p.kind[kind].last.state {
		case permissionGranted, permissionDeclined, permissionStopped:
			return true
		}
	}
	return false
}

// guidePermission returns the request that is on the badge now, or that there is
// nothing to ask. before: an earlier Dotway asked for the screen on this profile.
func (v *visionRuntime) guidePermission(ctx context.Context, before bool) (flow *permissionFlow, settled bool) {
	if v.computerUseBlocked() {
		return nil, false
	}
	kind := permitScreen
	if _, sees := v.permitted(permitScreen, v.shareOwner(permitScreen, v.desk.Device, v.desk.Owner)); sees {
		kind = permitInput // an earlier Dotway did not ask for it
	} else if before {
		return nil, true // they did not want it
	}
	switch code := v.askByPerson(ctx, kind, "first_connection"); {
	case code == permissionAlready || kind == permitInput && code == permissionNoDialog:
		return nil, true
	case code != "":
		return nil, false
	}
	v.permission.mu.Lock()
	defer v.permission.mu.Unlock()
	return v.permission.flow, false
}

// forgetLeftovers lets GNOME delete what it could not when the person took it back.
// That needs a session of GNOME for a moment, in which no choice on the badge counts,
// so it waits for a time without a call or a question.
func (v *visionRuntime) forgetLeftovers(ctx context.Context) {
	select {
	case v.calls <- struct{}{}:
		defer func() { <-v.calls }()
	default:
		return
	}
	if !v.promptWaiting() && !v.permissionPending() {
		v.shares.ForgetLeftovers(ctx, v.desk.StateDir)
	}
}

func permissionIDs(items []ospermissions.Item) []computer.SystemPermission {
	ids := make([]computer.SystemPermission, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	return ids
}

// Why a request of the person did not lead to the badge.
const (
	permissionAlready  = "already_granted"
	permissionOff      = "computer_use_off"
	permissionNoOwner  = "owner_unknown"
	permissionLocked   = "locked"
	permissionBusy     = "busy"
	permissionNoDialog = "unavailable"
)

// askByPerson shows the request now, also right after a refusal: the pause
// after "Not now" keeps an AI from nagging, not the person. Allow on the badge
// and Share in the system's dialog are needed as always.
func (v *visionRuntime) askByPerson(ctx context.Context, kind permissionKind, by string) string {
	if v.computerUseBlocked() {
		return permissionOff
	}
	if v.desk.Owner == "" || v.desk.Device == "" {
		return permissionNoOwner
	}
	ctx = engine.WithExecutionMeta(ctx, engine.ExecutionMeta{DeviceID: v.desk.Device, BadgeVietnamese: v.desk.language.Load()})
	if kind == permitInput {
		ctx = computer.WithPortalInput(ctx)
		if v.inputs == nil || !v.inputs.InputShareRoute(ctx) {
			return permissionNoDialog
		}
	} else {
		ctx = computer.WithPortalDisplayObservation(ctx)
	}
	if err := v.backend.CheckCaptureSession(ctx); err != nil {
		if errors.Is(err, computer.ErrProtectedSurface) {
			return permissionLocked
		}
		return permissionNoDialog
	}
	owner, p := v.shareOwner(kind, v.desk.Device, v.desk.Owner), &v.permission
	settled := func() (string, bool) { // needs the lock
		if p.flow != nil && !signalled(p.flow.ended) {
			if !p.flow.serves(kind, owner) {
				return permissionBusy, true
			}
			return "", true // the request is on the screen
		}
		// Mouse without keyboard is something to ask about again.
		if grant, ok := v.permitted(kind, owner); ok && (kind != permitInput || grant.Devices.Has(computer.InputPointer|computer.InputKeyboard)) {
			return permissionAlready, true
		}
		return "", false
	}
	slot := time.NewTimer(permissionSlotWait)
	defer slot.Stop()
	for {
		p.mu.Lock()
		code, ok := settled()
		over := p.flow == nil
		p.mu.Unlock()
		if ok {
			return code
		}
		if over {
			break
		}
		select { // the badge still shows how the request before ended
		case <-time.After(permissionDeskTick / 10):
		case <-slot.C:
			return permissionBusy
		}
	}
	select {
	case v.calls <- struct{}{}:
		defer func() { <-v.calls }()
	case <-slot.C:
		return permissionBusy
	case <-ctx.Done():
		return permissionBusy
	}
	if v.promptWaiting() {
		return permissionBusy
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if code, ok := settled(); ok {
		return code
	}
	p.kind[kind].releaseLocked()
	both := v.asksTogether(ctx, kind, owner)
	if both {
		kind = permitInput
		owner = v.of(kind, owner)
	}
	if _, err := v.beginPermissionLocked(ctx, kind, owner, both, by); err != nil {
		return permissionNoDialog
	}
	return ""
}

// forgetByPerson deletes the permission here and in GNOME and ends a request
// that is on the screen. Nothing of an earlier answer stays either. What was given
// in one dialog ends together: GNOME keeps it as one consent.
func (v *visionRuntime) forgetByPerson(ctx context.Context, kind permissionKind) {
	v.permission.mu.Lock()
	flow := v.permission.flow
	ends := flow != nil && flow.covers(kind)
	v.permission.mu.Unlock()
	if ends {
		flow.cancel()
		select {
		case <-flow.ended:
		case <-time.After(permissionSlotWait):
		}
	}
	if kind == permitScreen {
		if grant, ok := v.inputConsent(v.shareOwner(permitInput, v.desk.Device, v.desk.Owner)); ok && grant.Pictures {
			v.dropPermission(ctx, permitInput)
		}
	}
	v.dropPermission(ctx, kind)
	if kind == permitScreen {
		// One window is a smaller part of the same permission.
		v.dropPermission(ctx, permitWindow)
	}
	v.forgetPortalView()
	v.notePermission(kind, "forgotten", "", "person")
}

// permissionItems is what Settings shows. It holds no token.
func (v *visionRuntime) permissionItems(ctx context.Context) []ospermissions.Item {
	items := []ospermissions.Item{v.permissionItem(permitScreen, computer.PermissionScreenRecording)}
	if v.inputs != nil && v.inputs.InputShareRoute(computer.WithPortalInput(ctx)) {
		items = append(items, v.permissionItem(permitInput, computer.PermissionRemoteInput))
	}
	return items
}

// endsTogether: taking this permission back takes the other one too.
func (v *visionRuntime) endsTogether(kind permissionKind, owner computer.ScreenShareOwner) bool {
	input := v.of(permitInput, owner)
	grant, ok := v.inputConsent(input)
	if !ok || !grant.Pictures || grant.Devices == 0 {
		return false
	}
	return kind == permitScreen || v.source(permitScreen, v.of(permitScreen, owner)) == input
}

func (v *visionRuntime) permissionItem(kind permissionKind, id computer.SystemPermission) ospermissions.Item {
	item := ospermissions.Item{ID: id}
	owner := v.shareOwner(kind, v.desk.Device, v.desk.Owner)
	if v.computerUseBlocked() {
		item.Blocked = permissionOff
	} else if grant, ok := v.permitted(kind, owner); ok {
		item.Granted, item.Since = true, grant.Since.UTC()
		item.Together = v.endsTogether(kind, owner)
		if kind == permitInput {
			item.Devices, item.Clipboard = grant.Devices.Names(), grant.Clipboard
		}
	}
	v.permission.mu.Lock()
	defer v.permission.mu.Unlock()
	last := v.permission.kind[kind].last
	if flow := v.permission.flow; flow != nil && flow.covers(kind) && !signalled(flow.ended) {
		if flow.shared { // not before the person has said that pictures are enough
			item = ospermissions.Item{ID: id}
		}
		if item.Pending = "badge"; flow.state == permissionDialog {
			item.Pending = "system_dialog"
		}
	} else if !item.Granted && last.state != permissionGranted {
		item.Last = string(last.state)
	}
	return item
}
