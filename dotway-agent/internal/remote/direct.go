package remote

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dotway.dev/agent/internal/contracts"
)

// The public Gateway has a second, faster way over CloudFront (see
// deploy/spec002/aws/DESIGN.md). It is tried first. Whatever goes wrong there,
// the Agent goes on at once over the address it is enrolled with, and only that
// address can tell it that it is revoked or not approved.

const (
	publicDirect = "https://direct.trydotway.com" // for DefaultGateway only

	// In the state folder: another HTTPS origin, or "off".
	directFile  = "direct-gateway"
	directRest  = 10 * time.Minute // after a failure
	directShort = time.Minute      // a session that ends sooner is a failure too
)

// readDirectGateway returns the second way of an Agent enrolled at server, or
// nothing. Another Gateway, for example UAT, has one only if the file names it.
func readDirectGateway(stateDir, server string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(stateDir, directFile))
	if errors.Is(err, os.ErrNotExist) {
		if server == DefaultGateway {
			return publicDirect, nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	if strings.EqualFold(value, "off") {
		return "", nil
	}
	return validateGatewayOrigin(value)
}

// connectDirect reports whether it had a session. If not, the caller goes on
// with the main address.
func (r *Runner) connectDirect(ctx context.Context, manifest contracts.Manifest) (bool, error) {
	if time.Now().Before(r.directAfter) {
		return false, nil
	}
	origin, err := readDirectGateway(r.config.StateDir, r.config.ServerURL)
	if origin == "" || origin == r.config.ServerURL {
		if err != nil {
			r.config.Logger.Printf("state=direct_ignored error=%v", err)
			r.directAfter = time.Now().Add(directRest)
		}
		return false, nil
	}
	started := time.Now()
	connected, err := r.connectOnceProtocol(ctx, manifest, CapabilityProtocol, origin)
	if ctx.Err() == nil && !errors.Is(err, errRemoteDisconnectRequested) && time.Since(started) < directShort {
		r.config.Logger.Printf("state=direct_failed gateway=%s error=%v", origin, err)
		r.directAfter = time.Now().Add(directRest)
	}
	return connected, err
}
