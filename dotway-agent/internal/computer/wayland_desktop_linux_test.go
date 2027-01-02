//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func protection(protected bool, reason string, known bool) sessionProtection {
	return func(context.Context) (bool, string, bool) { return protected, reason, known }
}

func TestWaylandUnknownSessionCountsAsLocked(t *testing.T) {
	unknown, open := protection(false, "", false), protection(false, "", true)
	for _, tc := range []struct {
		name              string
		own, user, shield sessionProtection
		allowed           bool
	}{
		{"own session open", open, unknown, unknown, true},
		{"found through the user", unknown, open, open, true},
		{"no session known", unknown, unknown, open, false},
		{"own session locked", protection(true, "locked", true), open, open, false},
		{"user session locked", unknown, protection(true, "locked", true), open, false},
		{"shield before the lock", open, open, protection(true, "shield", true), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := waylandUnlockedWith(t.Context(), tc.own, tc.user, tc.shield)
			if tc.allowed != (err == nil) {
				t.Fatalf("err=%v", err)
			}
			if err != nil && (!errors.Is(err, ErrProtectedSurface) || !errors.Is(err, ErrUnavailable)) {
				t.Fatalf("untyped refusal: %v", err)
			}
		})
	}
}

func TestWaylandDisplaySessionValue(t *testing.T) {
	path := dbus.ObjectPath("/org/freedesktop/login1/session/_31")
	if got, ok := logindDisplaySession([]any{"1", path}); !ok || got != path {
		t.Fatalf("session=%q ok=%v", got, ok)
	}
	for _, value := range []any{nil, "1", []any{"1"}, []any{"", dbus.ObjectPath("/")}, []any{"1", dbus.ObjectPath("/")}, []any{"1", "text"}} {
		if got, ok := logindDisplaySession(value); ok {
			t.Fatalf("accepted %#v as %q", value, got)
		}
	}
}

func alwaysUnlocked(context.Context) error { return nil }

func (f *w12PortalFixture) seen() (calls []string, closed int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls), f.closeCount
}

func eventuallyClosed(t *testing.T, f *w12PortalFixture) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, closed := f.seen(); closed > 0 {
			return
		}
	}
	t.Fatal("the portal session was left open")
}

func TestWaylandStreamWithoutAFrameEnds(t *testing.T) {
	remote := waylandBoundedSource{&w12BlockingFrameSource{started: make(chan struct{})}, 50 * time.Millisecond}
	client, _ := w12ScreenCastFixture(t)
	grant, err := client.OpenMonitor(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Close(context.Background())
	if _, err := grant.Capture(t.Context(), remote); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "no frame") {
		t.Fatalf("err=%v", err)
	}
}
