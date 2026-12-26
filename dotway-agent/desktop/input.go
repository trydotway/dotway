package desktop

import (
	"context"
	"time"
)

type Point struct {
	X int
	Y int
}

type ActionContext struct {
	Target             TargetID
	SessionGeneration  uint64
	TopologyGeneration uint64
	Frame              FrameID
	ExpectedContext    string
	FenceGeneration    uint64
}

type InputFenceStage string

const (
	FenceBeforeQueue    InputFenceStage = "before_queue"
	FenceBeforeDispatch InputFenceStage = "before_dispatch"
	FenceBetweenEffects InputFenceStage = "between_effects"
)

type InputFenceCheck struct {
	Stage              InputFenceStage
	ActionKind         ActionKind
	Target             TargetID
	Frame              FrameID
	SessionGeneration  uint64
	TopologyGeneration uint64
	ExpectedContext    string
	FenceGeneration    uint64
	SequenceIndex      int
}

// InputFence lets an embedding integration revalidate foreground/scope/Stop
// state. Returning an error blocks remaining effects; it never grants OS
// permissions and is not itself an authorization token.
type InputFence func(context.Context, InputFenceCheck) error

type MouseButton string

const (
	ButtonLeft   MouseButton = "left"
	ButtonRight  MouseButton = "right"
	ButtonMiddle MouseButton = "middle"
)

type MoveRequest struct {
	RequestID string
	Context   ActionContext
	Point     Point
}

type ClickRequest struct {
	RequestID string
	Context   ActionContext
	Point     Point
	Button    MouseButton
	Count     int
}

type ScrollRequest struct {
	RequestID string
	Context   ActionContext
	Point     Point
	DX        int
	DY        int
}

type DragRequest struct {
	RequestID string
	Context   ActionContext
	From      Point
	To        Point
	Button    MouseButton
	Duration  time.Duration
	Steps     int
}

type Modifier uint8

const (
	ModCtrl Modifier = 1 << iota
	ModAlt
	ModShift
	ModMeta
)

type KeyChord struct {
	Key  string
	Mods Modifier
}

type KeyRequest struct {
	RequestID string
	Context   ActionContext
	Chord     KeyChord
	Repeat    int
}

type TypeTextRequest struct {
	RequestID string
	Context   ActionContext
	Text      string
	Delay     time.Duration
}

type ActionKind string

const (
	ActionMove     ActionKind = "move"
	ActionClick    ActionKind = "click"
	ActionScroll   ActionKind = "scroll"
	ActionDrag     ActionKind = "drag"
	ActionKey      ActionKind = "key"
	ActionTypeText ActionKind = "type_text"
)

type DispatchPhase string

const (
	DispatchBlockedBeforeSend DispatchPhase = "blocked_before_send"
	DispatchSequenceCompleted DispatchPhase = "sequence_completed"
	DispatchOutcomeUnknown    DispatchPhase = "outcome_unknown"
)

type CleanupStatus string

const (
	CleanupNotNeeded CleanupStatus = "not_needed"
	CleanupComplete  CleanupStatus = "complete"
	CleanupUnknown   CleanupStatus = "unknown"
)

type InputReceipt struct {
	RequestID          string
	ActionID           string
	ActionKind         ActionKind
	Target             TargetID
	Frame              FrameID
	SessionGeneration  uint64
	TopologyGeneration uint64
	Backend            string
	Phase              DispatchPhase
	Cleanup            CleanupStatus
	StartedAt          time.Time
	CompletedAt        time.Time
	Category           ErrorCategory
}
