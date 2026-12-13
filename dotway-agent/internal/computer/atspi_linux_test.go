//go:build linux && !android

package computer

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/jezek/xgb/xproto"
)

type atspiBusFixture struct{ address string }

func (b atspiBusFixture) GetAddress() (string, *dbus.Error) { return b.address, nil }

type atspiAccessibleFixture struct {
	children   []atspiRef
	role       uint32
	interfaces []string
}

func (a atspiAccessibleFixture) GetChildAtIndex(index int32) (atspiRef, *dbus.Error) {
	if index < 0 || int(index) >= len(a.children) {
		return atspiRef{Path: atspiNullPath}, nil
	}
	return a.children[index], nil
}

func (a atspiAccessibleFixture) GetRole() (uint32, *dbus.Error) { return a.role, nil }
func (a atspiAccessibleFixture) GetInterfaces() ([]string, *dbus.Error) {
	return append([]string(nil), a.interfaces...), nil
}

type atspiComponentFixture struct{ extents [4]int32 }

func (c atspiComponentFixture) GetExtents(_ uint32) (struct{ X, Y, Width, Height int32 }, *dbus.Error) {
	return struct{ X, Y, Width, Height int32 }{c.extents[0], c.extents[1], c.extents[2], c.extents[3]}, nil
}

type atspiTextFixture struct{ text string }

func (t atspiTextFixture) GetText(start, end int32) (string, *dbus.Error) {
	runes := []rune(t.text)
	if start < 0 {
		start = 0
	}
	if end < start || int(end) > len(runes) {
		end = int32(len(runes))
	}
	return string(runes[start:end]), nil
}

func startPrivateDBus(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is unavailable")
	}
	cmd := exec.Command(path, "--session", "--nofork", "--print-address=1", "--nopidfile")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	address, err := reader.ReadString(byte(10))
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	address = strings.TrimSpace(address)
	if address == "" {
		_ = cmd.Process.Kill()
		t.Fatal("dbus-daemon returned no address")
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	return address
}

func uniqueBusName(t *testing.T, conn *dbus.Conn) string {
	t.Helper()
	for _, name := range conn.Names() {
		if strings.HasPrefix(name, ":") {
			return name
		}
	}
	t.Fatal("D-Bus connection has no unique name")
	return ""
}

func exportATSPIProperties(t *testing.T, conn *dbus.Conn, path dbus.ObjectPath, name, id string, childCount int32, textCount *int32) {
	t.Helper()
	props := prop.Map{
		atspiAccessibleIface: {
			"Name":         {Value: name, Emit: prop.EmitConst},
			"AccessibleId": {Value: id, Emit: prop.EmitConst},
			"ChildCount":   {Value: childCount, Emit: prop.EmitConst},
		},
	}
	if textCount != nil {
		props[atspiTextIface] = map[string]*prop.Prop{
			"CharacterCount": {Value: *textCount, Emit: prop.EmitConst},
		}
	}
	if _, err := prop.Export(conn, path, props); err != nil {
		t.Fatal(err)
	}
}

func TestATSPIReadOnlySemanticProviderIsPIDBound(t *testing.T) {
	xvfbFixture(t)
	address := startPrivateDBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)

	busConn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busConn.Close() })
	if reply, err := busConn.RequestName("org.a11y.Bus", dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request org.a11y.Bus: %v %v", reply, err)
	}
	if err := busConn.Export(atspiBusFixture{address}, dbus.ObjectPath("/org/a11y/bus"), "org.a11y.Bus"); err != nil {
		t.Fatal(err)
	}

	registry, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	if reply, err := registry.RequestName(atspiRegistryName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request registry: %v %v", reply, err)
	}

	app, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	appName := uniqueBusName(t, app)
	appRoot := atspiRef{Bus: appName, Path: atspiRootPath}
	entryRef := atspiRef{Bus: appName, Path: dbus.ObjectPath("/org/a11y/atspi/accessible/entry")}
	passwordRef := atspiRef{Bus: appName, Path: dbus.ObjectPath("/org/a11y/atspi/accessible/password")}

	exportATSPIProperties(t, registry, atspiRootPath, "desktop", "", 1, nil)
	if err := registry.Export(atspiAccessibleFixture{children: []atspiRef{appRoot}, role: 14, interfaces: []string{atspiAccessibleIface}}, atspiRootPath, atspiAccessibleIface); err != nil {
		t.Fatal(err)
	}

	exportATSPIProperties(t, app, atspiRootPath, "fixture-app", "fixture-app", 2, nil)
	if err := app.Export(atspiAccessibleFixture{children: []atspiRef{entryRef, passwordRef}, role: 75, interfaces: []string{atspiAccessibleIface}}, atspiRootPath, atspiAccessibleIface); err != nil {
		t.Fatal(err)
	}
	value := "Visible fixture value"
	count := int32(len([]rune(value)))
	exportATSPIProperties(t, app, entryRef.Path, "Fixture entry", "fixture-entry", 0, &count)
	if err := app.Export(atspiAccessibleFixture{role: 79, interfaces: []string{atspiAccessibleIface, atspiComponentIface, atspiTextIface}}, entryRef.Path, atspiAccessibleIface); err != nil {
		t.Fatal(err)
	}
	if err := app.Export(atspiComponentFixture{extents: [4]int32{60, 70, 220, 32}}, entryRef.Path, atspiComponentIface); err != nil {
		t.Fatal(err)
	}
	if err := app.Export(atspiTextFixture{text: value}, entryRef.Path, atspiTextIface); err != nil {
		t.Fatal(err)
	}
	passwordCount := int32(6)
	exportATSPIProperties(t, app, passwordRef.Path, "Password", "fixture-password", 0, &passwordCount)
	if err := app.Export(atspiAccessibleFixture{role: atspiPasswordRole, interfaces: []string{atspiAccessibleIface, atspiComponentIface, atspiTextIface}}, passwordRef.Path, atspiAccessibleIface); err != nil {
		t.Fatal(err)
	}
	if err := app.Export(atspiComponentFixture{extents: [4]int32{60, 110, 220, 32}}, passwordRef.Path, atspiComponentIface); err != nil {
		t.Fatal(err)
	}
	if err := app.Export(atspiTextFixture{text: "secret"}, passwordRef.Path, atspiTextIface); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	x, err := openX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	win := x11TestWindow(t, x, x.root, image.Rect(40, 40, 360, 220), 0x334455, "atspi-fixture")
	pidAtom, err := x.atom("_NET_WM_PID", false)
	if err != nil {
		t.Fatal(err)
	}
	var pid [4]byte
	binary.LittleEndian.PutUint32(pid[:], uint32(os.Getpid()))
	if err := xproto.ChangePropertyChecked(x.conn, xproto.PropModeReplace, win, pidAtom, xproto.AtomCardinal, 32, 1, pid[:]).Check(); err != nil {
		t.Fatal(err)
	}
	if err := xproto.SetInputFocusChecked(x.conn, xproto.InputFocusPointerRoot, win, xproto.TimeCurrentTime).Check(); err != nil {
		t.Fatal(err)
	}
	if _, err := xproto.GetInputFocus(x.conn).Reply(); err != nil {
		t.Fatal(err)
	}
	owner, err := x.describeWindow(win)
	if err != nil || owner.PID != os.Getpid() || !owner.Controllable {
		t.Fatalf("owner=%+v err=%v", owner, err)
	}
	authorize := func() error { return nil }
	query := SemanticQuery{Role: "edit", AutomationID: "fixture-entry", Limit: 2, MaxDepth: 4}
	found, err := (x11{}).FindElements(ctx, owner, query, authorize)
	if err != nil || len(found) != 1 {
		t.Fatalf("find=%+v err=%v", found, err)
	}
	if found[0].Name != "Fixture entry" || found[0].Bounds != image.Rect(60, 70, 280, 102) {
		t.Fatalf("unexpected element: %+v", found[0])
	}
	read, err := (x11{}).ReadElement(ctx, owner, query, found[0], authorize)
	if err != nil || read.Text != value {
		t.Fatalf("read=%+v err=%v", read, err)
	}

	passwordQuery := SemanticQuery{AutomationID: "fixture-password", Limit: 2, MaxDepth: 4}
	password, err := (x11{}).FindElements(ctx, owner, passwordQuery, authorize)
	if err != nil {
		t.Fatal(err)
	}
	if len(password) != 0 {
		t.Fatalf("password accessible leaked through semantic provider: %+v", password)
	}

	foreign := owner
	foreign.PID++
	if _, err := (x11{}).FindElements(ctx, foreign, query, authorize); !errors.Is(err, ErrScopeDenied) {
		t.Fatalf("foreign owner was not rejected: %v", err)
	}
}

func TestATSPIRoleMappingUsesPublishedEnumValues(t *testing.T) {
	cases := map[uint32]string{
		29:  "text", // LABEL
		42:  "progress_bar",
		44:  "radio_button",
		55:  "table",
		56:  "data_item", // TABLE_CELL
		61:  "text",      // TEXT, not editable
		65:  "tree",
		66:  "table", // TREE_TABLE
		69:  "window",
		73:  "text",      // PARAGRAPH
		77:  "edit",      // EDITBAR
		79:  "edit",      // ENTRY
		90:  "data_item", // TABLE_ROW
		91:  "tree_item",
		98:  "list", // LIST_BOX
		116: "text", // STATIC
	}
	for role, want := range cases {
		if got := atspiRole(role); got != want {
			t.Fatalf("AT-SPI role %d mapped to %q, want %q", role, got, want)
		}
	}
}
