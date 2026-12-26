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
	case errors.Is(err, ErrSuspended):
		return "suspended", "plan_limit"
	case errors.Is(err, ErrIdentityMismatch):
		return "auth_required", "identity_pairing_mismatch"
	case AuthenticationFailure(err):
		return "auth_required", "enrollment_required"
	default:
		return "failed", "agent_start_failed"
	}
}

// suspendedRetry is how often a computer paused by the plan asks again. Once the
// owner restores it in the Portal it is back within this time, and nobody has to
// go to it.
var suspendedRetry = time.Minute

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
		suspended := errors.Is(err, ErrSuspended)
		if !suspended && (!errors.As(err, &gateway) || !gateway.Retryable) {
			return err
		}
		state, reason := "reconnecting", "gateway_unavailable"
		delay := min(backoff+reconnectJitter(backoff/4), c.config.MaxBackoff)
		if suspended {
			state, reason = FailureLifecycle(err)
			delay, backoff = suspendedRetry+reconnectJitter(suspendedRetry/4), time.Second/2
		}
		_ = WriteLifecycle(c.config.StateDir, state, map[string]any{
			"reason": reason, "device_id": c.identity.DeviceID,
		})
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
