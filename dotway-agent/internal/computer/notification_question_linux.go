//go:build linux && !android

package computer

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// A desktop without the badge (X11, KDE, ordinary Wayland builds) still has
// notifications. Their buttons are the choices. This is enough for a question
// whose answer a program of the same user could give as well, such as an update,
// and never for a permission.

const (
	notifyName      = "org.freedesktop.Notifications"
	notifyInterface = "org.freedesktop.Notifications"
)

var notifyPath = dbus.ObjectPath("/org/freedesktop/Notifications")

type notification struct {
	bus    *dbus.Conn
	id     uint32
	stop   chan struct{}
	quit   chan struct{}
	done   chan struct{}
	stopMu sync.Once
	quitMu sync.Once
}

func askByNotification(ctx context.Context, prompt *PromptDecision) (OwnQuestion, error) {
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: no desktop session", ErrUnavailable)
	}
	q, err := notify(ctx, bus, prompt)
	if err != nil {
		_ = bus.Close()
		return nil, err
	}
	return q, nil
}

func notify(ctx context.Context, bus *dbus.Conn, prompt *PromptDecision) (*notification, error) {
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	service := bus.Object(notifyName, notifyPath)
	var capabilities []string
	if err := service.CallWithContext(call, notifyInterface+".GetCapabilities", 0).Store(&capabilities); err != nil {
		return nil, fmt.Errorf("%w: this desktop shows no notifications", ErrUnavailable)
	}
	p := prompt.Prompt()
	if len(p.Options) > 0 && !slices.Contains(capabilities, "actions") {
		return nil, fmt.Errorf("%w: notifications have no buttons here", ErrUnavailable)
	}
	var owner string
	if err := bus.BusObject().CallWithContext(call, "org.freedesktop.DBus.GetNameOwner", 0, notifyName).Store(&owner); err != nil {
		return nil, fmt.Errorf("%w: this desktop shows no notifications", ErrUnavailable)
	}
	signals := make(chan *dbus.Signal, 16)
	bus.Signal(signals)
	if err := bus.AddMatchSignalContext(call, dbus.WithMatchSender(notifyName), dbus.WithMatchInterface(notifyInterface), dbus.WithMatchObjectPath(notifyPath)); err != nil {
		return nil, fmt.Errorf("%w: notifications cannot be followed", ErrUnavailable)
	}
	var actions []string
	for _, option := range p.Options {
		actions = append(actions, option.ID, option.Label)
	}
	n := &notification{bus: bus, stop: make(chan struct{}), quit: make(chan struct{}), done: make(chan struct{})}
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(1)), "resident": dbus.MakeVariant(true), "desktop-entry": dbus.MakeVariant("dotway")}
	// 0 keeps it in the list of the desktop until the question ends.
	if err := service.CallWithContext(call, notifyInterface+".Notify", 0, "Dotway", uint32(0), "", p.Question, p.note, actions, hints, int32(0)).Store(&n.id); err != nil {
		return nil, fmt.Errorf("%w: the notification was refused", ErrUnavailable)
	}
	go n.follow(signals, owner, prompt, p)
	return n, nil
}

func (n *notification) follow(signals <-chan *dbus.Signal, owner string, prompt *PromptDecision, p BadgePrompt) {
	defer close(n.done)
	for {
		select {
		case <-n.quit:
			return
		case <-prompt.Done():
			return
		case signal, ok := <-signals:
			if !ok {
				n.end()
				return
			}
			if signal.Sender != owner || len(signal.Body) < 2 || signal.Body[0] != n.id {
				continue
			}
			switch signal.Name {
			case notifyInterface + ".ActionInvoked":
				key, _ := signal.Body[1].(string)
				if i := slices.IndexFunc(p.Options, func(o PromptOption) bool { return o.ID == key }); i >= 0 {
					prompt.SelectLocal(i)
					return
				}
			case notifyInterface + ".NotificationClosed":
				if reason, _ := signal.Body[1].(uint32); reason == 2 {
					prompt.DeclineLocal() // the person put it away
				}
				n.end()
				return
			}
		}
	}
}

func (n *notification) end()                                 { n.stopMu.Do(func() { close(n.stop) }) }
func (n *notification) Stopped() <-chan struct{}             { return n.stop }
func (n *notification) CollapsePrompt(context.Context) error { return nil }
func (n *notification) Failed() bool                         { return false }

func (n *notification) Close() error {
	n.quitMu.Do(func() {
		close(n.quit)
		<-n.done
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = n.bus.Object(notifyName, notifyPath).CallWithContext(ctx, notifyInterface+".CloseNotification", 0, n.id).Err
		_ = n.bus.Close()
	})
	return nil
}
