package desktopruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type InputFenceStage string

const (
	FenceBeforeQueue    InputFenceStage = "before_queue"
	FenceBeforeDispatch InputFenceStage = "before_dispatch"
	FenceBetweenEffects InputFenceStage = "between_effects"
)

type FenceCheck struct {
	Stage              InputFenceStage
	ActionKind         string
	TargetID           string
	FrameID            string
	SessionGeneration  uint64
	TopologyGeneration uint64
	ExpectedContext    string
	FenceGeneration    uint64
	SequenceIndex      int
}

type InputFence func(context.Context, FenceCheck) error

type InputActionContext struct {
	TargetID           string
	SessionGeneration  uint64
	TopologyGeneration uint64
	FrameID            string
	ExpectedContext    string
	FenceGeneration    uint64
}

type InputPoint struct {
	X int
	Y int
}

type MoveInputRequest struct {
	RequestID string
	Context   InputActionContext
	Point     InputPoint
}

type ClickInputRequest struct {
	RequestID string
	Context   InputActionContext
	Point     InputPoint
	Button    string
	Count     int
}

type ScrollInputRequest struct {
	RequestID string
	Context   InputActionContext
	Point     InputPoint
	DX        int
	DY        int
}

type DragInputRequest struct {
	RequestID string
	Context   InputActionContext
	From      InputPoint
	To        InputPoint
	Button    string
	Duration  time.Duration
	Steps     int
}

type KeyChord struct {
	Key       string
	Modifiers []string
}

type KeyInputRequest struct {
	RequestID string
	Context   InputActionContext
	Chord     KeyChord
	Repeat    int
}

type TypeTextInputRequest struct {
	RequestID string
	Context   InputActionContext
	Text      string
	Delay     time.Duration
}

type InputBackendCapabilities struct {
	Move                      bool
	Click                     bool
	Scroll                    bool
	Drag                      bool
	KeyChord                  bool
	TypeText                  bool
	PhysicalConflictDetection bool
	AbsolutePointer           bool
	ExactTargetFence          bool
	UnicodeText               bool
	IME                       bool
	MaxTextBytes              int
}

type PhysicalInputState struct {
	Supported bool
	Buttons   map[string]bool
	Modifiers map[string]bool
}

type InputEffectResult struct {
	MayHaveDispatched bool
	Completed         bool
}

type InputBackend interface {
	ID() string
	Capabilities() InputBackendCapabilities
	PhysicalState(context.Context, Target) (PhysicalInputState, error)
	Move(context.Context, Target, InputPoint) (InputEffectResult, error)
	Button(context.Context, Target, string, bool) (InputEffectResult, error)
	Scroll(context.Context, Target, int, int) (InputEffectResult, error)
	Key(context.Context, Target, string, bool) (InputEffectResult, error)
	Text(context.Context, Target, string) (InputEffectResult, error)
	Close() error
}

type resolvedInput struct {
	target Target
	frame  *FrameRef
}

type ownedInputState struct {
	mu      sync.Mutex
	buttons []string
	keys    []string
}

func (s *ownedInputState) addButton(button string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.buttons {
		if existing == button {
			return
		}
	}
	s.buttons = append(s.buttons, button)
}

func (s *ownedInputState) removeButton(button string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.buttons) - 1; i >= 0; i-- {
		if s.buttons[i] == button {
			s.buttons = append(s.buttons[:i], s.buttons[i+1:]...)
			return
		}
	}
}

func (s *ownedInputState) addKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.keys {
		if existing == key {
			return
		}
	}
	s.keys = append(s.keys, key)
}

func (s *ownedInputState) removeKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.keys) - 1; i >= 0; i-- {
		if s.keys[i] == key {
			s.keys = append(s.keys[:i], s.keys[i+1:]...)
			return
		}
	}
}

func (s *ownedInputState) snapshot() (buttons, keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.buttons...), append([]string(nil), s.keys...)
}

type inputSequence struct {
	r          *Runtime
	backend    InputBackend
	resolved   resolvedInput
	ctx        context.Context
	actionKind string
	actionCtx  InputActionContext
	owned      *ownedInputState
	dispatched bool
	index      int
}

func (s *inputSequence) beforeEffect() error {
	if s.index > 0 {
		if err := s.r.runInputFence(s.ctx, FenceBetweenEffects, s.actionKind, s.actionCtx, s.index); err != nil {
			return err
		}
	}
	s.index++
	return contextError(s.ctx)
}

func (s *inputSequence) apply(result InputEffectResult, err error) error {
	if result.MayHaveDispatched {
		s.dispatched = true
	}
	if err != nil {
		return normalizeInputBackendError(err)
	}
	if !result.Completed {
		if result.MayHaveDispatched {
			return &Error{Category: "INPUT_OUTCOME_UNKNOWN", Message: "input backend did not confirm effect completion"}
		}
		return backendFailed("input backend returned incomplete effect", nil)
	}
	return nil
}

func (s *inputSequence) move(point InputPoint) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Move(s.ctx, s.resolved.target, point)
	return s.apply(result, err)
}

func (s *inputSequence) scroll(dx, dy int) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Scroll(s.ctx, s.resolved.target, dx, dy)
	return s.apply(result, err)
}

func (s *inputSequence) buttonDown(button string) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Button(s.ctx, s.resolved.target, button, true)
	if result.MayHaveDispatched {
		s.owned.addButton(button)
	}
	return s.apply(result, err)
}

func (s *inputSequence) buttonUp(button string) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Button(s.ctx, s.resolved.target, button, false)
	applyErr := s.apply(result, err)
	if applyErr == nil && result.Completed {
		s.owned.removeButton(button)
	}
	return applyErr
}

func (s *inputSequence) keyDown(key string) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Key(s.ctx, s.resolved.target, key, true)
	if result.MayHaveDispatched {
		s.owned.addKey(key)
	}
	return s.apply(result, err)
}

func (s *inputSequence) keyUp(key string) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Key(s.ctx, s.resolved.target, key, false)
	applyErr := s.apply(result, err)
	if applyErr == nil && result.Completed {
		s.owned.removeKey(key)
	}
	return applyErr
}

func (s *inputSequence) text(text string) error {
	if err := s.beforeEffect(); err != nil {
		return err
	}
	result, err := s.backend.Text(s.ctx, s.resolved.target, text)
	return s.apply(result, err)
}

func (s *inputSequence) pause(delay time.Duration) error {
	if delay <= 0 {
		return contextError(s.ctx)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return contextError(s.ctx)
	case <-timer.C:
		return nil
	}
}

func (s *inputSequence) cleanup() error {
	buttons, keys := s.owned.snapshot()
	if len(buttons) == 0 && len(keys) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	var errs []error
	for i := len(buttons) - 1; i >= 0; i-- {
		result, err := s.backend.Button(ctx, s.resolved.target, buttons[i], false)
		if err == nil && result.Completed {
			s.owned.removeButton(buttons[i])
			continue
		}
		errs = append(errs, normalizeInputBackendError(err))
	}
	for i := len(keys) - 1; i >= 0; i-- {
		result, err := s.backend.Key(ctx, s.resolved.target, keys[i], false)
		if err == nil && result.Completed {
			s.owned.removeKey(keys[i])
			continue
		}
		errs = append(errs, normalizeInputBackendError(err))
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.Join(errs...)
}

func normalizeInputBackendError(err error) error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return backendFailed("input backend failed", err)
}

func (r *Runtime) runInputFence(ctx context.Context, stage InputFenceStage, kind string, ac InputActionContext, index int) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	r.mu.RLock()
	closed := r.closed
	sessionGen, topologyGen := r.sessionGen, r.topologyGen
	r.mu.RUnlock()
	if closed {
		return sessionUnavailable("runtime closed")
	}
	if ac.SessionGeneration != sessionGen || ac.TopologyGeneration != topologyGen {
		return targetChanged("input context generation changed")
	}
	if r.cfg.InputFence == nil {
		if strings.TrimSpace(ac.ExpectedContext) != "" || ac.FenceGeneration != 0 {
			return &Error{Category: "SCOPE_DENIED", Message: "input context requires an integration fence"}
		}
		return nil
	}
	err := r.cfg.InputFence(ctx, FenceCheck{
		Stage: stage, ActionKind: kind, TargetID: ac.TargetID, FrameID: ac.FrameID,
		SessionGeneration: ac.SessionGeneration, TopologyGeneration: ac.TopologyGeneration,
		ExpectedContext: ac.ExpectedContext, FenceGeneration: ac.FenceGeneration, SequenceIndex: index,
	})
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Category: "SCOPE_DENIED", Message: "input integration fence rejected context"}
}

func (r *Runtime) resolveInput(ac InputActionContext, pointer bool) (resolvedInput, error) {
	if ac.TargetID == "" || ac.SessionGeneration == 0 || ac.TopologyGeneration == 0 {
		return resolvedInput{}, invalid("input target and generations are required")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return resolvedInput{}, sessionUnavailable("runtime closed")
	}
	if ac.SessionGeneration != r.sessionGen || ac.TopologyGeneration != r.topologyGen {
		return resolvedInput{}, targetChanged("input context generation changed")
	}
	target, ok := r.targets[ac.TargetID]
	if !ok || target.SessionGeneration != r.sessionGen || target.TopologyGeneration != r.topologyGen {
		return resolvedInput{}, targetChanged("input target is unknown or stale")
	}
	out := resolvedInput{target: target}
	if pointer && ac.FrameID == "" {
		return resolvedInput{}, invalid("pointer input requires FrameID")
	}
	if ac.FrameID != "" {
		frame, ok := r.frames[ac.FrameID]
		if !ok || frame.TargetID != target.ID ||
			frame.SessionGeneration != r.sessionGen || frame.TopologyGeneration != r.topologyGen {
			return resolvedInput{}, targetChanged("input frame is unknown or stale")
		}
		out.frame = &frame
	}
	return out, nil
}

func resolveFramePoint(frame *FrameRef, point InputPoint) (InputPoint, error) {
	if frame == nil {
		return InputPoint{}, invalid("pointer input requires current frame")
	}
	x, y, ok := MapImagePoint(frame.Source, frame.OutputWidth, frame.OutputHeight, point.X, point.Y)
	if !ok {
		return InputPoint{}, invalid("pointer coordinate is outside observed image")
	}
	return InputPoint{X: x, Y: y}, nil
}

func (r *Runtime) inputCapabilities() InputBackendCapabilities {
	if r.inputBackend == nil {
		return InputBackendCapabilities{}
	}
	return r.inputBackend.Capabilities()
}

func (r *Runtime) acquireInput(ctx context.Context) error {
	select {
	case <-r.closeCh:
		return sessionUnavailable("runtime closed")
	default:
	}
	select {
	case r.inputQueue <- struct{}{}:
	case <-r.closeCh:
		return sessionUnavailable("runtime closed")
	default:
		return resourceLimit("input queue is full")
	}
	select {
	case r.inputLane <- struct{}{}:
		<-r.inputQueue
		return nil
	case <-ctx.Done():
		<-r.inputQueue
		return contextError(ctx)
	case <-r.closeCh:
		<-r.inputQueue
		return sessionUnavailable("runtime closed")
	}
}

func (r *Runtime) releaseInput() {
	select {
	case <-r.inputLane:
	default:
	}
}

func (r *Runtime) setActiveOwned(state *ownedInputState, backend InputBackend, target Target, cancel context.CancelFunc) {
	r.inputStateMu.Lock()
	r.activeOwned = state
	r.activeInputBackend = backend
	r.activeInputTarget = target
	r.activeInputCancel = cancel
	r.inputStateMu.Unlock()
}

func (r *Runtime) clearActiveOwned(state *ownedInputState) {
	r.inputStateMu.Lock()
	if r.activeOwned == state {
		r.activeOwned = nil
		r.activeInputBackend = nil
		r.activeInputTarget = Target{}
		r.activeInputCancel = nil
	}
	r.inputStateMu.Unlock()
}

func (r *Runtime) executeInput(
	ctx context.Context,
	requestID, kind string,
	ac InputActionContext,
	pointer bool,
	required func(InputBackendCapabilities) bool,
	op func(*inputSequence, resolvedInput) error,
) (InputReceipt, error) {
	started := time.Now()
	receipt := InputReceipt{
		RequestID: requestID, ActionID: r.newID("a"), Kind: kind, TargetID: ac.TargetID, FrameID: ac.FrameID,
		SessionGeneration: ac.SessionGeneration, TopologyGeneration: ac.TopologyGeneration,
		Phase: "blocked_before_send", Cleanup: "not_needed", StartedAt: started,
	}
	failBefore := func(err error) (InputReceipt, error) {
		err = normalizeInputBackendError(err)
		receipt.CompletedAt = time.Now()
		if e, ok := err.(*Error); ok {
			receipt.Category = e.Category
		}
		return receipt, err
	}
	bounded, boundedCancel, err := r.bounded(ctx)
	if err != nil {
		return failBefore(err)
	}
	defer boundedCancel()
	if _, err := r.resolveInput(ac, pointer); err != nil {
		return failBefore(err)
	}
	if err := r.runInputFence(bounded, FenceBeforeQueue, kind, ac, 0); err != nil {
		return failBefore(err)
	}
	backend := r.inputBackend
	if backend == nil || !required(r.inputCapabilities()) {
		return failBefore(&Error{Category: "INPUT_UNAVAILABLE", Message: "input primitive unavailable"})
	}
	receipt.Backend = backend.ID()
	if err := r.acquireInput(bounded); err != nil {
		return failBefore(err)
	}
	defer r.releaseInput()

	resolved, err := r.resolveInput(ac, pointer)
	if err != nil {
		return failBefore(err)
	}
	if err := r.runInputFence(bounded, FenceBeforeDispatch, kind, ac, 0); err != nil {
		return failBefore(err)
	}

	actionCtx, actionCancel := context.WithCancel(bounded)
	defer actionCancel()
	owned := &ownedInputState{}
	seq := &inputSequence{
		r: r, backend: backend, resolved: resolved, ctx: actionCtx,
		actionKind: kind, actionCtx: ac, owned: owned,
	}
	r.setActiveOwned(owned, backend, resolved.target, actionCancel)
	defer r.clearActiveOwned(owned)

	opErr := op(seq, resolved)
	buttons, keys := owned.snapshot()
	cleanupNeeded := len(buttons) != 0 || len(keys) != 0
	cleanupErr := seq.cleanup()
	receipt.CompletedAt = time.Now()
	switch {
	case cleanupErr != nil:
		receipt.Cleanup = "unknown"
	case cleanupNeeded:
		receipt.Cleanup = "complete"
	default:
		receipt.Cleanup = "not_needed"
	}

	if opErr == nil && cleanupErr == nil {
		receipt.Phase = "sequence_completed"
		receipt.Category = ""
		return receipt, nil
	}
	if !seq.dispatched && cleanupErr == nil {
		receipt.Phase = "blocked_before_send"
		err := normalizeInputBackendError(opErr)
		if e, ok := err.(*Error); ok {
			receipt.Category = e.Category
		}
		return receipt, err
	}
	receipt.Phase = "outcome_unknown"
	receipt.Category = "INPUT_OUTCOME_UNKNOWN"
	return receipt, &Error{
		Category: "INPUT_OUTCOME_UNKNOWN",
		Message:  "one or more input effects may have occurred; automatic replay is unsafe",
	}
}

func inputConflict(state PhysicalInputState, buttons, modifiers bool) bool {
	if !state.Supported {
		return false
	}
	if buttons {
		for _, held := range state.Buttons {
			if held {
				return true
			}
		}
	}
	if modifiers {
		for _, held := range state.Modifiers {
			if held {
				return true
			}
		}
	}
	return false
}

func (r *Runtime) physicalPreflight(ctx context.Context, backend InputBackend, target Target, buttons, modifiers bool) error {
	state, err := backend.PhysicalState(ctx, target)
	if err != nil {
		return normalizeInputBackendError(err)
	}
	if inputConflict(state, buttons, modifiers) {
		return &Error{Category: "INPUT_CONFLICT", Message: "physical input state conflicts with synthetic action"}
	}
	return nil
}

func validMouseButton(button string) bool {
	switch button {
	case "left", "right", "middle":
		return true
	default:
		return false
	}
}

func (r *Runtime) Move(ctx context.Context, req MoveInputRequest) (InputReceipt, error) {
	return r.executeInput(ctx, req.RequestID, "move", req.Context, true,
		func(c InputBackendCapabilities) bool { return c.Move },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, true, false); err != nil {
				return err
			}
			point, err := resolveFramePoint(resolved.frame, req.Point)
			if err != nil {
				return err
			}
			return seq.move(point)
		})
}

func (r *Runtime) Click(ctx context.Context, req ClickInputRequest) (InputReceipt, error) {
	if !validMouseButton(req.Button) {
		return r.inputValidationReceipt(req.RequestID, "click", req.Context, invalid("unsupported mouse button"))
	}
	if req.Count == 0 {
		req.Count = 1
	}
	if req.Count < 1 || req.Count > 3 {
		return r.inputValidationReceipt(req.RequestID, "click", req.Context, invalid("click count must be from 1 through 3"))
	}
	return r.executeInput(ctx, req.RequestID, "click", req.Context, true,
		func(c InputBackendCapabilities) bool { return c.Click },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, true, true); err != nil {
				return err
			}
			point, err := resolveFramePoint(resolved.frame, req.Point)
			if err != nil {
				return err
			}
			if err := seq.move(point); err != nil {
				return err
			}
			for i := 0; i < req.Count; i++ {
				if err := seq.buttonDown(req.Button); err != nil {
					return err
				}
				if err := seq.buttonUp(req.Button); err != nil {
					return err
				}
			}
			return nil
		})
}

func (r *Runtime) Scroll(ctx context.Context, req ScrollInputRequest) (InputReceipt, error) {
	if req.DX < -120 || req.DX > 120 || req.DY < -120 || req.DY > 120 || (req.DX == 0 && req.DY == 0) {
		return r.inputValidationReceipt(req.RequestID, "scroll", req.Context, invalid("scroll dx/dy must be within -120..120 and not both zero"))
	}
	return r.executeInput(ctx, req.RequestID, "scroll", req.Context, true,
		func(c InputBackendCapabilities) bool { return c.Scroll },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, true, true); err != nil {
				return err
			}
			point, err := resolveFramePoint(resolved.frame, req.Point)
			if err != nil {
				return err
			}
			if err := seq.move(point); err != nil {
				return err
			}
			return seq.scroll(req.DX, req.DY)
		})
}

func (r *Runtime) Drag(ctx context.Context, req DragInputRequest) (InputReceipt, error) {
	if !validMouseButton(req.Button) {
		return r.inputValidationReceipt(req.RequestID, "drag", req.Context, invalid("unsupported mouse button"))
	}
	if req.Steps == 0 {
		req.Steps = 8
	}
	if req.Steps < 2 || req.Steps > 64 {
		return r.inputValidationReceipt(req.RequestID, "drag", req.Context, invalid("drag steps must be from 2 through 64"))
	}
	if req.Duration < 0 || req.Duration > 500*time.Millisecond {
		return r.inputValidationReceipt(req.RequestID, "drag", req.Context, invalid("drag duration must be from 0 through 500ms"))
	}
	return r.executeInput(ctx, req.RequestID, "drag", req.Context, true,
		func(c InputBackendCapabilities) bool { return c.Drag },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, true, true); err != nil {
				return err
			}
			from, err := resolveFramePoint(resolved.frame, req.From)
			if err != nil {
				return err
			}
			to, err := resolveFramePoint(resolved.frame, req.To)
			if err != nil {
				return err
			}
			if err := seq.move(from); err != nil {
				return err
			}
			if err := seq.buttonDown(req.Button); err != nil {
				return err
			}
			delay := time.Duration(0)
			if req.Duration > 0 {
				delay = req.Duration / time.Duration(req.Steps)
			}
			for i := 1; i <= req.Steps; i++ {
				if err := seq.pause(delay); err != nil {
					return err
				}
				point := InputPoint{
					X: from.X + (to.X-from.X)*i/req.Steps,
					Y: from.Y + (to.Y-from.Y)*i/req.Steps,
				}
				if err := seq.move(point); err != nil {
					return err
				}
			}
			return seq.buttonUp(req.Button)
		})
}

var namedKeys = map[string]struct{}{
	"backspace": {}, "tab": {}, "enter": {}, "escape": {}, "space": {},
	"pageup": {}, "pagedown": {}, "end": {}, "home": {},
	"left": {}, "up": {}, "right": {}, "down": {},
	"insert": {}, "delete": {},
	"minus": {}, "equal": {}, "comma": {}, "period": {}, "slash": {}, "semicolon": {},
	"quote": {}, "backquote": {}, "bracketleft": {}, "bracketright": {}, "backslash": {},
}

// punctuationKeys maps an unshifted ASCII key to the canonical name that every
// native adapter uses. Shifted symbols have no portable key; callers send text.
var punctuationKeys = map[string]string{
	"-": "minus", "=": "equal", ",": "comma", ".": "period", "/": "slash", ";": "semicolon",
	"'": "quote", "`": "backquote", "[": "bracketleft", "]": "bracketright", "\\": "backslash",
}

func normalizeLogicalKey(key string) (string, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	if name, ok := punctuationKeys[key]; ok {
		return name, nil
	}
	if key == "" {
		return "", invalid("key is required")
	}
	if _, ok := namedKeys[key]; ok {
		return key, nil
	}
	if len(key) >= 2 && key[0] == 'f' {
		var n int
		if _, err := fmt.Sscanf(key, "f%d", &n); err == nil && n >= 1 && n <= 24 {
			return fmt.Sprintf("f%d", n), nil
		}
	}
	if len(key) == 1 && (key[0] >= 'a' && key[0] <= 'z' || key[0] >= '0' && key[0] <= '9') {
		return key, nil
	}
	return "", &Error{Category: "INPUT_UNAVAILABLE", Message: "logical key is not in the portable V1 vocabulary"}
}

func normalizeModifiers(mods []string) ([]string, error) {
	order := []string{"ctrl", "alt", "shift", "meta"}
	set := make(map[string]bool, len(mods))
	for _, mod := range mods {
		mod = strings.ToLower(strings.TrimSpace(mod))
		switch mod {
		case "ctrl", "alt", "shift", "meta":
			if set[mod] {
				return nil, invalid("duplicate modifier")
			}
			set[mod] = true
		default:
			return nil, invalid("unsupported modifier")
		}
	}
	out := make([]string, 0, len(set))
	for _, mod := range order {
		if set[mod] {
			out = append(out, mod)
		}
	}
	return out, nil
}

func (r *Runtime) Key(ctx context.Context, req KeyInputRequest) (InputReceipt, error) {
	key, err := normalizeLogicalKey(req.Chord.Key)
	if err != nil {
		return r.inputValidationReceipt(req.RequestID, "key", req.Context, err)
	}
	mods, err := normalizeModifiers(req.Chord.Modifiers)
	if err != nil {
		return r.inputValidationReceipt(req.RequestID, "key", req.Context, err)
	}
	if req.Repeat == 0 {
		req.Repeat = 1
	}
	if req.Repeat < 1 || req.Repeat > 16 {
		return r.inputValidationReceipt(req.RequestID, "key", req.Context, invalid("key repeat must be from 1 through 16"))
	}
	return r.executeInput(ctx, req.RequestID, "key", req.Context, false,
		func(c InputBackendCapabilities) bool { return c.KeyChord },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, false, true); err != nil {
				return err
			}
			for _, mod := range mods {
				if err := seq.keyDown(mod); err != nil {
					return err
				}
			}
			for i := 0; i < req.Repeat; i++ {
				if err := seq.keyDown(key); err != nil {
					return err
				}
				if err := seq.keyUp(key); err != nil {
					return err
				}
			}
			for i := len(mods) - 1; i >= 0; i-- {
				if err := seq.keyUp(mods[i]); err != nil {
					return err
				}
			}
			return nil
		})
}

func validateTypeText(text string, delay time.Duration, maxBytes int) error {
	if !utf8.ValidString(text) {
		return invalid("type text must be valid UTF-8")
	}
	if strings.IndexByte(text, 0) >= 0 {
		return &Error{Category: "INPUT_UNAVAILABLE", Message: "NUL text is unsupported"}
	}
	if maxBytes <= 0 {
		maxBytes = 64 << 10
	}
	if len(text) > maxBytes {
		return resourceLimit("type text exceeds backend limit")
	}
	if delay < 0 || delay > 500*time.Millisecond {
		return invalid("type text delay must be from 0 through 500ms")
	}
	return nil
}

const (
	// typeTextPerRune is the native dispatch and fence allowance per rune
	// when the caller sets no deadline of its own.
	typeTextPerRune = 5 * time.Millisecond
	typeTextMaximum = 5 * time.Minute
)

// typeTextDeadline sizes the default deadline to the text, and refuses before
// the first rune a paced text that cannot finish within the caller's deadline.
// Stopping half way would leave the document in a state nobody asked for.
func (r *Runtime) typeTextDeadline(ctx context.Context, text string, delay time.Duration) (context.Context, context.CancelFunc, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	runes := time.Duration(utf8.RuneCountInString(text))
	if deadline, ok := ctx.Deadline(); ok {
		if runes*delay > time.Until(deadline) {
			return nil, nil, &Error{
				Category: "DEADLINE_EXCEEDED", Message: "paced text cannot finish before the request deadline; nothing was typed",
			}
		}
		return ctx, func() {}, nil
	}
	bounded, cancel := context.WithTimeout(ctx, min(r.cfg.DefaultTimeout+runes*(delay+typeTextPerRune), typeTextMaximum))
	return bounded, cancel, nil
}

func (r *Runtime) TypeText(ctx context.Context, req TypeTextInputRequest) (InputReceipt, error) {
	caps := r.inputCapabilities()
	if err := validateTypeText(req.Text, req.Delay, caps.MaxTextBytes); err != nil {
		return r.inputValidationReceipt(req.RequestID, "type_text", req.Context, err)
	}
	ctx, cancel, err := r.typeTextDeadline(ctx, req.Text, req.Delay)
	if err != nil {
		return r.inputValidationReceipt(req.RequestID, "type_text", req.Context, err)
	}
	defer cancel()
	return r.executeInput(ctx, req.RequestID, "type_text", req.Context, false,
		func(c InputBackendCapabilities) bool { return c.TypeText },
		func(seq *inputSequence, resolved resolvedInput) error {
			if err := r.physicalPreflight(seq.ctx, seq.backend, resolved.target, false, true); err != nil {
				return err
			}
			for _, value := range req.Text {
				if err := seq.text(string(value)); err != nil {
					return err
				}
				if err := seq.pause(req.Delay); err != nil {
					return err
				}
			}
			return nil
		})
}

func (r *Runtime) inputValidationReceipt(requestID, kind string, ac InputActionContext, err error) (InputReceipt, error) {
	rec := InputReceipt{
		RequestID: requestID, ActionID: r.newID("a"), Kind: kind, TargetID: ac.TargetID, FrameID: ac.FrameID,
		SessionGeneration: ac.SessionGeneration, TopologyGeneration: ac.TopologyGeneration,
		Phase: "blocked_before_send", Cleanup: "not_needed", StartedAt: time.Now(), CompletedAt: time.Now(),
	}
	err = normalizeInputBackendError(err)
	if e, ok := err.(*Error); ok {
		rec.Category = e.Category
	}
	return rec, err
}
