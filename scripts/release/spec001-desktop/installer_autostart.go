package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	desktopAutostartRegistryKey     = "HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Run"
	desktopAutostartRegistryName    = "dotway"
	legacyTrayAutostartRegistryName = "Dotway Tray"
	legacyTrayExecutableName        = "dotway-tray.exe"
)

type installerUIPreferences struct {
	LaunchAtLogin *bool `json:"launchAtLogin"`
}

type installerOptions struct {
	Action string
	Launch bool
}

// No arguments is the interactive install path. Explicit actions stay headless
// unless --launch is supplied, preserving existing QA and upgrade invocation.
func parseInstallerOptions(args []string) (installerOptions, error) {
	set := flag.NewFlagSet("Dotway setup", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	install := set.Bool("install", false, "install application files")
	rollback := set.Bool("rollback", false, "restore the most recently retained verified version")
	uninstall := set.Bool("uninstall", false, "remove application files")
	launch := set.Bool("launch", false, "launch Desktop after install or rollback")
	noLaunch := set.Bool("no-launch", false, "install or rollback without launching")
	version := set.Bool("version", false, "print setup version")
	help := set.Bool("help", false, "show setup usage")
	shortHelp := set.Bool("h", false, "show setup usage")
	if err := set.Parse(args); err != nil {
		return installerOptions{}, err
	}
	if set.NArg() != 0 {
		return installerOptions{}, errors.New("unexpected positional arguments")
	}
	var disabled string
	set.Visit(func(f *flag.Flag) {
		if f.Value.String() != "true" {
			disabled = f.Name
		}
	})
	if disabled != "" {
		return installerOptions{}, fmt.Errorf("--%s is an action switch and cannot be false", disabled)
	}
	if *launch && *noLaunch {
		return installerOptions{}, errors.New("--launch and --no-launch cannot be combined")
	}
	action := ""
	for _, item := range []struct {
		name     string
		selected bool
	}{
		{"install", *install}, {"rollback", *rollback}, {"uninstall", *uninstall},
		{"version", *version}, {"help", *help || *shortHelp},
	} {
		if !item.selected {
			continue
		}
		if action != "" {
			return installerOptions{}, errors.New("choose one setup action")
		}
		action = item.name
	}
	if action == "" {
		action = "install"
	}
	if action != "install" && action != "rollback" && (*launch || *noLaunch) {
		return installerOptions{}, errors.New("launch switches require install or rollback")
	}
	return installerOptions{Action: action, Launch: len(args) == 0 || *launch}, nil
}

func printInstallerUsage(out io.Writer) {
	fmt.Fprintln(out, "Open setup without arguments to install and launch Dotway Desktop.")
	fmt.Fprintln(out, "  --install       Install, repair or upgrade without launching Desktop")
	fmt.Fprintln(out, "  --rollback      Restore the most recently retained verified version")
	fmt.Fprintln(out, "  --uninstall     Remove application files and retained versions")
	fmt.Fprintln(out, "  --launch        Launch Desktop after install or rollback")
	fmt.Fprintln(out, "  --no-launch     Install or rollback without launching Desktop")
	fmt.Fprintln(out, "  --version       Print setup version")
	fmt.Fprintln(out, "  --help          Show this help")
}

func desktopAutostartDesired(raw []byte) (bool, error) {
	if len(raw) == 0 {
		return true, nil
	}
	var prefs installerUIPreferences
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return false, errors.New("invalid Dotway UI preferences")
	}
	if prefs.LaunchAtLogin == nil {
		return true, nil
	}
	return *prefs.LaunchAtLogin, nil
}

func readDesktopAutostartPreference() (bool, error) {
	appData := os.Getenv("APPDATA")
	if !filepath.IsAbs(appData) {
		return false, errors.New("APPDATA is unavailable")
	}
	raw, err := os.ReadFile(filepath.Join(appData, "dotway", "ui-preferences.json"))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return desktopAutostartDesired(raw)
}

// Quote Windows argv directly; registry command text is never run by a shell.
func quoteDesktopWindowsArg(arg string) string {
	var out strings.Builder
	out.WriteByte('"')
	slashes := 0
	for _, r := range arg {
		if r == '\\' {
			slashes++
			continue
		}
		if r == '"' {
			out.WriteString(strings.Repeat("\\", 2*slashes+1))
		} else {
			out.WriteString(strings.Repeat("\\", slashes))
		}
		out.WriteRune(r)
		slashes = 0
	}
	out.WriteString(strings.Repeat("\\", 2*slashes))
	out.WriteByte('"')
	return out.String()
}

func desktopAutostartCommand(exe string, args ...string) string {
	items := []string{quoteDesktopWindowsArg(filepath.Clean(exe))}
	for _, arg := range args {
		items = append(items, quoteDesktopWindowsArg(arg))
	}
	return strings.Join(items, " ")
}

func splitDesktopWindowsCommand(command string) ([]string, error) {
	if strings.ContainsAny(command, "\x00\r\n") {
		return nil, errors.New("invalid startup command")
	}
	var args []string
	for i := 0; i < len(command); {
		for i < len(command) && (command[i] == ' ' || command[i] == '\t') {
			i++
		}
		if i == len(command) {
			break
		}
		var arg strings.Builder
		quoted := false
		for i < len(command) {
			if !quoted && (command[i] == ' ' || command[i] == '\t') {
				break
			}
			slashes := 0
			for i < len(command) && command[i] == '\\' {
				slashes++
				i++
			}
			if i < len(command) && command[i] == '"' {
				arg.WriteString(strings.Repeat("\\", slashes/2))
				if slashes%2 == 1 {
					arg.WriteByte('"')
				} else if quoted && i+1 < len(command) && command[i+1] == '"' {
					arg.WriteByte('"')
					i++
				} else {
					quoted = !quoted
				}
				i++
				continue
			}
			arg.WriteString(strings.Repeat("\\", slashes))
			if i == len(command) {
				break
			}
			if !quoted && (command[i] == ' ' || command[i] == '\t') {
				break
			}
			arg.WriteByte(command[i])
			i++
		}
		if quoted {
			return nil, errors.New("unbalanced startup command quotes")
		}
		args = append(args, arg.String())
	}
	return args, nil
}

func sameDesktopExecutable(candidate, expected string) bool {
	// Accept Windows case/separator equivalence, never alternate executables,
	// traversal normalization or environment-variable expansion from Run text.
	return strings.EqualFold(strings.ReplaceAll(candidate, "/", "\\"), strings.ReplaceAll(expected, "/", "\\"))
}

func legacyDesktopExecutable(exe string) (string, bool) {
	// Parse the trusted Windows install layout explicitly so Linux-host release tests
	// exercise the same migration rule without depending on host filepath semantics.
	clean := strings.ReplaceAll(exe, "/", "\\")
	last := strings.LastIndex(clean, "\\")
	if last < 0 || !strings.EqualFold(clean[last+1:], "dotway.exe") {
		return "", false
	}
	dotwayDir := clean[:last]
	last = strings.LastIndex(dotwayDir, "\\")
	if last < 0 || !strings.EqualFold(dotwayDir[last+1:], "dotway") {
		return "", false
	}
	programs := dotwayDir[:last]
	last = strings.LastIndex(programs, "\\")
	if last < 0 || !strings.EqualFold(programs[last+1:], "Programs") {
		return "", false
	}
	return programs + "\\dotway-prod\\dotway.exe", true
}

func desktopArgumentsContainAgentOverride(args []string) bool {
	for _, arg := range args {
		name := strings.TrimLeft(arg, "-")
		if name == "agent" || strings.HasPrefix(name, "agent=") {
			return true
		}
	}
	return false
}

func desktopAutostartArgumentsForInstall(exe, command string) ([]string, bool) {
	if args, ok := desktopAutostartArguments(exe, command); ok {
		return args, true
	}
	legacy, ok := legacyDesktopExecutable(exe)
	if !ok {
		return nil, false
	}
	args, ok := desktopAutostartArguments(legacy, command)
	if !ok || desktopArgumentsContainAgentOverride(args) {
		return nil, false
	}
	// The legacy dotway-prod Desktop used the same state/server/portal flags. Preserve
	// only those validated options; an explicit legacy --agent path is deliberately
	// not migrated because the new installer owns a different canonical sibling.
	return args, true
}

func absoluteDesktopStatePath(value string) bool {
	if len(value) >= 3 && (value[0] >= 'a' && value[0] <= 'z' || value[0] >= 'A' && value[0] <= 'Z') &&
		value[1] == ':' && (value[2] == '\\' || value[2] == '/') {
		return true
	}
	if strings.HasPrefix(value, "\\\\") {
		parts := strings.Split(strings.TrimPrefix(value, "\\\\"), "\\")
		return len(parts) >= 2 && parts[0] != "" && parts[0] != "." && parts[0] != "?" && parts[1] != ""
	}
	return false
}

// Preserve only known Desktop options attached to this exact installed exe.
// In particular, an Agent override must still name the installed sibling.
func desktopAutostartArguments(exe, command string) ([]string, bool) {
	argv, err := splitDesktopWindowsCommand(command)
	if err != nil || len(argv) == 0 || !sameDesktopExecutable(argv[0], filepath.Clean(exe)) {
		return nil, false
	}
	seen := map[string]bool{}
	for i := 1; i < len(argv); i++ {
		option, value, inline := strings.Cut(argv[i], "=")
		name := strings.TrimPrefix(strings.TrimPrefix(option, "-"), "-")
		if option != "-"+name && option != "--"+name || seen[name] {
			return nil, false
		}
		seen[name] = true
		// The Desktop login marker is a boolean flag, not an argument carrying a path.
		if name == "autostart" {
			if inline && value != "true" {
				return nil, false
			}
			continue
		}
		if !inline {
			i++
			if i == len(argv) {
				return nil, false
			}
			value = argv[i]
		}
		if value == "" || strings.ContainsAny(value, "\x00\r\n") {
			return nil, false
		}
		switch name {
		case "state-dir":
			if !absoluteDesktopStatePath(value) {
				return nil, false
			}
		case "server", "portal":
			parsed, err := url.Parse(value)
			if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
				return nil, false
			}
		case "agent":
			slash := strings.LastIndexAny(exe, "/\\")
			if slash < 0 || !sameDesktopExecutable(value, exe[:slash+1]+"dotway-agent.exe") {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	return append([]string(nil), argv[1:]...), true
}

func desktopRunValue(raw string) (string, bool) {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != desktopAutostartRegistryName || fields[1] != "REG_SZ" {
			continue
		}
		line = strings.TrimSpace(line)
		rest := strings.TrimSpace(strings.TrimPrefix(line, desktopAutostartRegistryName))
		return strings.TrimSpace(strings.TrimPrefix(rest, "REG_SZ")), true
	}
	return "", false
}

func readDesktopAutostartArguments(exe string) ([]string, error) {
	if runtime.GOOS != "windows" {
		return nil, nil
	}
	if !filepath.IsAbs(exe) {
		return nil, errors.New("Dotway executable path is not absolute")
	}
	query := exec.Command("reg.exe", "QUERY", desktopAutostartRegistryKey, "/v", desktopAutostartRegistryName)
	out, err := query.CombinedOutput()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("query Desktop autostart: %w", err)
	}
	command, ok := desktopRunValue(string(out))
	if !ok {
		return nil, nil
	}
	args, ok := desktopAutostartArgumentsForInstall(exe, command)
	if !ok {
		return nil, nil
	}
	return args, nil
}

func containsAutostartMarker(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--autostart", "-autostart", "--autostart=true", "-autostart=true":
			return true
		}
	}
	return false
}

func configureDesktopAutostart(exe string, enabled bool) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	if !filepath.IsAbs(exe) {
		return errors.New("Dotway executable path is not absolute")
	}
	if enabled {
		args, err := readDesktopAutostartArguments(exe)
		if err != nil {
			return err
		}
		// Preserve validated profile flags but add the marker to legacy registrations.
		if !containsAutostartMarker(args) {
			args = append([]string{"--autostart"}, args...)
		}
		cmd := exec.Command("reg.exe", "ADD", desktopAutostartRegistryKey,
			"/v", desktopAutostartRegistryName, "/t", "REG_SZ",
			"/d", desktopAutostartCommand(exe, args...), "/f")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("register Desktop autostart: %w: %s", err, string(out))
		}
		return nil
	}
	query := exec.Command("reg.exe", "QUERY", desktopAutostartRegistryKey, "/v", desktopAutostartRegistryName)
	if err := query.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("query Desktop autostart: %w", err)
	}
	cmd := exec.Command("reg.exe", "DELETE", desktopAutostartRegistryKey, "/v", desktopAutostartRegistryName, "/f")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove Desktop autostart: %w: %s", err, string(out))
	}
	return nil
}

func removeLegacyTrayAutostart() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	query := exec.Command("reg.exe", "QUERY", desktopAutostartRegistryKey, "/v", legacyTrayAutostartRegistryName)
	if err := query.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("query legacy Tray autostart: %w", err)
	}
	cmd := exec.Command("reg.exe", "DELETE", desktopAutostartRegistryKey, "/v", legacyTrayAutostartRegistryName, "/f")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("remove legacy Tray autostart: %w: %s", err, string(out))
	}
	return nil
}

func reconcileInstallerDesktopAutostart(target string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	// Pre-Wails production packages launched a second dotway-tray.exe from HKCU Run.
	// Remove that obsolete startup entry during every install/rollback repair. Stopping an
	// already-running legacy tray is best-effort; the canonical Wails Desktop owns the tray.
	if err := removeLegacyTrayAutostart(); err != nil {
		return err
	}
	_ = exec.Command("taskkill.exe", "/IM", legacyTrayExecutableName, "/F").Run()
	if err := reconcileInstallerAgent(target); err != nil {
		return err
	}
	desired, err := readDesktopAutostartPreference()
	if err != nil {
		return err
	}
	return configureDesktopAutostart(filepath.Join(target, "dotway.exe"), desired)
}

// Dotway Agent's Run value starts the process. BinaryPath is independently
// used to validate its PID. Migrating just one of them makes a live device
// look offline. Only repair the original production layout and exact profile.
const (
	agentConfigKey = "HKCU\\Software\\Dotway\\Agent"
	agentRunName   = "Dotway Agent"
)

type installerAgentRegistration struct {
	Schema     int    `json:"schema"`
	Installed  bool   `json:"installed"`
	BinaryPath string `json:"binary_path"`
	StateDir   string `json:"state_dir"`
	ServerURL  string `json:"server_url"`
}

func installerAgentRunValue(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if len(line) <= len(agentRunName) || !strings.EqualFold(line[:len(agentRunName)], agentRunName) ||
			!strings.ContainsAny(line[len(agentRunName):len(agentRunName)+1], " \t") {
			continue
		}
		rest := strings.TrimSpace(line[len(agentRunName):])
		if strings.HasPrefix(rest, "REG_SZ ") || strings.HasPrefix(rest, "REG_SZ\t") {
			return strings.TrimSpace(rest[len("REG_SZ"):])
		}
	}
	return ""
}

func installerAgentExecutable(path string) bool {
	clean := strings.ReplaceAll(path, "/", "\\")
	if !absoluteDesktopStatePath(clean) {
		return false
	}
	last := strings.LastIndex(clean, "\\")
	if last < 0 {
		return false
	}
	base := strings.ToLower(clean[last+1:])
	return strings.HasPrefix(base, "dotway-agent") && strings.HasSuffix(base, ".exe")
}

func sameProfileQAAgent(path, stateDir string) bool {
	path = strings.ReplaceAll(path, "/", "\\")
	stateDir = strings.ReplaceAll(stateDir, "/", "\\")
	marker := "\\AppData\\Roaming\\Dotway\\ProdAgent"
	if !installerAgentExecutable(path) || len(stateDir) <= len(marker) ||
		!strings.EqualFold(stateDir[len(stateDir)-len(marker):], marker) {
		return false
	}
	userRoot := stateDir[:len(stateDir)-len(marker)]
	qaRoot := userRoot + "\\AppData\\Local\\Dotway-QA\\"
	return len(path) > len(qaRoot) && strings.EqualFold(path[:len(qaRoot)], qaRoot)
}

func migrateAgentRegistration(desktop, command string, cfg installerAgentRegistration,
	set func(key, name, value string) error) error {
	legacy, ok := legacyDesktopExecutable(desktop)
	if !ok || cfg.Schema != 1 || !cfg.Installed || !absoluteDesktopStatePath(cfg.StateDir) ||
		cfg.ServerURL != "https://mcp.trydotway.com" {
		return nil
	}
	sibling := func(path string) string {
		return path[:strings.LastIndexAny(path, "/\\")+1] + "dotway-agent.exe"
	}
	old, current := sibling(legacy), sibling(desktop)
	args, err := splitDesktopWindowsCommand(command)
	if err != nil || len(args) != 6 || args[1] != "service-run" || args[2] != "--state-dir" ||
		!sameDesktopExecutable(args[3], cfg.StateDir) || args[4] != "--server" || args[5] != cfg.ServerURL ||
		!installerAgentExecutable(args[0]) || !installerAgentExecutable(cfg.BinaryPath) {
		return nil
	}
	runKnown := sameDesktopExecutable(args[0], old) || sameDesktopExecutable(args[0], current)
	cfgKnown := sameDesktopExecutable(cfg.BinaryPath, old) || sameDesktopExecutable(cfg.BinaryPath, current)
	// A same-profile QA or engineering binary may have registered itself before
	// the verified MSI repair. Migrate it only when both registry records name the
	// exact same Dotway Agent executable. Never reconcile two unrelated custom paths.
	if !runKnown || !cfgKnown {
		if !sameDesktopExecutable(args[0], cfg.BinaryPath) || !sameProfileQAAgent(args[0], cfg.StateDir) {
			return nil
		}
	}
	// A partially completed repair is safe to retry. Never start a process or
	// write RunningPID from the installer; only make the verified sibling the
	// next-login registration and service identity.
	if !sameDesktopExecutable(args[0], current) {
		newCommand := desktopAutostartCommand(current, "service-run", "--state-dir", cfg.StateDir, "--server", cfg.ServerURL)
		if err := set(desktopAutostartRegistryKey, agentRunName, newCommand); err != nil {
			return fmt.Errorf("migrate Agent startup: %w", err)
		}
	}
	if !sameDesktopExecutable(cfg.BinaryPath, current) {
		if err := set(agentConfigKey, "BinaryPath", current); err != nil {
			return fmt.Errorf("migrate Agent registration: %w", err)
		}
	}
	return nil
}

func reconcileInstallerAgent(target string) error {
	raw, err := exec.Command("reg.exe", "QUERY", desktopAutostartRegistryKey, "/v", agentRunName).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil
		}
		return fmt.Errorf("query Agent startup: %w", err)
	}
	command := installerAgentRunValue(string(raw))
	if command == "" {
		return nil
	}
	// Ask only the just-verified sibling for its read-only service config.
	// Never execute an image or shell command from registry text.
	desktop := filepath.Join(target, "dotway.exe")
	exe := filepath.Join(target, "dotway-agent.exe")
	argv, parseErr := splitDesktopWindowsCommand(command)
	_, ok := legacyDesktopExecutable(desktop)
	if !ok || parseErr != nil || len(argv) != 6 || !installerAgentExecutable(argv[0]) {
		return nil
	}
	out, err := exec.Command(exe, "service", "config").Output()
	if err != nil {
		return fmt.Errorf("read Agent service registration: %w", err)
	}
	var cfg installerAgentRegistration
	if err := json.Unmarshal(out, &cfg); err != nil {
		return errors.New("invalid Agent registration response")
	}
	return migrateAgentRegistration(desktop, command, cfg, func(key, name, value string) error {
		return exec.Command("reg.exe", "ADD", key, "/v", name, "/t", "REG_SZ", "/d", value, "/f").Run()
	})
}
