package computer

import (
	"context"
	"image"
	"slices"
	"time"
)

const (
	SemanticTimeout           = 750 * time.Millisecond
	SemanticMaxResults        = 64
	SemanticMaxDepth          = 16 // generic discovery
	SemanticNamedEditMaxDepth = 64 // explicit exact edit selectors only
	SemanticMaxLabelBytes     = 256
	SemanticMaxValueBytes     = 2048
)

// SemanticReader works beneath an authorized native window. Providers enforce
// the query bounds during traversal, independently verify native ownership,
// and call authorize before collecting data. The authorization callback may
// run on a worker thread and remains subject to the request context.
type SemanticReader interface {
	FindElements(context.Context, Window, SemanticQuery, func() error) ([]SemanticElement, error)
	ReadElement(context.Context, Window, SemanticQuery, SemanticElement, func() error) (SemanticValue, error)
}

// SemanticAvailabilityReporter lets a platform with an optional accessibility
// service report whether its read-only provider is usable in this session.
type SemanticAvailabilityReporter interface {
	SemanticAvailable(context.Context) bool
}

// SemanticInvoker must re-resolve the element and call authorize immediately
// before an OS effect, synchronously within InvokeElement. A refusal before
// dispatch wraps ErrInputNotSent.
type SemanticInvoker interface {
	InvokeElement(context.Context, Window, SemanticQuery, string, func(SemanticElement) error) error
}

type SemanticQuery struct {
	Role         string
	Roles        []string // any of these, instead of Role
	Name         string
	AutomationID string
	Limit        int
	MaxDepth     int
}

// NarrowExactEdit is a single exact field selector, not broad discovery.
func (q SemanticQuery) NarrowExactEdit() bool {
	return q.Role == "edit" && len(q.Roles) == 0 && (q.Name != "" || q.AutomationID != "")
}

func (q SemanticQuery) DepthLimit() int {
	if q.NarrowExactEdit() {
		return SemanticNamedEditMaxDepth
	}
	return SemanticMaxDepth
}

// Only an explicitly deep, exact field query may take longer. The native
// provider's single-worker and visit limits still apply.
func (q SemanticQuery) Timeout() time.Duration {
	if q.NarrowExactEdit() && q.MaxDepth > SemanticMaxDepth {
		return 2 * time.Second
	}
	return SemanticTimeout
}

func (q SemanticQuery) Matches(e SemanticElement) bool {
	return (q.Role == "" || q.Role == e.Role) &&
		(len(q.Roles) == 0 || slices.Contains(q.Roles, e.Role)) &&
		(q.Name == "" || q.Name == e.Name) &&
		(q.AutomationID == "" || q.AutomationID == e.AutomationID)
}

type SemanticElement struct {
	Owner        Window
	NativeID     string
	Role         string
	Name         string
	AutomationID string
	Bounds       image.Rectangle
	CanInvoke    bool
}

func (e SemanticElement) SameTarget(other SemanticElement) bool {
	return e.NativeID == other.NativeID && e.Bounds == other.Bounds &&
		e.Role == other.Role && e.Name == other.Name && e.AutomationID == other.AutomationID &&
		SameSemanticWindow(e.Owner, other.Owner)
}

// SameSemanticWindow compares the native window and application identity.
// Titles may legitimately change without changing ownership.
func SameSemanticWindow(a, b Window) bool {
	return a.Controllable && b.Controllable && a.Elevated == b.Elevated &&
		a.WindowID != "" && a.WindowID == b.WindowID &&
		a.ScopeID != "" && a.ScopeID == b.ScopeID &&
		a.PID > 0 && a.PID == b.PID &&
		a.RootOwnerID == b.RootOwnerID && a.ProcessName == b.ProcessName &&
		a.Bounds == b.Bounds
}

type SemanticValue struct {
	Element SemanticElement
	Text    string
}
