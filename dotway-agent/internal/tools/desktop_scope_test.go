package tools

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/policy"
)

type fakeGrants struct {
	granted    map[string]bool
	generation uint64
}

func (g *fakeGrants) Allows(id string) bool { return g.granted[id] }
func (g *fakeGrants) Generation() uint64    { return g.generation }

type scopedFixture struct {
	*v2Fixture
	hit         computer.Window
	masked      int
	beforeFrame func()
	hitPoints   []image.Point
}

func (f *scopedFixture) WindowAt(_ context.Context, point image.Point) (computer.Window, error) {
	f.hitPoints = append(f.hitPoints, point)
	return f.hit, nil
}

func (f *scopedFixture) CaptureScoped(_ context.Context, rect image.Rectangle, allow func(computer.Window) bool) (image.Image, error) {
	f.masked++
	base := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	var img image.Image = base
	if allow(f.window) {
		base.Pix[0] = 120
		if f.frames != nil {
			img = f.frames(f.masked)
		}
	}
	if f.beforeFrame != nil {
		f.beforeFrame()
	}
	return img, nil
}

func (f *scopedFixture) ActivateScoped(_ context.Context, _ computer.AppTarget, allow func(computer.Window) error) (computer.Window, error) {
	if err := allow(f.activateWin); err != nil {
		return computer.Window{}, err
	}
	f.events = append(f.events, "activate")
	f.window = f.activateWin
	return f.activateWin, nil
}

func (*scopedFixture) OpenScoped(context.Context, string, func(string) bool) (string, error) {
	return "", computer.ErrScopeDenied
}

func newScopedFixture() (*visionRuntime, *scopedFixture, *fakeGrants) {
	f := &scopedFixture{v2Fixture: newV2Fixture()}
	f.window.Controllable = true
	f.window.PID = 4816
	f.displays = []computer.Display{{ID: "fixture", Bounds: f.window.Bounds}}
	f.hit = f.window
	grants := &fakeGrants{granted: map[string]bool{}}
	return &visionRuntime{backend: f, scopes: grants}, f, grants
}

func TestDesktopScopeRejectsForeignActivationAndPointerOverlay(t *testing.T) {
	v, f, g := newScopedFixture()
	g.granted[f.window.ScopeID] = true
	f.activateWin = computer.Window{ScopeID: strings.Repeat("c", 32), WindowID: strings.Repeat("d", 32), Controllable: true}
	f.hit = f.activateWin
	for _, action := range []map[string]any{
		{"type": "activate", "scope_id": f.activateWin.ScopeID},
		{"type": "click", "x": 5, "y": 5},
	} {
		_, state, receipts := runV2(t, v, v2Args(action))
		if state["code"] != "SCOPE_DENIED" || receipts[0]["input_dispatched"] != false || len(f.events) != 0 {
			t.Fatalf("out-of-scope effect: %#v / %#v", f.events, state)
		}
	}
	if _, err := v.desktopClick(t.Context(), map[string]any{"x": 5, "y": 5}); !errors.Is(err, computer.ErrScopeDenied) || f.clicks != 0 {
		t.Fatalf("raw click bypassed the scope: %v", err)
	}
}

func TestDesktopScopeAllowsSameAppDialogAndStopsAtForeignFocus(t *testing.T) {
	v, f, g := newScopedFixture()
	parent := f.window
	g.granted[parent.ScopeID] = true
	dialog := parent
	dialog.RootOwnerID, dialog.WindowID, dialog.Title = parent.WindowID, strings.Repeat("c", 32), "Create Table"
	f.window, f.hit = dialog, dialog
	f.onClick = func() {
		f.window = computer.Window{Title: "private-title", ProcessName: "private-process", PID: 70001,
			ScopeID: strings.Repeat("d", 32), Controllable: true, Bounds: dialog.Bounds}
	}
	args := v2Args(map[string]any{"type": "click", "x": 5, "y": 5}, map[string]any{"type": "key", "keys": "enter"})
	args["expected_scope"] = parent.ScopeID
	raw, _ := json.Marshal(parent)
	var expected map[string]any
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	args["expected_window"] = expected
	response, state, receipts := runV2(t, v, args)
	if state["status"] != "stopped" || response["isError"] == true || receipts[0]["phase"] != phaseFocusMoved || f.clicks != 1 || f.keys != 0 {
		t.Fatalf("dialog and foreign focus status: %#v", state)
	}
	for _, result := range []any{response, mustWindowMetadata(t, v)} {
		payload, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"private-title", "private-process", "70001"} {
			if strings.Contains(string(payload), secret) {
				t.Fatalf("foreign metadata leaked: %s", payload)
			}
		}
	}
}

func mustWindowMetadata(t *testing.T, v *visionRuntime) any {
	t.Helper()
	result, err := v.screenGetActiveWindow(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestDesktopScopeRawPathsAndLegacyOptIn(t *testing.T) {
	v, f, g := newScopedFixture()
	for _, call := range []func() (any, error){
		func() (any, error) { return v.desktopType(t.Context(), map[string]any{"text": "fixture"}) },
		func() (any, error) { return v.writeDesktopClipboard(t.Context(), map[string]any{"text": "fixture"}) },
	} {
		if _, err := call(); !errors.Is(err, computer.ErrScopeDenied) {
			t.Fatalf("input did not fail closed: %v", err)
		}
	}
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	for _, legacy := range []bool{false, true} {
		v.legacyDesktop = legacy
		_, state, _ := runV2(t, v, args)
		if state["code"] != "SCOPE_DENIED" || f.keys != 0 {
			t.Fatalf("v2 scope could be opted out remotely: %#v", state)
		}
	}
	v.legacyDesktop = false
	g.granted[f.window.ScopeID] = true
	if _, err := v.screenGetLatest(t.Context(), nil); err != nil || f.masked != 0 || f.captures != 1 {
		t.Fatalf("full localization did not use raw authorized display capture: masked=%d raw=%d err=%v", f.masked, f.captures, err)
	}
	f.beforeFrame = func() {
		delete(g.granted, f.window.ScopeID)
		g.generation++
	}
	if _, err := v.screenCaptureRegion(t.Context(), map[string]any{
		"x": 0, "y": 0, "width": 20, "height": 20, "format": "png",
	}); !errors.Is(err, computer.ErrScopeDenied) {
		t.Fatalf("revoked scoped region escaped capture guard: %v", err)
	}
}

func TestDesktopScopeDoesNotAcceptGrantArguments(t *testing.T) {
	v, f, _ := newScopedFixture()
	args := v2Args(map[string]any{"type": "key", "keys": "enter"})
	args["allowed_apps"] = []any{f.window.ScopeID}
	if _, err := v.desktopUse(t.Context(), args); err == nil || f.keys != 0 {
		t.Fatal("remote request could supply an allowlist")
	}
	f.window.Controllable = false
	delete(args, "allowed_apps")
	if _, state, _ := runV2(t, v, args); state["code"] != "UNCONTROLLABLE_WINDOW" || f.keys != 0 {
		t.Fatalf("uncontrollable window accepted: %#v", state)
	}
}

func TestDesktopVerifyFileUsesExplicitPolicyRoots(t *testing.T) {
	base := t.TempDir()
	approved := filepath.Join(base, "approved")
	if err := os.Mkdir(approved, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(approved, "inside.xlsx")
	outside := filepath.Join(base, "outside.xlsx")
	for _, path := range []string{inside, outside} {
		if err := os.WriteFile(path, []byte("fixture workbook"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := policy.Open(filepath.Join(base, "config.json"), filepath.Join(base, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if verifyApprovedFile(manager, fileCondition{path: inside}) {
		t.Fatal("an unrestricted file policy granted desktop verification")
	}
	if err := manager.Set("allowedDirectories", []string{approved}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path     string
		minBytes int64
		want     bool
	}{
		{inside, 1, true}, {inside, 1024, false}, {outside, 1, false},
		{approved, 1, false}, {filepath.Join(approved, "missing.xlsx"), 0, false},
	} {
		if actual := verifyApprovedFile(manager, fileCondition{tc.path, tc.minBytes}); actual != tc.want {
			t.Errorf("path %s, min %d = %v, want %v", tc.path, tc.minBytes, actual, tc.want)
		}
	}
}

// Focus or permission that changes while the frame is being rendered must not
// deliver that frame, whichever window the pixels came from.
func TestDesktopFocusChangeDuringCaptureReturnsNoImage(t *testing.T) {
	for name, change := range map[string]func(*scopedFixture, *fakeGrants){
		"other app": func(f *scopedFixture, _ *fakeGrants) {
			f.window.ScopeID, f.window.WindowID = strings.Repeat("c", 32), strings.Repeat("d", 32)
		},
		"other granted app": func(f *scopedFixture, g *fakeGrants) {
			f.window.ScopeID, f.window.WindowID = strings.Repeat("c", 32), strings.Repeat("d", 32)
			g.granted[f.window.ScopeID] = true
		},
		"other window of the app": func(f *scopedFixture, _ *fakeGrants) { f.window.WindowID = strings.Repeat("d", 32) },
		"protected window":        func(f *scopedFixture, _ *fakeGrants) { f.window.Controllable = false },
		"grant withdrawn": func(f *scopedFixture, g *fakeGrants) {
			delete(g.granted, f.window.ScopeID)
			g.generation++
		},
	} {
		t.Run(name, func(t *testing.T) {
			v, f, g := newScopedFixture()
			g.granted[f.window.ScopeID] = true
			f.beforeFrame = func() { change(f, g); f.beforeFrame = nil }
			response, state, _ := runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window"}))
			if state["status"] == "ready" || response["isError"] != true || state["observation"] != nil {
				t.Fatalf("frame delivered after the change: %+v", state)
			}
			for _, item := range response["content"].([]any) {
				if item.(map[string]any)["type"] == "image" {
					t.Fatal("image returned after the change")
				}
			}
		})
	}
}

// In the window that is in scope the ordinary shortcuts of a Mac app work. The
// ones of the system stay out, and so does every key once another app is there.
func TestMacShortcutsStayInTheScopedWindow(t *testing.T) {
	previous := shortcutPlatform
	shortcutPlatform = "darwin"
	defer func() { shortcutPlatform = previous }()

	run := func(foreign bool, action map[string]any) (map[string]any, *scopedFixture) {
		v, f, g := newScopedFixture()
		g.granted[f.window.ScopeID] = true
		if foreign {
			f.window.ScopeID, f.window.PID = strings.Repeat("e", 32), 70001
		}
		_, state, _ := runV2(t, v, v2Args(action))
		return state, f
	}
	for _, keys := range []string{"cmd+c", "cmd+v", "cmd+x", "cmd+z", "cmd+a", "cmd+w", "cmd+shift+z", "cmd+f", "ctrl+a"} {
		chord, _ := computer.ParseKeyChord(keys)
		state, f := run(false, map[string]any{"type": "key", "keys": keys})
		if state["code"] != nil || strings.Join(f.events, "|") != "key:"+chord.String() {
			t.Errorf("%s: %v %v", keys, state["code"], f.events)
		}
		if state, f = run(true, map[string]any{"type": "key", "keys": keys}); state["code"] != "SCOPE_DENIED" || len(f.events) != 0 {
			t.Errorf("%s in another app: %v %v", keys, state["code"], f.events)
		}
	}
	// Control becomes Command only on request, and never a way around the rule.
	if state, f := run(false, map[string]any{"type": "key", "keys": "ctrl+c", "platform_shortcuts": true}); state["code"] != nil || strings.Join(f.events, "|") != "key:meta+c" {
		t.Errorf("translated copy: %v %v", state["code"], f.events)
	}
	for _, keys := range []string{"ctrl+q", "ctrl+h", "ctrl+space", "ctrl+tab"} {
		if state, f := run(false, map[string]any{"type": "key", "keys": keys, "platform_shortcuts": true}); state["code"] != "SCOPE_DENIED" || len(f.events) != 0 {
			t.Errorf("translated %s: %v %v", keys, state["code"], f.events)
		}
	}
	for _, keys := range []string{"cmd+tab", "cmd+q", "cmd+shift+q", "cmd+ctrl+q", "cmd+alt+esc", "cmd+space", "cmd+h", "cmd+m",
		"cmd+`", "cmd+shift+3", "cmd+shift+5", "ctrl+up", "ctrl+left", "ctrl+space", "ctrl+f2", "f11"} {
		if state, f := run(false, map[string]any{"type": "key", "keys": keys}); state["code"] != "SCOPE_DENIED" || len(f.events) != 0 {
			t.Errorf("%s: %v %v", keys, state["code"], f.events)
		}
	}
}

type askingMac struct {
	*scopedFixture
	requests int
	granted  bool
}

func (m *askingMac) ActiveWindow(context.Context) (computer.Window, error) {
	if !m.granted {
		return computer.Window{}, computer.ErrAppNotAllowed
	}
	return m.window, nil
}
func (m *askingMac) RequestForegroundConsent(_ context.Context, allowed func(computer.Window) bool) bool {
	if !allowed(m.window) {
		return false
	}
	m.requests++
	return true
}
func TestMacAskFirstStopsWithoutReplay(t *testing.T) {
	v, f, g := newScopedFixture()
	m := &askingMac{scopedFixture: f}
	v.backend = m
	key := map[string]any{"type": "key", "keys": "a"}
	runV2(t, v, v2Args(key)) // no Portal grant
	g.granted[f.window.ScopeID] = true
	runV2(t, v, v2Args(map[string]any{"type": "observe", "mode": "window"}))
	wrong := v2Args(key)
	wrong["expected_scope"] = strings.Repeat("c", 32)
	runV2(t, v, wrong)
	if m.requests != 0 || len(f.events) != 0 {
		t.Fatalf("prompted for probe or foreign window: %d", m.requests)
	}
	_, state, receipts := runV2(t, v, v2Args(key))
	if m.requests != 1 || state["code"] != "CONSENT_REQUIRED" || receipts[0]["consent_requested"] != true || receipts[0]["input_dispatched"] != false || len(f.events) != 0 {
		t.Fatalf("requests=%d state=%+v", m.requests, state)
	}
	m.granted = true
	runV2(t, v, v2Args(key))
	if m.requests != 1 || f.keys != 1 {
		t.Fatalf("after manual retry: %d %v", m.requests, f.events)
	}
}

// typingMac repeats the check of the window every 16 characters, as the macOS
// backend does.
type typingMac struct {
	*scopedFixture
	typed int
	after func(int)
}

func (m *typingMac) Type(ctx context.Context, text string, _ time.Duration) error {
	for range text {
		if (m.typed+1)%16 == 0 {
			if err := computer.CheckInputForTest(ctx, image.Pt(5, 5)); err != nil {
				return errors.New(err.Error()) // part of the text was sent
			}
		}
		m.typed++
		m.after(m.typed)
	}
	return nil
}

func TestTypingGoesOnWhenTheTitleChangesAndStopsInAnotherWindow(t *testing.T) {
	text := strings.Repeat("đủ dấu ", 7) // 49 characters
	for name, tc := range map[string]struct {
		after func(*scopedFixture, int)
		typed int
	}{
		"title counts the characters": {func(f *scopedFixture, n int) { f.window.Title = strings.Repeat("x", n) }, 49},
		"other window of the same app": {func(f *scopedFixture, n int) {
			if n == 20 {
				f.window.WindowID = strings.Repeat("e", 32)
			}
		}, 31},
		"other app": {func(f *scopedFixture, n int) {
			if n == 20 {
				f.window.ScopeID, f.window.WindowID = strings.Repeat("d", 32), strings.Repeat("e", 32)
			}
		}, 31},
	} {
		t.Run(name, func(t *testing.T) {
			v, f, g := newScopedFixture()
			g.granted[f.window.ScopeID] = true
			m := &typingMac{scopedFixture: f, after: func(n int) { tc.after(f, n) }}
			v.backend = m
			_, state, receipts := runV2(t, v, v2Args(map[string]any{"type": "type", "text": text}))
			if m.typed != tc.typed {
				t.Fatalf("typed %d of 49, want %d: %#v", m.typed, tc.typed, state)
			}
			if stopped := receipts[0]["phase"] == phaseUnknown; stopped != (tc.typed != 49) {
				t.Fatalf("phase %v after %d characters: %#v", receipts[0]["phase"], m.typed, state)
			}
		})
	}
}
