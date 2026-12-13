//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	atspiAccessibleIface = "org.a11y.atspi.Accessible"
	atspiComponentIface  = "org.a11y.atspi.Component"
	atspiTextIface       = "org.a11y.atspi.Text"
	atspiValueIface      = "org.a11y.atspi.Value"
	atspiRegistryName    = "org.a11y.atspi.Registry"
	atspiRootPath        = dbus.ObjectPath("/org/a11y/atspi/accessible/root")
	atspiNullPath        = dbus.ObjectPath("/org/a11y/atspi/null")
	atspiMaxApps         = 128
	atspiPasswordRole    = uint32(40)
)

var (
	atspiReaderSlot = make(chan struct{}, 1)
	atspiConnectMu  sync.Mutex
)

type atspiRef struct {
	Bus  string
	Path dbus.ObjectPath
}

type atspiTree struct {
	conn      *dbus.Conn
	owner     Window
	app       atspiRef
	authorize func() error
}

type atspiNode struct {
	tree         *atspiTree
	ref          atspiRef
	parent       atspiRef
	index, count int
}

var _ SemanticReader = x11{}

func (x11) FindElements(ctx context.Context, owner Window, query SemanticQuery, authorize func() error) ([]SemanticElement, error) {
	if err := validateSemanticQuery(query); err != nil {
		return nil, err
	}
	return runSemanticRead(ctx, atspiReaderSlot, func(ctx context.Context) ([]SemanticElement, error) {
		tree, root, cleanup, err := openATSPITree(ctx, owner, authorize)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		elements, err := findSemanticTree(ctx, root, query)
		if err != nil {
			return nil, err
		}
		if err := tree.authorized(ctx); err != nil {
			return nil, err
		}
		return elements, nil
	})
}

func (x11) ReadElement(ctx context.Context, owner Window, query SemanticQuery, expected SemanticElement, authorize func() error) (SemanticValue, error) {
	if err := validateSemanticQuery(query); err != nil {
		return SemanticValue{}, err
	}
	return runSemanticRead(ctx, atspiReaderSlot, func(ctx context.Context) (SemanticValue, error) {
		tree, root, cleanup, err := openATSPITree(ctx, owner, authorize)
		if err != nil {
			return SemanticValue{}, err
		}
		defer cleanup()
		value, err := readSemanticTree(ctx, root, query, expected)
		if err != nil {
			return SemanticValue{}, err
		}
		if err := tree.authorized(ctx); err != nil {
			return SemanticValue{}, err
		}
		return value, nil
	})
}

// SemanticAvailable checks only whether the session exposes a usable AT-SPI bus.
// Individual queries still bind that bus to the exact scoped X11 process.
func (x11) SemanticAvailable(ctx context.Context) bool {
	conn, err := connectATSPI(ctx)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func connectATSPI(ctx context.Context) (*dbus.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Serialise the two-stage session-bus -> accessibility-bus discovery so a
	// bounded semantic request cannot fan out connection attempts.
	atspiConnectMu.Lock()
	defer atspiConnectMu.Unlock()

	session, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: session D-Bus is unavailable", ErrUnavailable)
	}
	var address string
	call := session.Object("org.a11y.Bus", dbus.ObjectPath("/org/a11y/bus")).
		CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0)
	if err := call.Store(&address); err != nil || strings.TrimSpace(address) == "" {
		_ = session.Close()
		return nil, fmt.Errorf("%w: AT-SPI accessibility bus is unavailable", ErrUnavailable)
	}
	_ = session.Close()
	conn, err := dbus.Connect(address)
	if err != nil {
		return nil, fmt.Errorf("%w: AT-SPI accessibility bus connection failed", ErrUnavailable)
	}
	return conn, nil
}

func openATSPITree(ctx context.Context, owner Window, authorize func() error) (*atspiTree, semanticTreeNode, func(), error) {
	if authorize == nil || owner.PID <= 0 || owner.WindowID == "" || owner.ScopeID == "" || !owner.Controllable || owner.Elevated {
		return nil, nil, func() {}, ErrScopeDenied
	}
	if err := authorize(); err != nil {
		return nil, nil, func() {}, err
	}
	current, err := (x11{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(owner, current) {
		return nil, nil, func() {}, ErrScopeDenied
	}
	conn, err := connectATSPI(ctx)
	if err != nil {
		return nil, nil, func() {}, err
	}
	cleanup := func() { _ = conn.Close() }
	tree := &atspiTree{conn: conn, owner: owner, authorize: authorize}
	app, err := tree.appForPID(ctx, owner.PID)
	if err != nil {
		cleanup()
		return nil, nil, func() {}, err
	}
	tree.app = app
	root := &atspiNode{tree: tree, ref: app}
	if err := tree.authorized(ctx); err != nil {
		cleanup()
		return nil, nil, func() {}, err
	}
	return tree, root, cleanup, nil
}

func (t *atspiTree) authorized(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.authorize == nil {
		return ErrScopeDenied
	}
	if err := t.authorize(); err != nil {
		return err
	}
	current, err := (x11{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(t.owner, current) {
		return ErrScopeDenied
	}
	// appForPID binds the tree to the application's unique D-Bus connection
	// name before traversal. Unique bus names do not change owner during the
	// bus lifetime, so repeating GetConnectionUnixProcessID for every node
	// adds round-trips without strengthening the binding. The current X11
	// window/scope is still re-authorized on every call, and every node below
	// must remain on this exact app bus.
	return nil
}

func (t *atspiTree) appForPID(ctx context.Context, pid int) (atspiRef, error) {
	registry := atspiRef{Bus: atspiRegistryName, Path: atspiRootPath}
	count, err := atspiChildCount(ctx, t.conn, registry)
	if err != nil {
		return atspiRef{}, fmt.Errorf("%w: AT-SPI registry is unavailable", ErrUnavailable)
	}
	if count < 0 || count > atspiMaxApps {
		return atspiRef{}, fmt.Errorf("%w: AT-SPI application list exceeds the bound", ErrUnavailable)
	}
	var match atspiRef
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return atspiRef{}, err
		}
		ref, err := atspiChildAt(ctx, t.conn, registry, i)
		if err != nil || ref.Bus == "" || ref.Path == atspiNullPath {
			continue
		}
		appPID, err := atspiBusPID(ctx, t.conn, ref.Bus)
		if err != nil || int(appPID) != pid {
			continue
		}
		if match.Bus != "" && (match.Bus != ref.Bus || match.Path != ref.Path) {
			return atspiRef{}, fmt.Errorf("%w: multiple AT-SPI applications claim the scoped process", ErrUnavailable)
		}
		match = ref
	}
	if match.Bus == "" {
		return atspiRef{}, fmt.Errorf("%w: scoped application has no AT-SPI tree", ErrUnavailable)
	}
	return match, nil
}

func atspiBusPID(ctx context.Context, conn *dbus.Conn, bus string) (uint32, error) {
	var pid uint32
	err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixProcessID", 0, bus).Store(&pid)
	return pid, err
}

func atspiProperty(ctx context.Context, conn *dbus.Conn, ref atspiRef, iface, name string) (dbus.Variant, error) {
	var value dbus.Variant
	err := conn.Object(ref.Bus, ref.Path).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, iface, name).
		Store(&value)
	return value, err
}

func atspiChildCount(ctx context.Context, conn *dbus.Conn, ref atspiRef) (int, error) {
	value, err := atspiProperty(ctx, conn, ref, atspiAccessibleIface, "ChildCount")
	if err != nil {
		return 0, err
	}
	switch n := value.Value().(type) {
	case int32:
		return int(n), nil
	case uint32:
		return int(n), nil
	default:
		return 0, errors.New("invalid AT-SPI ChildCount type")
	}
}

func atspiChildAt(ctx context.Context, conn *dbus.Conn, parent atspiRef, index int) (atspiRef, error) {
	var ref atspiRef
	err := conn.Object(parent.Bus, parent.Path).
		CallWithContext(ctx, atspiAccessibleIface+".GetChildAtIndex", 0, int32(index)).
		Store(&ref)
	if !ref.Path.IsValid() || ref.Path == atspiNullPath {
		return atspiRef{}, err
	}
	return ref, err
}

func (n *atspiNode) firstChild(ctx context.Context) (semanticTreeNode, error) {
	if err := n.tree.authorized(ctx); err != nil {
		return nil, err
	}
	count, err := atspiChildCount(ctx, n.tree.conn, n.ref)
	if err != nil || count <= 0 {
		return nil, err
	}
	if count > semanticMaxVisited {
		count = semanticMaxVisited + 1
	}
	ref, err := atspiChildAt(ctx, n.tree.conn, n.ref, 0)
	if err != nil {
		return nil, err
	}
	return &atspiNode{tree: n.tree, ref: ref, parent: n.ref, index: 0, count: count}, nil
}

func (n *atspiNode) nextSibling(ctx context.Context) (semanticTreeNode, error) {
	next := n.index + 1
	if n.parent.Bus == "" || next >= n.count {
		return nil, nil
	}
	ref, err := atspiChildAt(ctx, n.tree.conn, n.parent, next)
	if err != nil {
		return nil, err
	}
	return &atspiNode{tree: n.tree, ref: ref, parent: n.parent, index: next, count: n.count}, nil
}

func (n *atspiNode) release() {}

func (n *atspiNode) owned(ctx context.Context) (bool, error) {
	if err := n.tree.authorized(ctx); err != nil {
		return false, err
	}
	if n.ref.Bus != n.tree.app.Bus || n.ref.Path == atspiNullPath || !n.ref.Path.IsValid() {
		return false, nil
	}
	return true, nil
}

func (n *atspiNode) describe(ctx context.Context) (SemanticElement, bool, error) {
	empty := SemanticElement{Owner: n.tree.owner}
	if ok, err := n.owned(ctx); err != nil || !ok {
		return empty, false, err
	}
	role, err := n.role(ctx)
	if err != nil {
		return empty, false, err
	}
	if role == atspiPasswordRole {
		return empty, false, nil
	}
	name, _ := n.stringProperty(ctx, atspiAccessibleIface, "Name")
	automationID, _ := n.stringProperty(ctx, atspiAccessibleIface, "AccessibleId")
	interfaces, err := n.interfaces(ctx)
	if err != nil {
		return empty, false, err
	}
	bounds := image.Rectangle{}
	if interfaces[atspiComponentIface] {
		var ext struct {
			X, Y, Width, Height int32
		}
		err := n.tree.conn.Object(n.ref.Bus, n.ref.Path).
			CallWithContext(ctx, atspiComponentIface+".GetExtents", 0, uint32(0)).
			Store(&ext)
		if err == nil && ext.Width > 0 && ext.Height > 0 {
			bounds = image.Rect(int(ext.X), int(ext.Y), int(ext.X+ext.Width), int(ext.Y+ext.Height))
		}
	}
	element := SemanticElement{
		Owner:        n.tree.owner,
		NativeID:     windowIdentity("atspi", n.ref.Bus, string(n.ref.Path)),
		Role:         atspiRole(role),
		Name:         strings.ToValidUTF8(name, "�"),
		AutomationID: strings.ToValidUTF8(automationID, "�"),
		Bounds:       bounds,
		CanInvoke:    false,
	}
	ownerBounds := image.Rect(n.tree.owner.X, n.tree.owner.Y, n.tree.owner.X+n.tree.owner.Width, n.tree.owner.Y+n.tree.owner.Height)
	visible := !bounds.Empty() && bounds.Overlaps(ownerBounds)
	return element, visible, nil
}

func (n *atspiNode) value(ctx context.Context) (string, error) {
	if ok, err := n.owned(ctx); err != nil || !ok {
		return "", errors.Join(ErrScopeDenied, err)
	}
	role, err := n.role(ctx)
	if err != nil {
		return "", err
	}
	if role == atspiPasswordRole {
		return "", ErrScopeDenied
	}
	interfaces, err := n.interfaces(ctx)
	if err != nil {
		return "", err
	}
	if interfaces[atspiTextIface] {
		value, err := atspiProperty(ctx, n.tree.conn, n.ref, atspiTextIface, "CharacterCount")
		if err == nil {
			count, _ := value.Value().(int32)
			if count > 0 {
				if count > int32(SemanticMaxValueBytes) {
					count = int32(SemanticMaxValueBytes)
				}
				var text string
				err = n.tree.conn.Object(n.ref.Bus, n.ref.Path).
					CallWithContext(ctx, atspiTextIface+".GetText", 0, int32(0), count).
					Store(&text)
				if err == nil {
					return strings.ToValidUTF8(text, "�"), nil
				}
			}
		}
	}
	if interfaces[atspiValueIface] {
		if text, err := n.stringProperty(ctx, atspiValueIface, "Text"); err == nil && text != "" {
			return strings.ToValidUTF8(text, "�"), nil
		}
		if value, err := atspiProperty(ctx, n.tree.conn, n.ref, atspiValueIface, "CurrentValue"); err == nil {
			if number, ok := value.Value().(float64); ok {
				return strconv.FormatFloat(number, 'g', -1, 64), nil
			}
		}
	}
	if name, err := n.stringProperty(ctx, atspiAccessibleIface, "Name"); err == nil {
		return strings.ToValidUTF8(name, "�"), nil
	}
	return "", nil
}

func (n *atspiNode) stringProperty(ctx context.Context, iface, name string) (string, error) {
	value, err := atspiProperty(ctx, n.tree.conn, n.ref, iface, name)
	if err != nil {
		return "", err
	}
	text, ok := value.Value().(string)
	if !ok || len(text) > SemanticMaxValueBytes || !utf8.ValidString(text) {
		return "", errors.New("invalid AT-SPI string property")
	}
	return text, nil
}

func (n *atspiNode) role(ctx context.Context) (uint32, error) {
	var role uint32
	err := n.tree.conn.Object(n.ref.Bus, n.ref.Path).
		CallWithContext(ctx, atspiAccessibleIface+".GetRole", 0).
		Store(&role)
	return role, err
}

func (n *atspiNode) interfaces(ctx context.Context) (map[string]bool, error) {
	var raw []string
	err := n.tree.conn.Object(n.ref.Bus, n.ref.Path).
		CallWithContext(ctx, atspiAccessibleIface+".GetInterfaces", 0).
		Store(&raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(raw))
	for _, iface := range raw {
		out[iface] = true
	}
	return out, nil
}

func atspiRole(role uint32) string {
	// Keep the public semantic vocabulary small while mapping the AT-SPI role
	// enum accurately. In particular, ATSPI_ROLE_TEXT (61) is read-only text;
	// editable controls are EDITBAR (77) and ENTRY (79).
	switch role {
	case 7:
		return "check_box"
	case 11:
		return "combo_box"
	case 16:
		return "dialog"
	case 23, 69:
		return "window"
	case 29, 61, 73, 116:
		return "text"
	case 31, 98:
		return "list"
	case 32:
		return "list_item"
	case 35:
		return "menu_item"
	case 37:
		return "tab"
	case 39:
		return "pane"
	case 42:
		return "progress_bar"
	case 43, 62:
		return "button"
	case 44:
		return "radio_button"
	case 51:
		return "slider"
	case 55, 66:
		return "table"
	case 56, 90:
		return "data_item"
	case 65:
		return "tree"
	case 77, 79:
		return "edit"
	case 91:
		return "tree_item"
	default:
		return "custom"
	}
}
