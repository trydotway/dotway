package computer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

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
