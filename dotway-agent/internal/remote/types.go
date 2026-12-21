package remote

import (
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"dotway.dev/agent/internal/engine"
)

const (
	CapabilityProtocol       = "014"
	LegacyCapabilityProtocol = "013.1"
	DefaultGateway           = "https://mcp.trydotway.com"
)

var (
	ErrApprovalRequired = errors.New("Dotway device approval is required")
	ErrRevoked          = errors.New("Dotway device authorization was revoked")
	ErrIdentityMismatch = errors.New("Dotway pairing does not match the Gateway or device identity")
)

type ComputerUseState struct {
	Enabled   bool      `json:"enabled"`
	Revision  int64     `json:"revision"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Config struct {
	ServerURL             string
	StateDir              string
	DeviceName            string
	AgentVersion          string
	RuntimeVersion        string
	ComputerUseState      func() (ComputerUseState, bool, error)
	ApplyComputerUseState func(ComputerUseState) error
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
	DesktopVersion   string            `json:"desktop_version,omitempty"`
	BuildInfo        map[string]string `json:"build_info,omitempty"`
	CapabilityDigest string            `json:"capability_digest,omitempty"`
	CapabilityCount  int               `json:"capability_count,omitempty"`
	ProtocolVersion  string            `json:"protocol_version,omitempty"`
	OS               string            `json:"os,omitempty"`
	Arch             string            `json:"arch,omitempty"`
	CorrelationID    string            `json:"correlation_id,omitempty"`
	JobID            string            `json:"job_id,omitempty"`
	Actor            string            `json:"actor,omitempty"`
	BoundDevice      string            `json:"bound_device,omitempty"`
	IdempotencyKey   string            `json:"idempotency_key,omitempty"`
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
	config      Config
	identity    Identity
	registry    *engine.Registry
	receiptInit sync.Once
	receipts    *mutationReceiptCache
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
	return &Runner{config: normalized, identity: identity, registry: registry}, nil
}
