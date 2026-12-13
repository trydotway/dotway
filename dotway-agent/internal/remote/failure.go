package remote

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// AuthenticationFailure requires a user action. A service restart must not
// retry it or disguise it as a transient network outage.
func AuthenticationFailure(err error) bool {
	if errors.Is(err, ErrApprovalRequired) || errors.Is(err, ErrRevoked) || errors.Is(err, ErrIdentityMismatch) {
		return true
	}
	var gateway *GatewayError
	return errors.As(err, &gateway) && !gateway.Retryable &&
		(gateway.Status == http.StatusUnauthorized || gateway.Status == http.StatusForbidden ||
			gateway.Kind == "not_enrolled")
}

func FailureLifecycle(err error) (string, string) {
	switch {
	case errors.Is(err, ErrRevoked):
		return "revoked", "gateway_revoked"
	case errors.Is(err, ErrIdentityMismatch):
		return "auth_required", "identity_pairing_mismatch"
	case AuthenticationFailure(err):
		return "auth_required", "enrollment_required"
	default:
		return "failed", "agent_start_failed"
	}
}

// WaitUntilApproved keeps transient failures inside one process. Background
// startup previously exited before the Runner's reconnect loop was entered.
func (c *Client) WaitUntilApproved(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, _, err := c.EnsureApproved(ctx, false)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var gateway *GatewayError
		if !errors.As(err, &gateway) || !gateway.Retryable {
			return err
		}
		_ = WriteLifecycle(c.config.StateDir, "reconnecting", map[string]any{
			"reason": "gateway_unavailable", "device_id": c.identity.DeviceID,
		})
		delay := backoff + reconnectJitter(backoff/4)
		if delay > c.config.MaxBackoff {
			delay = c.config.MaxBackoff
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > c.config.MaxBackoff {
			backoff = c.config.MaxBackoff
		}
	}
}
