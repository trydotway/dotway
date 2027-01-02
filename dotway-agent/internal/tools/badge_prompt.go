package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"sync"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

type badgePromptState struct {
	mu     sync.Mutex
	active *badgePromptRecord
	recent map[string]*badgePromptRecord
}
type badgePromptOwner struct{ Actor, Device, Session string }
type badgePromptRecord struct {
	id, request string
	owner       badgePromptOwner
	prompt      computer.BadgePrompt
	deadline    time.Time
	timeout     int
	decision    *computer.PromptDecision
	key         presentationKey
	result      *computer.PromptResponse
	cancel      context.CancelFunc
}

var badgeRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func badgeOwner(ctx context.Context) (badgePromptOwner, error) {
	m := engine.ExecutionMetaFromContext(ctx)
	if m.Actor == "" || m.DeviceID == "" || m.SessionID == "" {
		return badgePromptOwner{}, errors.New("verified device, actor and session required")
	}
	return badgePromptOwner{m.Actor, m.DeviceID, m.SessionID}, nil
}
func badgePromptResponse(r *badgePromptRecord) map[string]any {
	state := map[string]any{"prompt_id": r.id, "status": "pending", "expires_at": r.deadline.UTC().Format(time.RFC3339)}
	if r.result != nil {
		state["status"] = string(r.result.Status)
		if r.result.OptionID != "" {
			state["option_id"] = r.result.OptionID
		}
	}
	raw, _ := json.Marshal(state)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(raw)}}, "structuredContent": state}
}
func (v *visionRuntime) promptWaiting() bool {
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	return v.prompts.active != nil
}
func (v *visionRuntime) cancelBadgePrompt() {
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	if v.prompts.active != nil {
		v.prompts.active.cancel()
	}
}
func (v *visionRuntime) askBadgeUser(ctx context.Context, args map[string]any) (any, error) {
	owner, err := badgeOwner(ctx)
	if err != nil {
		return nil, err
	}
	request, _ := args["request_id"].(string)
	if !badgeRequestID.MatchString(request) {
		return nil, errors.New("invalid request_id")
	}
	q, _ := args["question"].(string)
	raw, _ := json.Marshal(args["options"])
	icon, _ := args["icon"].(string)
	if x, exists := args["icon"]; exists && x != icon {
		return nil, errors.New("invalid badge icon")
	}
	p := computer.BadgePrompt{Question: q, Icon: icon}
	if json.Unmarshal(raw, &p.Options) != nil {
		return nil, errors.New("invalid options")
	}
	if err = p.Validate(); err != nil {
		return nil, err
	}
	seconds := 60
	if x, ok := args["timeout_seconds"]; ok {
		n, ok := x.(float64)
		if !ok || n != float64(int(n)) || n < 10 || n > 300 {
			return nil, errors.New("timeout_seconds must be 10..300")
		}
		seconds = int(n)
	}
	v.prompts.mu.Lock()
	if v.prompts.recent == nil {
		v.prompts.recent = map[string]*badgePromptRecord{}
	}
	for id, r := range v.prompts.recent {
		if r.result != nil && time.Now().After(r.deadline.Add(5*time.Minute)) {
			delete(v.prompts.recent, id)
			continue
		}
		if r.owner == owner && r.request == request {
			if !reflect.DeepEqual(r.prompt, p) || r.timeout != seconds {
				v.prompts.mu.Unlock()
				return nil, errors.New("prompt request_id conflict")
			}
			out := badgePromptResponse(r)
			v.prompts.mu.Unlock()
			return out, nil
		}
	}
	if v.prompts.active != nil || len(v.prompts.recent) >= 32 {
		v.prompts.mu.Unlock()
		return nil, errors.New("another badge question is pending or recent limit reached")
	}
	v.prompts.mu.Unlock()
	if v.indicator == nil {
		return nil, computer.ErrUnavailable
	}
	// Do not disturb an independent long-lived desktop session.
	v.sessions.mu.Lock()
	desktopSession := v.sessions.now
	v.sessions.mu.Unlock()
	if desktopSession != nil {
		desktopSession.mu.Lock()
		active := !desktopSession.over()
		desktopSession.mu.Unlock()
		if active {
			return nil, errors.New("another desktop session is active")
		}
	}
	if err = v.backend.CheckCaptureSession(ctx); err != nil {
		return nil, err
	}
	v.revokePresentation()
	v.permission.mu.Lock()
	v.permission.kind[permitInput].releaseLocked() // no choice counts while an input session lives
	v.permission.mu.Unlock()
	v.releaseInput()
	presKey := v.presentationKey(ctx)
	var key [16]byte
	if _, err = rand.Read(key[:]); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	decision, err := computer.NewPromptDecision(p, deadline)
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	r := &badgePromptRecord{id: hex.EncodeToString(key[:]), request: request, owner: owner, prompt: p, deadline: deadline, timeout: seconds, decision: decision, key: presKey, cancel: cancel}
	v.prompts.mu.Lock()
	v.prompts.active = r
	v.prompts.recent[r.id] = r
	v.prompts.mu.Unlock()
	meta := engine.ExecutionMetaFromContext(ctx)
	lease, err := v.indicator.BeginControl(work, computer.ControlIndicatorRequest{Mode: computer.ControlObserving, TaskTitle: "Waiting for you", Vietnamese: meta.BadgeVietnamese, Prompt: decision})
	if err != nil {
		cancel()
		v.prompts.mu.Lock()
		v.prompts.active = nil
		delete(v.prompts.recent, r.id)
		v.prompts.mu.Unlock()
		return nil, fmt.Errorf("badge prompt unavailable: %w", err)
	}
	v.badgeOpened()
	go v.watchBadgePrompt(work, r, lease, meta.SessionDone)
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	return badgePromptResponse(r), nil
}
func (v *visionRuntime) watchBadgePrompt(ctx context.Context, r *badgePromptRecord, lease computer.ControlLease, sessionDone <-chan struct{}) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	defer r.cancel()
	run := true
	for run {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				r.decision.Expire()
			} else {
				r.decision.Cancel()
			}
			run = false
		case <-sessionDone:
			r.decision.Cancel()
			run = false
		case <-lease.Stopped():
			r.decision.Cancel()
			v.stopLocally()
			run = false
		case <-r.decision.Done():
			run = false
		case <-ticker.C:
			if v.computerUseBlocked() || v.backend.CheckCaptureSession(ctx) != nil {
				r.decision.Cancel()
				run = false
			}
		}
	}
	result, ok := r.decision.Result()
	// Expiry, revoked grants and stop win over a concurrently received choice.
	if !ok || v.computerUseBlocked() || ctx.Err() != nil || signalled(lease.Stopped()) || signalled(sessionDone) {
		if time.Now().Before(r.deadline) {
			result = computer.PromptResponse{Status: computer.PromptCancelled}
		} else {
			result = computer.PromptResponse{Status: computer.PromptExpired}
		}
	}
	parked := false
	if result.Status == computer.PromptSelected {
		if collapse, ok := lease.(computer.PromptCollapseLease); ok {
			if err := collapse.CollapsePrompt(ctx); err == nil {
				parked = v.parkPresentation(ctx, r.key, lease, computer.ControlObserving)
			}
		}
	}
	if !parked {
		if err := lease.Close(); err != nil {
			result = computer.PromptResponse{Status: computer.PromptCancelled}
		}
	}
	// Local Stop or revocation during collapse wins over the selection.
	if result.Status == computer.PromptSelected && (v.computerUseBlocked() || ctx.Err() != nil || signalled(lease.Stopped()) || signalled(sessionDone)) {
		result = computer.PromptResponse{Status: computer.PromptCancelled}
		if parked {
			v.revokePresentation()
		}
	}
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	r.result = &result
	if v.prompts.active == r {
		v.prompts.active = nil
	}
}
func (v *visionRuntime) badgeUserStatus(ctx context.Context, args map[string]any) (any, error) {
	owner, err := badgeOwner(ctx)
	if err != nil {
		return nil, err
	}
	id, _ := args["prompt_id"].(string)
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	r := v.prompts.recent[id]
	if r == nil || r.owner != owner {
		return nil, errors.New("prompt not found or not assigned")
	}
	return badgePromptResponse(r), nil
}
func (v *visionRuntime) badgeUserCancel(ctx context.Context, args map[string]any) (any, error) {
	owner, err := badgeOwner(ctx)
	if err != nil {
		return nil, err
	}
	id, _ := args["prompt_id"].(string)
	v.prompts.mu.Lock()
	defer v.prompts.mu.Unlock()
	r := v.prompts.recent[id]
	if r == nil || r.owner != owner {
		return nil, errors.New("prompt not found or not assigned")
	}
	if r.result == nil {
		r.cancel()
	}
	return badgePromptResponse(r), nil
}
