package tools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

var (
	ErrTaskContextInvalid     = errors.New("TASK_CONTEXT_INVALID")
	ErrTaskContextStale       = errors.New("TASK_CONTEXT_STALE")
	ErrTaskContextConflict    = errors.New("TASK_CONTEXT_CONFLICT")
	ErrTaskContextLeaseFenced = errors.New("TASK_CONTEXT_LEASE_FENCED")
)

const (
	// A host may use a new session for every call, so the revision fences of
	// finished sessions are kept only for the most recent ones.
	maxTaskContextRecords = 64
	// A title that is not on the screen is dropped after this time. Until then
	// the badge of the same conversation shows it again: a pause, a failed call
	// or a second chat in between used to leave only "In control".
	taskContextPendingTTL = 10 * time.Minute
)

type TaskContextUpdate struct {
	Actor        string
	SessionID    string
	DeviceID     string
	Operation    string
	TaskID       string
	Revision     uint64
	DisplayTitle string
}

type TaskContextAck struct {
	TaskID     string
	Revision   uint64
	Rendered   bool
	LeaseEpoch uint64
	Status     string
}

type taskContextBinding struct {
	device  string
	actor   string
	session string
}

type taskContextRecord struct {
	taskID        string
	revision      uint64
	title         string
	lastOperation string
	leaseEpoch    uint64
	updatedAt     time.Time
}

type activeTaskPresentation struct {
	binding taskContextBinding
	epoch   uint64
	lease   computer.ControlLease
}

type TaskContextMetrics struct {
	Accepted       uint64
	Rejected       uint64
	Rendered       uint64
	Retired        uint64
	LastRevision   uint64
	LastRenderTime time.Duration
}

type TaskContextRegistry struct {
	// OnRetire receives counters and a reason code when a stored title is
	// removed. It never receives the title, task, actor or session.
	OnRetire func(reason string, metrics TaskContextMetrics)

	mu        sync.Mutex
	records   map[taskContextBinding]taskContextRecord
	active    *activeTaskPresentation
	nextEpoch uint64
	pending   *time.Timer // set while a title waits for its first lease

	accepted atomic.Uint64
	rejected atomic.Uint64
	rendered atomic.Uint64
	retired  atomic.Uint64
	lastRev  atomic.Uint64
	lastNS   atomic.Int64
}

func NewTaskContextRegistry() *TaskContextRegistry {
	return &TaskContextRegistry{records: make(map[taskContextBinding]taskContextRecord)}
}

func validTaskContextIdentity(value string, maxBytes int) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func taskTitleUnsafeRune(r rune) bool {
	if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
		return true
	}
	// Reject invisible direction controls that can visually reorder trusted
	// local text. Normal RTL letters remain valid.
	switch {
	case r == '\u200e' || r == '\u200f' || r == '\u061c':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	}
	return false
}

func normalizeTaskTitle(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.Join(ErrTaskContextInvalid, errors.New("display_title must be valid UTF-8"))
	}
	for _, r := range value {
		if taskTitleUnsafeRune(r) {
			return "", errors.Join(ErrTaskContextInvalid, errors.New("display_title contains an unsafe control, line separator or bidi override"))
		}
	}
	// Whitespace is presentation-only. Collapse it before enforcing the visible
	// code-point bound. Markup is never parsed by the renderer, so punctuation
	// remains inert plain text rather than gaining HTML/Markdown semantics.
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if value == "" || utf8.RuneCountInString(value) > 64 {
		return "", errors.Join(ErrTaskContextInvalid, errors.New("display_title must contain 1..64 Unicode code points"))
	}
	return value, nil
}

func normalizeTaskContextUpdate(in TaskContextUpdate) (TaskContextUpdate, error) {
	in.Actor = strings.TrimSpace(in.Actor)
	in.SessionID = strings.TrimSpace(in.SessionID)
	in.DeviceID = strings.TrimSpace(in.DeviceID)
	in.Operation = strings.ToLower(strings.TrimSpace(in.Operation))
	in.TaskID = strings.TrimSpace(in.TaskID)
	if !validTaskContextIdentity(in.Actor, 250) || !validTaskContextIdentity(in.SessionID, 64) ||
		!validTaskContextIdentity(in.DeviceID, 48) || !validTaskContextIdentity(in.TaskID, 128) ||
		in.Revision == 0 {
		return TaskContextUpdate{}, errors.Join(ErrTaskContextInvalid, errors.New("invalid task-context identity or revision"))
	}
	switch in.Operation {
	case "set", "update":
		title, err := normalizeTaskTitle(in.DisplayTitle)
		if err != nil {
			return TaskContextUpdate{}, err
		}
		in.DisplayTitle = title
	case "clear":
		in.DisplayTitle = ""
	default:
		return TaskContextUpdate{}, errors.Join(ErrTaskContextInvalid, errors.New("operation must be set, update or clear"))
	}
	return in, nil
}

func taskContextBindingFromMeta(meta engine.ExecutionMeta) (taskContextBinding, bool) {
	b := taskContextBinding{
		device:  strings.TrimSpace(meta.DeviceID),
		actor:   strings.TrimSpace(meta.Actor),
		session: strings.TrimSpace(meta.SessionID),
	}
	return b, b.device != "" && b.actor != "" && b.session != ""
}

func (r *TaskContextRegistry) reject(err error) (TaskContextAck, error) {
	if r != nil {
		r.rejected.Add(1)
	}
	return TaskContextAck{}, err
}

func sameTaskContextPayload(rec taskContextRecord, in TaskContextUpdate) bool {
	return rec.taskID == in.TaskID && rec.revision == in.Revision &&
		rec.lastOperation == in.Operation && rec.title == in.DisplayTitle
}

func (r *TaskContextRegistry) Apply(ctx context.Context, in TaskContextUpdate) (TaskContextAck, error) {
	if r == nil {
		return TaskContextAck{}, errors.Join(ErrTaskContextInvalid, errors.New("task-context registry is unavailable"))
	}
	var err error
	in, err = normalizeTaskContextUpdate(in)
	if err != nil {
		return r.reject(err)
	}
	binding := taskContextBinding{device: in.DeviceID, actor: in.Actor, session: in.SessionID}

	r.mu.Lock()
	if r.active != nil && r.active.binding != binding {
		r.mu.Unlock()
		return r.reject(errors.Join(ErrTaskContextLeaseFenced, errors.New("another authenticated session owns the visible Computer Use lease")))
	}
	rec, had := r.records[binding]
	if had {
		switch {
		case in.Revision < rec.revision:
			r.mu.Unlock()
			return r.reject(errors.Join(ErrTaskContextStale, errors.New("task-context revision is older than the current revision")))
		case in.Revision == rec.revision:
			if sameTaskContextPayload(rec, in) {
				epoch := rec.leaseEpoch
				rendered := r.active != nil && r.active.binding == binding && r.active.epoch == epoch && rec.title != ""
				r.mu.Unlock()
				r.accepted.Add(1)
				r.lastRev.Store(in.Revision)
				return TaskContextAck{TaskID: in.TaskID, Revision: in.Revision, Rendered: rendered, LeaseEpoch: epoch, Status: "idempotent"}, nil
			}
			r.mu.Unlock()
			return r.reject(errors.Join(ErrTaskContextConflict, errors.New("same revision carries different task-context content")))
		}
		if in.Operation == "update" && (rec.taskID != in.TaskID || rec.title == "") {
			r.mu.Unlock()
			return r.reject(errors.Join(ErrTaskContextConflict, errors.New("update requires the current active task_id")))
		}
		if in.Operation == "clear" && rec.taskID != in.TaskID {
			r.mu.Unlock()
			return r.reject(errors.Join(ErrTaskContextConflict, errors.New("clear requires the current task_id")))
		}
	} else if in.Operation == "update" {
		r.mu.Unlock()
		return r.reject(errors.Join(ErrTaskContextConflict, errors.New("update requires an existing task context")))
	}

	rec = taskContextRecord{
		taskID: in.TaskID, revision: in.Revision, title: in.DisplayTitle,
		lastOperation: in.Operation, updatedAt: time.Now().UTC(),
	}
	var updater computer.TaskAwareLease
	if r.active != nil && r.active.binding == binding {
		rec.leaseEpoch = r.active.epoch
		updater, _ = r.active.lease.(computer.TaskAwareLease)
	}
	r.records[binding] = rec
	r.trimLocked()
	if updater == nil && rec.title != "" {
		r.watchPendingLocked(taskContextPendingTTL)
	}
	r.mu.Unlock()

	r.accepted.Add(1)
	r.lastRev.Store(in.Revision)
	ack := TaskContextAck{TaskID: in.TaskID, Revision: in.Revision, LeaseEpoch: rec.leaseEpoch, Status: "stored"}
	if in.Operation == "clear" {
		ack.Status = "cleared"
	}
	if updater == nil {
		return ack, nil
	}
	started := time.Now()
	if err := updater.UpdateTask(ctx, in.DisplayTitle); err != nil {
		_ = updater.UpdateTask(context.Background(), "")
		ack.Status = "generic_fallback"
		return ack, nil
	}
	ack.Rendered = in.DisplayTitle != ""
	if ack.Rendered {
		ack.Status = "rendered"
		r.rendered.Add(1)
	}
	r.lastNS.Store(time.Since(started).Nanoseconds())
	return ack, nil
}

func (r *TaskContextRegistry) Title(meta engine.ExecutionMeta) string {
	if r == nil {
		return ""
	}
	binding, ok := taskContextBindingFromMeta(meta)
	if !ok {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil && r.active.binding != binding {
		return ""
	}
	return r.records[binding].title
}

// Remember keeps the title that came with a call. It leaves task ID and
// revision alone, which belong to task_context.update.
func (r *TaskContextRegistry) Remember(meta engine.ExecutionMeta) {
	binding, ok := taskContextBindingFromMeta(meta)
	if r == nil || !ok || meta.TaskTitle == "" {
		return
	}
	title, err := normalizeTaskTitle(shortTaskTitle(meta.TaskTitle))
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.records[binding]
	rec.title, rec.updatedAt = title, time.Now().UTC()
	r.records[binding] = rec
	r.trimLocked()
	r.watchPendingLocked(taskContextPendingTTL)
}

// shortTaskTitle cuts a long title instead of showing none.
func shortTaskTitle(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if runes := []rune(value); len(runes) > 64 {
		return strings.TrimSpace(string(runes[:63])) + "…"
	}
	return value
}

// Activate shows the title of this conversation, or label if it has none.
func (r *TaskContextRegistry) Activate(ctx context.Context, meta engine.ExecutionMeta, lease computer.ControlLease, label ...string) (uint64, string) {
	if r == nil || lease == nil {
		return 0, ""
	}
	binding, ok := taskContextBindingFromMeta(meta)
	if !ok {
		return 0, ""
	}
	r.mu.Lock()
	if r.active == nil || r.active.binding != binding || r.active.lease != lease {
		if r.active != nil && r.active.binding != binding {
			r.hideLocked(r.active.binding)
		}
		r.nextEpoch++
		r.active = &activeTaskPresentation{binding: binding, epoch: r.nextEpoch, lease: lease}
	}
	epoch := r.active.epoch
	rec, known := r.records[binding]
	if known {
		rec.leaseEpoch = epoch
		r.records[binding] = rec
	}
	title := rec.title
	updater, _ := lease.(computer.TaskAwareLease)
	r.mu.Unlock()
	if updater != nil {
		shown := title
		if shown == "" && len(label) != 0 {
			shown = label[0]
		}
		_ = updater.UpdateTask(ctx, shown)
	}
	return epoch, title
}

// hideLocked keeps a title that left the screen for the pending time.
func (r *TaskContextRegistry) hideLocked(binding taskContextBinding) {
	rec, ok := r.records[binding]
	if !ok {
		return
	}
	rec.leaseEpoch, rec.updatedAt = 0, time.Now().UTC()
	r.records[binding] = rec
	if rec.title != "" {
		r.watchPendingLocked(taskContextPendingTTL)
	}
}

// clearTitleLocked forgets the title and lease but keeps the revision fence.
// It reports whether there was a title to forget.
func (r *TaskContextRegistry) clearTitleLocked(binding taskContextBinding) bool {
	rec, ok := r.records[binding]
	if !ok {
		return false
	}
	had := rec.title != ""
	rec.title, rec.leaseEpoch, rec.updatedAt = "", 0, time.Now().UTC()
	r.records[binding] = rec
	return had
}

// trimLocked drops the oldest records that are not on screen.
func (r *TaskContextRegistry) trimLocked() {
	for len(r.records) > maxTaskContextRecords {
		var oldest taskContextBinding
		var at time.Time
		for binding, rec := range r.records {
			if r.active != nil && r.active.binding == binding {
				continue
			}
			if at.IsZero() || rec.updatedAt.Before(at) {
				oldest, at = binding, rec.updatedAt
			}
		}
		delete(r.records, oldest)
	}
}

func (r *TaskContextRegistry) watchPendingLocked(after time.Duration) {
	if r.pending == nil {
		r.pending = time.AfterFunc(after, r.expirePending)
	}
}

func (r *TaskContextRegistry) expirePending() {
	r.mu.Lock()
	r.pending = nil
	cleared, next := false, time.Duration(0)
	for binding, rec := range r.records {
		if rec.title == "" || (r.active != nil && r.active.binding == binding) {
			continue
		}
		left := taskContextPendingTTL - time.Since(rec.updatedAt)
		if left <= 0 {
			cleared = r.clearTitleLocked(binding) || cleared
		} else if next == 0 || left < next {
			next = left
		}
	}
	if next > 0 {
		r.watchPendingLocked(next)
	}
	r.mu.Unlock()
	if cleared {
		r.retired.Add(1)
	}
	r.reportRetired(cleared, "unused_title_expired")
}

// RetireLease ends the presentation. Local Stop, a disabled permission and a
// lost connection forget the titles too, see RetireAll.
func (r *TaskContextRegistry) RetireLease(lease computer.ControlLease, reason string) {
	if r == nil || lease == nil {
		return
	}
	r.mu.Lock()
	if r.active == nil || r.active.lease != lease {
		r.mu.Unlock()
		return
	}
	r.hideLocked(r.active.binding)
	r.active = nil
	r.mu.Unlock()
	r.retired.Add(1)
}

func (r *TaskContextRegistry) reportRetired(cleared bool, reason string) {
	if cleared && r.OnRetire != nil {
		r.OnRetire(reason, r.Metrics())
	}
}

func (r *TaskContextRegistry) RetireAll(reason string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	var updater computer.TaskAwareLease
	if r.active != nil {
		updater, _ = r.active.lease.(computer.TaskAwareLease)
	}
	cleared := false
	for binding := range r.records {
		cleared = r.clearTitleLocked(binding) || cleared
	}
	if r.pending != nil {
		r.pending.Stop()
		r.pending = nil
	}
	had := r.active != nil
	r.active = nil
	r.mu.Unlock()
	if updater != nil {
		_ = updater.UpdateTask(context.Background(), "")
	}
	if had || reason != "" {
		r.retired.Add(1)
	}
	r.reportRetired(cleared, reason)
}

func (r *TaskContextRegistry) Metrics() TaskContextMetrics {
	if r == nil {
		return TaskContextMetrics{}
	}
	return TaskContextMetrics{
		Accepted: r.accepted.Load(), Rejected: r.rejected.Load(), Rendered: r.rendered.Load(),
		Retired: r.retired.Load(), LastRevision: r.lastRev.Load(),
		LastRenderTime: time.Duration(r.lastNS.Load()),
	}
}
