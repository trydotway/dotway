package computer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestUIAElementUnavailableIsSemanticStale(t *testing.T) {
	err := uiaHRESULT("method at slot 35", uintptr(0x80040201))
	if !errors.Is(err, ErrSemanticStale) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("UIA_E_ELEMENTNOTAVAILABLE classification = %v", err)
	}
	if err := uiaHRESULT("method at slot 35", 0); err != nil {
		t.Fatalf("success HRESULT failed: %v", err)
	}
}

func TestDesktopNativeUIAReaderIsReadOnly(t *testing.T) {
	backend := New()
	if _, ok := backend.(SemanticReader); !ok {
		t.Fatal("qualified Windows UI Automation reader is not exposed")
	}
	if _, ok := backend.(SemanticInvoker); ok {
		t.Fatal("unqualified Windows UI Automation invoke is enabled")
	}
}

func TestDesktopNativeUIARefusesCanceledRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	query := SemanticQuery{Role: "edit", Limit: 1, MaxDepth: 1}
	if _, err := (windowsUIAReader{}).FindElements(ctx, Window{}, query, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled find returned %v", err)
	}
	if _, err := (windowsUIAReader{}).ReadElement(ctx, Window{}, query, SemanticElement{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read returned %v", err)
	}
	if err := focusWindowsUIA(ctx, 0, Window{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled focus fallback returned %v", err)
	}
}

const (
	fixtureUIAMode     = "DOTWAY_NATIVE_FIXTURE_UIA"
	fixtureUIANameBox  = "A1"
	fixtureUIAPassword = "synthetic-password-value"
)

func addFixtureUIAEdits(parent, instance uintptr) error {
	editClass, _ := windows.UTF16PtrFromString("EDIT")
	const childEdit = 0x50810080 // WS_CHILD | WS_VISIBLE | WS_BORDER | WS_TABSTOP | ES_AUTOHSCROLL
	for index, field := range []struct {
		text  string
		style uintptr
	}{
		{fixtureUIANameBox, childEdit},
		{fixtureUIAPassword, childEdit | 0x20}, // ES_PASSWORD
	} {
		value, _ := windows.UTF16PtrFromString(field.text)
		hwnd, _, callErr := createWindowW.Call(0, uintptr(unsafe.Pointer(editClass)),
			uintptr(unsafe.Pointer(value)), field.style, 12, uintptr(120+30*index), 155, 24,
			parent, uintptr(501+index), instance, 0)
		if hwnd == 0 {
			return winError("CreateWindowExW synthetic edit", callErr)
		}
	}
	return nil
}

// This runs only with the existing native fixture lease, in an isolated local
// Windows session. It never selects an application outside the fixture.
func TestNativeUIAFixture(t *testing.T) {
	if os.Getenv(fixtureMode) != "consented" || os.Getenv(fixtureUIAMode) != "1" {
		t.Skip("UI Automation needs an explicit isolated native fixture run")
	}
	if _, _, err := nativeFixturePreflight(t.Context(), "consented"); err != nil {
		t.Fatal(err)
	}
	title := fmt.Sprintf("Dotway UI Automation fixture %d", os.Getpid())
	child := startNativeChild(t, title)
	ready := child.next(t, "ready")
	desktop := New()
	waitNativeForeground(t, desktop, title, ready.Window)
	ctx := t.Context()
	owner, err := desktop.ActiveWindow(ctx)
	if err != nil || owner.PID != child.cmd.Process.Pid || owner.Title != title || owner.Bounds != ready.Window {
		t.Fatal("fixture process or foreground window could not be verified")
	}

	reader := windowsUIAReader{}
	authorize := func() error { return ctx.Err() }
	query := SemanticQuery{Role: "edit", Limit: 8, MaxDepth: 6}
	elements, err := reader.FindElements(ctx, owner, query, authorize)
	if err != nil || len(elements) != 1 {
		t.Fatalf("expected one readable edit and one protected edit, got %d elements / %v", len(elements), err)
	}
	element := elements[0]
	if strings.Contains(element.Name, fixtureUIAPassword) || strings.Contains(element.AutomationID, fixtureUIAPassword) ||
		!SameSemanticWindow(element.Owner, owner) || element.CanInvoke {
		t.Fatal("unexpected scope, protected metadata or invoke capability in the fixture")
	}
	value, err := reader.ReadElement(ctx, owner, query, element, authorize)
	if err != nil || value.Text != fixtureUIANameBox {
		t.Fatalf("could not read the synthetic Name Box edit: %v", err)
	}
	wrongOwner := owner
	wrongOwner.WindowID = "foreign-window"
	if elements, err := reader.FindElements(ctx, wrongOwner, query, authorize); len(elements) != 0 ||
		!errors.Is(err, ErrScopeDenied) {
		t.Fatalf("fixture reader accepted a different native window: %v", err)
	}

	// T902/T908 native qualification: changed references and revoked
	// authorization must fail closed without returning text, and the
	// backend must still not expose invoke before qualified native evidence.
	moved, renamed := element, element
	moved.Bounds.Max.X++
	renamed.AutomationID += "-replaced"
	for name, changed := range map[string]SemanticElement{"moved": moved, "renamed": renamed} {
		if value, err := reader.ReadElement(ctx, owner, query, changed, authorize); !errors.Is(err, ErrScopeDenied) || value.Text != "" {
			t.Fatalf("fixture reader returned a value for a %s element reference: %v", name, err)
		}
	}
	revoked := func() error { return ErrScopeDenied }
	if value, err := reader.ReadElement(ctx, owner, query, element, revoked); err == nil || value.Text != "" {
		t.Fatal("fixture reader ignored revoked authorization")
	}
	if elements, err := reader.FindElements(ctx, owner, query, revoked); err == nil || len(elements) != 0 {
		t.Fatal("fixture finder ignored revoked authorization")
	}
	if _, ok := desktop.(SemanticInvoker); ok {
		t.Fatal("native fixture backend exposes unqualified invoke")
	}
}

func TestNativeAuthorizedUIAResilienceDiagnostic(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_UIA_RESILIENCE_QA") != "1" {
		t.Skip("requires explicit read-only UIA QA target")
	}
	pid, err := strconv.Atoi(os.Getenv("DOTWAY_NATIVE_UIA_QA_PID"))
	if err != nil || pid <= 0 {
		t.Fatal("invalid explicit UIA QA PID")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreground, _, _ := foregroundWindow.Call()
	targetWindow, err := describeWindowsWindow(foreground, false)
	if err != nil || targetWindow.PID != pid || !targetWindow.Controllable || targetWindow.Elevated ||
		targetWindow.Width < 800 || targetWindow.Height < 500 ||
		!(strings.EqualFold(targetWindow.ProcessName, "brave.exe") ||
			strings.EqualFold(targetWindow.ProcessName, "msedge.exe") ||
			strings.EqualFold(targetWindow.ProcessName, "chrome.exe")) {
		end()
		t.Skip("explicit Chromium target is not the exact authorized foreground window")
	}
	target := windowsScopeLayer{hwnd: foreground, window: targetWindow}
	owner, targetOK := windowsProcess(uint32(target.window.PID))
	self, selfOK := windowsProcess(uint32(os.Getpid()))
	end()
	if !targetOK || !selfOK || owner.sid != self.sid || owner.session != self.session {
		t.Skip("target is outside the current authorized Windows user/session")
	}

	authorize := func() error {
		end, err := beginWindows(ctx)
		if err != nil {
			return err
		}
		defer end()
		if current, _, _ := foregroundWindow.Call(); current != target.hwnd {
			return ErrScopeDenied
		}
		actual, err := describeWindowsWindow(target.hwnd, false)
		if err != nil || !SameSemanticWindow(target.window, actual) {
			return ErrScopeDenied
		}
		return ctx.Err()
	}
	reader := windowsUIAReader{}
	query := SemanticQuery{Role: "button", Limit: 8, MaxDepth: 10}
	total := 0
	for i := 0; i < 10; i++ {
		start := time.Now()
		elements, err := reader.FindElements(ctx, target.window, query, authorize)
		if err != nil {
			t.Fatalf("iteration %d UIA read failed: %v", i+1, err)
		}
		for _, element := range elements {
			if !SameSemanticWindow(element.Owner, target.window) || element.NativeID == "" ||
				element.Role != "button" || element.Bounds.Empty() {
				t.Fatalf("iteration %d returned unverified semantic element", i+1)
			}
		}
		total += len(elements)
		t.Logf("iteration=%d buttons=%d elapsed=%v", i+1, len(elements), time.Since(start).Round(time.Millisecond))
	}
	if total == 0 {
		t.Fatal("UIA returned no verified buttons across repeated live reads")
	}
}
