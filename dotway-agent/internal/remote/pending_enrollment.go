package remote

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const pendingEnrollmentFile = "pending-enrollment.json"

// The Gateway keeps only a one-time code hash and refuses a second Begin for
// an unexpired pending device. This short-lived local cache lets an explicit
// retry reopen its existing verification link without rotating identity.
type pendingEnrollmentCache struct {
	Schema    int       `json:"schema"`
	Server    string    `json:"server"`
	DeviceID  string    `json:"device_id"`
	RequestID string    `json:"request_id"`
	Code      string    `json:"code"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

var ErrPendingVerificationUnavailable = errors.New("Dotway verification link is unavailable or expired; finish the sign-in page already opened, or retry after the pending approval expires")

func clearPendingEnrollment(stateDir string) error {
	err := os.Remove(filepath.Join(stateDir, pendingEnrollmentFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

const verificationCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func normalizeVerificationCode(value string) (string, bool) {
	code := strings.ToUpper(strings.TrimSpace(value))
	if len(code) == 9 && code[4] == '-' {
		raw := code[:4] + code[5:]
		for _, ch := range raw {
			if !strings.ContainsRune(verificationCodeAlphabet, ch) {
				return "", false
			}
		}
		return code, true
	}
	if len(code) == 8 {
		for _, ch := range code {
			if !strings.ContainsRune(verificationCodeAlphabet, ch) {
				return "", false
			}
		}
		return code[:4] + "-" + code[4:], true
	}
	if len(code) == 12 {
		if _, err := hex.DecodeString(code); err == nil {
			return code, true
		}
	}
	return "", false
}

func validVerificationCode(code string) bool {
	_, ok := normalizeVerificationCode(code)
	return ok
}

func (c *Client) cachePendingEnrollment(pair Pairing, code string) error {
	if !validVerificationCode(code) {
		return errors.New("Dotway Gateway returned an invalid verification code")
	}
	now := time.Now().UTC()
	expires := now.Add(10 * time.Minute)
	if pair.Expires != "" {
		serverExpiry, err := time.Parse(time.RFC3339, pair.Expires)
		if err != nil || !serverExpiry.After(now) {
			return errors.New("Dotway Gateway returned an invalid approval expiry")
		}
		if serverExpiry.Before(expires) {
			expires = serverExpiry
		}
	}
	displayCode, ok := normalizeVerificationCode(code)
	if !ok {
		return errors.New("Dotway Gateway returned an invalid verification code")
	}
	value := pendingEnrollmentCache{
		Schema: 1, Server: c.config.ServerURL, DeviceID: c.identity.DeviceID,
		RequestID: pair.RequestID, Code: displayCode, IssuedAt: now, ExpiresAt: expires,
	}
	return atomicWriteJSON(filepath.Join(c.config.StateDir, pendingEnrollmentFile), value, 0o600)
}

func (c *Client) resumePendingEnrollment(pair Pairing) (Enrollment, error) {
	unavailable := func() (Enrollment, error) {
		_ = clearPendingEnrollment(c.config.StateDir)
		return Enrollment{}, ErrPendingVerificationUnavailable
	}
	file, err := os.Open(filepath.Join(c.config.StateDir, pendingEnrollmentFile))
	if err != nil {
		return unavailable()
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		_ = file.Close()
		return unavailable()
	}
	raw, err := io.ReadAll(io.LimitReader(file, 8193))
	_ = file.Close()
	if err != nil || len(raw) > 8192 {
		return unavailable()
	}
	var value pendingEnrollmentCache
	now := time.Now().UTC()
	if json.Unmarshal(raw, &value) != nil || value.Schema != 1 ||
		value.Server != c.config.ServerURL || value.Server != pair.Server ||
		value.DeviceID != c.identity.DeviceID || value.DeviceID != pair.DeviceID ||
		value.RequestID != pair.RequestID || !validVerificationCode(value.Code) ||
		value.IssuedAt.IsZero() || value.IssuedAt.After(now) ||
		!value.ExpiresAt.After(now) || value.ExpiresAt.After(value.IssuedAt.Add(10*time.Minute)) {
		return unavailable()
	}
	if pair.Expires != "" {
		serverExpiry, err := time.Parse(time.RFC3339, pair.Expires)
		if err != nil || !serverExpiry.After(now) || value.ExpiresAt.After(serverExpiry) {
			return unavailable()
		}
	}
	return Enrollment{
		Pairing: pair, Status: "pending", Code: value.Code,
		VerificationURL: c.config.ServerURL + "/portal/verify?user_code=" + value.Code,
	}, nil
}
