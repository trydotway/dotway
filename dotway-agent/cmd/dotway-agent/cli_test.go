package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
)

func TestOnlyTheDotwayNameOrANewCommandSelectsTheCLI(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"/usr/local/bin/dotway", nil, true},
		{`C:\Users\a\node_modules\@trydotway\cli-win32-x64\bin\dotway.exe`, []string{"status"}, true},
		{"dotway", []string{"service", "status"}, false},
		{"dotway", []string{"config", "get"}, false},
		{"dotway", []string{"service-run", "--state-dir", "/x"}, false},
		{"/opt/dotway-agent", nil, false},
		{"dotway-agent.exe", []string{"status"}, false},
		{"dotway-agent", []string{"connect"}, false},
		{"dotway-agent", []string{"version"}, false},
		{"dotway-agent", []string{"--version"}, false},
		{"dotway-agent", []string{"up", "--json"}, true},
		{".dotway-agent-123.exe", []string{"version"}, false},
	} {
		if got := useCLI(tc.name, tc.args); got != tc.want {
			t.Errorf("useCLI(%q, %v)=%v", tc.name, tc.args, got)
		}
	}
}

func TestEveryHelpLineNamesARealCommand(t *testing.T) {
	saved := cliLanguage
	t.Cleanup(func() { cliLanguage = saved })
	var listed []int
	for _, language := range []string{"en", "vi"} {
		cliLanguage = language
		count := 0
		for _, group := range helpGroups() {
			for _, row := range group.rows {
				count++
				name := strings.Fields(row[0])[1]
				if _, ok := cliCommands[name]; !ok && !agentOnly[name] {
					t.Errorf("%s help names unknown command %q", language, name)
				}
			}
		}
		listed = append(listed, count)
	}
	if listed[0] != listed[1] {
		t.Fatalf("help differs between languages: %v", listed)
	}
	for alias, name := range cliAliases {
		if _, ok := cliCommands[name]; !ok {
			t.Errorf("alias %q points to unknown command %q", alias, name)
		}
	}
}

// Every sentence the CLI prints has a Vietnamese version with the same
// placeholders, and no translation is left over.
func TestTranslationsAreComplete(t *testing.T) {
	used := map[string]bool{}
	files, _ := filepath.Glob("cli*.go")
	if len(files) == 0 {
		t.Skip("the test binary runs without its source")
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			if fn, ok := call.Fun.(*ast.Ident); !ok || fn.Name != "tr" && fn.Name != "trf" {
				return true
			}
			if literal, ok := call.Args[0].(*ast.BasicLit); ok {
				text, _ := strconv.Unquote(literal.Value)
				used[text] = true
			}
			return true
		})
	}
	verbs := regexp.MustCompile(`%[sd]`)
	same := map[string]bool{"Gateway": true, "Computer Use": true}
	for text := range used {
		translated, ok := vietnamese[text]
		if !ok && !same[text] {
			t.Errorf("no Vietnamese text for %q", text)
		}
		if ok && strings.Join(verbs.FindAllString(text, -1), "") != strings.Join(verbs.FindAllString(translated, -1), "") {
			t.Errorf("placeholders differ: %q and %q", text, translated)
		}
	}
	for text := range vietnamese {
		if !used[text] {
			t.Errorf("unused translation %q", text)
		}
	}
}

func TestDetectLanguage(t *testing.T) {
	system := func() string { return "vi-VN" }
	for _, tc := range []struct {
		env  map[string]string
		want string
	}{
		{nil, "vi"},
		{map[string]string{"LANG": "C.UTF-8"}, "vi"},
		{map[string]string{"LANG": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "DOTWAY_LANG": "vi"}, "vi"},
		{map[string]string{"LANG": "vi_VN.UTF-8", "LC_ALL": "en_GB.UTF-8"}, "en"},
		{map[string]string{"LANG": "vie"}, "en"},
	} {
		if got := detectLanguage(func(key string) string { return tc.env[key] }, system); got != tc.want {
			t.Errorf("%v: %s", tc.env, got)
		}
	}
}

func TestGroupCode(t *testing.T) {
	for code, want := range map[string]string{"JA3J-U2UZ": "JA3J-U2UZ", "ABC123DEF456": "ABC1-23DE-F456", "ABCD": "ABCD", "": ""} {
		if got := groupCode(code); got != want {
			t.Errorf("%q shown as %q", code, got)
		}
	}
}

func TestSafeLink(t *testing.T) {
	if link, err := safeLink("https://trydotway.com/portal/verify?user_code=JA3J-U2UZ"); err != nil || !strings.HasSuffix(link, "JA3J-U2UZ") {
		t.Fatalf("%q %v", link, err)
	}
	for _, raw := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "https://user:pass@example.test/", "calc.exe", "/portal"} {
		if link, err := safeLink(raw); err == nil {
			t.Errorf("%q accepted as %q", raw, link)
		}
	}
}

func testCLI(t *testing.T) (*cli, *bytes.Buffer) {
	t.Helper()
	saved := cliLanguage
	cliLanguage = "en"
	t.Cleanup(func() { cliLanguage = saved })
	var out bytes.Buffer
	return &cli{
		out: &out, term: &cliui.Terminal{Out: &out, Width: 80}, ctx: t.Context(),
		store: cliruntime.Store{Home: t.TempDir()}, service: &bytes.Buffer{},
	}, &out
}

func TestExitCodes(t *testing.T) {
	c, _ := testCLI(t)
	for _, tc := range []struct {
		err  error
		want int
	}{
		{nil, 0}, {flag.ErrHelp, 0}, {usageError{"x"}, 2}, {errReported, 1}, {errors.New("x"), 1}, {context.Canceled, 130},
		{&control.Error{Code: control.CodeInterrupted, Err: context.Canceled}, 130},
		{&control.Error{Code: control.CodeStartFailed, Err: errors.New("x")}, 1},
	} {
		if got := c.exit(tc.err); got != tc.want {
			t.Errorf("%v: exit %d want %d", tc.err, got, tc.want)
		}
	}
}

func TestQuestionsAreNotAnsweredForThePerson(t *testing.T) {
	c, out := testCLI(t)
	if c.ask("Remove?", true, false) {
		t.Fatal("a pipe answered yes")
	}
	if !c.ask("Continue?", false, true) || out.Len() != 0 {
		t.Fatalf("fallback ignored or question printed: %q", out.String())
	}
}

func TestEventStreamMatchesTheContract(t *testing.T) {
	var out bytes.Buffer
	stream := newJSONReporter(&out)
	stream.Step("sign_in", "running")
	stream.Verification("JA3J-U2UZ", "https://trydotway.com/portal/verify?user_code=JA3J-U2UZ&x=1")
	if err := stream.result("connected", "pc1", nil); err != nil {
		t.Fatal(err)
	}
	failure := &control.Error{Code: control.CodeStartFailed, Err: errors.New("stopped"), Restored: true}
	if err := stream.result("connected", "", failure); !errors.Is(err, errReported) {
		t.Fatalf("result error %v", err)
	}
	want := `{"event":"step","id":"sign_in","state":"running"}
{"event":"verification","code":"JA3J-U2UZ","url":"https://trydotway.com/portal/verify?user_code=JA3J-U2UZ&x=1"}
{"event":"result","ok":true,"state":"connected","device_id":"pc1"}
{"event":"result","ok":false,"code":"start_failed","message":"stopped","restored":true}
`
	if out.String() != want {
		t.Fatalf("got\n%s", out.String())
	}
}

func TestHeadline(t *testing.T) {
	running := platformservice.Status{Installed: true, Enabled: true, Running: true}
	at := func(state string) remote.Lifecycle { return remote.Lifecycle{State: state} }
	c, _ := testCLI(t)
	_ = c
	for want, state := range map[string]control.State{
		"Connected":           {Enrolled: true, Wanted: true, Service: running, Lifecycle: at("ready")},
		"Offline":             {Enrolled: true, Wanted: true, Lifecycle: at("ready")},
		"Off":                 {Enrolled: true, Lifecycle: at("stopped")},
		"Not connected yet":   {Wanted: true},
		"Sign in again":       {Wanted: true, Lifecycle: at("revoked")},
		"Reconnecting":        {Enrolled: true, Wanted: true, Service: running, Lifecycle: at("reconnecting")},
		"Paused by your plan": {Enrolled: true, Wanted: true, Service: running, Lifecycle: at("suspended")},
		"Connecting":          {Enrolled: true, Wanted: true, Service: running, Lifecycle: at("initializing_tools")},
	} {
		if got, _ := headline(state); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestRuntimeVersion(t *testing.T) {
	path := filepath.Join("home", "runtime", "2.0.0-rc.12-0123456789ab", "dotway-agent")
	if got := runtimeVersion(control.Profile{Owner: control.OwnerCLI, BinaryPath: path}); got != "2.0.0-rc.12" {
		t.Fatalf("got %q", got)
	}
	if got := runtimeVersion(control.Profile{Owner: control.OwnerOther, BinaryPath: path}); got != "" {
		t.Fatalf("App version guessed: %q", got)
	}
	if got := runtimeVersion(control.Profile{Owner: control.OwnerCLI, BinaryPath: filepath.Join("home", "bin", "dotway-agent")}); got != "" {
		t.Fatalf("legacy version guessed: %q", got)
	}
}

func TestFindUpdate(t *testing.T) {
	tags := map[string]string{}
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/-/package/dotway/dist-tags" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(tags)
	}))
	defer server.Close()
	saved := npmRegistry
	npmRegistry = server.URL
	t.Cleanup(func() { npmRegistry = saved })
	for _, tc := range []struct {
		current, latest, next, want string
	}{
		{"2.0.0-rc.12", "0.0.0-stage", "2.0.0-rc.12", ""},
		{"2.0.0-rc.12", "0.0.0-stage", "2.0.0-rc.13", "2.0.0-rc.13"},
		{"2.0.0-rc.12", "2.0.0", "2.0.0-rc.13", "2.0.0"},
		{"2.0.0-rc.12", "2.0.0", "2.1.0-rc.1", "2.1.0-rc.1"},
		{"2.0.0", "2.0.0", "2.1.0-rc.1", ""},
		{"2.0.0", "2.0.1", "", "2.0.1"},
		{"2.0.1", "2.0.0", "", ""},
		{"2.0.0", "2.0.1; rm -rf /", "", ""},
	} {
		tags["latest"], tags["next"] = tc.latest, tc.next
		got, err := findUpdate(t.Context(), tc.current)
		if err != nil || got.Available != (tc.want != "") || got.Available && (got.Latest != tc.want || got.Command != "npm install -g dotway@"+tc.want) {
			t.Errorf("%+v: %+v %v", tc, got, err)
		}
	}
	status = http.StatusBadGateway
	if _, err := findUpdate(t.Context(), "2.0.0"); err == nil {
		t.Error("a registry error looks like no update")
	}
	if _, err := findUpdate(t.Context(), "2.0.0-dev"); err == nil {
		t.Error("a development build was compared")
	}
}

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	var content strings.Builder
	for i := range 200000 {
		content.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tail(&out, path, 2); err != nil || out.String() != "line 199998\nline 199999\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	out.Reset()
	if err := tail(&out, path, 10000000); err != nil || strings.HasPrefix(out.String(), "ine") || out.Len() > 1<<20 {
		t.Fatalf("%d bytes, starts %q, %v", out.Len(), out.String()[:10], err)
	}
}

func TestAfterConnectSaysWhichVersionRuns(t *testing.T) {
	profile := control.Profile{Owner: control.OwnerCLI, BinaryPath: "/x", Server: "https://mcp.trydotway.com"}
	for name, tc := range map[string]struct {
		result                  control.UpResult
		former, running, newest string
		want, not               []string
	}{
		"up to date": {control.UpResult{Already: true}, "2.0.0-rc.12", "2.0.0-rc.12", "2.0.0-rc.12", []string{"Connected", "2.0.0-rc.12 is the newest version"}, []string{"close this window"}},
		"updated":    {control.UpResult{Updated: true}, "2.0.0-rc.11", "2.0.0-rc.12", "2.0.0-rc.12", []string{"Updated from 2.0.0-rc.11 to 2.0.0-rc.12"}, []string{"newest"}},
		"old":        {control.UpResult{Already: true}, "2.0.0-rc.11", "2.0.0-rc.11", "2.0.0-rc.12", []string{"2.0.0-rc.12 is available", "npx --yes dotway@2.0.0-rc.12 up"}, []string{"newest"}},
		"offline":    {control.UpResult{Already: true}, "2.0.0-rc.12", "2.0.0-rc.12", "", []string{"Connected"}, []string{"newest", "available"}},
	} {
		t.Run(name, func(t *testing.T) {
			c, out := testCLI(t)
			t.Setenv("DISPLAY", ":0") // a desktop computer, so sign-out does not matter
			c.afterConnect(profile, tc.result, tc.former, tc.running, tc.newest)
			for _, text := range tc.want {
				if !strings.Contains(out.String(), text) {
					t.Errorf("missing %q in\n%s", text, out.String())
				}
			}
			for _, text := range tc.not {
				if strings.Contains(out.String(), text) {
					t.Errorf("unexpected %q in\n%s", text, out.String())
				}
			}
		})
	}
}

func TestFindApp(t *testing.T) {
	const good = "https://github.com/trydotway/dotway/releases/download/v2.0.0-rc.13/dotway.msi"
	catalog := `{"releases":[
		{"version":"2.0.0-rc.11","status":"approved","artifacts":[{"os":"windows","arch":"x64","versioned_path":"/downloads/desktop/2.0.0-rc.11/a.msi"},{"os":"macos","arch":"arm64","versioned_path":"/downloads/desktop/2.0.0-rc.11/a.zip"}]},
		{"version":"2.0.0-rc.13","status":"approved","artifacts":[{"os":"windows","arch":"x64","versioned_path":"` + good + `"}]},
		{"version":"2.0.0-rc.14","status":"withdrawn","artifacts":[{"os":"windows","arch":"x64","versioned_path":"/downloads/desktop/2.0.0-rc.14/a.msi"}]},
		{"version":"2.0.0-rc.15","status":"approved","artifacts":[{"os":"windows","arch":"x64","versioned_path":"https://example.com/a.msi"}]}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, catalog) }))
	defer server.Close()
	defer func(former string) { appCatalog = former }(appCatalog)
	appCatalog = server.URL
	for _, tc := range [][4]string{
		{"windows", "amd64", "2.0.0-rc.13", good},
		{"darwin", "arm64", "2.0.0-rc.11", "https://trydotway.com/downloads/desktop/2.0.0-rc.11/a.zip"},
		{"linux", "arm64", "", ""},
	} {
		if version, address, err := findApp(t.Context(), tc[0], tc[1]); version != tc[2] || address != tc[3] || (err == nil) != (tc[2] != "") {
			t.Errorf("%v: %q %q %v", tc, version, address, err)
		}
	}
}

// DD-013-05: no command here may turn Computer Use on.
func TestComputerUseOnNeverChangesTheSwitch(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "APPDATA", "XDG_CONFIG_HOME"} {
		t.Setenv(key, home)
	}
	t.Setenv("DOTWAY_NO_BROWSER", "1")
	stubService(t, platformservice.Status{}, nil)
	c, _ := testCLI(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c.ctx = ctx
	for _, args := range [][]string{{"on"}, {"enable"}, {"app-enable"}, {"on", "--force"}} {
		if err := c.computerUse(args); err == nil {
			t.Errorf("computer-use %v succeeded", args)
		}
	}
	if enabled, known := ownerComputerUse(); enabled || known {
		t.Fatalf("enabled=%v known=%v", enabled, known)
	}
	if err := c.computerUse([]string{"off"}); err != nil {
		t.Fatal(err)
	}
	if enabled, known := ownerComputerUse(); enabled || !known {
		t.Fatalf("after off: enabled=%v known=%v", enabled, known)
	}
}

// The App leaves showing the sign-in page to the core, and still gets the same
// event stream (Spec 013).
func TestOpeningReporterKeepsTheEventStream(t *testing.T) {
	c, out := testCLI(t)
	stopped := false
	reporter := &openingReporter{jsonReporter: newJSONReporter(out), c: c, signedIn: func() { stopped = true }}
	reporter.Step(control.StepSignIn, control.Running)
	if stopped {
		t.Fatal("the browser download ended before the approval")
	}
	reporter.Verification("JA3J-U2UZ", "javascript:alert(1)") // never opened
	reporter.Step(control.StepSignIn, control.Done)
	want := `{"event":"step","id":"sign_in","state":"running"}
{"event":"verification","code":"JA3J-U2UZ","url":"javascript:alert(1)"}
{"event":"step","id":"sign_in","state":"done"}
`
	if out.String() != want || !stopped {
		t.Fatalf("stopped=%v got\n%s", stopped, out.String())
	}
}

func TestInPlaceRuntimeIsTheProgramItself(t *testing.T) {
	home := t.TempDir()
	path, err := inPlaceRuntime{cliruntime.Store{Home: home}}.Install(t.Context(), "1.2.3")
	self, _ := os.Executable()
	if err != nil || path != self {
		t.Fatalf("%q %v", path, err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("a copy was installed: %v", entries)
	}
}

func TestStatusSaysWhoManagesTheAgent(t *testing.T) {
	t.Setenv("DOTWAY_HOME", "")
	t.Setenv("HOME", t.TempDir()) // no registration there
	t.Setenv("XDG_CONFIG_HOME", "")
	document := statusDocument(t.TempDir())
	if document["version"] != buildinfo.Version {
		t.Errorf("version %v", document["version"])
	}
	if runtime.GOOS == "linux" && document["managed_by"] != control.OwnerNone {
		t.Errorf("managed_by %v", document["managed_by"])
	}
}

// A removed App takes its Agent along, but not from a person who also uses the
// command.
func TestUsedAsCommand(t *testing.T) {
	name := "dotway"
	if runtime.GOOS == "windows" {
		name = "dotway.exe"
	}
	put := func(dir string) string {
		_ = os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		resolved, _ := filepath.EvalSymlinks(dir)
		return resolved
	}
	c, _ := testCLI(t)
	app := put(filepath.Join(t.TempDir(), "app"))
	t.Setenv("PATH", strings.Join([]string{"", t.TempDir(), app}, string(os.PathListSeparator)))
	if c.usedAsCommand(app) {
		t.Error("the App itself counts as the command")
	}
	other := put(filepath.Join(t.TempDir(), "npm"))
	t.Setenv("PATH", other)
	if !c.usedAsCommand(app) {
		t.Error("the npm command was not seen")
	}
	t.Setenv("PATH", "")
	put(filepath.Join(c.store.Home, "cli"))
	if !c.usedAsCommand(app) {
		t.Error("the installed command was not seen")
	}
}
