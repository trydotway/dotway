package remote

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/contracts"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/tools"
	"github.com/coder/websocket"
)

const maxConcurrentRemoteRequests = 16

type session struct {
	language                  badgeLanguage
	done                      <-chan struct{}
	runner                    *Runner
	conn                      *websocket.Conn
	write                     sync.Mutex
	active                    sync.Mutex
	jobs                      map[string]context.CancelFunc
	requestSlots              chan struct{}
	fileTransfers             tools.FileTransfers
	stopSession               context.CancelFunc
	disconnectRequested       atomic.Bool
	routeReady                atomic.Bool
	lastResult                atomic.Int64 // Unix nanoseconds
	routeAckRequired          bool
	computerUseStateSupported bool
	binaryFrames              bool
	onlineUpdates             bool
	protocol                  string
	attemptID                 string
	origin                    string
}

type lifecycleAuditFunc func(event, outcome string, details map[string]any)

func defaultLifecycleAudit(event, outcome string, details map[string]any) {
	if mgr, err := policy.Global(); err == nil {
		mgr.Audit(event, outcome, details)
	}
}

func writeLifecycleDiagnostic(stateDir, state string, details map[string]any, audit lifecycleAuditFunc) error {
	err := WriteLifecycle(stateDir, state, details)
	diagnostic := make(map[string]any, len(details)+2)
	diagnostic["state"] = state
	for key, value := range details {
		diagnostic[key] = value
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
		diagnostic["write_error"] = err.Error()
	}
	if audit != nil {
		audit("agent.lifecycle", outcome, diagnostic)
	}
	return err
}

func (r *Runner) writeLifecycle(state string, details map[string]any) error {
	return writeLifecycleDiagnostic(r.config.StateDir, state, details, defaultLifecycleAudit)
}

func (r *Runner) finishStopped(err error) error {
	_ = r.writeLifecycle("stopped", map[string]any{
		"device_id": r.identity.DeviceID, "reason": "agent_stopped",
	})
	return err
}

func (r *Runner) Run(ctx context.Context) error {
	if r.e2eeTransfers != nil {
		defer r.e2eeTransfers.Close()
		if err := r.e2eeTransfers.Recover(filepath.Join(r.config.StateDir, "e2ee-staging")); err != nil {
			r.config.Logger.Printf("state=starting device=%s error=%v", r.identity.DeviceID, err)
		}
	}
	backoff := time.Second
	for {
		connected, err := r.connectOnceState(ctx)
		if ctx.Err() != nil {
			return r.finishStopped(ctx.Err())
		}
		if errors.Is(err, errRemoteDisconnectRequested) {
			_ = r.writeLifecycle("stopped", map[string]any{
				"device_id": r.identity.DeviceID, "reason": "remote_agent_disconnect",
				"operating_system_shutdown": false, "enrollment_preserved": true,
			})
			return nil
		}
		if AuthenticationFailure(err) {
			state := "auth_required"
			if errors.Is(err, ErrRevoked) {
				state = "revoked"
			}
			_ = r.writeLifecycle(state, map[string]any{
				"device_id": r.identity.DeviceID, "reason": err.Error(),
			})
			return err
		}
		backoff = reconnectBackoffAfterSession(backoff, connected)
		state, reason := "reconnecting", "transport_disconnected"
		delay := min(backoff+reconnectJitter(backoff/4), r.config.MaxBackoff)
		if r.suspended = errors.Is(err, ErrSuspended); r.suspended {
			state, reason = FailureLifecycle(err)
			delay, backoff = suspendedRetry+reconnectJitter(suspendedRetry/4), time.Second/2
		}
		_ = r.writeLifecycle(state, map[string]any{
			"device_id": r.identity.DeviceID, "reason": reason,
		})
		r.config.Logger.Printf("state=%s device=%s error=%v", state, r.identity.DeviceID, err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return r.finishStopped(ctx.Err())
		case <-timer.C:
		}
		backoff *= 2
		if backoff > r.config.MaxBackoff {
			backoff = r.config.MaxBackoff
		}
	}
}

func (r *Runner) ConnectOnce(ctx context.Context) error {
	_, err := r.connectOnceState(ctx)
	return err
}

var (
	errCapabilityProtocolFallback = errors.New("retry Agent connection with legacy capability protocol")
	errRemoteDisconnectRequested  = errors.New("remote Agent disconnect requested after response")
)

func (r *Runner) connectOnceState(ctx context.Context) (bool, error) {
	manifest, err := contracts.ComputeManifest(r.registry.Tools())
	if err != nil {
		return false, err
	}
	if connected, err := r.connectDirect(ctx, manifest); connected || ctx.Err() != nil {
		return connected, err
	}
	connected, err := r.connectOnceProtocol(ctx, manifest, CapabilityProtocol, r.config.ServerURL)
	if errors.Is(err, errCapabilityProtocolFallback) {
		r.config.Logger.Printf("state=protocol_fallback preferred=%s fallback=%s", CapabilityProtocol, LegacyCapabilityProtocol)
		return r.connectOnceProtocol(ctx, manifest, LegacyCapabilityProtocol, r.config.ServerURL)
	}
	return connected, err
}

func (r *Runner) connectOnceProtocol(ctx context.Context, manifest contracts.Manifest, protocol, origin string) (bool, error) {
	attemptID, err := randomNonce()
	if err != nil {
		return false, err
	}
	if !r.suspended { // asking again is no news for the person who looks at the status
		_ = r.writeLifecycle("connecting", map[string]any{
			"device_id": r.identity.DeviceID, "gateway": origin, "capability_protocol": protocol,
			"connection_attempt_id": attemptID,
		})
	}
	ts := timestamp()
	nonce, err := randomNonce()
	if err != nil {
		return false, err
	}
	signature, err := r.identity.Sign("CONNECT", r.identity.DeviceID, ts, nonce)
	if err != nil {
		return false, err
	}
	endpoint, err := agentWebSocketURL(origin)
	if err != nil {
		return false, err
	}
	headers := http.Header{}
	headers.Set("X-DOTB-Device", r.identity.DeviceID)
	headers.Set("X-DOTB-Timestamp", ts)
	headers.Set("X-DOTB-Nonce", nonce)
	headers.Set("X-DOTB-Signature", signature)
	headers.Set("X-DOTB-Agent-Version", r.config.AgentVersion)
	headers.Set("X-DOTB-Runtime-Version", r.config.RuntimeVersion)
	headers.Set("X-DOTB-Capability-Digest", manifest.Digest)
	headers.Set("X-DOTB-Capability-Count", fmt.Sprintf("%d", manifest.Count))
	headers.Set("X-DOTB-Capability-Protocol", protocol)
	headers.Set("X-DOTB-Connection-Attempt", attemptID)
	if protocol == CapabilityProtocol {
		features := []string{TaskContextFeature, BadgeLocaleFeature, RouteReadyFeature, ComputerUseStateFeature, BinaryFrameFeature}
		if r.config.Updates != nil {
			features = append(features, OnlineUpdateFeature)
		}
		headers.Set("X-DOTB-Features", strings.Join(features, ","))
	}
	headers.Set("X-DOTB-OS", runtime.GOOS)
	headers.Set("X-DOTB-Arch", runtime.GOARCH)

	dialCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	conn, response, err := websocket.Dial(dialCtx, endpoint, &websocket.DialOptions{
		HTTPHeader: headers, CompressionMode: websocket.CompressionDisabled,
	})
	cancel()
	if err != nil {
		if response != nil {
			switch response.StatusCode {
			case http.StatusUnauthorized:
				return false, ErrApprovalRequired
			case http.StatusForbidden:
				return false, ErrRevoked
			case http.StatusLocked:
				return false, ErrSuspended
			case http.StatusUpgradeRequired:
				if protocol == CapabilityProtocol {
					return false, errCapabilityProtocolFallback
				}
				return false, errors.New("Dotway Gateway requires a newer capability protocol")
			}
		}
		return false, fmt.Errorf("Dotway Gateway transport unavailable: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "Dotway Agent session ended")
	conn.SetReadLimit(16 << 20)
	routeAckRequired, stateSupported, binaryFrames, onlineUpdates := false, false, false, false
	if response != nil {
		for _, feature := range strings.Split(response.Header.Get("X-DOTB-Gateway-Features"), ",") {
			switch strings.TrimSpace(feature) {
			case RouteReadyFeature:
				routeAckRequired = true
			case ComputerUseStateFeature:
				stateSupported = true
			case BinaryFrameFeature:
				binaryFrames = true
			case OnlineUpdateFeature:
				onlineUpdates = r.config.Updates != nil
			}
		}
	}
	sessionCtx, stop := context.WithCancel(ctx)
	s := &session{
		done: sessionCtx.Done(), runner: r, conn: conn, jobs: map[string]context.CancelFunc{},
		requestSlots: make(chan struct{}, maxConcurrentRemoteRequests), stopSession: stop,
		protocol: protocol, routeAckRequired: routeAckRequired, attemptID: attemptID, origin: origin,
		computerUseStateSupported: stateSupported, binaryFrames: binaryFrames, onlineUpdates: onlineUpdates,
	}
	s.initBadgeLanguage()
	lifecycleState := "ready"
	lifecycleReason := "legacy_transport_authenticated"
	if routeAckRequired {
		lifecycleState = "initializing_tools"
		lifecycleReason = "awaiting_routed_tools_proof"
	} else {
		s.routeReady.Store(true)
	}
	_ = r.writeLifecycle(lifecycleState, map[string]any{
		"device_id": r.identity.DeviceID, "gateway": origin,
		"agent_version": r.config.AgentVersion, "runtime_version": r.config.RuntimeVersion,
		"capability_digest": manifest.Digest, "capability_count": manifest.Count, "capability_protocol": protocol,
		"reason": lifecycleReason, "connection_attempt_id": attemptID,
	})
	r.config.Logger.Printf("state=%s device=%s tools=%d reason=%s", lifecycleState, r.identity.DeviceID, manifest.Count, lifecycleReason)
	if !routeAckRequired {
		s.announceReady()
	}

	defer stop()
	defer s.fileTransfers.Close()
	heartbeatErr := make(chan error, 1)
	go func() {
		heartbeatErr <- s.heartbeatLoop(sessionCtx, manifest, protocol)
	}()
	if onlineUpdates {
		go s.followUpdates(sessionCtx)
	}
	silent := make(chan error, 1)
	go func() {
		every, patience := livenessEvery, livenessPatience
		if r.liveness > 0 {
			every, patience = r.liveness, r.liveness
		}
		if err := s.watchGateway(sessionCtx, every, patience); errors.Is(err, errGatewaySilent) {
			silent <- err
			stop()
		}
	}()
	readErr := s.readLoop(sessionCtx)
	stop()
	s.cancelAll()
	if s.disconnectRequested.Load() {
		return true, errRemoteDisconnectRequested
	}
	select {
	case err = <-silent:
		return true, err
	default:
	}
	select {
	case err = <-heartbeatErr:
	default:
		err = readErr
	}
	if err == nil {
		err = readErr
	}
	return true, err
}

func agentWebSocketURL(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", errors.New("invalid Dotway Gateway scheme")
	}
	u.Path = "/agent/v3/connect"
	return u.String(), nil
}

func reconnectBackoffAfterSession(current time.Duration, connected bool) time.Duration {
	if connected {
		return time.Second
	}
	return current
}

func reconnectJitter(max time.Duration) time.Duration {
	if max <= 0 {
		return 0
	}
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return 0
	}
	return time.Duration(binary.LittleEndian.Uint64(value[:]) % uint64(max))
}

func (s *session) heartbeatLoop(ctx context.Context, manifest contracts.Manifest, protocol string) error {
	sendHeartbeat := func() error {
		var report ReleaseReport
		if s.runner.config.Release != nil {
			report = s.runner.config.Release()
		}
		stage := "initializing_tools"
		if s.routeReady.Load() {
			stage = "ready"
		}
		return s.send(ctx, Frame{
			Type: "heartbeat", Stage: stage, CorrelationID: s.attemptID,
			AgentVersion: s.runner.config.AgentVersion, RuntimeVersion: s.runner.config.RuntimeVersion,
			DesktopVersion: report.DesktopVersion, BuildInfo: report.BuildInfo,
			CapabilityDigest: manifest.Digest, CapabilityCount: manifest.Count,
			ProtocolVersion: protocol, OS: runtime.GOOS, Arch: runtime.GOARCH,
		})
	}
	lastStateRevision := int64(0)
	sendComputerUseState := func(force bool) error {
		// An older Gateway closes the connection on this frame, for example
		// after a rollback. The local state still applies and is sent later.
		if s.runner.config.ComputerUseState == nil || !s.computerUseStateSupported {
			return nil
		}
		state, ok, err := s.runner.config.ComputerUseState()
		// "portal" is the Gateway's own setting, mirrored here.
		if err != nil || !ok || state.Revision <= 0 || state.Source == "portal" {
			return err
		}
		if !force && state.Revision == lastStateRevision {
			return nil
		}
		copyState := state
		if err := s.send(ctx, Frame{Type: "computer_use_state", ComputerUseState: &copyState}); err != nil {
			return err
		}
		lastStateRevision = state.Revision
		return nil
	}
	if err := sendHeartbeat(); err != nil {
		return err
	}
	if err := sendComputerUseState(true); err != nil {
		return err
	}
	heartbeatTicker := time.NewTicker(s.runner.config.Heartbeat)
	stateTicker := time.NewTicker(time.Second)
	defer heartbeatTicker.Stop()
	defer stateTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-heartbeatTicker.C:
			if err := sendHeartbeat(); err != nil {
				return err
			}
		case <-stateTicker.C:
			if err := sendComputerUseState(false); err != nil {
				return err
			}
		}
	}
}

func (s *session) markRouteReady() error {
	if !s.routeAckRequired {
		return errors.New("Dotway Gateway sent route readiness without negotiating it")
	}
	if !s.routeReady.CompareAndSwap(false, true) {
		return nil
	}
	manifest, err := contracts.ComputeManifest(s.runner.registry.Tools())
	if err != nil {
		s.routeReady.Store(false)
		return err
	}
	err = s.runner.writeLifecycle("ready", map[string]any{
		"device_id": s.runner.identity.DeviceID, "gateway": s.origin,
		"agent_version": s.runner.config.AgentVersion, "runtime_version": s.runner.config.RuntimeVersion,
		"capability_digest": manifest.Digest, "capability_count": manifest.Count, "capability_protocol": s.protocol,
		"reason": "routed_tools_verified", "connection_attempt_id": s.attemptID,
	})
	if err != nil {
		s.routeReady.Store(false)
		return err
	}
	s.runner.config.Logger.Printf("state=ready device=%s tools=%d reason=routed_tools_verified", s.runner.identity.DeviceID, manifest.Count)
	s.announceReady()
	return nil
}

func (s *session) announceReady() {
	if s.runner.config.OnReady != nil {
		s.runner.config.OnReady(&s.language.vietnamese)
	}
}

func (s *session) readLoop(ctx context.Context) error {
	defer func() {
		if s.runner.config.RetireTaskContext != nil {
			s.runner.config.RetireTaskContext("agent_session_disconnected")
		}
	}()
	for {
		var frame Frame
		if err := s.readFrame(ctx, &frame); err != nil {
			return err
		}
		switch frame.Type {
		case "request":
			if !validRequestID(frame.ID) {
				return errors.New("Dotway Gateway sent an invalid request ID")
			}
			select {
			case s.requestSlots <- struct{}{}:
				go func(request Frame) {
					defer func() { <-s.requestSlots }()
					s.handleRequest(ctx, request)
				}(frame)
			default:
				s.sendResult(ctx, frame.ID, toolError("AGENT_BUSY", "Dotway Agent request concurrency limit reached"))
			}
		case "cancel":
			if !validRequestID(frame.ID) {
				return errors.New("Dotway Gateway sent an invalid cancellation ID")
			}
			s.cancel(frame.ID)
		case "badge_locale":
			s.applyBadgeLanguage(frame.BadgeLocale)
		case "update_offer":
			if !s.onlineUpdates {
				return errors.New("Dotway Gateway sent an update without negotiating it")
			}
			var offer UpdateOffer
			if decodePayload(frame.Payload, &offer) == nil {
				s.runner.config.Updates.Offer(offer)
			}
		case "route_ready":
			if !s.routeAckRequired || frame.Stage != "ready" || frame.CorrelationID != s.attemptID {
				return errors.New("Dotway Gateway sent an invalid route readiness ACK")
			}
			if err := s.markRouteReady(); err != nil {
				return err
			}
		case "computer_use_state":
			if frame.ComputerUseState == nil || s.runner.config.ApplyComputerUseState == nil {
				return errors.New("Dotway Gateway sent an invalid Computer Use state")
			}
			if err := s.runner.config.ApplyComputerUseState(*frame.ComputerUseState); err != nil {
				return fmt.Errorf("apply Computer Use state: %w", err)
			}
		default:
			return errors.New("Dotway Gateway sent an unsupported frame")
		}
	}
}

func validRequestID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, r := range value {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// transferFailureResponse exposes only a bounded fixed-vocabulary reason. The
// underlying os.PathError can contain a private local pathname and therefore
// must never be forwarded to the Gateway or persisted in a job record.
func transferFailureResponse(payload map[string]any, err error) map[string]any {
	op, _ := payload["op"].(string)
	targetOperation := op == "open_target" || op == "write" || op == "commit"
	switch {
	case errors.Is(err, os.ErrExist):
		return toolError("TARGET_EXISTS", "transfer destination already exists")
	case errors.Is(err, os.ErrPermission) && targetOperation:
		return toolError("TARGET_DIRECTORY_UNWRITABLE", "transfer destination directory is not writable by the Dotway Agent user")
	case errors.Is(err, os.ErrPermission):
		return toolError("SOURCE_UNREADABLE", "transfer source is not readable by the Dotway Agent user")
	case errors.Is(err, os.ErrNotExist) && targetOperation:
		return toolError("TARGET_DIRECTORY_NOT_FOUND", "transfer destination directory does not exist")
	case errors.Is(err, os.ErrNotExist):
		return toolError("SOURCE_NOT_FOUND", "transfer source does not exist")
	case err.Error() == "target must be a regular file":
		return toolError("TARGET_NOT_REGULAR", "transfer destination must be a regular file")
	default:
		return toolError("TRANSFER_AGENT_FAILED", "transfer failed a local path, file, digest or IO check")
	}
}

func (s *session) handleRequest(parent context.Context, frame Frame) {
	if frame.BoundDevice != "" && frame.BoundDevice != s.runner.identity.DeviceID {
		s.sendResult(parent, frame.ID, toolError("DEVICE_ROUTE_MISMATCH", "request was bound to another Dotway device"))
		return
	}
	ctx, cancel := context.WithCancel(parent)
	if !s.track(frame.ID, cancel) {
		cancel()
		s.sendResult(parent, frame.ID, toolError("DUPLICATE_REQUEST", "duplicate Dotway request ID"))
		return
	}
	defer func() {
		cancel()
		s.untrack(frame.ID)
	}()

	var response map[string]any
	switch {
	case frame.Method == http.MethodGet && frame.Endpoint == "tools":
		response = map[string]any{"tools": s.runner.registry.Tools()}
	case frame.Method == http.MethodPost && frame.Endpoint == "call":
		response = s.invokeWithReceipt(ctx, frame)
	case frame.Method == http.MethodPost && frame.Endpoint == "receipt":
		response = s.lookupMutationReceipt(ctx, frame)
	case frame.Method == http.MethodPost && frame.Endpoint == "task-context":
		response = s.applyTaskContext(ctx, frame)
	case frame.Method == http.MethodPost && frame.Endpoint == "update" && s.onlineUpdates &&
		frame.BoundDevice == s.runner.identity.DeviceID && frameHasGrant(frame, GrantOnlineUpdate):
		response = s.startUpdate(ctx, frame)
	case frame.Method == http.MethodPost && frame.Endpoint == "file-transfer" &&
		frame.BoundDevice == s.runner.identity.DeviceID && frameHasGrant(frame, "file_transfer"):
		var err error
		op, _ := frame.Payload["op"].(string)
		if strings.HasSuffix(op, "_e2ee") {
			if s.runner.e2eeTransfers == nil {
				err = errors.New("E2EE transfer runtime unavailable")
			} else {
				response, err = s.runner.e2eeTransfers.Handle(ctx, frame.Actor, frame.JobID, frame.Payload)
			}
		} else {
			response, err = s.fileTransfers.Handle(ctx, frame.Actor, frame.JobID, frame.Payload)
		}
		if err != nil {
			response = transferFailureResponse(frame.Payload, err)
		}
	default:
		response = toolError("OPERATION_NOT_PERMITTED", "unsupported Dotway Agent operation")
	}
	action := engine.TakePostResponseAction(response)
	sendErr := s.sendResult(parent, frame.ID, response)
	s.completePostResponse(action, sendErr)
}

type taskContextWireRequest struct {
	Operation    string `json:"operation"`
	TaskID       string `json:"task_id"`
	Revision     uint64 `json:"revision"`
	DisplayTitle string `json:"display_title,omitempty"`
}

func taskContextFailure(err error) map[string]any {
	code := "TASK_CONTEXT_FAILED"
	switch {
	case errors.Is(err, tools.ErrTaskContextInvalid):
		code = "TASK_CONTEXT_INVALID"
	case errors.Is(err, tools.ErrTaskContextStale):
		code = "TASK_CONTEXT_STALE"
	case errors.Is(err, tools.ErrTaskContextConflict):
		code = "TASK_CONTEXT_CONFLICT"
	case errors.Is(err, tools.ErrTaskContextLeaseFenced):
		code = "TASK_CONTEXT_LEASE_FENCED"
	}
	return toolError(code, cleanToolError(err))
}

func (s *session) applyTaskContext(ctx context.Context, frame Frame) map[string]any {
	if s.runner.config.ApplyTaskContext == nil {
		return toolError("TASK_CONTEXT_UNSUPPORTED", "task_context_v1 is not enabled by this Agent")
	}
	raw, err := json.Marshal(frame.Payload)
	if err != nil {
		return toolError("TASK_CONTEXT_INVALID", "task context payload is invalid")
	}
	var request taskContextWireRequest
	if err = json.Unmarshal(raw, &request); err != nil {
		return toolError("TASK_CONTEXT_INVALID", "task context payload is invalid")
	}
	actor := cleanMeta(frame.Actor, 250)
	sessionID := cleanMeta(frame.ConnectorSessionID, 64)
	if actor == "" || sessionID == "" {
		return toolError("TASK_CONTEXT_INVALID", "task context requires an authenticated actor and MCP session")
	}
	ack, err := s.runner.config.ApplyTaskContext(ctx, TaskContextUpdate{
		Actor: actor, SessionID: sessionID, DeviceID: s.runner.identity.DeviceID,
		Operation: request.Operation, TaskID: request.TaskID, Revision: request.Revision, DisplayTitle: request.DisplayTitle,
	})
	if err != nil {
		return taskContextFailure(err)
	}
	state := map[string]any{
		"task_id": ack.TaskID, "revision": ack.Revision, "rendered": ack.Rendered,
		"lease_epoch": ack.LeaseEpoch, "status": ack.Status,
	}
	encoded, _ := json.Marshal(state)
	return map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": string(encoded)}},
		"structuredContent": state,
	}
}

func (s *session) invoke(ctx context.Context, frame Frame) map[string]any {
	name, _ := frame.Payload["name"].(string)
	if name == "" {
		return toolError("INVALID_REQUEST", "tool name is required")
	}
	args, _ := frame.Payload["arguments"].(map[string]any)
	ctx = engine.WithExecutionMeta(ctx, engine.ExecutionMeta{
		CorrelationID:   cleanMeta(frame.CorrelationID, 128),
		JobID:           cleanMeta(frame.JobID, 64),
		Actor:           cleanMeta(frame.Actor, 250),
		DeviceID:        s.runner.identity.DeviceID,
		SessionID:       cleanMeta(frame.ConnectorSessionID, 64),
		IdempotencyKey:  cleanMeta(frame.IdempotencyKey, 256),
		TaskTitle:       cleanMeta(frame.TaskTitle, 256),
		AgentName:       cleanMeta(frame.AgentName, 64),
		ComputerUse:     frameHasGrant(frame, GrantComputerUse),
		BadgeVietnamese: &s.language.vietnamese,
		SessionDone:     s.done,
	})
	result, err := s.runner.registry.Call(ctx, name, args)
	if err != nil {
		code := "TOOL_EXECUTION_FAILED"
		switch {
		case errors.Is(err, computer.ErrComputerUseDisabled):
			code = "COMPUTER_USE_DISABLED"
		case errors.Is(err, computer.ErrConsentRequired):
			code = "CONSENT_REQUIRED"
		case errors.Is(err, computer.ErrProtectedSurface):
			code = "PROTECTED_SURFACE"
		case errors.Is(err, computer.ErrCaptureInvalid):
			code = "CAPTURE_INVALID"
		case errors.Is(err, computer.ErrUnavailable):
			code = "UNAVAILABLE"
		}
		return toolError(code, cleanToolError(err))
	}
	switch value := result.(type) {
	case map[string]any:
		return value
	default:
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": fmt.Sprint(value)}}}
	}
}

func cleanMeta(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) > max || strings.ContainsAny(value, "\r\n\t") {
		return ""
	}
	return value
}

func cleanToolError(err error) string {
	value := strings.TrimSpace(err.Error())
	if len(value) > 2000 {
		value = value[:2000]
	}
	return value
}

func toolError(code, message string) map[string]any {
	return map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": message}},
		"isError":           true,
		"structuredContent": map[string]any{"code": code, "retryable": false},
	}
}

func (s *session) sendResult(ctx context.Context, id string, response map[string]any) error {
	kind, message, err := encodeFrame(Frame{Type: "result", ID: id, Response: response}, s.binaryFrames)
	if err == nil {
		writeTimeout := 10 * time.Second
		if len(message) > 256<<10 {
			writeTimeout = 30 * time.Second
		}
		err = s.writeWithTimeout(ctx, writeTimeout, kind, message)
	}
	s.lastResult.Store(time.Now().UnixNano())
	return err
}

func (s *session) completePostResponse(action engine.PostResponseAction, sendErr error) {
	if action != engine.PostResponseDisconnectSession || !s.disconnectRequested.CompareAndSwap(false, true) {
		return
	}
	if sendErr != nil && s.runner != nil && s.runner.config.Logger != nil {
		s.runner.config.Logger.Printf("state=remote_disconnect response_delivery=failed error=%v", sendErr)
	}
	if s.stopSession != nil {
		s.stopSession()
	}
}

// writeWithTimeout starts the per-frame write budget only after the
// serialized WebSocket writer is available. Large concurrent tool results can
// spend meaningful time queued behind earlier frames; counting that queue time
// against every result's write timeout causes later results to expire before
// they can write and can destabilize an otherwise healthy Agent session.
func (s *session) writeWithTimeout(ctx context.Context, timeout time.Duration, kind websocket.MessageType, message []byte) error {
	s.write.Lock()
	defer s.write.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.conn.Write(writeCtx, kind, message)
}

func (s *session) send(ctx context.Context, frame Frame) error {
	message, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	s.write.Lock()
	defer s.write.Unlock()
	return s.conn.Write(ctx, websocket.MessageText, message)
}

func (s *session) track(id string, cancel context.CancelFunc) bool {
	s.active.Lock()
	defer s.active.Unlock()
	if _, exists := s.jobs[id]; exists {
		return false
	}
	s.jobs[id] = cancel
	return true
}

func (s *session) untrack(id string) {
	s.active.Lock()
	delete(s.jobs, id)
	s.active.Unlock()
}

func (s *session) cancel(id string) {
	s.active.Lock()
	cancel := s.jobs[id]
	s.active.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *session) cancelAll() {
	s.active.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.jobs))
	for _, cancel := range s.jobs {
		cancels = append(cancels, cancel)
	}
	s.active.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
