package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"html/template"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"dotway.dev/desktop/internal/agentctl"
	"dotway.dev/desktop/internal/safeurl"
)

//go:embed computer_scope_panel.html
var computerScopePanelHTML string

var scopePanel = template.Must(template.New("computer-use").Parse(computerScopePanelHTML))

// computerUsePage is the Computer Use window (Spec006 T614, FR-043): the
// device owner's Portal switch grants Computer Use; this computer keeps a
// local kill switch that can only block it. The obsolete per-application
// approval list is gone.
type computerUsePage struct {
	Activity                                      []agentctl.DesktopActivity
	Prefix, ScopeMode, ActivityError, StatusError string
	LocalBlocked, CanOpenPortal                   bool
}

func buildComputerUsePage(activity agentctl.DesktopActivityPage, activityErr error, notBlocked bool, statusErr error, portal, prefix string) computerUsePage {
	page := computerUsePage{Activity: activity.Records, Prefix: prefix,
		ScopeMode: agentctl.DesktopScopeModeLabel(activity.LastAgentMode), CanOpenPortal: portalDevicesURL(portal) != ""}
	if activityErr != nil {
		page.ActivityError = activityErr.Error()
	}
	if statusErr != nil {
		page.StatusError = "The local Computer Use status is unavailable: " + statusErr.Error()
	} else {
		page.LocalBlocked = !notBlocked
	}
	return page
}

// portalDevicesURL returns the Portal page that holds the device-level
// Computer Use switch, or "" when no valid Portal URL is configured.
func portalDevicesURL(portal string) string {
	base, err := safeurl.Validate(portal)
	if err != nil {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/devices"
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

func renderComputerUsePage(page computerUsePage) (string, error) {
	var body bytes.Buffer
	err := scopePanel.Execute(&body, page)
	return body.String(), err
}

func openComputerScope(app *application.App, controller *agentctl.Controller, portal string, openSettings func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	activity, activityErr := controller.DesktopActivity(ctx)
	cancel()
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	notBlocked, statusErr := controller.ComputerUseStatus(ctx)
	cancel()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return
	}
	eventPrefix := "dotway:computer-scope:" + hex.EncodeToString(token[:]) + ":"
	page := buildComputerUsePage(activity, activityErr, notBlocked, statusErr, portal, eventPrefix)
	html, err := renderComputerUsePage(page)
	if err != nil {
		return
	}
	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Dotway Computer Use",
		HTML:  html,
		Width: 720, Height: 620,
		InitialPosition:      application.WindowCentered,
		AllowSimpleEventEmit: true,
	})
	panelCtx, stop := context.WithCancel(context.Background())
	var busy atomic.Bool
	var listeners []func()
	add := func(action string, run func(context.Context) (string, bool, error)) {
		unsubscribe := app.Event.On(eventPrefix+action, func(*application.CustomEvent) {
			if !busy.CompareAndSwap(false, true) {
				return
			}
			go func() {
				defer busy.Store(false)
				ctx, cancel := context.WithTimeout(panelCtx, 45*time.Second)
				defer cancel()
				message, reopen, err := run(ctx)
				if panelCtx.Err() != nil {
					return
				}
				if err != nil {
					win.EmitEvent("dotway:scope-status", err.Error())
					return
				}
				if reopen {
					win.Close()
					openComputerScope(app, controller, portal, openSettings)
					return
				}
				win.EmitEvent("dotway:scope-status", message)
			}()
		})
		listeners = append(listeners, unsubscribe)
	}
	if page.CanOpenPortal {
		add("portal", func(context.Context) (string, bool, error) {
			return "Opened the Dotway Portal in your browser.", false, safeurl.Open(portalDevicesURL(portal))
		})
	}
	if statusErr == nil && !page.LocalBlocked {
		// Blocking is the safe direction and uses the existing local control.
		add("block", func(ctx context.Context) (string, bool, error) {
			return "", true, controller.SetComputerUse(ctx, false)
		})
	}
	if page.LocalBlocked && openSettings != nil {
		// Unblocking stays in Settings, which owns the enable flow.
		add("settings", func(context.Context) (string, bool, error) {
			openSettings()
			return "Opened Dotway Settings.", false, nil
		})
	}
	add("refresh", func(context.Context) (string, bool, error) { return "", true, nil })
	win.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		stop()
		for _, unsubscribe := range listeners {
			unsubscribe()
		}
	})
	win.Show()
}
