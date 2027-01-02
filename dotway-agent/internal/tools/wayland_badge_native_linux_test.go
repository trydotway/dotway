//go:build linux && !android && cgo && pipewire

package tools

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/ospermissions"
	"github.com/godbus/dbus/v5"
)

// TestWaylandNativeAskUserTools calls the question tools the way the Gateway
// does, on the throwaway GNOME of scripts/qa/wayland-rc32. All input there is
// injected, so no question may ever come back as selected.
func TestWaylandNativeAskUserTools(t *testing.T) {
	session := dbus.ObjectPath(os.Getenv("DOTWAY_WAYLAND_TEST_LOGIND_SESSION"))
	if !session.IsValid() || os.Getenv("DOTWAY_WAYLAND_TEST_BADGE_DIR") == "" {
		t.Skip("run badge.sh in the throwaway GNOME")
	}
	var stops atomic.Int32
	var revoked atomic.Bool
	v := &visionRuntime{
		backend: computer.New(), scopes: deviceGrant{},
		blocked: func() bool { return stops.Load() > 0 || revoked.Load() }, localStop: func() { stops.Add(1) },
	}
	t.Setenv("DOTWAY_BADGE_PROMPT_ENABLED", "")
	off, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(off, v); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	ctx := func(actor, id string, done <-chan struct{}) context.Context {
		return engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: actor, DeviceID: "fixture-device", SessionID: id, ComputerUse: true, SessionDone: done})
	}
	owner := ctx("owner", "one", ended)
	if _, err := off.Call(owner, "desktop.ask_user", promptArgs()); err == nil {
		t.Fatal("ask_user exists without the setting")
	}

	t.Setenv("DOTWAY_BADGE_PROMPT_ENABLED", "1")
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(registry, v); err != nil {
		t.Fatal(err)
	}
	ask := func(c context.Context, request string, seconds float64) string {
		t.Helper()
		args := promptArgs()
		args["request_id"], args["timeout_seconds"] = request, seconds
		begin := time.Now()
		out, err := registry.Call(c, "desktop.ask_user", args)
		state := promptState(t, out, err)
		if state["status"] != "pending" {
			t.Fatalf("%s: %v", request, state)
		}
		t.Logf("%s shown after %s", request, time.Since(begin).Round(time.Millisecond))
		return state["prompt_id"].(string)
	}
	status := func(c context.Context, id string) string {
		out, err := registry.Call(c, "desktop.ask_user_status", map[string]any{"prompt_id": id})
		if err != nil {
			return err.Error()
		}
		return promptState(t, out, err)["status"].(string)
	}
	settles := func(c context.Context, id, want string, limit time.Duration) {
		t.Helper()
		for end := time.Now().Add(limit); ; time.Sleep(20 * time.Millisecond) {
			got := status(c, id)
			if got == want {
				return
			}
			if got != "pending" || time.Now().After(end) {
				t.Fatalf("status=%q want %q", got, want)
			}
		}
	}

	// Pending: one badge, bound to its owner, and no other desktop tool.
	first := ask(owner, "first", 60)
	if again := ask(owner, "first", 60); again != first {
		t.Fatal("the same request gave a second question")
	}
	other, sameOwner := ctx("other", "two", nil), ctx("owner", "two", nil)
	for _, c := range []context.Context{other, sameOwner} {
		if got := status(c, first); !strings.Contains(got, "not assigned") {
			t.Fatalf("another session read the question: %s", got)
		}
		if _, err := registry.Call(c, "desktop.ask_user_cancel", map[string]any{"prompt_id": first}); err == nil {
			t.Fatal("another session cancelled the question")
		}
		if _, err := registry.Call(c, "desktop.ask_user", promptArgs()); err == nil {
			t.Fatal("two questions at once")
		}
	}
	for name, args := range map[string]map[string]any{
		"screen.capture": {}, "screen.get_latest": {}, "desktop.click": {"x": 640, "y": 190},
		"desktop.type": {"text": "x"}, "desktop.use": {"actions": []any{map[string]any{"type": "observe"}}},
	} {
		if _, err := registry.Call(owner, name, args); err == nil || !strings.Contains(err.Error(), "USER_INPUT_PENDING") {
			t.Fatalf("%s while a question waits: %v", name, err)
		}
	}
	if _, err := registry.Call(owner, "desktop.ask_user_cancel", map[string]any{"prompt_id": first}); err != nil {
		t.Fatal(err)
	}
	settles(owner, first, "cancelled", 3*time.Second)

	// The question opens neither input nor any capture but the one of the whole display.
	for name, args := range map[string]map[string]any{
		"desktop.click": {"x": 640, "y": 190}, "desktop.type": {"text": "x"}, "screen.get_latest": {}, "screen.capture_region": {"x": 0, "y": 0, "width": 9, "height": 9},
	} {
		if _, err := registry.Call(owner, name, args); err == nil {
			t.Fatalf("%s works after a question", name)
		}
	}

	expiring := ask(owner, "expiring", 10)
	settles(owner, expiring, "expired", 12*time.Second)

	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	lock := func(locked bool) {
		t.Helper()
		if err := bus.Object("org.freedesktop.login1", session).Call("org.freedesktop.login1.Session.SetLockedHint", 0, locked).Err; err != nil {
			t.Fatal(err)
		}
	}
	locked := ask(owner, "locked", 60)
	lock(true)
	settles(owner, locked, "cancelled", 3*time.Second)
	args := promptArgs()
	args["request_id"] = "while-locked"
	if _, err := registry.Call(owner, "desktop.ask_user", args); !errors.Is(err, computer.ErrProtectedSurface) {
		t.Fatalf("question on a locked desktop: %v", err)
	}
	lock(false)

	grant := ask(owner, "revoked", 60)
	revoked.Store(true)
	for end := time.Now().Add(3 * time.Second); v.promptWaiting() && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	revoked.Store(false)
	settles(owner, grant, "cancelled", time.Second)

	// The connection ends.
	gone := ask(owner, "disconnected", 60)
	close(ended)
	settles(owner, gone, "cancelled", 3*time.Second)
	owner = ctx("owner", "three", nil)

	// Stop on the badge turns Computer Use off on this device.
	stopped := ask(owner, "stopped", 60)
	if err := pressStop(714, 110); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(3 * time.Second); stops.Load() == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if stops.Load() != 1 {
		t.Fatalf("stops=%d", stops.Load())
	}
	v.prompts.mu.Lock()
	result := v.prompts.recent[stopped].result
	v.prompts.mu.Unlock()
	if result == nil || result.Status != computer.PromptCancelled {
		t.Fatalf("result after Stop: %+v", result)
	}
}

// TestWaylandNativeScreenPermissionDesk plays Settings against the real badge
// and the real portal of the throwaway GNOME. Input there is injected, which
// never counts as an answer, so no dialog opens and nothing is ever allowed.
func TestWaylandNativeScreenPermissionDesk(t *testing.T) {
	if os.Getenv("DOTWAY_WAYLAND_TEST_LOGIND_SESSION") == "" || os.Getenv("DOTWAY_WAYLAND_TEST_BADGE_DIR") == "" {
		t.Skip("run badge.sh in the throwaway GNOME")
	}
	var stops atomic.Int32
	native, dir := computer.New(), t.TempDir()
	v := &visionRuntime{
		backend: native, scopes: deviceGrant{}, shares: native.(computer.ScreenShares),
		blocked: func() bool { return stops.Load() > 0 }, localStop: func() { stops.Add(1) }, stateRevision: func() int64 { return 1 },
		desk: &ScreenPermissionDesk{StateDir: dir, Version: "test", Device: "fixture-device", Owner: ownerBinding("owner", "fixture-device")},
	}
	registry, err := engine.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerVisionRuntime(registry, v); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); v.followPermissionDesk(ctx) }()
	defer func() { cancel(); <-done }()
	shows := func(what string, met func(ospermissions.Item) bool) {
		t.Helper()
		begin := time.Now()
		for time.Since(begin) < 6*time.Second {
			if state, err := ospermissions.Read(dir); err == nil && met(state.Items[0]) {
				t.Logf("%s after %s", what, time.Since(begin).Round(10*time.Millisecond))
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		state, err := ospermissions.Read(dir)
		t.Fatalf("never %s: %+v %v", what, state, err)
	}
	asks := func(i ospermissions.Item) bool { return i.Pending == "badge" && !i.Granted }

	// As after "Not now": the AI waits, the person does not.
	owner := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "fixture-device", SessionID: "one", ComputerUse: true})
	binding, err := v.screenShareOwner(owner, permitScreen)
	if err != nil {
		t.Fatal(err)
	}
	v.permission.mu.Lock()
	v.permission.kind[permitScreen].last = permissionEnd{owner: binding, state: permissionDeclined, err: refusedLater, at: time.Now()}
	v.permission.mu.Unlock()
	if _, err := registry.Call(owner, "screen.capture", map[string]any{}); err == nil || !strings.Contains(err.Error(), "chose Not now") {
		t.Fatalf("an AI right after a refusal: %v", err)
	}
	if err := ospermissions.Ask(t.Context(), dir, computer.PermissionScreenRecording); err != nil {
		t.Fatal(err)
	}
	shows("Settings asks on the badge", asks)
	if _, err := registry.Call(owner, "desktop.click", map[string]any{"x": 640, "y": 190}); err == nil {
		t.Fatal("another tool works while the person is asked")
	}
	if err := ospermissions.Forget(t.Context(), dir, computer.PermissionScreenRecording); err != nil {
		t.Fatal(err)
	}
	shows("the badge is gone", func(i ospermissions.Item) bool { return i.Pending == "" && i.Last == "" })

	if err := ospermissions.Ask(t.Context(), dir, computer.PermissionScreenRecording); err != nil {
		t.Fatal(err)
	}
	shows("the badge asks again", asks)
	time.Sleep(700 * time.Millisecond) // the card opens
	if err := pressStop(714, 110); err != nil {
		t.Fatal(err)
	}
	shows("Stop blocks", func(i ospermissions.Item) bool { return i.Blocked == permissionOff && i.Pending == "" })
	var refused *ospermissions.RequestError
	if err := ospermissions.Ask(t.Context(), dir, computer.PermissionScreenRecording); !errors.As(err, &refused) || refused.Code != permissionOff {
		t.Fatalf("Settings goes around Stop: %v", err)
	}
	if stops.Load() != 1 {
		t.Fatalf("stops=%d", stops.Load())
	}
}

// pressStop moves the pointer of the throwaway desktop with Mutter's own
// interface. The consent dialog is never touched.
func pressStop(x, y int) error {
	const name = "org.gnome.Mutter.RemoteDesktop"
	desktop, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer desktop.Close()
	var path dbus.ObjectPath
	if err := desktop.Object(name, "/org/gnome/Mutter/RemoteDesktop").Call(name+".CreateSession", 0).Store(&path); err != nil {
		return err
	}
	for _, step := range []struct {
		method string
		args   []any
	}{
		{"Start", nil},
		// The first motion only makes the pointer and can be lost.
		{"NotifyPointerMotionRelative", []any{1.0, 1.0}},
		// 1280x720. From the bottom right corner: the top left one opens the
		// Overview. Stop is at 714,110 on the badge.
		{"NotifyPointerMotionRelative", []any{5000.0, 5000.0}},
		{"NotifyPointerMotionRelative", []any{float64(x - 1279), float64(y - 719)}},
		{"NotifyPointerButton", []any{int32(0x110), true}},
		{"NotifyPointerButton", []any{int32(0x110), false}},
	} {
		if err := desktop.Object(name, path).Call(name+".Session."+step.method, 0, step.args...).Err; err != nil {
			return err
		}
		time.Sleep(400 * time.Millisecond)
	}
	return nil
}
