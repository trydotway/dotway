package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
)

type GatewayError struct {
	Status     int
	Kind       string
	Retryable  bool
	RetryAfter time.Duration
}

func (e *GatewayError) Error() string {
	if e.Status > 0 {
		return fmt.Sprintf("Dotway Gateway request failed (%s, HTTP %d)", e.Kind, e.Status)
	}
	return "Dotway Gateway request failed (" + e.Kind + ")"
}

type Client struct {
	config   Config
	identity Identity
}

func NewClient(config Config, identity Identity) (*Client, error) {
	normalized, err := normalizeConfig(config)
	if err != nil {
		return nil, err
	}
	if identity.DeviceID == "" {
		return nil, errors.New("Dotway identity is required")
	}
	return &Client{config: normalized, identity: identity}, nil
}

func normalizeConfig(config Config) (Config, error) {
	if strings.TrimSpace(config.ServerURL) == "" {
		config.ServerURL = DefaultGateway
	}
	origin, err := validateGatewayOrigin(config.ServerURL)
	if err != nil {
		return Config{}, err
	}
	config.ServerURL = origin
	config.StateDir, err = ResolveStateDir(config.StateDir)
	if err != nil {
		return Config{}, err
	}
	if config.DeviceName == "" {
		name, hostErr := os.Hostname()
		if hostErr != nil {
			name = "Dotway Device"
		}
		config.DeviceName = cleanDeviceName(name)
	}
	// Fallbacks follow the single build identity (version policy); callers
	// such as the CLI normally pass both values explicitly.
	if config.AgentVersion == "" {
		config.AgentVersion = buildinfo.Version
	}
	if config.RuntimeVersion == "" {
		config.RuntimeVersion = "dotway-go-" + buildinfo.Version
	}
	if config.Release == nil {
		config.Release = DefaultReleaseReport()
	}
	if config.Heartbeat == 0 {
		config.Heartbeat = 20 * time.Second
	}
	if config.Heartbeat < time.Second || config.Heartbeat > time.Minute {
		return Config{}, errors.New("invalid Dotway heartbeat interval")
	}
	if config.MaxBackoff == 0 {
		config.MaxBackoff = 30 * time.Second
	}
	if config.MaxBackoff < time.Second || config.MaxBackoff > 5*time.Minute {
		return Config{}, errors.New("invalid Dotway reconnect backoff")
	}
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if config.Logger == nil {
		config.Logger = log.New(os.Stderr, "dotway-agent ", log.LstdFlags|log.Lmicroseconds)
	}
	return config, nil
}

func validateGatewayOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid Dotway Gateway origin")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("Dotway Gateway must be an origin without a path")
	}
	if u.Scheme != "https" {
		host := u.Hostname()
		if u.Scheme != "http" || !(host == "localhost" || net.ParseIP(host).IsLoopback()) {
			return "", errors.New("Dotway Gateway requires HTTPS; loopback HTTP is allowed for tests")
		}
	}
	u.Path, u.RawPath = "", ""
	return strings.TrimSuffix(u.String(), "/"), nil
}

func cleanDeviceName(value string) string {
	var b strings.Builder
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || strings.ContainsRune(" ._-", r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
		if b.Len() >= 64 {
			break
		}
	}
	value = strings.TrimSpace(b.String())
	if value == "" {
		return "Dotway Device"
	}
	return value
}

func randomNonce() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func timestamp() string {
	return fmt.Sprintf("%d", time.Now().Unix())
}

func platformName() string {
	if runtime.GOOS == "windows" {
		return "windows"
	}
	return runtime.GOOS
}

func (c *Client) postJSON(ctx context.Context, route string, input any, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.ServerURL+route, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return &GatewayError{Kind: "network", Retryable: true}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil {
		return &GatewayError{Status: resp.StatusCode, Kind: "invalid_response", Retryable: true}
	}
	if len(raw) > 1<<20 {
		return &GatewayError{Status: resp.StatusCode, Kind: "oversized_response"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var payload struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(raw, &payload)
		if payload.Code == "DEVICE_SUSPENDED" {
			return ErrSuspended
		}
		kind := strings.TrimSpace(payload.Error)
		if kind == "" {
			kind = "http_error"
		}
		gatewayErr := &GatewayError{Status: resp.StatusCode, Kind: kind}
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			gatewayErr.Retryable = true
		case resp.StatusCode >= 500:
			gatewayErr.Retryable = true
		case resp.StatusCode == http.StatusForbidden && route == "/api/v3/enrollment/recover" && kind == "not approved":
			gatewayErr.Kind = "not_enrolled"
		}
		return gatewayErr
	}
	if err := json.Unmarshal(raw, output); err != nil {
		return &GatewayError{Status: resp.StatusCode, Kind: "invalid_response"}
	}
	return nil
}

func (c *Client) Begin(ctx context.Context) (Enrollment, error) {
	ts, nonce := timestamp(), ""
	var err error
	if nonce, err = randomNonce(); err != nil {
		return Enrollment{}, err
	}
	osName := platformName()
	signature, err := c.identity.Sign("BEGIN", c.identity.DeviceID, c.config.DeviceName, osName, ts, nonce)
	if err != nil {
		return Enrollment{}, err
	}
	var response struct {
		RequestID   string `json:"request_id"`
		Expires     string `json:"expires"`
		Code        string `json:"code"`
		AuthContext string `json:"auth_context"`
	}
	err = c.postJSON(ctx, "/api/v3/enrollment/begin", map[string]any{
		"device_id": c.identity.DeviceID, "name": c.config.DeviceName, "os": osName,
		"public_key": c.identity.PublicKey, "timestamp": ts, "nonce": nonce, "signature": signature,
	}, &response)
	if err != nil {
		return Enrollment{}, err
	}
	if response.RequestID == "" || response.Code == "" {
		return Enrollment{}, errors.New("Dotway Gateway returned an incomplete enrollment")
	}
	pairing := Pairing{
		Server: c.config.ServerURL, DeviceID: c.identity.DeviceID,
		RequestID: response.RequestID, Expires: response.Expires, AuthContext: response.AuthContext,
		ApprovalStatus: "pending",
	}
	if err := SavePairing(c.config.StateDir, pairing); err != nil {
		return Enrollment{}, err
	}
	if err := c.cachePendingEnrollment(pairing, response.Code); err != nil {
		return Enrollment{}, err
	}
	verify := c.config.ServerURL + "/portal/verify?user_code=" + url.QueryEscape(strings.ToUpper(response.Code))
	_ = WriteLifecycle(c.config.StateDir, "enrolled_offline", map[string]any{
		"device_id": c.identity.DeviceID, "reason": "awaiting_approval",
	})
	return Enrollment{Pairing: pairing, Status: "pending", VerificationURL: verify, Code: response.Code}, nil
}

func (c *Client) Recover(ctx context.Context) (Pairing, error) {
	ts, nonce := timestamp(), ""
	var err error
	if nonce, err = randomNonce(); err != nil {
		return Pairing{}, err
	}
	signature, err := c.identity.Sign("RECOVER", c.identity.DeviceID, ts, nonce)
	if err != nil {
		return Pairing{}, err
	}
	var response struct {
		DeviceID          string `json:"device_id"`
		RequestID         string `json:"request_id"`
		Status            string `json:"status"`
		AuthContext       string `json:"auth_context"`
		OwnerBinding      string `json:"owner_binding"`
		EnrollmentBinding string `json:"enrollment_binding"`
	}
	if err = c.postJSON(ctx, "/api/v3/enrollment/recover", map[string]string{
		"device_id": c.identity.DeviceID, "timestamp": ts, "nonce": nonce, "signature": signature,
	}, &response); err != nil {
		return Pairing{}, err
	}
	if response.DeviceID != c.identity.DeviceID || response.Status != "approved" || response.RequestID == "" {
		return Pairing{}, errors.New("Dotway Gateway returned an invalid recovery result")
	}
	pairing := Pairing{
		Server: c.config.ServerURL, DeviceID: c.identity.DeviceID, RequestID: response.RequestID,
		Expires:     time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		AuthContext: response.AuthContext, OwnerBinding: response.OwnerBinding,
		EnrollmentBinding: response.EnrollmentBinding, ApprovalStatus: "approved",
	}
	if err := SavePairing(c.config.StateDir, pairing); err != nil {
		return Pairing{}, err
	}
	return pairing, nil
}

func (c *Client) Status(ctx context.Context, pairing Pairing) (string, Pairing, error) {
	pairOrigin, originErr := validateGatewayOrigin(pairing.Server)
	if originErr != nil || pairOrigin != c.config.ServerURL || pairing.DeviceID != c.identity.DeviceID {
		return "", pairing, ErrIdentityMismatch
	}
	ts, nonce := timestamp(), ""
	var err error
	if nonce, err = randomNonce(); err != nil {
		return "", pairing, err
	}
	signature, err := c.identity.Sign("STATUS", pairing.RequestID, ts, nonce)
	if err != nil {
		return "", pairing, err
	}
	var response struct {
		RequestID         string `json:"request_id"`
		Status            string `json:"status"`
		AuthContext       string `json:"auth_context"`
		OwnerBinding      string `json:"owner_binding"`
		EnrollmentBinding string `json:"enrollment_binding"`
	}
	err = c.postJSON(ctx, "/api/v3/enrollment/status", map[string]string{
		"request_id": pairing.RequestID, "timestamp": ts, "nonce": nonce, "signature": signature,
	}, &response)
	if err != nil {
		return "", pairing, err
	}
	if response.RequestID != "" && response.RequestID != pairing.RequestID {
		return "", pairing, fmt.Errorf("%w: enrollment context changed", ErrIdentityMismatch)
	}
	if pairing.AuthContext != "" && response.AuthContext != pairing.AuthContext {
		return "", pairing, fmt.Errorf("%w: authentication context changed", ErrIdentityMismatch)
	}
	if pairing.OwnerBinding != "" && response.OwnerBinding != pairing.OwnerBinding {
		return "", pairing, fmt.Errorf("%w: owner binding changed", ErrIdentityMismatch)
	}
	if pairing.EnrollmentBinding != "" && response.EnrollmentBinding != pairing.EnrollmentBinding {
		return "", pairing, fmt.Errorf("%w: enrollment generation changed", ErrIdentityMismatch)
	}
	if response.Status == "suspended" { // a Gateway before 27 December 2026
		return "", pairing, ErrSuspended
	}
	pairing.AuthContext = firstValue(pairing.AuthContext, response.AuthContext)
	pairing.OwnerBinding = firstValue(pairing.OwnerBinding, response.OwnerBinding)
	pairing.EnrollmentBinding = firstValue(pairing.EnrollmentBinding, response.EnrollmentBinding)
	pairing.ApprovalStatus = response.Status
	if err := SavePairing(c.config.StateDir, pairing); err != nil {
		return "", pairing, err
	}
	return response.Status, pairing, nil
}

func firstValue(current, candidate string) string {
	if current != "" {
		return current
	}
	return candidate
}

func (c *Client) EnsureApproved(ctx context.Context, interactive bool) (Pairing, *Enrollment, error) {
	pairing, err := LoadPairing(c.config.StateDir)
	if errors.Is(err, os.ErrNotExist) {
		pairing, err = c.Recover(ctx)
		if gatewayErr := new(GatewayError); errors.As(err, &gatewayErr) && gatewayErr.Kind == "not_enrolled" {
			if !interactive {
				return Pairing{}, nil, ErrApprovalRequired
			}
			enrollment, beginErr := c.Begin(ctx)
			if beginErr != nil {
				return Pairing{}, nil, beginErr
			}
			return enrollment.Pairing, &enrollment, nil
		}
	}
	if err != nil {
		return Pairing{}, nil, err
	}
	status, pairing, err := c.Status(ctx, pairing)
	if err != nil {
		var gatewayErr *GatewayError
		// A stale local pairing may refer to a request the Gateway no longer
		// knows. Current Gateway policy reports this as 403 not_enrolled. Treat
		// it as the same recoverable enrollment state as a missing request,
		// while background mode still fails closed and waits for user action.
		if errors.As(err, &gatewayErr) && gatewayErr.Kind == "not_enrolled" {
			if !interactive {
				return Pairing{}, nil, ErrApprovalRequired
			}
			enrollment, beginErr := c.Begin(ctx)
			if beginErr != nil {
				return Pairing{}, nil, beginErr
			}
			return enrollment.Pairing, &enrollment, nil
		}
		if errors.As(err, &gatewayErr) && gatewayErr.Status == http.StatusNotFound {
			recovered, recoverErr := c.Recover(ctx)
			if recoverErr == nil {
				return recovered, nil, nil
			}
			if errors.As(recoverErr, &gatewayErr) && gatewayErr.Kind == "not_enrolled" {
				if !interactive {
					return Pairing{}, nil, ErrApprovalRequired
				}
				enrollment, beginErr := c.Begin(ctx)
				if beginErr != nil {
					return Pairing{}, nil, beginErr
				}
				return enrollment.Pairing, &enrollment, nil
			}
			return Pairing{}, nil, recoverErr
		}
		return Pairing{}, nil, err
	}
	switch status {
	case "approved":
		return pairing, nil, nil
	case "revoked", "rejected":
		return Pairing{}, nil, ErrRevoked
	case "pending":
		if interactive {
			enrollment, resumeErr := c.resumePendingEnrollment(pairing)
			if resumeErr != nil {
				return Pairing{}, nil, resumeErr
			}
			return pairing, &enrollment, nil
		}
		return Pairing{}, nil, ErrApprovalRequired
	case "verified":
		if interactive {
			// The one-time code has been consumed. Keep waiting for the
			// approval already in progress in the existing browser page.
			return pairing, &Enrollment{Pairing: pairing, Status: status}, nil
		}
		return Pairing{}, nil, ErrApprovalRequired
	case "expired":
		recovered, recoverErr := c.Recover(ctx)
		if recoverErr == nil {
			return recovered, nil, nil
		}
		var gatewayErr *GatewayError
		if errors.As(recoverErr, &gatewayErr) && gatewayErr.Kind == "not_enrolled" {
			if !interactive {
				return Pairing{}, nil, ErrApprovalRequired
			}
			enrollment, beginErr := c.Begin(ctx)
			if beginErr != nil {
				return Pairing{}, nil, beginErr
			}
			return enrollment.Pairing, &enrollment, nil
		}
		return Pairing{}, nil, recoverErr
	default:
		return Pairing{}, nil, fmt.Errorf("unexpected Dotway enrollment state %q", status)
	}
}

func (c *Client) Unenroll(ctx context.Context) error {
	ts, nonce := timestamp(), ""
	var err error
	if nonce, err = randomNonce(); err != nil {
		return err
	}
	signature, err := c.identity.Sign("UNENROLL", c.identity.DeviceID, ts, nonce)
	if err != nil {
		return err
	}
	var response struct {
		Status string `json:"status"`
	}
	err = c.postJSON(ctx, "/api/v3/enrollment/unenroll", map[string]string{
		"device_id": c.identity.DeviceID, "timestamp": ts, "nonce": nonce, "signature": signature,
	}, &response)
	if err != nil {
		return err
	}
	if response.Status != "revoked" {
		return errors.New("Dotway Gateway returned an invalid unenrollment result")
	}
	return ClearAuthorization(c.config.StateDir, true)
}

func (c *Client) WaitApproved(ctx context.Context, pairing Pairing) (Pairing, error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		status, updated, err := c.Status(ctx, pairing)
		if err != nil {
			return Pairing{}, err
		}
		pairing = updated
		switch status {
		case "approved":
			return pairing, nil
		case "revoked", "rejected", "expired":
			return Pairing{}, fmt.Errorf("Dotway enrollment %s", status)
		}
		select {
		case <-ctx.Done():
			return Pairing{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
