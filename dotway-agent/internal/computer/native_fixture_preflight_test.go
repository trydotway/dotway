package computer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

const fixtureHashEnv = "DOTWAY_NATIVE_FIXTURE_SHA256"

type fixtureRunConfig struct {
	mode        string
	lease       string
	expectedSHA string
}

func (cfg fixtureRunConfig) preflight(ctx context.Context, executable string, identity func() error, consent func(context.Context, bool) error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cfg.mode != "consented" && cfg.mode != "denied" {
		return "", errors.New("fixture mode must be consented or denied")
	}
	if strings.TrimSpace(cfg.lease) == "" {
		return "", errors.New("missing D-issued machine lease reference")
	}
	expected, err := hex.DecodeString(strings.TrimSpace(cfg.expectedSHA))
	if err != nil || len(expected) != sha256.Size {
		return "", errors.New("fixture requires the expected executable SHA-256")
	}
	file, err := os.Open(executable)
	if err != nil {
		return "", errors.New("cannot read fixture executable")
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", errors.New("cannot hash fixture executable")
	}
	actual := digest.Sum(nil)
	if !bytes.Equal(actual, expected) {
		return "", errors.New("fixture executable SHA-256 differs from the approved hash")
	}
	if err := identity(); err != nil {
		return "", err
	}
	if err := consent(ctx, cfg.mode == "consented"); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(actual), nil
}

func verifyFixtureMacIdentity(uid, euid int, consoleCheck func() error) error {
	if uid != 502 || euid != 502 {
		return errors.New("fixture process real and effective UID must both be dotway-uat (502)")
	}
	return consoleCheck()
}

func verifyFixtureWindowsIdentity(expectedAccount, expectedSID, account, sid string, elevated bool) error {
	if expectedAccount == "" || expectedSID == "" {
		return errors.New("approved Windows test account and SID are required")
	}
	if elevated || !strings.EqualFold(sid, expectedSID) || !strings.EqualFold(account, expectedAccount) {
		return errors.New("current Windows token is not the approved non-elevated test identity")
	}
	return nil
}

func verifyFixtureWindowsSession(consented bool, session, console uint32, checkDesktop func() error) error {
	interactive := session != 0 && session != ^uint32(0) && session == console
	if consented && !interactive {
		return errors.New("fixture process is outside the approved interactive Windows console")
	}
	if !consented && interactive {
		return errors.New("Windows denied fixture requires a noninteractive process session")
	}
	err := checkDesktop()
	if consented {
		return err
	}
	if errors.Is(err, ErrUnavailable) {
		return nil
	}
	return errors.New("Windows backend did not report the noninteractive session as unavailable")
}

func verifyFixtureMacConsent(consented, screen, accessibility, posting bool) error {
	if consented {
		if !screen {
			return errors.New("native fixture blocked by macOS Screen Recording permission")
		}
		if !accessibility || !posting {
			return errors.New("native fixture blocked by macOS Accessibility or input posting permission")
		}
		return nil
	}
	if screen && accessibility && posting {
		return errors.New("denied fixture requires an unapproved macOS capture or input permission")
	}
	return nil
}

func ensureFixtureMacRegularActivation(current func() int, setRegular func() bool) error {
	const regular = 0
	if current() == regular {
		return nil
	}
	if !setRegular() || current() != regular {
		return errors.New("cannot initialize fixture AppKit activation")
	}
	return nil
}

func verifyFixtureForeground(ctx context.Context, title string, expected Bounds, activeWindow func(context.Context) (Window, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w, err := activeWindow(ctx)
	if err != nil || w.Title != title || w.Bounds != expected {
		return errors.New("synthetic fixture lost verified foreground")
	}
	return ctx.Err()
}

func TestNativeFixturePinnedPreflight(t *testing.T) {
	const image = "synthetic executable"
	exe, err := os.CreateTemp(t.TempDir(), "fixture-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exe.WriteString(image); err != nil {
		t.Fatal(err)
	}
	if err := exe.Close(); err != nil {
		t.Fatal(err)
	}
	same := sha256.Sum256([]byte(image))
	other := sha256.Sum256([]byte("different executable"))
	pin := hex.EncodeToString(same[:])
	t.Run("reject before native probes", func(t *testing.T) {
		for _, cfg := range []fixtureRunConfig{
			{"consented", "test-only", ""},
			{"consented", "test-only", "invalid"},
			{"consented", "test-only", hex.EncodeToString(other[:])},
			{"consented", " ", pin},
			{"other", "test-only", pin},
			{"denied", "test-only", hex.EncodeToString(other[:])},
		} {
			touched := false
			got, err := cfg.preflight(t.Context(), exe.Name(), func() error { touched = true; return nil },
				func(context.Context, bool) error { touched = true; return nil })
			if err == nil || got != "" || touched {
				t.Fatal("invalid fixture preflight reached an OS probe")
			}
		}
	})
	for _, mode := range []string{"consented", "denied"} {
		t.Run(mode, func(t *testing.T) {
			cfg := fixtureRunConfig{mode, "test-only", strings.ToUpper(pin)}
			blocked := errors.New("synthetic gate denial")
			if _, err := cfg.preflight(t.Context(), exe.Name(), func() error { return blocked },
				func(context.Context, bool) error { t.Fatal("identity failure reached consent probe"); return nil }); !errors.Is(err, blocked) {
				t.Fatal("identity error was not returned")
			}
			if _, err := cfg.preflight(t.Context(), exe.Name(), func() error { return nil },
				func(context.Context, bool) error { return blocked }); !errors.Is(err, blocked) {
				t.Fatal("consent error was not returned")
			}
			got, err := cfg.preflight(t.Context(), exe.Name(), func() error { return nil },
				func(_ context.Context, allowed bool) error {
					if allowed != (mode == "consented") {
						t.Fatal("preflight applied the wrong consent expectation")
					}
					return nil
				})
			if err != nil || got != pin {
				t.Fatalf("verified fixture digest=%q error=%v", got, err)
			}
		})
	}
}

func TestNativeFixtureIdentityAndConsent(t *testing.T) {
	for _, ids := range [][2]int{{501, 502}, {502, 501}, {0, 0}} {
		if err := verifyFixtureMacIdentity(ids[0], ids[1], func() error { t.Fatal("invalid UID reached console probe"); return nil }); err == nil {
			t.Fatal("unexpected macOS identity authorized")
		}
	}
	if err := verifyFixtureMacIdentity(502, 502, func() error { return ErrUnavailable }); !errors.Is(err, ErrUnavailable) {
		t.Fatal("macOS console mismatch was not returned")
	}
	const account, sid = "FIXTURE\\test", "fixture-sid"
	for _, tc := range []struct {
		account, sid string
		elevated     bool
	}{
		{account, "another-sid", false},
		{"FIXTURE\\other", sid, false},
		{account, sid, true},
	} {
		if err := verifyFixtureWindowsIdentity(account, sid, tc.account, tc.sid, tc.elevated); err == nil {
			t.Fatal("unexpected Windows identity authorized")
		}
	}
	if err := verifyFixtureWindowsIdentity(account, sid, strings.ToLower(account), sid, false); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][2]uint32{{0, 1}, {2, 1}, {1, ^uint32(0)}} {
		if err := verifyFixtureWindowsSession(true, ids[0], ids[1], func() error { t.Fatal("wrong session reached desktop probe"); return nil }); err == nil {
			t.Fatal("wrong Windows session was accepted")
		}
	}
	if err := verifyFixtureWindowsSession(false, 1, 1, func() error { return ErrUnavailable }); err == nil {
		t.Fatal("generic desktop failure qualified as a noninteractive denial")
	}
	if err := verifyFixtureWindowsSession(false, 2, 1, func() error { return ErrUnavailable }); err != nil {
		t.Fatal(err)
	}
	for _, permissions := range [][3]bool{{false, true, true}, {true, false, true}, {true, true, false}} {
		if err := verifyFixtureMacConsent(true, permissions[0], permissions[1], permissions[2]); err == nil {
			t.Fatal("a missing macOS permission was accepted")
		}
		if err := verifyFixtureMacConsent(false, permissions[0], permissions[1], permissions[2]); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyFixtureMacConsent(false, true, true, true); err == nil {
		t.Fatal("macOS denied mode accepted full consent")
	}
}

func TestFixtureMacRegularActivation(t *testing.T) {
	t.Run("already regular", func(t *testing.T) {
		calls := 0
		if err := ensureFixtureMacRegularActivation(func() int { return 0 }, func() bool {
			calls++
			return false
		}); err != nil {
			t.Fatal(err)
		}
		if calls != 0 {
			t.Fatal("already-Regular AppKit state attempted an unnecessary policy transition")
		}
	})
	t.Run("transition to regular", func(t *testing.T) {
		policy := 1
		if err := ensureFixtureMacRegularActivation(func() int { return policy }, func() bool {
			policy = 0
			return true
		}); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct {
		name string
		set  func(*int) bool
	}{
		{"transition rejected", func(*int) bool { return false }},
		{"transition did not stick", func(*int) bool { return true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := 1
			if err := ensureFixtureMacRegularActivation(func() int { return policy }, func() bool {
				return tc.set(&policy)
			}); err == nil {
				t.Fatal("invalid AppKit activation state was accepted")
			}
		})
	}
}

func TestNativeFixtureForegroundGuard(t *testing.T) {
	const title = "synthetic fixture"
	bounds := Bounds{X: 20, Y: 30, Width: 320, Height: 240}
	for _, w := range []Window{
		{Title: "foreign", Bounds: bounds},
		{Title: title, Bounds: Bounds{Width: 320, Height: 240}},
	} {
		if err := verifyFixtureForeground(t.Context(), title, bounds, func(context.Context) (Window, error) { return w, nil }); err == nil {
			t.Fatal("foreground loss allowed a fixture operation")
		}
	}
	if err := verifyFixtureForeground(t.Context(), title, bounds, func(context.Context) (Window, error) {
		return Window{Title: title, Bounds: bounds}, ErrUnavailable
	}); err == nil {
		t.Fatal("failed foreground probe allowed a fixture operation")
	}
	if err := verifyFixtureForeground(t.Context(), title, bounds, func(context.Context) (Window, error) {
		return Window{Title: title, Bounds: bounds}, nil
	}); err != nil {
		t.Fatal(err)
	}
}
