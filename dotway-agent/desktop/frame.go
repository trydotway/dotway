package desktop

import "time"

// FrameID refers to metadata for one successful capture. The runtime does not
// retain an extra pixel copy merely because a FrameID exists.
type FrameID string

type CaptureRequest struct {
	RequestID string
	Target    TargetID
	// Region is expressed in source/native target coordinates and must be
	// fully contained by Target.Bounds.
	Region *Rect
	Output Output
}

type SourceGeometry struct {
	Bounds   Rect
	Scale    Scale
	Rotation Rotation
}

type OutputGeometry struct {
	Width  int
	Height int
}

type Transform struct {
	Source       Rect
	OutputWidth  int
	OutputHeight int
	ScaleX       float64
	ScaleY       float64
}

type Freshness string

const FreshnessFresh Freshness = "fresh"

type CaptureResult struct {
	RequestID          string
	FrameID            FrameID
	Target             TargetID
	SessionGeneration  uint64
	TopologyGeneration uint64
	Backend            string
	CapturedAt         time.Time
	CompletedAt        time.Time
	Source             SourceGeometry
	Output             OutputGeometry
	Transform          Transform
	Image              Image
	Freshness          Freshness
	// FallbackReason is empty when Backend is the preferred route for the
	// target. Otherwise it says why the compatibility route was used.
	FallbackReason string
}
