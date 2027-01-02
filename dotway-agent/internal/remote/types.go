package remote

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/tools"
)

const (
	CapabilityProtocol       = "014"
	LegacyCapabilityProtocol = "013.1"
	DefaultGateway           = "https://mcp.trydotway.com"
	TaskContextFeature       = "task_context_v1"
	RouteReadyFeature        = "route_ready_v1"
	BadgeLocaleFeature       = "badge_locale_v1"
	ComputerUseStateFeature  = "computer_use_state_v1"
	OnlineUpdateFeature      = "online_update_v1"
)

var (
	ErrApprovalRequired = errors.New("Dotway device approval is required")
	ErrRevoked          = errors.New("Dotway device authorization was revoked")
	ErrIdentityMismatch = errors.New("Dotway pairing does not match the Gateway or device identity")
	// ErrSuspended is not final: the approval stays, and the Agent asks again until
	// the plan covers this computer.
	ErrSuspended = errors.New("the plan of your Dotway account does not cover this computer now")
)

type ComputerUseState struct {
	Enabled   bool      `json:"enabled"`
	Revision  int64     `json:"revision"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}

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

// UpdateOffer is the newest release that the Gateway found for this computer.
// An empty version means that there is none.
type UpdateOffer struct {
	Version           string `json:"version"`
	Integrity         string `json:"integrity"`
	PlatformIntegrity string `json:"platform_integrity"`
}

// UpdateRequest is the consent of the owner, given in the Portal or in a chat.
type UpdateRequest struct {
	ID string `json:"update_id"`
	UpdateOffer
	Source string `json:"source"`
	// Interrupt: the owner knows that commands run here and will be stopped.
	Interrupt bool `json:"interrupt"`
}

// UpdateState is what the journal of this computer says about one update.
type UpdateState struct {
	ID        string    `json:"update_id"`
	Source    string    `json:"source"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	State     string    `json:"state"`
	Code      string    `json:"code,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// UpdateRefusal is a typed reason why no update was started.
type UpdateRefusal struct {
	Code    string
	Message string
	Running int // commands that would be stopped
}

func (e *UpdateRefusal) Error() string { return e.Message }

// Updates installs new versions of this Agent. It is nil where somebody else
// installs them, such as a Store or a macOS App.
type Updates interface {
	// Command names the program and the shell for "update --apply".
	Command() (program, shell string)
	// Offer must not block.
	Offer(UpdateOffer)
	Start(context.Context, UpdateRequest) (UpdateState, error)
	// Follow sends the state of the newest update, and each change, until the
	// connection ends.
	Follow(ctx context.Context, send func(UpdateState) error) error
}

type Config struct {
	ServerURL             string
	StateDir              string
	DeviceName            string
	AgentVersion          string
	RuntimeVersion        string
	ComputerUseState      func() (ComputerUseState, bool, error)
	ApplyComputerUseState func(ComputerUseState) error
	ApplyTaskContext      func(context.Context, TaskContextUpdate) (TaskContextAck, error)
	RetireTaskContext     func(string)
	// OnReady is called each time the Gateway confirms a working connection.
	// The flag follows the badge language of the owner. It must not block.
	OnReady func(vietnamese *atomic.Bool)
	Updates Updates
	// Release reports the installed Desktop version and build metadata on
	// each heartbeat (optional; nil uses the package next to this binary).
	Release    func() ReleaseReport
	HTTPClient *http.Client
	Logger     *log.Logger
	Heartbeat  time.Duration
	MaxBackoff time.Duration
}

type Identity struct {
	PrivatePEM string
	PublicKey  string
	DeviceID   string
}

type Pairing struct {
	Server            string `json:"server"`
	DeviceID          string `json:"device_id"`
	RequestID         string `json:"request_id"`
	Expires           string `json:"expires,omitempty"`
	ApprovalStatus    string `json:"approval_status,omitempty"`
	AuthContext       string `json:"auth_context,omitempty"`
	OwnerBinding      string `json:"owner_binding,omitempty"`
	EnrollmentBinding string `json:"enrollment_binding,omitempty"`
}

type Lifecycle struct {
	Schema    int            `json:"schema"`
	State     string         `json:"state"`
	UpdatedAt time.Time      `json:"updated_at"`
	Details   map[string]any `json:"details,omitempty"`
}

type ConnectionIntent struct {
	Schema    int       `json:"schema"`
	Desired   string    `json:"desired"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Enrollment struct {
	Pairing         Pairing
	Status          string
	VerificationURL string
	Code            string
}

type Frame struct {
	BadgeLocale    string         `json:"badge_locale,omitempty"`
	Type           string         `json:"type"`
	ID             string         `json:"id,omitempty"`
	Method         string         `json:"method,omitempty"`
	Endpoint       string         `json:"endpoint,omitempty"`
	Payload        map[string]any `json:"payload,omitempty"`
	Response       map[string]any `json:"response,omitempty"`
	Error          string         `json:"error,omitempty"`
	Stage          string         `json:"stage,omitempty"`
	AgentVersion   string         `json:"agent_version,omitempty"`
	RuntimeVersion string         `json:"runtime_version,omitempty"`
	// DesktopVersion is the installed Desktop release version, sent only when
	// the Desktop binary matches the installed package manifest. BuildInfo
	// carries build number, revision and date separately from versions.
	DesktopVersion     string            `json:"desktop_version,omitempty"`
	BuildInfo          map[string]string `json:"build_info,omitempty"`
	CapabilityDigest   string            `json:"capability_digest,omitempty"`
	CapabilityCount    int               `json:"capability_count,omitempty"`
	ProtocolVersion    string            `json:"protocol_version,omitempty"`
	OS                 string            `json:"os,omitempty"`
	Arch               string            `json:"arch,omitempty"`
	CorrelationID      string            `json:"correlation_id,omitempty"`
	JobID              string            `json:"job_id,omitempty"`
	Actor              string            `json:"actor,omitempty"`
	ConnectorSessionID string            `json:"connector_session_id,omitempty"`
	BoundDevice        string            `json:"bound_device,omitempty"`
	IdempotencyKey     string            `json:"idempotency_key,omitempty"`
	TaskTitle          string            `json:"task_title,omitempty"`
	AgentName          string            `json:"agent_name,omitempty"`
	// Grants are Gateway-authored, per-request device grants, for example
	// "computer_use" when the owner turned on Computer Use in the Portal.
	Grants           []string          `json:"grants,omitempty"`
	ComputerUseState *ComputerUseState `json:"computer_use_state,omitempty"`
}

// GrantComputerUse is the Gateway grant that authorizes desktop tools.
const GrantComputerUse = "computer_use"

func frameHasGrant(frame Frame, grant string) bool {
	for _, g := range frame.Grants {
		if g == grant {
			return true
		}
	}
	return false
}

type Runner struct {
	config        Config
	identity      Identity
	registry      *engine.Registry
	receiptInit   sync.Once
	receipts      *mutationReceiptCache
	e2eeTransfers *tools.E2EETransfers
	directAfter   time.Time     // no try of the direct way before
	liveness      time.Duration // shorter times for tests
	suspended     bool          // the last answer was that the plan does not cover this computer
}

func NewRunner(config Config, identity Identity, registry *engine.Registry) (*Runner, error) {
	if registry == nil {
		return nil, errors.New("Dotway tool registry is required")
	}
	normalized, err := normalizeConfig(config)
	if err != nil {
		return nil, err
	}
	if identity.DeviceID == "" || identity.PublicKey == "" || identity.PrivatePEM == "" {
		return nil, errors.New("Dotway device identity is incomplete")
	}
	return &Runner{config: normalized, identity: identity, registry: registry, e2eeTransfers: newE2EETransfers(identity)}, nil
}

// newE2EETransfers returns nil when this device cannot take part: its settings
// are invalid, or its ID was migrated from the previous Agent and does not
// identify its key the way encrypted transfers require. Requests then fail
// with an explicit error while the Agent keeps running.
func newE2EETransfers(identity Identity) *tools.E2EETransfers {
	config, err := tools.E2EETransferConfigFromEnv()
	if err != nil {
		return nil
	}
	transfers, err := tools.NewE2EETransfers(tools.TransferIdentity{
		DeviceID:  identity.DeviceID,
		PublicKey: identity.PublicKey,
		Sign:      identity.Sign,
	}, config)
	if err != nil {
		return nil
	}
	return transfers
}
