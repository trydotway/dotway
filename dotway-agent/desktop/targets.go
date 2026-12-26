package desktop

// TargetID is an opaque process-local desktop target reference. It is not an
// OS handle and does not carry remote authorization.
type TargetID string

type TargetKind string

const (
	TargetDisplay   TargetKind = "display"
	TargetWindow    TargetKind = "window"
	TargetRegion    TargetKind = "region"
	TargetAggregate TargetKind = "aggregate"
)

type Rect struct {
	X      int
	Y      int
	Width  int
	Height int
}

func (r Rect) Empty() bool { return r.Width <= 0 || r.Height <= 0 }

func (r Rect) Contains(other Rect) bool {
	if r.Empty() || other.Empty() {
		return false
	}
	rx2 := int64(r.X) + int64(r.Width)
	ry2 := int64(r.Y) + int64(r.Height)
	ox2 := int64(other.X) + int64(other.Width)
	oy2 := int64(other.Y) + int64(other.Height)
	return other.X >= r.X && other.Y >= r.Y && ox2 <= rx2 && oy2 <= ry2
}

type Scale struct {
	X float64
	Y float64
}

type Rotation int

const (
	Rotate0   Rotation = 0
	Rotate90  Rotation = 90
	Rotate180 Rotation = 180
	Rotate270 Rotation = 270
)

type Target struct {
	ID                 TargetID
	Kind               TargetKind
	Bounds             Rect
	Primary            bool
	Scale              Scale
	Rotation           Rotation
	SessionGeneration  uint64
	TopologyGeneration uint64
	Label              string
}

type TargetQuery struct {
	Kinds       []TargetKind
	PrimaryOnly bool
}
