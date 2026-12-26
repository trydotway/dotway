//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"
)

// Controls by their words on Linux, over AT-SPI. A program without an
// accessibility tree answers ErrUnavailable, and the caller looks at a picture.

const (
	atspiActionIface  = "org.a11y.atspi.Action"
	atspiVisitLimit   = 1500
	atspiChildLimit   = 400
	atspiStateEdit    = 7
	atspiStateShowing = 25
)

var (
	_ ControlFinder  = x11{}
	_ ControlPresser = x11{}

	// Names of the actions that do what a click does.
	atspiPressNames = []string{"click", "press", "activate", "jump", "toggle"}
)

func (x11) ControlsNamed(ctx context.Context, w Window, text string) ([]Control, error) {
	var found []Control
	err := eachATSPIControl(ctx, w, func(_ *atspiTree, _ atspiRef, c Control) (bool, error) {
		if strings.Contains(strings.ToLower(c.Name), strings.ToLower(text)) && (text != "" || !c.Hidden) {
			found = append(found, c)
		}
		return len(found) >= controlFindMost, nil
	})
	return found, err
}

func (x11) PressControl(ctx context.Context, w Window, want Control) (string, error) {
	if want.Role == "edit" {
		return "", ErrNoPress
	}
	how, tried := "", false
	err := eachATSPIControl(ctx, w, func(t *atspiTree, ref atspiRef, c Control) (bool, error) {
		if c.ID != want.ID || c.Role != want.Role || c.Name != want.Name {
			return false, nil
		}
		tried = true
		var err error
		how, err = pressATSPI(ctx, t, ref)
		return true, err
	})
	if err == nil && !tried {
		err = ErrSemanticStale
	}
	return how, err
}

func pressATSPI(ctx context.Context, t *atspiTree, ref atspiRef) (string, error) {
	object := t.conn.Object(ref.Bus, ref.Path)
	value, err := atspiProperty(ctx, t.conn, ref, atspiActionIface, "NActions")
	count, _ := value.Value().(int32)
	if err != nil || count <= 0 {
		return "", ErrNoPress
	}
	for i := range min(count, 8) {
		var name string
		if object.CallWithContext(ctx, atspiActionIface+".GetName", 0, i).Store(&name) != nil ||
			!slices.Contains(atspiPressNames, strings.ToLower(name)) {
			continue
		}
		if err := checkInitialInput(ctx, nil); err != nil {
			return "", err
		}
		var done bool
		if err := object.CallWithContext(ctx, atspiActionIface+".DoAction", 0, i).Store(&done); err != nil {
			return "", fmt.Errorf("%w: the control did not answer to its action", ErrUnavailable)
		}
		if !done {
			return "", ErrNoPress
		}
		return strings.ToLower(name), nil
	}
	return "", ErrNoPress
}

// eachATSPIControl walks the tree of the window in front in the order of the
// page. What is not showing, like a closed menu, is not entered.
func eachATSPIControl(ctx context.Context, w Window, visit func(*atspiTree, atspiRef, Control) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, controlFindLimit)
	defer cancel()
	tree, root, cleanup, err := openATSPITree(ctx, w, func() error { return nil })
	if err != nil {
		return err
	}
	defer cleanup()
	visited := 0
	var walk func(ref atspiRef, depth int) (bool, error)
	walk = func(ref atspiRef, depth int) (bool, error) {
		count, err := atspiChildCount(ctx, tree.conn, ref)
		if err != nil || depth > 40 {
			return false, ctx.Err() // it went away meanwhile
		}
		for i := range min(count, atspiChildLimit) {
			if visited++; visited > atspiVisitLimit {
				return true, nil
			}
			child, err := atspiChildAt(ctx, tree.conn, ref, i)
			if err != nil || child.Bus != tree.app.Bus || child.Path == "" || child.Path == atspiNullPath {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				continue
			}
			c, showing, err := tree.control(ctx, child, w)
			if err != nil {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				continue
			}
			if c.Role != "" {
				if stop, err := visit(tree, child, c); stop || err != nil {
					return stop, err
				}
			}
			if !showing {
				continue
			}
			if stop, err := walk(child, depth+1); stop || err != nil {
				return stop, err
			}
		}
		return false, nil
	}
	if _, err := walk(root.(*atspiNode).ref, 0); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: the program took too long to name its controls", ErrUnavailable)
		}
		return err
	}
	return nil
}

func (t *atspiTree) control(ctx context.Context, ref atspiRef, w Window) (Control, bool, error) {
	node := &atspiNode{tree: t, ref: ref}
	number, err := node.role(ctx)
	if err != nil {
		return Control{}, false, err
	}
	var states []uint32
	if err := t.conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiAccessibleIface+".GetState", 0).Store(&states); err != nil || len(states) == 0 {
		return Control{}, false, errors.Join(errors.New("no AT-SPI state"), err)
	}
	has := func(state int) bool { return states[0]&(1<<state) != 0 }
	showing := has(atspiStateShowing)
	role := controlRoleATSPI(number, has(atspiStateEdit))
	c := Control{ID: windowIdentity("atspi", ref.Bus, string(ref.Path)), PID: w.PID, Hidden: !showing}
	if role == "" { // a box around others
		return c, showing, nil
	}
	c.Role = role
	c.Name, _ = node.stringProperty(ctx, atspiAccessibleIface, "Name")
	if len(c.Name) > SemanticMaxLabelBytes {
		c.Name = strings.ToValidUTF8(c.Name[:SemanticMaxLabelBytes], "")
	}
	var at struct{ X, Y, Width, Height int32 }
	if t.conn.Object(ref.Bus, ref.Path).CallWithContext(ctx, atspiComponentIface+".GetExtents", dbus.Flags(0), uint32(0)).Store(&at) == nil && at.Width > 0 && at.Height > 0 &&
		at.X > math.MinInt32 && at.Y > math.MinInt32 { // GTK says so for rows out of sight
		c.Bounds = image.Rect(int(at.X), int(at.Y), int(at.X)+int(at.Width), int(at.Y)+int(at.Height))
	} else {
		c.Hidden = true
	}
	return c, showing, nil
}

// controlRoleATSPI uses the words of the Windows list.
func controlRoleATSPI(role uint32, editable bool) string {
	switch role {
	case 8, 33, 45: // check menu item, menu, radio menu item
		return "menu_item"
	case 37:
		return "tab_item"
	case 52, 79: // spin button, entry
		return "edit"
	case 61:
		if editable {
			return "edit"
		}
		return "text"
	case atspiPasswordRole:
		return "edit"
	case 81, 83: // caption, heading
		return "text"
	case 88:
		return "link"
	}
	switch name := atspiRole(role); name {
	case "check_box", "combo_box", "text", "list_item", "menu_item", "button", "radio_button", "edit", "tree_item", "data_item":
		return name
	}
	return ""
}
