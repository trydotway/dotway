package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/release"
	platformservice "dotway.dev/agent/internal/service"
)

// check is one line of "dotway doctor".
type check struct {
	ID     string `json:"id"`
	Title  string `json:"-"`
	State  string `json:"state"` // ok, warn or fail
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

func (c *cli) checks(profile control.Profile, state control.State) []check {
	var list []check
	add := func(id, title string, ok bool, bad, detail, fix string) {
		entry := check{ID: id, Title: title, State: "ok", Detail: detail}
		if !ok {
			entry.State, entry.Fix = bad, fix
		}
		list = append(list, entry)
	}
	config := policy.InspectConfigFile(policy.DefaultConfigPath())
	configOK := config.State == "valid" || config.State == "missing"
	add("config", tr("Settings file"), configOK, map[bool]string{true: "warn", false: "fail"}[config.State == "attention"], config.State, "dotway config check")
	add("sign_in", tr("Sign-in"), !state.NeedsSignIn(), "fail", state.Lifecycle.State, "dotway up")

	reach, detail := gatewayReachable(c.ctx, profile.Server)
	add("gateway", tr("Gateway reachable"), reach, "fail", detail, "")

	available := platformservice.Available()
	serviceDetail := state.Service.Manager
	if available != nil {
		serviceDetail = available.Error()
	}
	add("background", tr("Starts by itself"), available == nil && profile.Registered() && state.Service.Enabled, "fail", serviceDetail, map[bool]string{true: "dotway up", false: "dotway run"}[available == nil])
	if enabled, known := linger(); known {
		add("sign_out", tr("Stays on after sign-out"), enabled || hasDesktop(os.Getenv), "warn", "", lingerCommand())
	}
	connection := state.Lifecycle.State
	if !state.Wanted {
		connection = "off"
	}
	add("connection", tr("Connection"), state.Connected(), "fail", connection, map[bool]string{true: "dotway restart", false: "dotway up"}[state.Service.Running])
	return list
}

func gatewayReachable(parent context.Context, server string) (bool, string) {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(server, "/")+"/healthz", nil)
	if err != nil {
		return false, "invalid address"
	}
	started := time.Now()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			return false, hostOf(server) + ": no answer"
		}
		cause := err
		for next := errors.Unwrap(cause); next != nil; next = errors.Unwrap(cause) {
			cause = next
		}
		return false, hostOf(server) + ": " + cause.Error()
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("%s: HTTP %d", hostOf(server), response.StatusCode)
	}
	return true, fmt.Sprintf("%s, %d ms", hostOf(server), time.Since(started).Milliseconds())
}

func (c *cli) doctor(args []string) error {
	o, err := c.parse("doctor", args, func(set *flag.FlagSet, o *cliOptions) {
		set.BoolVar(&o.export, "export", false, "save a report without private data")
	})
	if err != nil {
		return err
	}
	controller := c.controller(nil)
	profile, err := controller.Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	list := c.checks(profile, controller.State(profile.StateDir))
	failed := 0
	for _, entry := range list {
		if entry.State != "ok" {
			failed++
		}
	}
	exported := ""
	if o.export {
		if exported, err = c.exportReport(profile, list); err != nil {
			return err
		}
	}
	if o.asJSON {
		encoder := json.NewEncoder(c.out)
		encoder.SetIndent("", "  ")
		if err = encoder.Encode(struct {
			Version  string  `json:"version"`
			OK       bool    `json:"ok"`
			Checks   []check `json:"checks"`
			Exported string  `json:"exported,omitempty"`
		}{buildinfo.Version, failed == 0, list, exported}); err != nil {
			return err
		}
	} else {
		c.printChecks(list, failed)
		if exported != "" {
			c.term.Println(trf("Saved a report without private data: %s", exported))
		}
	}
	if failed > 0 {
		return errReported
	}
	return nil
}

func (c *cli) printChecks(list []check, failed int) {
	t := c.term
	t.Println("")
	width := 0
	for _, entry := range list {
		width = max(width, len([]rune(entry.Title)))
	}
	for _, entry := range list {
		mark := t.Paint(cliui.Good, t.Symbol("✓", "+"))
		switch entry.State {
		case "warn":
			mark = t.Paint(cliui.Warn, "!")
		case "fail":
			mark = t.Paint(cliui.Bad, t.Symbol("✗", "x"))
		}
		line := mark + " " + entry.Title
		if entry.Detail != "" {
			line += strings.Repeat(" ", width-len([]rune(entry.Title))+3) + t.Paint(cliui.Muted, entry.Detail)
		}
		t.Println(line)
		if entry.Fix != "" {
			t.Println("  " + trf("Try %s", t.Paint(cliui.Brand, entry.Fix)))
		}
	}
	t.Println("")
	if failed == 0 {
		t.Println(t.Paint(cliui.Strong, tr("Everything works")))
		return
	}
	t.Println(t.Paint(cliui.Strong, trf("%d of %d checks need attention", failed, len(list))))
}

// exportReport writes the share-safe diagnostics and activity projections.
func (c *cli) exportReport(profile control.Profile, list []check) (string, error) {
	dir, err := dotwayConfigDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "exports")
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	now := time.Now().UTC()
	var activityLines strings.Builder
	if err = writeActivity(&activityLines, policy.DefaultAuditPath(), activityOptions{limit: 200, export: true}); err != nil {
		activityLines.Reset()
	}
	activity := []string{}
	for _, line := range strings.Split(activityLines.String(), "\n") {
		if line != "" {
			activity = append(activity, line)
		}
	}
	raw, err := json.MarshalIndent(struct {
		GeneratedAt time.Time         `json:"generatedAt"`
		Checks      []check           `json:"checks"`
		Diagnostics diagnosticsReport `json:"diagnostics"`
		Activity    []string          `json:"activity"`
	}{now, list, collectDiagnostics(diagnosticsInput{
		stateDir: profile.StateDir, configPath: policy.DefaultConfigPath(), auditPath: policy.DefaultAuditPath(),
		home: home, service: currentServiceStatus,
	}), activity}, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "dotway-diagnostics-"+now.Format("20060102T150405Z")+".json")
	return path, os.WriteFile(path, append(raw, '\n'), 0o600)
}

func (c *cli) logs(args []string) error {
	o, err := c.parse("logs", args, func(set *flag.FlagSet, o *cliOptions) {
		set.IntVar(&o.lines, "n", 50, "number of lines")
		set.BoolVar(&o.path, "path", false, "print where the log is")
	})
	if err != nil {
		return err
	}
	if o.lines < 1 || o.lines > 10000 {
		return usageError{"-n must be between 1 and 10000"}
	}
	profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		journal := []string{"--user", "--unit", platformservice.Name, "--no-pager", "--output", "short-iso"}
		if o.path {
			fmt.Fprintln(c.out, "journalctl "+strings.Join(journal, " "))
			return nil
		}
		command := exec.CommandContext(c.ctx, "journalctl", append(journal, "--lines", strconv.Itoa(o.lines))...)
		command.Stdout, command.Stderr = c.out, os.Stderr
		return command.Run()
	}
	if o.path {
		fmt.Fprintln(c.out, profile.StateDir)
		return nil
	}
	for _, name := range []string{"agent.log", "agent.err.log"} {
		if err = tail(c.out, filepath.Join(profile.StateDir, name), o.lines); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// tail prints the last lines of a log without loading a large file.
func tail(w io.Writer, path string, lines int) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	const window = 1 << 20
	start := max(0, info.Size()-window)
	raw, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return err
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if start > 0 && len(all) > 1 {
		all = all[1:] // the first line is probably cut
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	if text := strings.Join(all, "\n"); text != "" {
		_, err = fmt.Fprintln(w, text)
	}
	return err
}

// npmRegistry is where the package is published; tests replace it.
var npmRegistry = "https://registry.npmjs.org"

type updateStatus struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Channel   string `json:"channel"`
	Available bool   `json:"available"`
	Command   string `json:"command,omitempty"`
}

// findUpdate compares with the npm tags. A release candidate also follows
// "next"; a stable version only follows "latest".
func findUpdate(ctx context.Context, current string) (updateStatus, error) {
	status := updateStatus{Current: current, Latest: current, Channel: releaseChannel(current)}
	installed, err := release.Parse(current)
	if err != nil {
		return status, errors.New("this is a development build, so versions cannot be compared")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, npmRegistry+"/-/package/dotway/dist-tags", nil)
	if err != nil {
		return status, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return status, errors.New("the npm registry could not be reached")
	}
	defer response.Body.Close()
	var tags map[string]string
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&tags) != nil {
		return status, errors.New("the npm registry did not list the Dotway versions")
	}
	best, tag := installed, ""
	for _, name := range []string{"latest", "next"} {
		if name == "next" && status.Channel == release.ChannelStable {
			continue
		}
		candidate, parseErr := release.Parse(tags[name])
		// Only real releases count; a placeholder such as 0.0.0-stage does not.
		if parseErr != nil || candidate.Channel() == release.ChannelDevelopment {
			continue
		}
		if release.Compare(candidate, best) > 0 {
			best, tag = candidate, name
		}
	}
	if tag != "" {
		status.Latest, status.Available = best.String(), true
		status.Command = "npm install -g dotway@" + best.String()
	}
	return status, nil
}

// update installs the newest version when install.sh or install.ps1 put this
// program here. For npm the launcher does it, because npm cannot replace this
// executable while it runs on Windows.
func (c *cli) update(args []string) error {
	o, err := c.parse("update", args, func(set *flag.FlagSet, o *cliOptions) {
		set.BoolVar(&o.check, "check", false, "only look for a new version")
		set.StringVar(&o.apply, "apply", "", "let the background Agent install this version")
		set.StringVar(&o.of, "status", "", "how the update with this id went")
	})
	if err != nil {
		return err
	}
	switch {
	case o.of != "":
		return c.updateState(o)
	case o.apply != "":
		return c.applyUpdate(o)
	}
	status, err := findUpdate(c.ctx, buildinfo.Version)
	if err != nil {
		return err
	}
	if status.Available {
		status.Command = c.updateCommand(status.Latest)
	}
	if o.asJSON {
		return json.NewEncoder(c.out).Encode(status)
	}
	if !status.Available {
		c.term.Println(trf("Dotway %s is the newest version", status.Current))
		return nil
	}
	c.term.Println(trf("Dotway %s is available, you have %s", status.Latest, status.Current))
	switch {
	case o.check:
		c.next("dotway update", "")
	case c.canUpdateTo(status.Latest):
		return c.selfUpdate(status.Latest, "__after-update")
	default:
		c.term.Println(trf("To install it: %s", status.Command))
	}
	return nil
}

// appCatalog lists the published Apps; tests replace it.
var appCatalog = "https://trydotway.com/api/v3/public/releases/desktop"

// appVersion says whether the App that owns the Agent here is the newest one,
// and otherwise downloads the new installer through the browser. The command
// line never replaces files of the App.
func (c *cli) appVersion(profile control.Profile) {
	installed := agentVersion(c.ctx, profile.BinaryPath)
	if installed == "" {
		return
	}
	latest, address, err := findApp(c.ctx, runtime.GOOS, runtime.GOARCH)
	t := c.term
	switch {
	case err != nil:
		t.Println(t.Paint(cliui.Muted, trf("Dotway App %s", installed)))
	case newerThan(latest, installed):
		t.Println(trf("Dotway App %s is available, you have %s. Downloading it…", latest, installed))
		c.showPage(address)
	default:
		t.Println(t.Paint(cliui.Good, t.Symbol("✓", "+")) + " " + trf("Dotway App %s is the newest version", installed))
	}
}

// agentVersion asks a registered Agent for its version.
func agentVersion(parent context.Context, path string) string {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return ""
	}
	for _, word := range strings.Fields(string(raw)) {
		if v, err := release.Parse(strings.Trim(word, `",`)); err == nil {
			return v.String()
		}
	}
	return ""
}

// findApp returns the newest approved App for this computer. Its address must
// be one of the two places Dotway publishes files.
func findApp(parent context.Context, goos, goarch string) (version, address string, err error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, appCatalog, nil)
	if err != nil {
		return "", "", err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", "", err
	}
	defer response.Body.Close()
	var catalog struct {
		Releases []struct {
			Version   string `json:"version"`
			Status    string `json:"status"`
			Artifacts []struct {
				OS   string `json:"os"`
				Arch string `json:"arch"`
				Path string `json:"versioned_path"`
			} `json:"artifacts"`
		} `json:"releases"`
	}
	if response.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("HTTP %d", response.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&catalog); err != nil {
		return "", "", err
	}
	osName := map[string]string{"darwin": "macos"}[goos]
	if osName == "" {
		osName = goos
	}
	arch := map[string]string{"amd64": "x64"}[goarch]
	if arch == "" {
		arch = goarch
	}
	for _, item := range catalog.Releases {
		if _, parseErr := release.Parse(item.Version); parseErr != nil || item.Status != "approved" || version != "" && !newerThan(item.Version, version) {
			continue
		}
		for _, artifact := range item.Artifacts {
			if artifact.OS != osName || artifact.Arch != arch {
				continue
			}
			switch {
			case strings.HasPrefix(artifact.Path, "https://github.com/trydotway/dotway/releases/download/v"+item.Version+"/"):
				version, address = item.Version, artifact.Path
			case strings.HasPrefix(artifact.Path, "/downloads/desktop/"+item.Version+"/"):
				version, address = item.Version, "https://trydotway.com"+artifact.Path
			}
		}
	}
	if version == "" {
		return "", "", errors.New("no App is published for this computer")
	}
	return version, address, nil
}
