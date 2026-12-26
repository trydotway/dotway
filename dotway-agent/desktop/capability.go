package desktop

type SessionState string

const (
	SessionReady       SessionState = "ready"
	SessionUnavailable SessionState = "unavailable"
	SessionClosed      SessionState = "closed"
)

type ConsentState string

const (
	ConsentNotRequired ConsentState = "not_required"
	ConsentUnknown     ConsentState = "unknown"
	ConsentRequired    ConsentState = "required"
	ConsentDenied      ConsentState = "denied"
	ConsentGranted     ConsentState = "granted"
)

type DisplayCapabilities struct {
	Ready        bool
	Backend      string
	Formats      []ImageFormat
	TargetKinds  []TargetKind
	NativePixels bool
	Reason       string
}

type InputCapabilities struct {
	Ready                     bool
	Backend                   string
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
	Reason                    string
}

type Capabilities struct {
	Platform           string
	Architecture       string
	SessionState       SessionState
	DisplayConsent     ConsentState
	InputConsent       ConsentState
	Display            DisplayCapabilities
	Input              InputCapabilities
	SessionGeneration  uint64
	TopologyGeneration uint64
}
