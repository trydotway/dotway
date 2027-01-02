package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/release"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

const lockWait = 3 * time.Second

func (c *cli) up(args []string) error {
	o, err := c.parse("up", args, func(set *flag.FlagSet, o *cliOptions) {
		confirmFlag(set, o)
		set.BoolVar(&o.repair, "repair", false, "register and start the background Agent again")
		set.BoolVar(&o.takeOver, "take-over", false, "let the command line own an Agent installed by the App")
		set.BoolVar(&o.openPage, "open", false, "with --json: also open the sign-in page")
		set.BoolVar(&o.inPlace, "in-place", false, "run the Agent from this program instead of a copy")
	})
	if err != nil {
		return err
	}
	if !o.asJSON {
		if c.store.Command() != "" {
			if done, err := c.upWithNewest(args); done {
				return err
			}
		}
		c.banner()
	}
	return c.connect(o)
}

func (c *cli) restart(args []string) error {
	o, err := c.parse("restart", args, confirmFlag)
	if err != nil {
		return err
	}
	o.repair = true
	return c.connect(o)
}

func (c *cli) connect(o cliOptions) error {
	stream := newJSONReporter(c.out)
	deviceID := ""
	err := func() error {
		release, err := c.store.Lock(c.ctx, lockWait)
		if err != nil {
			return lockError(err)
		}
		defer release()
		if err = platformservice.Available(); err != nil {
			return &control.Error{Code: control.CodeServiceUnavailable, Err: err}
		}
		profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
		if err != nil {
			return err
		}
		var report control.Reporter = stream
		if !o.asJSON {
			human := c.human(profile)
			defer human.progress.Close()
			report = human
		} else if o.openPage {
			opening := &openingReporter{jsonReporter: stream, c: c}
			defer func() {
				if opening.signedIn != nil {
					opening.signedIn()
				}
			}()
			report = opening
		}
		former := runtimeVersion(profile)
		keep := !o.repair && newerThan(former, buildinfo.Version)
		var newest <-chan string
		if !o.asJSON {
			newest = c.lookUpNewest(profile, o)
		}
		controller := c.controller(report)
		if o.inPlace {
			// The command line's own copy is newer or the same program, so an
			// App bundle never pushes it aside.
			keep = keep || profile.Owner == control.OwnerCLI
			controller.Runtimes = inPlaceRuntime{c.store}
		}
		result, err := controller.Up(c.ctx, profile, control.UpOptions{Repair: o.repair, TakeOver: o.takeOver, Keep: keep})
		if err != nil {
			return err
		}
		deviceID = c.controller(nil).State(profile.StateDir).DeviceID
		if !o.asJSON {
			running := buildinfo.Version
			if keep {
				running = former
			}
			c.afterConnect(profile, result, former, running, <-newest)
		}
		return nil
	}()
	if o.asJSON {
		return stream.result("connected", deviceID, err)
	}
	if err != nil {
		c.explain(err)
	}
	return err
}

// inPlaceRuntime registers the running program where it is. macOS grants screen
// and input access to the App's own Agent, and a Store package may not install
// programs elsewhere.
type inPlaceRuntime struct{ cliruntime.Store }

func (inPlaceRuntime) Install(context.Context, string) (string, error) { return os.Executable() }
func (inPlaceRuntime) Prune(...string)                                 {}

func lockError(err error) error {
	if errors.Is(err, context.Canceled) {
		return &control.Error{Code: control.CodeInterrupted, Err: err}
	}
	return &control.Error{Code: control.CodeBusy, Err: err}
}

func newerThan(a, b string) bool {
	x, errX := release.Parse(a)
	y, errY := release.Parse(b)
	return errX == nil && errY == nil && release.Compare(x, y) > 0
}

// lookUpNewest finds the newest npm version while "up" works. It answers ""
// when that is unknown: offline, a development build, or an Agent of the App.
func (c *cli) lookUpNewest(profile control.Profile, o cliOptions) <-chan string {
	answer := make(chan string, 1)
	if profile.Owner == control.OwnerOther && !o.takeOver {
		answer <- ""
		return answer
	}
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 4*time.Second)
		defer cancel()
		status, err := findUpdate(ctx, buildinfo.Version)
		if err != nil {
			status.Latest = ""
		}
		answer <- status.Latest
	}()
	return answer
}

func (c *cli) afterConnect(profile control.Profile, result control.UpResult, former, running, newest string) {
	t := c.term
	good := func(text string) { t.Println(t.Paint(cliui.Good, t.Symbol("✓", "+")) + " " + text) }
	if result.Already {
		good(tr("Connected"))
	}
	switch {
	case result.Updated && former != "" && former != running:
		good(trf("Updated from %s to %s", former, running))
	case profile.Owner == control.OwnerOther && result.BinaryPath == profile.BinaryPath:
		c.appVersion(profile)
	case newest != "" && newerThan(newest, running):
		t.Println(trf("Dotway %s is available, you have %s", newest, running))
		if c.store.Command() != "" {
			c.next("dotway update", "")
		} else {
			t.Println("  " + t.Paint(cliui.Brand, "npx --yes dotway@"+newest+" up"))
		}
	case newest != "" && !result.SignedIn:
		good(trf("Dotway %s is the newest version", running))
	}
	c.stayOnAfterSignOut()
	if !result.Already {
		t.Println("")
		t.Println(tr("Dotway runs in the background. You can close this window."))
	}
	if result.SignedIn {
		c.explainComputerUse()
	}
}

// explainComputerUse tells a person who just approved this computer what that
// allows. The Gateway turns Computer Use on for a newly approved computer.
func (c *cli) explainComputerUse() {
	enabled, known := ownerComputerUse()
	for deadline := time.Now().Add(3 * time.Second); !known && time.Now().Before(deadline) && c.ctx.Err() == nil; {
		time.Sleep(100 * time.Millisecond)
		enabled, known = ownerComputerUse()
	}
	switch {
	case known && enabled:
		c.term.Println(trf("AI agents can also control the screen. To block that: %s", c.term.Paint(cliui.Brand, "dotway computer-use off")))
	case known && hasDesktop(os.Getenv):
		c.term.Println("")
		c.next("dotway computer-use on", tr("let AI agents see and control the screen"))
	}
}

func (c *cli) next(command, purpose string) {
	c.term.Println(c.term.Paint(cliui.Muted, tr("Next")) + "   " + c.term.Paint(cliui.Brand, command) + "   " + purpose)
}

func (c *cli) down(args []string) error {
	o, err := c.parse("down", args, nil)
	if err != nil {
		return err
	}
	stream := newJSONReporter(c.out)
	setUp := true
	err = func() error {
		release, err := c.store.Lock(c.ctx, lockWait)
		if err != nil {
			return lockError(err)
		}
		defer release()
		profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
		if err != nil {
			return err
		}
		if _, statErr := os.Stat(profile.StateDir); !profile.Registered() && statErr != nil {
			setUp = false
			return nil
		}
		var report control.Reporter = stream
		if !o.asJSON {
			human := c.human(profile)
			defer human.progress.Close()
			report = human
		}
		return c.controller(report).Down(profile)
	}()
	if o.asJSON {
		return stream.result("stopped", "", err)
	}
	if err != nil {
		c.explain(err)
		return err
	}
	if !setUp {
		c.term.Println(tr("Dotway is not set up on this computer."))
		return nil
	}
	c.term.Println(c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " " + trf("Dotway is off. It stays off until you run %s.", "dotway up"))
	return nil
}

func (c *cli) login(args []string) error {
	o, err := c.parse("login", args, nil)
	if err != nil {
		return err
	}
	stream := newJSONReporter(c.out)
	deviceID := ""
	err = func() error {
		release, err := c.store.Lock(c.ctx, lockWait)
		if err != nil {
			return lockError(err)
		}
		defer release()
		profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
		if err != nil {
			return err
		}
		var report control.Reporter = stream
		if !o.asJSON {
			human := c.human(profile)
			defer human.progress.Close()
			report = human
		}
		if err = c.controller(report).SignIn(c.ctx, profile); err != nil {
			return err
		}
		deviceID = c.controller(nil).State(profile.StateDir).DeviceID
		return nil
	}()
	if o.asJSON {
		return stream.result("signed_in", deviceID, err)
	}
	if err != nil {
		c.explain(err)
		return err
	}
	c.next("dotway up", tr("connect this computer"))
	return nil
}

func (c *cli) logout(args []string) error {
	o, err := c.parse("logout", args, confirmFlag)
	if err != nil {
		return err
	}
	profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(profile.StateDir); statErr != nil {
		c.term.Println(tr("Dotway is not set up on this computer."))
		return nil
	}
	if !o.yes {
		c.term.Println(tr("This removes the sign-in of this computer. You approve it again the next time you connect."))
		if !c.ask(tr("Sign this computer out?"), false, true) {
			c.term.Println(tr("Nothing was changed."))
			return c.ctx.Err()
		}
	}
	release, err := c.store.Lock(c.ctx, lockWait)
	if err != nil {
		return lockError(err)
	}
	defer release()
	if _, err = logoutProfile(profile.StateDir, commonOptions{stateDir: profile.StateDir, server: profile.Server}); err != nil {
		return err
	}
	c.term.Println(c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " " + tr("Signed out"))
	return nil
}

// home is "dotway" without arguments.
func (c *cli) home() error {
	if !c.term.Interactive {
		c.help()
		return nil
	}
	c.banner()
	profile, err := c.controller(nil).Profile(c.ctx, "", "")
	if err != nil {
		return err
	}
	state := c.controller(nil).State(profile.StateDir)
	c.printStatus(profile, state)
	c.term.Println("")
	if !state.Enrolled && c.term.Input {
		if c.ask(tr("Connect this computer now?"), true, false) {
			c.term.Println("")
			return c.connect(cliOptions{})
		}
		if err = c.ctx.Err(); err != nil {
			return err
		}
		c.term.Println("")
	}
	switch {
	case state.Connected():
		c.next("dotway help", tr("every command"))
	case state.NeedsSignIn():
		c.next("dotway up", tr("connect this computer"))
	case !state.Running():
		c.next("dotway up", tr("turn Dotway on"))
	case state.Suspended(): // printStatus says what to do
	default:
		c.next("dotway doctor", tr("find out what is wrong"))
	}
	return nil
}

func (c *cli) status(args []string) error {
	o, err := c.parse("status", args, nil)
	if err != nil {
		return err
	}
	controller := c.controller(nil)
	profile, err := controller.Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	state := controller.State(profile.StateDir)
	if !o.asJSON && c.term.Interactive {
		c.term.Println("")
		c.printStatus(profile, state)
		c.term.Println("")
		return nil
	}
	document := statusDocument(profile.StateDir)
	document["version"] = buildinfo.Version
	document["connected"] = state.Connected()
	document["managed_by"] = profile.Owner
	if enabled, known := ownerComputerUse(); known {
		document["computer_use"] = enabled
	}
	if running := runtimeVersion(profile); running != "" {
		document["running_version"] = running
	}
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.out, string(raw))
	return err
}

// runtimeVersion reads the version from the directory name the store gave the
// registered runtime: <version>-<12 hex digits>.
func runtimeVersion(profile control.Profile) string {
	if profile.Owner != control.OwnerCLI {
		return ""
	}
	name := filepath.Base(filepath.Dir(profile.BinaryPath))
	if cut := len(name) - 13; cut > 0 && name[cut] == '-' {
		return name[:cut]
	}
	return ""
}

func headline(state control.State) (string, cliui.Tone) {
	switch {
	case state.Connected():
		return tr("Connected"), cliui.Good
	case !state.Enrolled && state.Lifecycle.State != "auth_required" && state.Lifecycle.State != "revoked":
		return tr("Not connected yet"), cliui.Muted
	case state.NeedsSignIn():
		return tr("Sign in again"), cliui.Warn
	case !state.Wanted:
		return tr("Off"), cliui.Muted
	case state.Suspended():
		return tr("Paused by your plan"), cliui.Warn
	case !state.Running():
		return tr("Offline"), cliui.Bad
	case state.Lifecycle.State == "reconnecting":
		return tr("Reconnecting"), cliui.Warn
	}
	return tr("Connecting"), cliui.Warn
}

func (c *cli) printStatus(profile control.Profile, state control.State) {
	t := c.term
	title, tone := headline(state)
	t.Println(t.Paint(tone, t.Symbol("●", "*")) + " " + t.Paint(cliui.Strong, title))
	t.Println("")
	computer := hostname()
	if state.DeviceID != "" {
		computer += t.Paint(cliui.Muted, "  "+maskIdentifier(state.DeviceID))
	}
	rows := []cliui.Row{{Label: tr("Computer"), Value: computer}, {Label: tr("Gateway"), Value: hostOf(profile.Server)}}
	background := tr("not set up")
	switch {
	case state.InTerminal():
		background = tr("Dotway runs in a terminal and ends with it")
	case state.Service.Running && state.Service.Enabled:
		background = tr("running, starts when you sign in")
	case state.Service.Running:
		background = tr("running")
	case profile.Registered():
		background = tr("stopped")
	}
	rows = append(rows, cliui.Row{Label: tr("Background"), Value: background})
	computerUse := tr("off")
	if enabled, known := ownerComputerUse(); enabled {
		computerUse = tr("on")
	} else if !known {
		computerUse = tr("you decide in the Portal after connecting")
	}
	rows = append(rows, cliui.Row{Label: "Computer Use", Value: computerUse})
	if profile.Owner == control.OwnerOther {
		rows = append(rows, cliui.Row{Label: tr("Managed by"), Value: tr("the Dotway App or another installation")})
	}
	version := cliui.Row{Label: tr("Version"), Value: buildinfo.Version}
	if running := runtimeVersion(profile); running != "" && running != buildinfo.Version {
		version.Value = running + ", " + trf("%s is installed, run %s to switch to it", buildinfo.Version, "dotway up")
		version.Tone = cliui.Warn
	}
	t.Rows(append(rows, version))
	if state.Wanted && state.Suspended() {
		t.Println("")
		c.planHelp(profile.Server)
	}
}

// foreground keeps the Agent in this window. It is the fallback where no
// service manager exists, such as a container.
func (c *cli) foreground(args []string) error {
	o, err := c.parse("run", args, nil)
	if err != nil {
		return err
	}
	controller := c.controller(nil)
	profile, err := controller.Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	state := controller.State(profile.StateDir)
	if state.Service.Running {
		return errors.New("the background Agent is already running; run dotway down first")
	}
	if state.Working {
		return anotherAgent(state.Agent)
	}
	human := c.human(profile)
	defer human.progress.Close()
	if state.NeedsSignIn() {
		if err = c.controller(human).SignIn(c.ctx, profile); err != nil {
			c.explain(err)
			return err
		}
	}
	if err = remote.WriteConnectionIntent(profile.StateDir, "connected"); err != nil {
		return err
	}
	watch, stop := context.WithCancel(c.ctx)
	defer stop()
	go c.announceForeground(watch, profile, human)
	err = runRemote(c.ctx, commonOptions{stateDir: profile.StateDir, server: profile.Server, noLegacyMigration: true})
	if c.ctx.Err() != nil {
		return nil // Ctrl+C is the normal way to end this command.
	}
	return err
}

func (c *cli) announceForeground(ctx context.Context, profile control.Profile, human *humanReporter) {
	started := time.Now()
	human.Step(control.StepConnect, control.Running)
	for {
		lifecycle, err := remote.ReadLifecycle(profile.StateDir)
		if err == nil && lifecycle.State == "ready" && lifecycle.UpdatedAt.After(started) {
			human.Step(control.StepConnect, control.Done)
			return
		}
		select {
		case <-ctx.Done():
			human.progress.Close()
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (c *cli) computerUse(args []string) error {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	switch action {
	case "help", "-h", "--help":
		fmt.Fprintln(c.out, "dotway computer-use status | on | off | shell masked | shell visible")
		if gnomePermissionHelp != "" {
			fmt.Fprintln(c.out, gnomePermissionHelp)
		}
		return nil
	case "on", "enable":
		if len(args) > 1 {
			return usageError{"dotway computer-use on takes no other arguments"}
		}
		return c.computerUseOn()
	case "off":
		args = []string{"disable"}
	case "status", "disable", "shell", "status-json":
	case "screen":
		return screenShareCommand(args[1:], c.out)
	case "input":
		return inputShareCommand(args[1:], c.out)
	default:
		return usageError{"use dotway computer-use on, off, status, shell masked or shell visible"}
	}
	if len(args) == 0 {
		args = []string{"status"}
	}
	if args[0] == "disable" {
		if _, err := policy.SetLocalComputerUseState(false, "local_stop"); err != nil {
			return err
		}
		c.term.Println(c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " " + tr("Computer Use is off"))
		return nil
	}
	return computerUseCommand(args)
}

// computerUseOn never enables anything itself (DD-013-05): an AI agent can run
// commands here, and must not be able to grant itself the screen.
func (c *cli) computerUseOn() error {
	t := c.term
	progress := cliui.NewProgress(t)
	defer progress.Close()
	if enabled, _ := ownerComputerUse(); enabled {
		progress.Done(tr("Computer Use is on"))
		return nil
	}
	controller := c.controller(nil)
	profile, err := controller.Profile(c.ctx, "", "")
	if err != nil {
		return err
	}
	if !controller.State(profile.StateDir).Connected() {
		c.next("dotway up", tr("connect this computer"))
		return errReported
	}
	link := portalLink(profile.Server, "settings")
	t.Println(tr("Turn Computer Use on in the Portal, under Settings."))
	c.showPage(link)
	t.Println("")
	if t.Interactive {
		progress.Start(tr("Waiting for the Portal…"))
	}
	deadline := time.After(3 * time.Minute)
	for {
		if enabled, _ := ownerComputerUse(); enabled {
			break
		}
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-deadline:
			progress.Note(tr("Computer Use is still off"))
			return errReported
		case <-time.After(500 * time.Millisecond):
		}
	}
	progress.Done(tr("Computer Use is on"))
	return nil
}

// ownerComputerUse is the owner's switch. known is false on a computer that
// never received it, where the local default says nothing about the owner.
func ownerComputerUse() (enabled, known bool) {
	state, ok, err := policy.ReadComputerUseState()
	if err != nil {
		return false, true // an unreadable switch blocks Computer Use
	}
	return ok && state.Enabled, ok
}

func portalLink(server, page string) string {
	return strings.TrimSuffix(server, "/") + "/portal/" + page
}

func (c *cli) portal(args []string) error {
	o, err := c.parse("portal", args, nil)
	if err != nil {
		return err
	}
	profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	c.showPage(portalLink(profile.Server, "devices"))
	return nil
}

func (c *cli) uninstall(args []string) error {
	o, err := c.parse("uninstall", args, func(set *flag.FlagSet, o *cliOptions) {
		confirmFlag(set, o)
		set.BoolVar(&o.purge, "purge", false, "also sign this computer out and delete its Dotway identity")
	})
	if err != nil {
		return err
	}
	if !o.yes {
		c.term.Println(tr("This removes the background Agent from this computer."))
		if o.purge {
			c.term.Println(tr("This removes the sign-in of this computer. You approve it again the next time you connect."))
		}
		if !c.ask(tr("Remove Dotway?"), false, false) {
			c.term.Println(tr("Nothing was changed."))
			if !c.term.Input {
				return usageError{"add --yes to confirm"}
			}
			return c.ctx.Err()
		}
	}
	release, err := c.store.Lock(c.ctx, lockWait)
	if err != nil {
		return lockError(err)
	}
	defer release()
	profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	good := c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " "
	if profile.Owner == control.OwnerOther {
		c.term.Println(tr("The Dotway App still runs the background Agent, so it was left alone."))
	} else {
		if o.purge {
			if _, statErr := os.Stat(profile.StateDir); statErr == nil {
				if _, err = logoutProfile(profile.StateDir, commonOptions{stateDir: profile.StateDir, server: profile.Server}); err != nil {
					return err
				}
				c.term.Println(good + tr("Signed out"))
			}
		}
		if profile.Registered() {
			backend := cliBackend{c}
			if err = backend.StopService(); err == nil {
				err = backend.managed(platformservice.Uninstall)
			}
			if err != nil {
				return err
			}
		}
		if err = c.store.Remove(); err != nil {
			return err
		}
		c.term.Println(good + tr("The background Agent was removed"))
		if !o.purge && c.controller(nil).State(profile.StateDir).Enrolled {
			c.term.Println(tr("The sign-in of this computer was kept."))
		}
	}
	c.term.Println(trf("To remove the command itself: %s", c.removeHint()))
	return nil
}

// afterUpdate runs in the new version right after it was installed.
func (c *cli) afterUpdate(args []string) error {
	o, err := c.parse("update", args, nil)
	if err != nil {
		return err
	}
	controller := c.controller(nil)
	profile, err := controller.Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	if profile.Owner != control.OwnerCLI || !controller.State(profile.StateDir).Wanted {
		// Nothing of this installation is running; the next "dotway up" uses
		// the new version.
		c.term.Println(c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " " + trf("Dotway %s is the newest version", buildinfo.Version))
		return nil
	}
	return c.connect(o)
}
