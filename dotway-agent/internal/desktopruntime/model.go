package desktopruntime

import (
	"fmt"
	"time"
)

type Config struct {
	Mode           string
	MaxConcurrent  int
	MaxInputQueue  int
	DefaultTimeout time.Duration
	MaxPixels      int
	Platform       string
	Architecture   string
	InputFence     InputFence
	// InputBackend is an internal integration hook. Public callers cannot
	// supply native event implementations; Computer Use owns policy/scope and
	// injects only a platform adapter that already runs in the authorized user
	// session. Synthetic mode uses its deterministic backend when nil.
	InputBackend InputBackend
	// CaptureClient is the capture-only worker boundary. It is injected by the
	// owning Agent process so the reusable runtime never discovers arbitrary
	// executables, sockets, or native handles.
	CaptureClient CaptureClient
}

type Rect struct {
	X      int
	Y      int
	Width  int
	Height int
}

func (r Rect) empty() bool { return r.Width <= 0 || r.Height <= 0 }

func (r Rect) contains(other Rect) bool {
	if r.empty() || other.empty() {
		return false
	}
	rx2 := int64(r.X) + int64(r.Width)
	ry2 := int64(r.Y) + int64(r.Height)
	ox2 := int64(other.X) + int64(other.Width)
	oy2 := int64(other.Y) + int64(other.Height)
	return other.X >= r.X && other.Y >= r.Y && ox2 <= rx2 && oy2 <= ry2
}

type Target struct {
	ID                 string
	Kind               string
	Bounds             Rect
	Primary            bool
	ScaleX             float64
	ScaleY             float64
	Rotation           int
	SessionGeneration  uint64
	TopologyGeneration uint64
	Label              string
}

type TargetQuery struct {
	Kinds       []string
	PrimaryOnly bool
}

type Capabilities struct {
	Platform       string
	Architecture   string
	SessionState   string
	DisplayConsent string
	InputConsent   string

	DisplayReady   bool
	DisplayBackend string
	DisplayFormats []string
	TargetKinds    []string
	NativePixels   bool
	DisplayReason  string

	InputReady            bool
	InputBackend          string
	InputMove             bool
	InputClick            bool
	InputScroll           bool
	InputDrag             bool
	InputKeyChord         bool
	InputTypeText         bool
	InputPhysicalConflict bool
	InputAbsolutePointer  bool
	InputExactTargetFence bool
	InputUnicodeText      bool
	InputIME              bool
	InputMaxTextBytes     int
	InputReason           string

	SessionGeneration  uint64
	TopologyGeneration uint64
}

type Output struct {
	Format    string
	MaxWidth  int
	MaxHeight int
	Quality   int
}

type CaptureRequest struct {
	RequestID string
	TargetID  string
	Region    *Rect
	Output    Output
}

type CaptureResult struct {
	RequestID          string
	FrameID            string
	TargetID           string
	SessionGeneration  uint64
	TopologyGeneration uint64
	Backend            string
	CapturedAt         time.Time
	CompletedAt        time.Time
	Source             Rect
	ScaleX             float64
	ScaleY             float64
	Rotation           int
	OutputWidth        int
	OutputHeight       int
	TransformScaleX    float64
	TransformScaleY    float64
	Format             string
	Stride             int
	Bytes              []byte
	Freshness          string
	FallbackReason     string
}

type FrameRef struct {
	ID                 string
	TargetID           string
	SessionGeneration  uint64
	TopologyGeneration uint64
	Source             Rect
	OutputWidth        int
	OutputHeight       int
	TransformScaleX    float64
	TransformScaleY    float64
	CapturedAt         time.Time
}

type InputRequest struct {
	RequestID          string
	Kind               string
	TargetID           string
	FrameID            string
	SessionGeneration  uint64
	TopologyGeneration uint64
}

type InputReceipt struct {
	RequestID          string
	ActionID           string
	Kind               string
	TargetID           string
	FrameID            string
	SessionGeneration  uint64
	TopologyGeneration uint64
	Backend            string
	Phase              string
	Cleanup            string
	StartedAt          time.Time
	CompletedAt        time.Time
	Category           string
}

type Error struct {
	Category  string
	Message   string
	Retryable bool
	Cause     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Category
	}
	return fmt.Sprintf("%s: %s", e.Category, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

type Stats struct {
	Captures uint64
	Encodes  uint64
}
