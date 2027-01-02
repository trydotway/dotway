package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"dotway.dev/desktop/internal/agentctl"
	"dotway.dev/desktop/internal/safeurl"
)

var version = "2.0.0-dev"

//go:embed all:frontend/dist
var frontendAssets embed.FS

// appIcon is the colour logo in a square: a wide picture is stretched by Windows.
//
//go:embed build/appicon.png
var appIcon []byte

type EnrollmentEvent struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

func init() {
	application.RegisterEvent[EnrollmentEvent]("dotway:enrollment")
}

func main() {
	if err := runApp(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func runApp() error {
	var agentPath, stateDir, serverURL, portalURL string
	var showVersion, startedAtLogin bool
	flag.StringVar(&agentPath, "agent", defaultAgentPath(), "absolute path to dotway-agent")
	flag.StringVar(&stateDir, "state-dir", "", "Dotway Agent state directory")
	flag.StringVar(&serverURL, "server", "", "Dotway Gateway origin")
	flag.StringVar(&portalURL, "portal", "", "Dotway Portal URL")
	flag.BoolVar(&showVersion, "version", false, "print version and exit")
	flag.BoolVar(&startedAtLogin, "autostart", false, "launch at login, respecting the window visibility preference")
	flag.Parse()

	if showVersion {
		fmt.Printf("dotway-desktop %s %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
		return nil
	}
	if portalURL != "" {
		if _, err := safeurl.Validate(portalURL); err != nil {
			return fmt.Errorf("portal URL: %w", err)
		}
	}

	if err := checkWebSandbox(); err != nil {
		return err
	}
	if len(os.Args) == 1 {
		if err := prepareMachineLaunch(); err != nil {
			return err
		}
	}
	cfg, err := agentctl.ResolveRegisteredProfile(context.Background(), agentctl.Config{
		AgentPath: agentPath,
		StateDir:  stateDir,
		ServerURL: serverURL,
	})
	if err != nil {
		return err
	}
	cfg, portalURL, err = applyReleaseDefaults(cfg, portalURL)
	if err != nil {
		return err
	}
	stateDir, serverURL = cfg.StateDir, cfg.ServerURL
	controller, err := agentctl.New(cfg)
	if err != nil {
		return err
	}
	prefs, err := NewPreferenceStore()
	if err != nil {
		return err
	}

	options := application.Options{
		Name:        "Dotway",
		Description: "Securely connect this device to Dotway.",
		Icon:        appIcon,
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(frontendAssets),
		},
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{
			ProgramName: "dotway",
			// GNOME finds the name and the icon of a window by this id, through
			// StartupWMClass in build/linux/dotway.desktop.
			ApplicationID: "app.dotway.desktop",
		},
		Mac: application.MacOptions{
			ActivationPolicy: application.ActivationPolicyRegular,
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
	}

	var windows *WindowManager
	ready := make(chan struct{})
	options.SingleInstance = &application.SingleInstanceOptions{
		UniqueID: "app.dotway.desktop",
		OnSecondInstanceLaunch: func(application.SecondInstanceData) {
			<-ready
			windows.ShowMain()
		},
	}
	app := application.New(options)
	windows = NewWindowManager(app, prefs)
	close(ready)
	if !startedAtLogin || prefs.Get().ShowWindowOnStartup {
		windows.ShowMain()
	}
	ui := NewUIService(app, controller, prefs, windows, version, portalURL, serverURL)
	app.RegisterService(application.NewService(ui))

	tray := app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		setMacApplicationMenu(app, windows)
		tray.SetTemplateIcon(trayIcon)
		app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(event *application.ApplicationEvent) {
			if !event.Context().HasVisibleWindows() {
				windows.ShowMain()
			}
		})
	} else {
		tray.SetIcon(trayIcon)
	}
	if runtime.GOOS == "linux" {
		tray.SetLabel("Dotway") // the name that the bar tells; it was "Wails"
	}
	tray.SetTooltip("Dotway")
	// A primary click on the tray icon must reopen the app on every desktop OS.
	// Right-click/context-menu behaviour remains owned by the tray menu below.
	tray.OnClick(windows.ShowMain)
	menu := app.NewMenu()
	menu.Add("Open Dotway").OnClick(func(*application.Context) {
		windows.ShowMain()
	})
	menu.Add("Settings...").OnClick(func(*application.Context) {
		windows.OpenSettings("general")
	})
	menu.Add("Open Portal").OnClick(func(*application.Context) {
		if strings.TrimSpace(portalURL) != "" {
			_ = safeurl.Open(portalURL)
		}
	})
	menu.AddSeparator()
	menu.Add("Quit").OnClick(func(*application.Context) {
		app.Quit()
	})
	tray.SetMenu(menu)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go ui.startUpdateChecks(ctx)
		go ui.syncCore(ctx)
		if runtime.GOOS == "linux" && startedAtLogin && !prefs.Get().ShowWindowOnStartup {
			// Some Linux desktop sessions have no working tray. Do not make the
			// application inaccessible when the launch-at-login window is hidden.
			go func() {
				for range 10 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(250 * time.Millisecond):
						if canReopenFromTray() {
							return
						}
					}
				}
				windows.ShowMain()
			}()
		}
	})

	if err := app.Run(); err != nil {
		return err
	}
	return nil
}

func setMacApplicationMenu(app *application.App, windows *WindowManager) {
	menu := app.NewMenu()
	dotway := menu.AddSubmenu("Dotway")
	dotway.AddRole(application.About)
	dotway.Add("Settings…").SetAccelerator("CmdOrCtrl+,").OnClick(func(*application.Context) {
		windows.OpenSettings("general")
	})
	dotway.AddSeparator()
	dotway.AddRole(application.ServicesMenu)
	dotway.AddSeparator()
	dotway.AddRole(application.Hide)
	dotway.AddRole(application.HideOthers)
	dotway.AddRole(application.UnHide)
	dotway.AddSeparator()
	dotway.AddRole(application.Quit)
	menu.AddRole(application.FileMenu)
	menu.AddRole(application.EditMenu)
	view := menu.AddSubmenu("View")
	view.AddRole(application.ZoomIn)
	view.AddRole(application.ZoomOut)
	view.AddRole(application.ResetZoom)
	menu.AddRole(application.WindowMenu)
	app.Menu.SetApplicationMenu(menu)
}

func defaultAgentPath() string {
	exe, err := os.Executable()
	if err != nil {
		if runtime.GOOS == "windows" {
			return "dotway-agent.exe"
		}
		return "dotway-agent"
	}
	name := "dotway-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if runtime.GOOS == "darwin" {
		if helper := macAgentPath(exe); isRegular(helper) {
			return helper
		}
	}
	return filepath.Join(filepath.Dir(exe), name)
}

// macAgentPath: the Agent has a bundle of its own inside the App, because
// macOS shows the name and the icon of a bundle next to a permission, and a
// plain program without either.
func macAgentPath(exe string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(exe)), "Helpers", "Dotway Agent.app", "Contents", "MacOS", "dotway-agent")
}

func isRegular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
