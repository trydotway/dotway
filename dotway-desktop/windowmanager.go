package main

import (
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	defaultWindowWidth   = 420
	advancedWindowWidth  = 920
	mainWindowHeight     = 560
	settingsWindowWidth  = 860
	settingsWindowHeight = 620
)

type WindowManager struct {
	app   *application.App
	prefs *PreferenceStore

	mu       sync.Mutex
	main     *application.WebviewWindow
	settings *application.WebviewWindow
}

func NewWindowManager(app *application.App, prefs *PreferenceStore) *WindowManager {
	return &WindowManager{app: app, prefs: prefs}
}

func windowWidthForView(mode ViewMode) int {
	if mode == ViewModeAdvanced {
		return advancedWindowWidth
	}
	return defaultWindowWidth
}

func (m *WindowManager) mainWidth() int {
	return windowWidthForView(m.prefs.Get().ViewMode)
}

func (m *WindowManager) ApplyMainViewMode(mode ViewMode) {
	m.mu.Lock()
	w := m.main
	m.mu.Unlock()
	if w == nil {
		return
	}
	w.SetSize(windowWidthForView(mode), mainWindowHeight)
	w.Center()
}

func (m *WindowManager) windowAppearance() (application.WindowsWindow, application.MacWindow, application.LinuxWindow) {
	pref := m.prefs.Get().Theme
	winTheme := application.Dark
	if pref == ThemeLight {
		winTheme = application.Light
	}
	if pref == ThemeSystem {
		winTheme = application.SystemDefault
	}
	return application.WindowsWindow{
			BackdropType: application.Mica,
			Theme:        winTheme,
		},
		application.MacWindow{
			Backdrop:           application.MacBackdropNormal,
			TitleBar:           application.MacTitleBarDefault,
			CollectionBehavior: application.MacWindowCollectionBehaviorFullScreenNone,
		},
		application.LinuxWindow{
			WindowIsTranslucent: false,
		}
}

func (m *WindowManager) CreateMain() *application.WebviewWindow {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.main != nil {
		return m.main
	}
	win, mac, linux := m.windowAppearance()
	w := m.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:                "main",
		Title:               "Dotway",
		Width:               m.mainWidth(),
		Height:              mainWindowHeight,
		DisableResize:       true,
		InitialPosition:     application.WindowCentered,
		BackgroundColour:    application.NewRGB(18, 20, 24),
		URL:                 "/?window=main",
		MinimiseButtonState: application.ButtonHidden,
		MaximiseButtonState: application.ButtonHidden,
		CloseButtonState:    application.ButtonEnabled,
		Windows:             win,
		Mac:                 mac,
		Linux:               linux,
	})
	w.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		if canReopenFromTray() {
			event.Cancel()
			w.Hide()
			return
		}
		m.mu.Lock()
		if m.main == w {
			m.main = nil
		}
		m.mu.Unlock()
	})
	m.main = w
	return w
}

func (m *WindowManager) ShowMain() {
	m.mu.Lock()
	w := m.main
	m.mu.Unlock()
	if w == nil {
		w = m.CreateMain()
	}
	showWindow(w)
}

func (m *WindowManager) OpenSettings(tab string) {
	if tab == "" {
		tab = "general"
	}
	// Keep the compact connection window visible and place Settings above it,
	// matching the familiar tray-app workflow used by NetBird.
	m.ShowMain()
	m.mu.Lock()
	if m.settings != nil {
		w := m.settings
		m.mu.Unlock()
		w.SetURL("/?window=settings&tab=" + tab)
		showWindow(w)
		return
	}
	win, mac, linux := m.windowAppearance()
	w := m.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:                "settings",
		Title:               "Dotway Settings",
		Width:               settingsWindowWidth,
		Height:              settingsWindowHeight,
		DisableResize:       true,
		InitialPosition:     application.WindowCentered,
		BackgroundColour:    application.NewRGB(18, 20, 24),
		URL:                 "/?window=settings&tab=" + tab,
		MinimiseButtonState: application.ButtonHidden,
		MaximiseButtonState: application.ButtonHidden,
		CloseButtonState:    application.ButtonEnabled,
		Windows:             win,
		Mac:                 mac,
		Linux:               linux,
	})
	m.settings = w
	w.OnWindowEvent(events.Common.WindowClosing, func(_ *application.WindowEvent) {
		m.mu.Lock()
		if m.settings == w {
			m.settings = nil
		}
		m.mu.Unlock()
	})
	m.mu.Unlock()
	showWindow(w)
}

func showWindow(w *application.WebviewWindow) {
	if w.IsMinimised() {
		w.UnMinimise()
	}
	// Some desktop shells restore a hidden tray window without granting it the
	// foreground position. Keep the one-shot topmost pulse long enough for the
	// native show/focus request to reach the compositor, then immediately
	// return to normal z-order. The delayed calls remain marshalled by Wails.
	w.SetAlwaysOnTop(true)
	w.Show()
	w.Focus()
	time.AfterFunc(180*time.Millisecond, func() {
		w.Focus()
		w.SetAlwaysOnTop(false)
	})
}
