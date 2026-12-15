package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

func canReopenFromTray() bool {
	bus, err := dbus.SessionBus()
	if err != nil {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	// Wails v3 registers its Linux tray service as
	// org.kde.StatusNotifierItem-<pid>-1 (systemtray_linux.go). If that exact
	// service owns a bus name, the tray item is live and the main window may
	// safely hide instead of closing. This avoids relying on desktop-specific
	// watcher aliases: GNOME/AppIndicator and KDE expose different watcher
	// representations, while the Wails service name is stable and process-bound.
	var owned bool
	err = bus.BusObject().
		CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, statusNotifierServiceName(os.Getpid())).
		Store(&owned)
	return err == nil && owned
}

func statusNotifierServiceName(pid int) string {
	return fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", pid)
}
