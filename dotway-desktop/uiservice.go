package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"dotway.dev/desktop/internal/agentctl"
	"dotway.dev/desktop/internal/safeurl"
)

type AppSnapshot struct {
	State              string `json:"state"`
	Detail             string `json:"detail"`
	DeviceName         string `json:"deviceName"`
	Environment        string `json:"environment"`
	Enrolled           bool   `json:"enrolled"`
	SwitchOn           bool   `json:"switchOn"`
	ConnectionPending  bool   `json:"connectionPending"`
	ServiceInstalled   bool   `json:"serviceInstalled"`
	ServiceEnabled     bool   `json:"serviceEnabled"`
	ServiceRunning     bool   `json:"serviceRunning"`
	DesktopVersion     string `json:"desktopVersion"`
	CoreVersion        string `json:"coreVersion"`
	Attention          string `json:"attention"`
	ComputerUseEnabled bool   `json:"computerUseEnabled"`

	// Permissions is empty where the operating system asks for none.
	Permissions          []SystemPermission `json:"permissions"`
	PermissionsAttention bool               `json:"permissionsAttention"`
}

type SettingsState struct {
	LaunchAtLogin      bool `json:"launchAtLogin"`
	ConnectOnStartup   bool `json:"connectOnStartup"`
	ComputerUseEnabled bool `json:"computerUseEnabled"`
}

type ActionResult struct {
	State   string `json:"state"`
	Message string `json:"message"`
}

type UIService struct {
	app        *application.App
	controller *agentctl.Controller
	prefs      *PreferenceStore
	windows    *WindowManager
	version    string
	portalURL  string
	serverURL  string

	connections            *agentctl.ConnectionManager
	metadata               snapshotMetadataCache
	updates                updateCache
	supportAttentionMu     sync.Mutex
	supportAttentionCancel context.CancelFunc
}

func NewUIService(app *application.App, controller *agentctl.Controller, prefs *PreferenceStore, windows *WindowManager, version, portalURL, serverURL string) *UIService {
	service := &UIService{
		app:        app,
		controller: controller,
		prefs:      prefs,
		windows:    windows,
		version:    version,
		portalURL:  portalURL,
		serverURL:  serverURL,
	}
	service.connections = agentctl.NewConnectionManager(controller, func(result agentctl.ConnectionResult) {
		if service.app != nil {
			service.app.Event.Emit("dotway:enrollment", EnrollmentEvent{OK: result.Err == nil, Message: result.Message()})
		}
	})
	return service
}

// Wails invokes this only for application shutdown, not close-to-tray.
func (s *UIService) ServiceShutdown() error {
	s.supportAttentionMu.Lock()
	if s.supportAttentionCancel != nil {
		s.supportAttentionCancel()
	}
	s.supportAttentionMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	metadataErr := s.metadata.close(ctx)
	if s.connections == nil {
		return metadataErr
	}
	return errors.Join(metadataErr, s.connections.Shutdown(ctx))
}

func (s *UIService) Snapshot(ctx context.Context) AppSnapshot {
	host, _ := os.Hostname()
	if strings.TrimSpace(host) == "" {
		host = "This device"
	}
	result := AppSnapshot{
		State:          "Unavailable",
		Detail:         "Dotway Core is not responding.",
		DeviceName:     host,
		Environment:    environmentLabel(s.serverURL, s.portalURL),
		DesktopVersion: s.version,
		CoreVersion:    "Unavailable",
		Permissions:    systemPermissions(nil),
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	status, err := s.controller.Status(probe)
	if err == nil {
		state, detail := status.Presentation()
		result.State = state
		result.Detail = detail
		result.Enrolled = status.Enrolled
		result.Environment = environmentLabel(s.serverURL, s.portalURL, status.Gateway)
		result.SwitchOn = status.SwitchOn()
		result.ServiceInstalled = status.Service.Installed
		result.ServiceEnabled = status.Service.Enabled
		result.ServiceRunning = status.AgentRunning
		result.Permissions = systemPermissions(status.Permissions)
		result.PermissionsAttention = permissionsAttention(result.Permissions)
	}
	metadata := s.metadata.get(s.loadSnapshotMetadata)
	result.CoreVersion = metadata.CoreVersion
	if running := status.RunningVersion(); running != "" && status.AgentRunning {
		result.CoreVersion = running
	}
	result.Attention = metadata.Attention
	result.ComputerUseEnabled = metadata.ComputerUseEnabled
	if s.connections != nil {
		applyConnectionIntent(&result, s.connections.State())
	}
	applyFreshEnrollmentPresentation(&result, metadata)
	return result
}

// DetailedSnapshot waits for metadata only for explicit settings/exports.
func (s *UIService) DetailedSnapshot(ctx context.Context) AppSnapshot {
	result := s.Snapshot(ctx)
	detailsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	metadata, _ := s.metadata.ready(detailsCtx, s.loadSnapshotMetadata)
	if result.CoreVersion == "Unavailable" {
		result.CoreVersion = metadata.CoreVersion
	}
	result.Attention = metadata.Attention
	result.ComputerUseEnabled = metadata.ComputerUseEnabled
	return result
}

func applyConnectionIntent(result *AppSnapshot, intent agentctl.ConnectionIntentState) {
	result.ConnectionPending = intent.Pending
	if intent.Pending {
		result.SwitchOn = intent.Wanted
		switch {
		case !intent.Wanted:
			result.State = "Disconnecting"
			result.Detail = "Stopping the background Agent."
		case intent.Enrolling:
			result.State = "Signing in"
			result.Detail = "Approve this device in the Dotway Portal, or switch off to cancel."
		case result.State == "Connected":
			// The core only checks that the newest Agent runs.
		case result.ServiceRunning && (result.State == "Connecting" || result.State == "Reconnecting" || result.State == "Needs attention" || result.State == agentctl.PausedByPlan):
			// Preserve the live Agent phase while the connection worker is waiting
			// for truthful routed readiness. The frontend refreshes every 3s, so a
			// slow route exposes its current phase/recovery before the Q29 deadline.
		default:
			result.State = "Connecting"
			result.Detail = "Starting the background Agent."
		}
	} else if intent.Failure != "" && result.State != "Sign in required" && result.State != "Revoked" && result.State != "Connected" && result.State != agentctl.PausedByPlan {
		result.State = "Needs attention"
		result.Detail = intent.Failure
		result.SwitchOn = result.ServiceRunning
	}
}

// Keep fresh-device onboarding in the Desktop workflow. The unmodified
// metadata attention remains available to explicit diagnostics and exports.
func applyFreshEnrollmentPresentation(result *AppSnapshot, metadata snapshotMetadata) {
	if result.Enrolled || result.State != "Not enrolled" || result.ConnectionPending {
		return
	}
	result.Detail = "Turn on the connection switch, then approve this device in the Dotway Portal."
	result.Attention = metadata.FreshEnrollmentAttention
}

func freshEnrollmentAttention(messages []string) string {
	const expected = "This device is not enrolled; run `dotway-agent enroll` to pair it with your Dotway account."
	visible := make([]string, 0, len(messages))
	for _, message := range messages {
		if strings.TrimSpace(message) != expected {
			visible = append(visible, message)
		}
	}
	return presentationAttention(visible)
}

func presentationAttention(messages []string) string {
	visible := make([]string, 0, len(messages))
	for _, message := range messages {
		trimmed := strings.TrimSpace(message)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		// A stopped background service is represented by the connection switch and
		// status label. CLI recovery commands are diagnostics, not user-facing UI.
		if strings.Contains(lower, "background agent") &&
			(strings.Contains(lower, "not running") || strings.Contains(lower, "service start")) {
			continue
		}
		visible = append(visible, trimmed)
	}
	return strings.Join(visible, "; ")
}

func environmentLabel(serverURL, portalURL string, cachedGateway ...string) string {
	for _, candidate := range append([]string{serverURL, portalURL}, cachedGateway...) {
		u, err := url.Parse(strings.TrimSpace(candidate))
		if err != nil || u.Hostname() == "" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		switch {
		case strings.Contains(host, "uat"):
			return "UAT"
		case strings.Contains(host, "prod"):
			return "Production"
		default:
			return u.Hostname()
		}
	}
	return "Local"
}

func (s *UIService) Connect(context.Context) (ActionResult, error) {
	s.connections.Request(true)
	return ActionResult{State: "connecting", Message: "Connecting Dotway."}, nil
}

// syncCore hands an Agent that an earlier App registered, or an older version,
// to the core this App brings. It leaves a computer alone that is switched off
// or not signed in.
func (s *UIService) syncCore(ctx context.Context) {
	probe, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	status, err := s.controller.Status(probe)
	if err == nil && status.NeedsCore() && status.SwitchOn() && status.Service.Installed {
		s.connections.Request(true)
	}
}

func (s *UIService) Disconnect(context.Context) (ActionResult, error) {
	s.connections.Request(false)
	return ActionResult{State: "disconnecting", Message: "Stopping Dotway background Agent."}, nil
}

func (s *UIService) ActivityLog(ctx context.Context) (string, error) {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.controller.Activity(probe)
}

func (s *UIService) GetPreferences(context.Context) UIPreferences {
	return s.prefs.Get()
}

func (s *UIService) SavePreferences(_ context.Context, changes UIPreferenceChanges) error {
	before := s.prefs.Get()
	changed, err := s.prefs.Update(changes)
	if err != nil {
		return err
	}
	after := s.prefs.Get()
	if before.ViewMode != after.ViewMode {
		s.windows.ApplyMainViewMode(after.ViewMode)
	}
	if changed {
		s.app.Event.Emit("dotway:preferences-changed")
		if after.CheckUpdatesAutomatically && (!before.CheckUpdatesAutomatically || before.UpdateChannel != after.UpdateChannel) {
			go s.CheckForUpdates(context.Background())
		}
	}
	return nil
}

func (s *UIService) OpenSettings(context.Context) {
	s.windows.OpenSettings("general")
}

func (s *UIService) OpenSettingsTab(_ context.Context, tab string) {
	switch tab {
	case "general", "connection", "privacy", "permissions", "interface", "updates", "diagnostics", "advanced", "about":
	default:
		tab = "general"
	}
	s.windows.OpenSettings(tab)
}

func (s *UIService) OpenPortal(context.Context) error {
	if strings.TrimSpace(s.portalURL) == "" {
		return errors.New("Portal URL is not configured")
	}
	return safeurl.Open(s.portalURL)
}

// OpenSupportPortal launches the ordinary authenticated Portal. The single
// non-sensitive hint opens chat, never grants tools or identifies a device.
func supportPortalURL(raw string) (string, error) {
	validated, err := safeurl.Validate(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(validated)
	if err != nil {
		return "", err
	}
	u.Path = "/portal/devices"
	u.RawPath = ""
	u.RawQuery = "support=1"
	u.Fragment = ""
	return u.String(), nil
}
func (s *UIService) OpenSupportPortal(context.Context) error {
	target, err := supportPortalURL(s.portalURL)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return safeurl.Open(target)
	}
	var raw [16]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return err
	}
	nonce := hex.EncodeToString(raw[:])
	u, err := url.Parse(target)
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("attention", nonce)
	u.RawQuery = q.Encode()
	if err = safeurl.Open(u.String()); err != nil {
		return err
	}
	// Public, UI-only marker. Not an authentication code or permission. The watcher
	// lasts ten minutes and never reads pages, sends keyboard input, or activates windows.
	s.supportAttentionMu.Lock()
	if s.supportAttentionCancel != nil {
		s.supportAttentionCancel()
	}
	watch, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	s.supportAttentionCancel = cancel
	s.supportAttentionMu.Unlock()
	go watchSupportAttention(watch, nonce)
	return nil
}

func (s *UIService) SettingsState(ctx context.Context) SettingsState {
	state := SettingsState{}
	if s.app.Autostart != nil {
		enabled, err := s.app.Autostart.IsEnabled()
		if err == nil {
			state.LaunchAtLogin = enabled
		}
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if status, err := s.controller.Status(probe); err == nil {
		state.ConnectOnStartup = status.Service.Installed && status.Service.Enabled && (status.ConnectionWanted == nil || *status.ConnectionWanted)
	}
	computerCtx, computerCancel := context.WithTimeout(ctx, 4*time.Second)
	defer computerCancel()
	if enabled, err := s.controller.ComputerUseStatus(computerCtx); err == nil {
		state.ComputerUseEnabled = enabled
	}
	if intent := s.connections.State(); intent.Pending {
		state.ConnectOnStartup = intent.Wanted
	}
	return state
}

func (s *UIService) SetLaunchAtLogin(_ context.Context, enabled bool) error {
	if s.app.Autostart == nil {
		return errors.New("launch at login is unavailable on this platform")
	}
	previous, err := s.app.Autostart.IsEnabled()
	if err != nil {
		return err
	}
	setEnabled := func(value bool) error {
		if value {
			return s.app.Autostart.EnableWithOptions(application.AutostartOptions{
				Arguments: autostartArguments(os.Args),
			})
		}
		return s.app.Autostart.Disable()
	}
	if err := setEnabled(enabled); err != nil {
		return err
	}
	if _, err := s.prefs.Update(UIPreferenceChanges{LaunchAtLogin: &enabled}); err != nil {
		return errors.Join(err, setEnabled(previous))
	}
	return nil
}

// Keep the same explicit environment and profile on the next login. Wails
// validates and escapes each argument for the platform registration format.
func autostartArguments(processArgs []string) []string {
	args := []string{"--autostart"}
	if len(processArgs) > 1 {
		for _, arg := range processArgs[1:] {
			if arg != "--autostart" && arg != "-autostart" && !strings.HasPrefix(arg, "--autostart=") && !strings.HasPrefix(arg, "-autostart=") {
				args = append(args, arg)
			}
		}
	}
	return args
}

func (s *UIService) SetConnectOnStartup(_ context.Context, enabled bool) error {
	s.connections.Request(enabled)
	return nil
}

func (s *UIService) SetComputerUse(ctx context.Context, enabled bool) error {
	actionCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	err := s.controller.SetComputerUse(actionCtx, enabled)
	if err != nil {
		return err
	}
	s.metadata.setComputerUse(enabled)
	if enabled {
		status, statusErr := s.controller.Status(actionCtx)
		if statusErr != nil {
			return fmt.Errorf("Computer Use enabled, but managed Agent status is unavailable: %w", statusErr)
		}
		if status.AgentRunning || status.Service.Running {
			if err := allowComputerUseAgentForeground(actionCtx, s.controller); err != nil {
				return fmt.Errorf("Computer Use enabled, but foreground activation handoff failed: %w", err)
			}
		}
	}
	return nil
}

func (s *UIService) LogoutProfile(ctx context.Context) error {
	actionCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.connections.Logout(actionCtx)
}

func (s *UIService) ExportDiagnostics(ctx context.Context) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	exportDir := filepath.Join(dir, "dotway", "exports")
	if err := os.MkdirAll(exportDir, 0o700); err != nil {
		return "", err
	}
	snapshot := s.DetailedSnapshot(ctx)
	activity, _ := s.ActivityLog(ctx)
	payload := struct {
		GeneratedAt time.Time   `json:"generatedAt"`
		Snapshot    AppSnapshot `json:"snapshot"`
		Activity    string      `json:"activity"`
	}{
		GeneratedAt: time.Now().UTC(),
		Snapshot:    snapshot,
		Activity:    activity,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(exportDir, "dotway-diagnostics-"+time.Now().UTC().Format("20060102T150405Z")+".json")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func (s *UIService) OpenLogsFolder(context.Context) error {
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "dotway")
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return openLocalPath(path)
}

func openLocalPath(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("open path: %w", err)
	}
	return nil
}
