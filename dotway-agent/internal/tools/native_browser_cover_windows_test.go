package tools

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"dotway.dev/agent/internal/computer"
)

// The page of the test. Every button tells the test that it was clicked. The
// first menu is built like "Add" of claude.ai/plugins on 2026-12-31: it stands
// at the end of the page, belongs for the accessibility tree (aria-owns) to a
// header that stays in place inside a list that scrolls, is shown outside the
// box of that header and has the keyboard. The second menu is last in the tree
// and has no keyboard. Two dialogs really cover something.
const browserCoverPage = `<!doctype html><html lang="en"><title>Dotway QA cover</title>
<style>
html,body{margin:0;height:100%;font:16px sans-serif;overflow:hidden} button{font:inherit;height:36px;width:200px;display:block}
main{position:absolute;inset:0;overflow:hidden} .scroll{height:100%;overflow:clip auto;contain:layout;position:relative}
header{position:sticky;top:0;height:14px;z-index:5;display:flex} .long{position:relative;height:1773px}
.card{position:absolute;left:20px;width:700px;height:130px;background:#eee} .at{position:absolute}
.pop{position:absolute;left:0;top:0;z-index:120;will-change:transform} .menu{background:#fff;border:1px solid #888;width:220px;position:relative}
.menu>div{position:relative;overflow:hidden auto} [role=menuitem]{height:36px;display:flex} [role=menuitem] span{overflow:hidden}
[role=dialog]{position:absolute;z-index:200;background:#ffd;border:1px solid #888;width:240px;height:90px}
</style>
<div id="root"><main><div class="scroll"><div class="long"><header><div style="height:10px;width:60px"><button aria-label="Add" onclick="hit(this)" style="height:10px;width:50px"></button><span aria-owns="owned" style="position:fixed"></span><span aria-owns="below" style="position:fixed"></span></div></header>
<div class="card" role="group" aria-label="First card" style="top:20px"><button class="at" style="left:0;top:0;width:700px;height:130px" aria-label="View first card" onclick="hit(this)"></button></div>
<div class="card" role="group" aria-label="Second card" style="top:170px"><button class="at" style="left:20px;top:20px" onclick="hit(this)">Plain button</button>
<button class="at" style="left:300px;top:20px" onclick="hit(this)">Below dialog</button></div>
<div class="card" role="group" aria-label="Third card" style="top:320px"></div>
<div role="dialog" aria-label="Page dialog" style="left:310px;top:175px"><p>Something over a button</p></div>
<button class="at" style="left:20px;top:480px" onclick="hit(this);ask()">Ask for the microphone</button>
</div></div></main></div>
<div><div id="owned"><div><div role="presentation" style="position:fixed;inset:0;clip-path:polygon(0 0,0 0,0 0)"></div>
<div class="pop" role="presentation" style="transform:translate(60px,40px)"><div class="menu" role="menu" tabindex="-1" id="menu" aria-label="Shown menu"><div><div>
<div role="menuitem" tabindex="-1" onclick="hit(this)"><span>Menu item one</span></div><div role="menuitem" tabindex="-1" onclick="hit(this)"><span>Menu item two</span></div></div></div></div></div></div></div></div>
<div><div id="below"><div class="pop" role="presentation" style="transform:translate(60px,350px)"><div class="menu" role="menu" aria-label="Covered menu"><div><div>
<div role="menuitem" tabindex="-1" onclick="hit(this)"><span>Covered item</span></div></div></div></div></div></div></div>
<div role="dialog" aria-label="Menu dialog" style="left:50px;top:325px"><p>Something over a menu</p></div>
<div><div class="pop" role="presentation" style="transform:translate(400px,40px)"><div class="menu" role="menu" aria-label="Late menu"><div>
<div role="menuitem" tabindex="-1" onclick="hit(this)"><span>Late item</span></div></div></div></div></div>
<script>
const menu=document.getElementById('menu')
function hit(b){fetch('/hit?'+encodeURIComponent(b.getAttribute('aria-label')||b.textContent));menu.focus()}
function ask(){navigator.mediaDevices.getUserMedia({audio:true}).catch(()=>{})}
menu.focus()
</script></html>`

// TestNativeBrowserCover clicks by text in a real browser with a new profile of
// its own that is deleted at the end. It sends real input, so it runs only when
// asked for, on a desktop nobody uses. No account and no other site is opened.
//
//	DOTWAY_NATIVE_BROWSER=<path of msedge.exe or firefox.exe> DOTWAY_EVIDENCE_DIR=<dir> go test -run TestNativeBrowserCover ./internal/tools/
func TestNativeBrowserCover(t *testing.T) {
	exe := os.Getenv("DOTWAY_NATIVE_BROWSER")
	if exe == "" {
		t.Skip("set DOTWAY_NATIVE_BROWSER on an idle interactive Windows desktop")
	}
	var mu sync.Mutex
	var hits []string
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hit" {
			name, _ := url.QueryUnescape(r.URL.RawQuery)
			mu.Lock()
			hits = append(hits, name)
			mu.Unlock()
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(browserCoverPage))
	})}
	go server.Serve(listener)
	defer server.Close()
	page := "http://" + listener.Addr().String() + "/"

	profile, err := os.MkdirTemp("", "dotway-qa-browser-")
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Base(exe)
	firefox := strings.EqualFold(app, "firefox.exe")
	args := []string{"--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check", "--disable-sync", "--window-size=1000,800", "--window-position=80,60", "--new-window", page}
	if firefox {
		// The preferences that Mozilla's own tests use to start without pages
		// of welcome; the microphone is a made-up one.
		prefs := `user_pref("browser.aboutwelcome.enabled", false);
user_pref("browser.preonboarding.enabled", false);
user_pref("termsofuse.bypassNotification", true);
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("datareporting.policy.dataSubmissionEnabled", false);
user_pref("toolkit.telemetry.reportingpolicy.firstRun", false);
user_pref("app.normandy.enabled", false);
user_pref("app.update.enabled", false);
user_pref("browser.translations.automaticallyPopup", false);
user_pref("media.navigator.streams.fake", true);
user_pref("media.navigator.permission.fake", true);
`
		if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(prefs), 0o600); err != nil {
			t.Fatal(err)
		}
		args = []string{"-no-remote", "-profile", profile, "-width", "1000", "-height", "800", "-new-window", page}
	}
	// A job ends the browser with everything it started, and nothing else.
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err != nil {
		t.Error(err)
	} else {
		if err := windows.AssignProcessToJobObject(job, handle); err != nil {
			t.Error(err)
		}
		windows.CloseHandle(handle)
	}
	defer func() {
		_ = windows.TerminateJobObject(job, 0)
		_ = cmd.Wait()
		for range 20 {
			if os.RemoveAll(profile) == nil {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Errorf("the test profile is still there: %s", profile)
	}()

	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}}
	var id string
	for until := time.Now().Add(20 * time.Second); id == "" && time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		if w, err := v.backend.(computer.WindowFinder).FindWindow(t.Context(), computer.AppTarget{App: app}, "Dotway QA cover"); err == nil {
			id = w.WindowID
		}
	}
	if id == "" {
		t.Fatal("the test page did not open")
	}
	front := map[string]any{"type": "activate", "window_id": id}
	lead := []any{front}
	run := func(name string, actions ...any) (map[string]any, []map[string]any) {
		t.Helper()
		response, state, receipts := runV2(t, v, map[string]any{"contract": 2, "timeout_ms": 25000, "actions": append(append([]any{}, lead...), actions...), "observe": map[string]any{"mode": "window", "max_edge": 1000}})
		for i, r := range receipts {
			t.Logf("%s %d %v %v %v ms %v %v", name, i+1, r["type"], r["phase"], r["duration_ms"], r["code"], r["message"])
		}
		if health, _ := json.Marshal(state["pixel_health"]); len(health) > 4 {
			t.Logf("%s picture %s", name, health)
		}
		for _, block := range response["content"].([]any) {
			if b := block.(map[string]any); b["type"] == "image" && os.Getenv("DOTWAY_EVIDENCE_DIR") != "" {
				raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
				if err := os.WriteFile(filepath.Join(os.Getenv("DOTWAY_EVIDENCE_DIR"), strings.TrimSuffix(app, ".exe")+"-"+strings.ReplaceAll(name, " ", "-")+".jpg"), raw, 0o600); err != nil {
					t.Error(err)
				}
			}
		}
		return state, receipts
	}
	named := func(text string, ms int) map[string]any {
		return map[string]any{"type": "click", "text": text, "timeout_ms": ms}
	}
	shown := map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": "Plain button"}, "timeout_ms": 10000}
	if state, _ := run("open", shown); state["status"] != "ready" {
		t.Fatalf("the page is not readable: %v", state["code"])
	}
	for _, test := range []struct {
		text    string
		covered bool
	}{
		{text: "Plain button"},
		{text: "Menu item one"},
		{text: "Menu item two"},
		{text: "Late item"},
		{text: "Below dialog", covered: true},
		{text: "Covered item", covered: true},
	} {
		mu.Lock()
		hits = nil
		mu.Unlock()
		started := time.Now()
		state, _ := run(test.text, named(test.text, 1500))
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		got := strings.Join(hits, ",")
		mu.Unlock()
		t.Logf("%q: status=%v code=%v reached=%q in %v", test.text, state["status"], state["code"], got, time.Since(started).Round(time.Millisecond))
		if test.covered && (state["code"] != "TARGET_COVERED" || got != "") {
			t.Errorf("%q is covered, but the click was sent", test.text)
		}
		if !test.covered && (state["status"] != "ready" || got != test.text) {
			t.Errorf("%q is in front, but the click did not reach it", test.text)
		}
	}
	if !firefox {
		return
	}

	// The panels of Firefox are windows of their own: first the question for the
	// microphone of this page, then what was allowed. The words on them are those
	// of an English Firefox; DOTWAY_NATIVE_FIREFOX_WORDS gives others: the button
	// that allows, the start of the name of the permissions in the address bar and
	// the button that takes back a permission for now, with | between them. In a
	// Vietnamese one: Cho phép (A)|Bạn đã cấp cho trang web này|Cho phép tạm thời
	words := []string{"Allow", "You have granted this website additional permissions", "Allowed Temporarily"}
	if given := strings.Split(os.Getenv("DOTWAY_NATIVE_FIREFOX_WORDS"), "|"); len(given) == len(words) {
		words = given
	}
	seen := func(text string) map[string]any {
		return map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": text}, "timeout_ms": 5000}
	}
	list := func(name string) string {
		_, state, _ := runV2(t, v, map[string]any{"contract": 2, "timeout_ms": 25000, "actions": []any{front}, "observe": map[string]any{"mode": "controls"}})
		t.Logf("%s controls:\n%v", name, state["controls"])
		return fmt.Sprint(state["controls"])
	}
	for _, step := range []struct {
		name    string
		actions []any
	}{
		{"ask", []any{named("Ask for the microphone", 3000), seen(words[0])}},
		{"allow", []any{named(words[0], 3000), seen(words[1])}},
		{"permissions", []any{named(words[1], 3000), seen(words[2])}},
		{"allowed for now", []any{named(words[2], 3000)}},
	} {
		if state, _ := run(step.name, step.actions...); state["status"] != "ready" {
			list(step.name)
			t.Fatalf("%s: %v", step.name, state["code"])
		}
		// Firefox does not take a click on a question that it has just shown, or
		// whose window has just come to the front.
		lead = nil
		time.Sleep(time.Second)
	}
	if strings.Contains(list("after"), words[2]) {
		t.Error("the permission is still there")
	}
}
