package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"dotway.dev/agent/internal/browser"
	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
	"dotway.dev/agent/internal/userunit"
)

// The dotway command line (Spec 013). The same binary is the background
// Agent; only its name and the commands below select this interface.

const signInTimeout = 10 * time.Minute

type cliCommand struct {
	run  func(*cli, []string) error
	help string // arguments and purpose for "dotway help"
	args string
}

var cliCommands map[string]cliCommand

func init() {
	cliCommands = map[string]cliCommand{
		"up":           {run: (*cli).up},
		"down":         {run: (*cli).down},
		"restart":      {run: (*cli).restart},
		"login":        {run: (*cli).login},
		"logout":       {run: (*cli).logout},
		"status":       {run: (*cli).status},
		"run":          {run: (*cli).foreground},
		"computer-use": {run: (*cli).computerUse},
		"activity":     {run: func(_ *cli, args []string) error { return activity(args) }},
		"doctor":       {run: (*cli).doctor},
		"logs":         {run: (*cli).logs},
		"portal":       {run: (*cli).portal},
		"update":       {run: (*cli).update},
		"uninstall":    {run: (*cli).uninstall},
		"help":         {run: func(c *cli, _ []string) error { c.help(); return nil }},
		"version":      {run: func(c *cli, _ []string) error { fmt.Fprintln(c.out, "dotway "+buildinfo.Version); return nil }},

		"__after-update": {run: (*cli).afterUpdate},
		"__app-removed":  {run: (*cli).appRemoved},
	}
}

var cliAliases = map[string]string{
	"connect": "up", "start": "up", "install": "up", "disconnect": "down", "stop": "down",
	"signin": "login", "signout": "logout", "diagnose": "doctor",
	"-h": "help", "--help": "help", "-v": "version", "-V": "version", "--version": "version",
}

// agentOnly commands keep their dotway-agent behaviour under both names.
var agentOnly = map[string]bool{
	"serve": true, "enroll": true, "remote": true, "service-run": true, "service-guard": true, "unenroll": true, "migrate": true,
	"service": true, "manifest": true, "diagnostics": true, "config": true, "permissions": true, "__capture-worker": true,
}

// newInCLI are command names dotway-agent did not have, so they can never
// change what an existing script gets.
var newInCLI = map[string]bool{
	"up": true, "down": true, "restart": true, "login": true, "run": true, "doctor": true, "logs": true,
	"portal": true, "update": true, "uninstall": true, "__after-update": true, "__app-removed": true,
}

func calledAsDotway(name string) bool {
	// Accept both separators: a Windows path can reach a test on Linux.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(name), ".exe") == "dotway"
}

func useCLI(name string, args []string) bool {
	if len(args) > 0 && (agentOnly[args[0]] || strings.HasPrefix(args[0], "--listen") || args[0] == "--manifest" || args[0] == "--verify-golden") {
		return false
	}
	return calledAsDotway(name) || len(args) > 0 && newInCLI[args[0]]
}

type cli struct {
	out     io.Writer
	term    *cliui.Terminal
	in      *os.File
	store   cliruntime.Store
	ctx     context.Context
	service *bytes.Buffer // last output of systemctl or launchctl
}

// usageError ends the command with exit code 2.
type usageError struct{ message string }

func (e usageError) Error() string { return e.message }

// errReported means the command already explained the failure.
var errReported = errors.New("already reported")

func runCLI(args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	c := &cli{out: os.Stdout, term: cliui.Detect(os.Stdout, os.Stdin), in: os.Stdin, ctx: ctx, service: &bytes.Buffer{}}
	platformservice.Output, platformservice.Errors = c.service, c.service
	log.SetFlags(0)
	store, err := cliruntime.Open()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dotway: "+err.Error())
		return 1
	}
	c.store = store
	if len(args) == 0 {
		return c.exit(c.home())
	}
	name := args[0]
	if name == "install" && slices.Contains(args, "--no-autostart") {
		// The first npm releases had this option.
		fmt.Fprintln(os.Stderr, "dotway: "+tr("dotway up always runs in the background. To stay in this window, use dotway run."))
		return 2
	}
	if alias, ok := cliAliases[name]; ok {
		name = alias
	}
	command, ok := cliCommands[name]
	if !ok {
		fmt.Fprintln(os.Stderr, "dotway: "+trf("Unknown command: %s", args[0]))
		fmt.Fprintln(os.Stderr, "        "+trf("Try %s", "dotway help"))
		return 2
	}
	if endsTheAgent[name] && userunit.Inside() {
		if code, ok := c.outside(args); ok {
			return code
		}
	}
	return c.exit(command.run(c, args[1:]))
}

// endsTheAgent are the commands that stop the background Agent. When the AI
// runs one, systemd would kill it with the Agent, before it starts the Agent
// again.
var endsTheAgent = map[string]bool{"up": true, "down": true, "restart": true, "logout": true, "uninstall": true, "__after-update": true}

// outside runs the command as a program of its own. It shows the output if the
// Agent, and so this process, lives that long. ok is false when nothing was
// started.
func (c *cli) outside(args []string) (code int, ok bool) {
	self, err := os.Executable()
	if err != nil || os.MkdirAll(c.store.Home, 0o700) != nil {
		return 0, false
	}
	output, err := os.CreateTemp(c.store.Home, "command-*.log")
	if err != nil {
		return 0, false
	}
	defer os.Remove(output.Name())
	defer output.Close()
	if !slices.Contains(args, "--json") {
		c.term.Println(tr("This command runs apart from the Agent, which may stop meanwhile. Later: dotway status"))
	}
	err = userunit.Run(c.ctx, userunit.Program{Path: self, Args: args, Env: os.Environ(), Description: "dotway " + args[0]}, output.Name())
	if errors.Is(err, userunit.ErrNoManager) {
		return 0, false
	}
	_, _ = io.Copy(c.out, output)
	if err != nil {
		return 1, true
	}
	return 0, true
}

func (c *cli) exit(err error) int {
	var usage usageError
	var failure *control.Error
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &usage):
		fmt.Fprintln(os.Stderr, "dotway: "+usage.message)
		return 2
	case errors.As(err, &failure) && failure.Code == control.CodeInterrupted:
		return 130
	case errors.Is(err, context.Canceled):
		return 130
	case !errors.Is(err, errReported) && failure == nil:
		c.explain(err)
	}
	return 1
}

// options are the flags every connection command accepts.
type cliOptions struct {
	state, server        string
	asJSON, yes          bool
	repair, takeOver     bool
	openPage, inPlace    bool
	purge, check, export bool
	path                 bool
	lines                int
	apply, of            string
}

func (c *cli) parse(name string, args []string, define func(*flag.FlagSet, *cliOptions)) (cliOptions, error) {
	var options cliOptions
	set := flag.NewFlagSet("dotway "+name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.StringVar(&options.state, "state-dir", "", "Dotway state directory")
	set.StringVar(&options.server, "server", "", "Dotway Gateway origin")
	set.BoolVar(&options.asJSON, "json", false, "print machine-readable output only")
	if define != nil {
		define(set, &options)
	}
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.help()
			return options, err
		}
		return options, usageError{err.Error()}
	}
	if set.NArg() > 0 {
		return options, usageError{fmt.Sprintf("dotway %s does not take %q", name, set.Arg(0))}
	}
	return options, nil
}

func confirmFlag(set *flag.FlagSet, o *cliOptions) {
	set.BoolVar(&o.yes, "yes", false, "answer yes to every question")
	set.BoolVar(&o.yes, "y", false, "answer yes to every question")
}

func (c *cli) controller(report control.Reporter) *control.Controller {
	return &control.Controller{Backend: cliBackend{c}, Runtimes: c.store, Version: buildinfo.Version, Report: report}
}

// cliBackend connects the controller to the real computer and Gateway.
type cliBackend struct{ c *cli }

func (b cliBackend) Registration(ctx context.Context) (platformservice.Registration, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return platformservice.CurrentRegistration(ctx)
}

func (b cliBackend) ServiceStatus() (platformservice.Status, error) {
	return currentServiceStatus()
}

func (b cliBackend) InstallService(cfg platformservice.Config) error {
	return b.managed(func() error { return platformservice.Install(cfg) })
}
func (b cliBackend) StartService() error { return b.managed(platformservice.Start) }
func (b cliBackend) StopService() error  { return b.managed(platformservice.Stop) }

// managed adds what the operating system's service tool said to its bare
// "exit status 1".
func (b cliBackend) managed(action func() error) error {
	b.c.service.Reset()
	err := action()
	if err == nil {
		return nil
	}
	if said := strings.TrimSpace(b.c.service.String()); said != "" {
		lines := strings.Split(said, "\n")
		return fmt.Errorf("%s (%w)", strings.TrimSpace(lines[0]), err)
	}
	return err
}

func (b cliBackend) SignIn(ctx context.Context, profile control.Profile, pending func(code, link string)) error {
	options := commonOptions{stateDir: profile.StateDir, server: profile.Server}
	_, err := enrollDevice(ctx, options, profile.StateDir, signInTimeout, func(enrollment *remote.Enrollment) {
		if link, err := safeLink(enrollment.VerificationURL); err == nil && enrollment.Code != "" {
			pending(strings.ToUpper(enrollment.Code), link)
		} else {
			pending("", "")
		}
	})
	return err
}

// safeLink accepts only web addresses, because the link is handed to the
// operating system.
func safeLink(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("the Gateway sent an invalid link")
	}
	return u.String(), nil
}

// jsonReporter writes the event stream of the contract.
type jsonReporter struct{ encoder *json.Encoder }

func newJSONReporter(w io.Writer) *jsonReporter {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	return &jsonReporter{encoder}
}

func (r *jsonReporter) Step(id, state string) {
	_ = r.encoder.Encode(struct {
		Event string `json:"event"`
		ID    string `json:"id"`
		State string `json:"state"`
	}{"step", id, state})
}

func (r *jsonReporter) Verification(code, link string) {
	_ = r.encoder.Encode(struct {
		Event string `json:"event"`
		Code  string `json:"code,omitempty"`
		URL   string `json:"url,omitempty"`
	}{"verification", code, link})
}

func (r *jsonReporter) result(state, deviceID string, err error) error {
	type result struct {
		Event    string `json:"event"`
		OK       bool   `json:"ok"`
		State    string `json:"state,omitempty"`
		DeviceID string `json:"device_id,omitempty"`
		Code     string `json:"code,omitempty"`
		Message  string `json:"message,omitempty"`
		Restored bool   `json:"restored,omitempty"`
	}
	if err == nil {
		return r.encoder.Encode(result{Event: "result", OK: true, State: state, DeviceID: deviceID})
	}
	out := result{Event: "result", Code: control.CodeFailed, Message: err.Error(), DeviceID: deviceID}
	var failure *control.Error
	if errors.As(err, &failure) {
		out.Code, out.Restored = failure.Code, failure.Restored
	}
	_ = r.encoder.Encode(out)
	if out.Code == control.CodeInterrupted {
		return err
	}
	return errReported
}

// humanReporter turns steps into the lines a person reads.
type humanReporter struct {
	c        *cli
	progress *cliui.Progress
	gateway  string
	// signedIn ends a browser download that is no longer needed.
	signedIn context.CancelFunc
}

func (c *cli) human(profile control.Profile) *humanReporter {
	return &humanReporter{c: c, progress: cliui.NewProgress(c.term), gateway: hostOf(profile.Server), signedIn: func() {}}
}

func (r *humanReporter) Step(id, state string) {
	type lines struct{ running, done, failed string }
	text, ok := map[string]lines{
		control.StepRuntime:  {tr("Preparing Dotway…"), "", tr("Dotway could not be prepared")},
		control.StepSignIn:   {tr("Signing in…"), tr("Approved"), tr("Sign-in did not finish")},
		control.StepRegister: {tr("Setting up the background Agent…"), "", tr("The background Agent could not be set up")},
		control.StepStart:    {tr("Starting…"), "", tr("The background Agent did not start")},
		control.StepStop:     {tr("Stopping…"), "", tr("The background Agent did not stop")},
		control.StepConnect:  {tr("Connecting…"), tr("Connected"), trf("Not connected to %s", r.gateway)},
		control.StepRestore:  {tr("Putting the previous version back…"), tr("The previous version is running again"), tr("The previous version did not start")},
	}[id]
	if !ok {
		return
	}
	if id == control.StepSignIn && state != control.Running {
		r.signedIn()
	}
	switch state {
	case control.Running:
		// Only a person watching a live line gains from "running" steps.
		if r.c.term.Interactive {
			r.progress.Start(text.running)
		}
	case control.Done:
		if text.done == "" {
			r.progress.Close()
		} else {
			r.progress.Done(text.done)
		}
	case control.Failed:
		r.progress.Fail(text.failed)
	}
}

func (r *humanReporter) Verification(code, link string) {
	r.progress.Close()
	t := r.c.term
	waiting := tr("Waiting for your approval…")
	var opened error
	if link != "" {
		opened = r.c.openBrowser(link)
		title := tr("Approve this computer in your browser")
		if errors.Is(opened, browser.ErrNoScreen) {
			title = tr("Open this link on your phone or computer")
		}
		t.Println("")
		t.Println(t.Paint(cliui.Strong, title))
		t.Println("")
		t.Println("   " + t.Paint(cliui.Brand, groupCode(code)))
		t.Println("   " + link)
		t.Println("")
	}
	if !t.Interactive {
		t.Println(waiting)
	} else {
		r.progress.Start(waiting)
	}
	if errors.Is(opened, browser.ErrNoBrowser) && browser.CanInstall() {
		ctx, cancel := context.WithCancel(r.c.ctx)
		r.signedIn = cancel
		go r.c.installBrowser(ctx, r.progress.Update, link, waiting)
	}
}

// openingReporter is the event stream for the App, which leaves showing the
// sign-in page to the core as well.
type openingReporter struct {
	*jsonReporter
	c        *cli
	signedIn context.CancelFunc
}

func (r *openingReporter) Step(id, state string) {
	if id == control.StepSignIn && state != control.Running && r.signedIn != nil {
		r.signedIn()
	}
	r.jsonReporter.Step(id, state)
}

func (r *openingReporter) Verification(code, link string) {
	r.jsonReporter.Verification(code, link)
	if link == "" || !errors.Is(r.c.openBrowser(link), browser.ErrNoBrowser) || !browser.CanInstall() {
		return
	}
	ctx, cancel := context.WithCancel(r.c.ctx)
	r.signedIn = cancel
	go r.c.installBrowser(ctx, func(string) {}, link, "")
}

// groupCode makes a long code readable: ABCD-1234-EF56. The Gateway already
// groups its current codes, which must be shown exactly as they are.
func groupCode(code string) string {
	if strings.Contains(code, "-") {
		return code
	}
	var groups []string
	for len(code) > 4 {
		groups, code = append(groups, code[:4]), code[4:]
	}
	return strings.Join(append(groups, code), "-")
}

func hostOf(server string) string {
	if u, err := url.Parse(server); err == nil && u.Host != "" {
		return u.Host
	}
	return server
}

// explain prints a failure with what to do about it.
func (c *cli) explain(err error) {
	t := c.term
	var failure *control.Error
	if !errors.As(err, &failure) {
		failure = &control.Error{Code: control.CodeFailed, Err: err}
		if errors.Is(err, cliruntime.ErrBusy) {
			failure.Code = control.CodeBusy
		}
	}
	t.Println("")
	switch failure.Code {
	case control.CodeInterrupted:
		t.Println(trf("Stopped. Run %s to continue.", "dotway up"))
		return
	case control.CodeBusy:
		t.Println(tr("Another Dotway command is still running. Try again in a moment."))
		return
	case control.CodeServiceUnavailable:
		t.Println(t.Paint(cliui.Bad, failure.Error()))
		t.Println(trf("This session cannot run a background Agent. Sign in to this computer directly or over SSH, or keep Dotway in this window with %s.", "dotway run"))
		return
	}
	if failure.Code == control.CodePlanLimit {
		t.Println(t.Paint(cliui.Warn, tr("Paused by your plan")))
		c.planHelp(remote.DefaultGateway)
		return
	}
	t.Println(t.Paint(cliui.Bad, tr("Something went wrong")) + ": " + failure.Error())
	if failure.Restored {
		t.Println(tr("The previous version keeps running, so nothing is lost."))
	}
	next := "dotway doctor"
	switch failure.Code {
	case control.CodeSignInFailed, control.CodeSignInTimeout, control.CodeRejected:
		next = "dotway up"
	}
	t.Println(trf("Try %s", t.Paint(cliui.Strong, next)))
}

// planHelp says what to do about a computer that the plan does not cover.
func (c *cli) planHelp(server string) {
	c.term.Println(tr("Your plan does not cover this computer now. Free covers one computer."))
	c.term.Println(trf("To use it again, upgrade if needed and press Restore here: %s", portalLink(server, "plan-billing")))
	c.term.Println(tr("Dotway keeps running and connects by itself after that."))
}

// ask returns fallback when nobody can answer.
func (c *cli) ask(question string, defaultYes, fallback bool) bool {
	if !c.term.Interactive || !c.term.Input {
		return fallback
	}
	choices := "[y/N]"
	if defaultYes {
		choices = "[Y/n]"
	}
	fmt.Fprint(c.term.Out, "  "+question+" "+c.term.Paint(cliui.Muted, choices)+" ")
	answers := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && line == "" {
			line = "n"
		}
		answers <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case <-c.ctx.Done():
		fmt.Fprintln(c.term.Out)
		return false
	case answer := <-answers:
		switch answer {
		case "":
			return defaultYes
		case "y", "yes", "c", "co", "có":
			return true
		}
		return false
	}
}

func (c *cli) banner() {
	if !c.term.Interactive || strings.TrimSpace(os.Getenv("DOTWAY_NO_BANNER")) != "" || os.Getenv("TERM") == "dumb" {
		return
	}
	c.term.Banner(bannerLines(), tr("Your computer, ready for AI agents")+" · "+buildinfo.Version)
}

type helpGroup struct {
	title string
	rows  [][2]string
}

func helpGroups() []helpGroup {
	groups := baseHelpGroups()
	if gnomePermissionHelp != "" {
		rows := [][2]string{
			{"dotway computer-use screen", "Check screen sharing. Add ask or forget"},
			{"dotway computer-use input", "Check mouse and keyboard access. Add ask or forget"},
		}
		if cliLanguage == "vi" {
			rows[0][1] = "Xem quyền chụp màn hình. Thêm ask để hỏi hoặc forget để thu hồi"
			rows[1][1] = "Xem quyền chuột và bàn phím. Thêm ask để hỏi hoặc forget để thu hồi"
		}
		groups[1].rows = append(groups[1].rows, rows...)
	}
	return groups
}

func baseHelpGroups() []helpGroup {
	if cliLanguage == "vi" {
		return []helpGroup{
			{"Kết nối", [][2]string{
				{"dotway up", "Đăng nhập nếu cần, chạy nền và kết nối"},
				{"dotway down", "Tắt và giữ tắt; vẫn giữ đăng nhập"},
				{"dotway restart", "Đăng ký lại và khởi động lại Agent nền"},
				{"dotway status", "Trạng thái hiện tại (thêm --json cho script)"},
				{"dotway run", "Chạy trong cửa sổ này, không chạy nền"},
			}},
			{"Quyền và tài khoản", [][2]string{
				{"dotway computer-use on|off", "Cho phép hoặc chặn xem và điều khiển màn hình"},
				{"dotway login | logout", "Đăng nhập hoặc đăng xuất máy này"},
				{"dotway portal", "Mở Portal"},
				{"dotway config get|set|check", "Thư mục được phép, lệnh bị chặn và cài đặt khác"},
			}},
			{"Kiểm tra", [][2]string{
				{"dotway activity", "AI agent vừa làm gì trên máy này"},
				{"dotway doctor [--export]", "Tìm lỗi và cách sửa"},
				{"dotway logs [-n 50]", "Nhật ký của Agent"},
			}},
			{"Bản cài", [][2]string{
				{"dotway update [--check]", "Cập nhật; tự quay lại bản cũ nếu bản mới lỗi"},
				{"dotway uninstall [--purge]", "Gỡ Agent nền; --purge xóa cả đăng nhập"},
				{"dotway version", "Phiên bản"},
			}},
		}
	}
	return []helpGroup{
		{"Connect", [][2]string{
			{"dotway up", "Sign in if needed, run in the background and connect"},
			{"dotway down", "Turn off and stay off; keeps the sign-in"},
			{"dotway restart", "Register and start the background Agent again"},
			{"dotway status", "Current state (add --json for scripts)"},
			{"dotway run", "Run in this window instead of the background"},
		}},
		{"Access and account", [][2]string{
			{"dotway computer-use on|off", "Allow or block seeing and controlling the screen"},
			{"dotway login | logout", "Sign this computer in or out"},
			{"dotway portal", "Open the Portal"},
			{"dotway config get|set|check", "Allowed folders, blocked commands and other settings"},
		}},
		{"Check", [][2]string{
			{"dotway activity", "What AI agents did on this computer"},
			{"dotway doctor [--export]", "Find problems and how to fix them"},
			{"dotway logs [-n 50]", "The Agent log"},
		}},
		{"Installation", [][2]string{
			{"dotway update [--check]", "Update; goes back by itself if the new version fails"},
			{"dotway uninstall [--purge]", "Remove the background Agent; --purge also signs out"},
			{"dotway version", "Version"},
		}},
	}
}

func (c *cli) help() {
	c.banner()
	if !c.term.Interactive {
		fmt.Fprintln(c.out, "Dotway "+buildinfo.Version)
	}
	width := 0
	for _, group := range helpGroups() {
		for _, row := range group.rows {
			width = max(width, len([]rune(row[0])))
		}
	}
	for _, group := range helpGroups() {
		c.term.Println(c.term.Paint(cliui.Strong, group.title))
		for _, row := range group.rows {
			c.term.Println("  " + c.term.Paint(cliui.Brand, row[0]) + strings.Repeat(" ", width-len([]rune(row[0]))+3) + row[1])
		}
		c.term.Println("")
	}
}

// dotwayConfigDir is where the App and CLI keep exports.
func dotwayConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dotway"), nil
}

func hostname() string {
	if name, err := os.Hostname(); err == nil && strings.TrimSpace(name) != "" {
		return name
	}
	return runtime.GOOS
}
