//go:build windows && !server && native_switch_qa

package main

// This file is excluded from product binaries. The self-test uses a hidden
// native WebView2 and the product frontend/controller with a synthetic CLI.
// The fixture50 suite touches no real service, registry, enrollment, OS input
// or user browser. The explicit opt-in LIVE test below uses the installed Core.
import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"dotway.dev/desktop/internal/agentctl"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type qaReply struct {
	ID    string "json:\"id\""
	Value string "json:\"value\""
	Error string "json:\"error\""
}
type qaRecord struct {
	Interaction string           "json:\"interaction\""
	Metrics     map[string]int64 "json:\"metrics,omitempty\""
	ID          string           "json:\"id\""
	Name        string           "json:\"name\""
	Result      string           "json:\"result\""
	Layer       string           "json:\"layer\""
	DurationMS  int64            "json:\"duration_ms\""
	Error       string           "json:\"error,omitempty\""
	DOM         map[string]any   "json:\"dom,omitempty\""
	Calls       map[string]int   "json:\"synthetic_cli_calls,omitempty\""
	Identity    string           "json:\"fixture_identity,omitempty\""
}

var qaNames = []string{
	"initial_enrolled_off_renders_stopped",
	"initial_fresh_profile_renders_not_enrolled",
	"dom_off_to_on_reaches_connected",
	"dom_on_to_off_preserves_identity",
	"stale_ready_without_service_does_not_suppress_connect",
	"reconnecting_switch_can_stop",
	"initializing_switch_can_stop",
	"unknown_running_state_switch_can_stop",
	"auth_required_cached_pairing_renders_off",
	"auth_required_connect_reenrolls",
	"revoked_connect_reenrolls",
	"logged_out_connect_enrolls",
	"missing_registration_repairs_then_connects",
	"disabled_registration_repairs_then_connects",
	"duplicate_on_backend_is_idempotent",
	"duplicate_off_backend_is_idempotent",
	"double_dom_toggle_ends_off",
	"triple_dom_toggle_ends_on",
	"double_dom_toggle_from_on_ends_on",
	"triple_dom_toggle_from_on_ends_off",
	"off_cancels_held_start",
	"on_during_held_stop_converges_on",
	"off_cancels_held_enrollment_and_late_approval",
	"start_error_unblocks_and_retry_connects",
	"stop_error_unblocks_and_retry_stops",
	"status_error_unblocks_and_retry_connects",
	"slow_failing_diagnostics_do_not_block_connect",
	"slow_failing_computer_status_does_not_block_connect",
	"failed_lifecycle_can_retry_connect",
	"degraded_lifecycle_can_retry_connect",
	"rejected_enrollment_can_retry",
	"fresh_approval_automatically_installs_and_connects",
	"duplicate_on_during_start_coalesces",
	"duplicate_off_during_stop_coalesces",
	"twelve_overlapping_backend_intents_end_off",
	"eleven_overlapping_backend_intents_end_on",
	"advanced_mode_off_then_connect",
	"default_mode_on_then_disconnect",
	"mode_change_during_start_keeps_cancel_working",
	"menu_dismissal_does_not_change_connection",
	"escape_closes_menu_without_toggle",
	"focus_does_not_move_switch_hitbox",
	"accessible_label_tracks_connect_disconnect",
	"busy_indicator_clears_after_start",
	"idle_off_does_not_autoconnect",
	"idle_on_does_not_restart",
	"renderer_reload_off_preserves_intent",
	"renderer_reload_on_preserves_connection",
	"logout_on_clears_fixture_profile_then_reenrolls",
	"logout_off_clears_fixture_profile_then_reenrolls",
}

// Helpers are subprocesses of this test binary, never dotway-agent.exe.
func init() {
	if len(os.Args) < 2 || strings.HasPrefix(os.Args[1], "-test.") {
		return
	}
	switch os.Args[1] {
	case "status", "diagnostics", "computer-use", "activity", "up", "down", "logout":
		qaCLIHelper()
		os.Exit(0)
	}
}
func qaCLIHelper() {
	endpoint := os.Getenv("DOTWAY_NATIVE_QA_CONTROL")
	token := os.Getenv("DOTWAY_NATIVE_QA_TOKEN")
	if !strings.HasPrefix(endpoint, "http://127.0.0.1:") || len(token) != 48 {
		os.Exit(97)
	}
	call := func(op string) []byte {
		payload, _ := json.Marshal(map[string]any{"op": op})
		req, err := http.NewRequest("POST", endpoint, bytes.NewReader(payload))
		if err != nil {
			os.Exit(96)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		client := http.Client{Timeout: 40 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			os.Exit(95)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil || resp.StatusCode != 200 {
			os.Exit(1)
		}
		return data
	}
	op := os.Args[1]
	if op == "computer-use" && len(os.Args) > 2 {
		op += " " + os.Args[2]
	}
	switch op {
	case "up":
		qaCoreUp(call)
		return
	case "down":
		_ = call("service stop")
		fmt.Println(`{"event":"result","ok":true,"state":"stopped"}`)
		return
	}
	os.Stdout.Write(call(op))
}

// qaCoreUp plays "dotway up --json --open" against the fixture.
func qaCoreUp(call func(string) []byte) {
	var now struct {
		Enrolled  bool
		Lifecycle struct{ State string }
		Service   struct{ Installed, Enabled, Running bool }
	}
	read := func() {
		if json.Unmarshal(call("status"), &now) != nil {
			os.Exit(1)
		}
	}
	rejected := func() bool {
		switch now.Lifecycle.State {
		case "auth_required", "revoked", "logged_out", "not_enrolled":
			return true
		}
		return !now.Enrolled
	}
	if read(); rejected() {
		fmt.Println(`{"event":"step","id":"sign_in","state":"running"}`)
		_ = call("enroll begin")
		fmt.Println(`{"event":"verification","code":"FIXTURE","url":"http://127.0.0.1/fixture-verification"}`)
		_ = call("enroll approve")
		fmt.Println(`{"event":"step","id":"sign_in","state":"done"}`)
		read()
	}
	if !now.Service.Installed || !now.Service.Enabled {
		_ = call("service install")
		_ = call("service start")
	} else if !now.Service.Running {
		_ = call("service start")
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if read(); now.Lifecycle.State == "ready" && now.Service.Running {
			fmt.Println(`{"event":"result","ok":true,"state":"connected"}`)
			return
		} else if rejected() {
			fmt.Println(`{"event":"result","ok":false,"code":"rejected"}`)
			os.Exit(1)
		}
	}
	fmt.Println(`{"event":"result","ok":false,"code":"connect_timeout"}`)
	os.Exit(1)
}

type qaFixture struct {
	mu                                                                         sync.Mutex
	State                                                                      string
	Enrolled, Wanted, Running, Installed, Enabled                              bool
	Identity                                                                   string
	HoldStart, HoldStop, HoldEnroll                                            bool
	FailStart, FailStop, FailStatus, FailDiagnostics, FailComputer, FailEnroll bool
	DelayStart, DelayStop, DelayDiagnostics, DelayComputer                     time.Duration
	Pending                                                                    map[string]int
	Calls                                                                      map[string]int
	Opened                                                                     int
	RouteReadyDelay                                                            time.Duration
	RouteReadyAt                                                               time.Time
}

func qaNewFixture(n int) *qaFixture {
	f := &qaFixture{State: "stopped", Enrolled: true, Installed: true, Enabled: true, Identity: "fixture-device", Calls: map[string]int{}, Pending: map[string]int{}}
	switch n {
	case 2, 23, 31, 32:
		f.Enrolled = false
		f.State = "not_enrolled"
		f.Identity = ""
	case 4, 15, 19, 20, 22, 25, 34, 38, 46, 48, 49:
		f.State = "ready"
		f.Wanted = true
		f.Running = true
	case 5:
		f.State = "ready"
	case 6:
		f.State = "reconnecting"
		f.Wanted = true
		f.Running = true
	case 7:
		f.State = "initializing_tools"
		f.Wanted = true
		f.Running = true
	case 8:
		f.State = "future_running_state"
		f.Wanted = true
		f.Running = true
	case 9, 10:
		f.State = "auth_required"
	case 11:
		f.State = "revoked"
	case 12:
		f.State = "logged_out"
		f.Enrolled = false
		f.Identity = ""
	case 29:
		f.State = "failed"
	case 30:
		f.State = "degraded"
	}
	switch n {
	case 13, 32:
		f.Installed = false
		f.Enabled = false
	case 14:
		f.Enabled = false
	case 17, 18:
		f.DelayStart = 250 * time.Millisecond
	case 19, 20:
		f.DelayStop = 250 * time.Millisecond
	case 21, 33, 39, 44:
		f.HoldStart = true
	case 22, 34:
		f.HoldStop = true
	case 23:
		f.HoldEnroll = true
	case 24:
		f.FailStart = true
	case 25:
		f.FailStop = true
	case 27:
		f.FailDiagnostics = true
		f.DelayDiagnostics = 4 * time.Second
	case 28:
		f.FailComputer = true
		f.DelayComputer = 4 * time.Second
	case 31:
		f.FailEnroll = true
	}
	return f
}
func (f *qaFixture) change(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }
func (f *qaFixture) active(op string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Pending[op] > 0
}
func (f *qaFixture) count(op string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.Calls[op] }
func (f *qaFixture) routeReadyTime() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.RouteReadyAt
}
func (f *qaFixture) handler(token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "denied", 403)
			return
		}
		var q struct {
			Op string "json:\"op\""
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&q) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		f.mu.Lock()
		f.Calls[q.Op]++
		f.Pending[q.Op]++
		f.mu.Unlock()
		defer func() { f.mu.Lock(); f.Pending[q.Op]--; f.mu.Unlock() }()
		if q.Op == "service start" || q.Op == "service stop" || q.Op == "enroll approve" {
			for {
				f.mu.Lock()
				hold := (q.Op == "service start" && f.HoldStart) || (q.Op == "service stop" && f.HoldStop) || (q.Op == "enroll approve" && f.HoldEnroll)
				f.mu.Unlock()
				if !hold {
					break
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(15 * time.Millisecond):
				}
			}
		}
		f.mu.Lock()
		delay := time.Duration(0)
		if q.Op == "service start" {
			delay = f.DelayStart
		}
		if q.Op == "service stop" {
			delay = f.DelayStop
		}
		f.mu.Unlock()
		if q.Op == "diagnostics" {
			delay = f.DelayDiagnostics
		}
		if q.Op == "computer-use status" {
			delay = f.DelayComputer
		}
		if delay > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(delay):
			}
		}
		if r.Context().Err() != nil {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		fail := func(message string) { http.Error(w, message, 500) }
		switch q.Op {
		case "status":
			if f.FailStatus {
				fail("synthetic status failure")
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"enrolled": f.Enrolled, "connection_wanted": f.Wanted, "lifecycle": map[string]any{"state": f.State}, "service": map[string]any{"installed": f.Installed, "enabled": f.Enabled, "running": f.Running, "manager": "windows-user-startup"}})
		case "diagnostics":
			if f.FailDiagnostics {
				fail("synthetic diagnostic failure")
				return
			}
			io.WriteString(w, "{\"version\":\"0.2.0-qa\",\"config\":{\"state\":\"valid\"},\"attention\":[]}")
		case "computer-use status":
			if f.FailComputer {
				fail("synthetic computer status failure")
				return
			}
			io.WriteString(w, "disabled")
		case "activity":
			io.WriteString(w, "{\"type\":\"dotway-activity-export\",\"schema\":2,\"records\":0}\n")
		case "service install":
			f.Installed = true
			f.Enabled = true
		case "service start":
			if f.FailStart {
				fail("synthetic start failure")
				return
			}
			f.Running = true
			f.Wanted = true
			if f.RouteReadyDelay > 0 {
				delay := f.RouteReadyDelay
				f.State = "initializing_tools"
				f.RouteReadyAt = time.Time{}
				go func() {
					time.Sleep(delay)
					f.mu.Lock()
					defer f.mu.Unlock()
					if f.Running && f.Wanted && f.State == "initializing_tools" {
						f.State = "ready"
						f.RouteReadyAt = time.Now()
					}
				}()
			} else {
				f.State = "ready"
				f.RouteReadyAt = time.Now()
			}
		case "service stop":
			if f.FailStop {
				fail("synthetic stop failure")
				return
			}
			f.Running = false
			f.Wanted = false
			f.State = "stopped"
			f.RouteReadyAt = time.Time{}
		case "enroll begin":
			f.Opened++ // the core opens the page
		case "enroll approve":
			if f.FailEnroll {
				fail("synthetic rejected approval")
				return
			}
			f.Enrolled = true
			f.State = "enrolled_offline"
			f.Wanted = false
			if f.Identity == "" {
				f.Identity = "fixture-device-new"
			}
		case "logout":
			f.Running = false
			f.Wanted = false
			f.Enrolled = false
			f.State = "logged_out"
			f.Identity = ""
		default:
			fail("unsupported fixture operation")
		}
	}
}

type qaNativeHarness struct {
	waitLimit   time.Duration
	resultNonce string
	metrics     map[string]int64
	app         *application.App
	window      *application.WebviewWindow
	ui          *UIService
	fixture     *qaFixture
	replies     chan qaReply
	seq         int
	last        map[string]any
}

const qaDOMExpression = "(()=>{const b=document.querySelector('#connection-switch');const r=b?.getBoundingClientRect();return {ready:!!b,url:location.href,state:document.querySelector('#connection-state')?.textContent,detail:document.querySelector('#connection-detail')?.textContent,checked:b?.getAttribute('aria-checked'),busy:b?.getAttribute('aria-busy'),label:b?.getAttribute('aria-label'),disabled:b?.disabled,mode:document.querySelector('.main-window')?.getAttribute('data-view'),menuHidden:document.querySelector('#more-menu')?.hidden,rect:r?{x:r.x,y:r.y,width:r.width,height:r.height}:null}})()"

func (h *qaNativeHarness) eval(expression string) (map[string]any, error) {
	h.seq++
	id := strconv.Itoa(h.seq)
	quotedID, _ := json.Marshal(id)
	nonce, _ := json.Marshal(h.resultNonce)
	code := "(async()=>{const reply={id:" + string(quotedID) + "};try{const value=await (" + expression + ");reply.value=JSON.stringify(value);}catch(e){reply.error=String(e);}await fetch('/__qa/native-switch-result',{method:'POST',headers:{'Content-Type':'application/json','X-Dotway-QA-Nonce':" + string(nonce) + "},body:JSON.stringify(reply)});})()"
	h.window.ExecJS(code)
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	for {
		select {
		case result := <-h.replies:
			if result.ID != id {
				continue
			}
			if result.Error != "" {
				return nil, errors.New(result.Error)
			}
			var value map[string]any
			if err := json.Unmarshal([]byte(result.Value), &value); err != nil {
				return nil, err
			}
			return value, nil
		case <-timer.C:
			return nil, errors.New("native JavaScript result deadline")
		}
	}
}
func (h *qaNativeHarness) dom() (map[string]any, error) {
	value, err := h.eval(qaDOMExpression)
	if err == nil {
		h.last = value
	}
	return value, err
}
func (h *qaNativeHarness) wait(description string, fn func() bool) error {
	limit := h.waitLimit
	if limit <= 0 {
		limit = 10 * time.Second
	}
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if fn() {
			return nil
		}
		time.Sleep(30 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s; last DOM=%v", description, h.last)
}
func (h *qaNativeHarness) render(state string, on bool) error {
	expected := strconv.FormatBool(on)
	return h.wait("render "+state, func() bool {
		d, e := h.dom()
		return e == nil && d["state"] == state && d["checked"] == expected && d["disabled"] == false
	})
}
func (h *qaNativeHarness) settled(on bool) error {
	state := "Stopped"
	if on {
		state = "Connected"
	}
	if err := h.render(state, on); err != nil {
		return err
	}
	return h.wait("manager settles", func() bool {
		d, e := h.dom()
		m := h.ui.connections.State()
		return e == nil && !m.Pending && d["busy"] == "false"
	})
}
func (h *qaNativeHarness) click(count int) error {
	_, err := h.eval(fmt.Sprintf("(()=>{for(let i=0;i<%d;i++)document.querySelector('#connection-switch').click();return {clicked:%d}})()", count, count))
	return err
}
func (h *qaNativeHarness) api(method string, count int) error {
	// These explicitly labeled backend cases bypass frontend input. All DOM
	// switch cases still use the production frontend and its own Wails runtime.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for i := 0; i < count; i++ {
		var err error
		switch method {
		case "Connect":
			_, err = h.ui.Connect(ctx)
		case "Disconnect":
			_, err = h.ui.Disconnect(ctx)
		case "LogoutProfile":
			err = h.ui.LogoutProfile(ctx)
		default:
			return errors.New("unsupported QA UIService method")
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (h *qaNativeHarness) emitRefresh() {
	h.app.Event.Emit("dotway:enrollment", EnrollmentEvent{OK: true, Message: ""})
}
func (h *qaNativeHarness) callSeen(op string) error {
	return h.wait("fixture "+op, func() bool { return h.fixture.count(op) > 0 })
}
func (h *qaNativeHarness) mode(mode string) error {
	selector, _ := json.Marshal("[data-menu='" + mode + "']")
	_, err := h.eval("(()=>{document.querySelector('#more-button').click();document.querySelector(" + string(selector) + ").click();return {changed:true}})()")
	if err != nil {
		return err
	}
	return h.wait("view "+mode, func() bool { d, e := h.dom(); return e == nil && d["mode"] == mode })
}
func (h *qaNativeHarness) require(ok bool, message string) error {
	if !ok {
		return errors.New(message)
	}
	return nil
}
func (h *qaNativeHarness) reload() error {
	marker := strconv.FormatInt(time.Now().UnixNano(), 10)
	h.window.SetURL("/?window=main&nativeQA=" + marker)
	return h.wait("new frontend document", func() bool {
		d, e := h.dom()
		u, _ := d["url"].(string)
		return e == nil && d["ready"] == true && strings.Contains(u, "nativeQA="+marker)
	})
}
func (h *qaNativeHarness) run(n int) error {
	f := h.fixture
	if err := h.wait("initial frontend", func() bool { d, e := h.dom(); return e == nil && d["ready"] == true }); err != nil {
		return err
	}
	switch n {
	case 1:
		return h.render("Stopped", false)
	case 2:
		return h.render("Not enrolled", false)
	case 3:
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 4:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(false); e != nil {
			return e
		}
		f.mu.Lock()
		id := f.Identity
		f.mu.Unlock()
		return h.require(id == "fixture-device", "OFF lost fixture identity")
	case 5:
		if e := h.render("Offline", false); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("service start") == 1, "stale ready did not call Start exactly once")
	case 6, 7, 8:
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(false)
	case 9:
		return h.render("Sign in required", false)
	case 10, 11, 12:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("enroll begin") == 1, "terminal auth did not enroll")
	case 13, 14:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("service install") == 1 && f.count("service start") == 1, "registration repair/start count")
	case 15:
		if e := h.api("Connect", 2); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("service start") == 0, "duplicate ON restarted fixture")
	case 16:
		if e := h.api("Disconnect", 2); e != nil {
			return e
		}
		if e := h.settled(false); e != nil {
			return e
		}
		return h.require(f.count("service stop") == 0, "duplicate OFF was not a no-op")
	case 17, 18, 19, 20:
		clicks := 2
		if n == 18 || n == 20 {
			clicks = 3
		}
		if e := h.click(clicks); e != nil {
			return e
		}
		return h.settled(n == 18 || n == 19)
	case 21:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service start"); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		f.change(func() { f.HoldStart = false })
		return h.settled(false)
	case 22:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service stop"); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		f.change(func() { f.HoldStop = false })
		return h.settled(true)
	case 23:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("enroll approve"); e != nil {
			return e
		}
		if e := h.render("Signing in", true); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.wait("enrollment cancellation", func() bool { return !h.ui.connections.State().Pending }); e != nil {
			return e
		}
		f.change(func() { f.HoldEnroll = false })
		time.Sleep(200 * time.Millisecond)
		h.emitRefresh()
		if e := h.render("Not enrolled", false); e != nil {
			return e
		}
		return h.require(f.count("service start") == 0, "late fixture approval started after OFF")
	case 24:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.render("Needs attention", false); e != nil {
			return e
		}
		f.change(func() { f.FailStart = false })
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 25:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.wait("stop error", func() bool { return !h.ui.connections.State().Pending && h.ui.connections.State().Failure != "" }); e != nil {
			return e
		}
		f.change(func() { f.FailStop = false })
		h.emitRefresh()
		if e := h.render("Connected", true); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(false)
	case 26:
		f.change(func() { f.FailStatus = true })
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.render("Needs attention", false); e != nil {
			return e
		}
		f.change(func() { f.FailStatus = false })
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 27, 28:
		op := "diagnostics"
		if n == 28 {
			op = "computer-use status"
		}
		if e := h.wait("ancillary probe in flight", func() bool { return f.active(op) }); e != nil {
			return e
		}
		began := time.Now()
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		elapsed := time.Since(began).Milliseconds()
		h.metrics = map[string]int64{"click_to_settled_ms": elapsed, "injected_ancillary_delay_ms": 4000}
		return h.require(elapsed < 3000 && f.active(op), "Connect waited behind the 4-second ancillary probe")
	case 29, 30:
		if e := h.render("Needs attention", false); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 31:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.render("Needs attention", false); e != nil {
			return e
		}
		f.change(func() { f.FailEnroll = false })
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 32:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("enroll approve") == 1 && f.count("service install") == 1 && f.count("service start") == 1, "fresh approval chain incorrect")
	case 33:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service start"); e != nil {
			return e
		}
		if e := h.api("Connect", 3); e != nil {
			return e
		}
		f.change(func() { f.HoldStart = false })
		if e := h.settled(true); e != nil {
			return e
		}
		return h.require(f.count("service start") == 1, "pending ON duplicated start")
	case 34:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service stop"); e != nil {
			return e
		}
		if e := h.api("Disconnect", 3); e != nil {
			return e
		}
		f.change(func() { f.HoldStop = false })
		if e := h.settled(false); e != nil {
			return e
		}
		return h.require(f.count("service stop") == 1, "pending OFF duplicated stop")
	case 35, 36:
		count := 12
		if n == 36 {
			count = 11
		}
		for i := 0; i < count; i++ {
			method := "Connect"
			if i%2 == 1 {
				method = "Disconnect"
			}
			if e := h.api(method, 1); e != nil {
				return e
			}
		}
		h.emitRefresh()
		return h.settled(n == 36)
	case 37:
		if e := h.mode("advanced"); e != nil {
			return e
		}
		if e := h.render("Stopped", false); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 38:
		if e := h.mode("advanced"); e != nil {
			return e
		}
		if e := h.mode("default"); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		return h.settled(false)
	case 39:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service start"); e != nil {
			return e
		}
		if e := h.mode("advanced"); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		f.change(func() { f.HoldStart = false })
		return h.settled(false)
	case 40, 41:
		js := "(()=>{document.querySelector('#more-button').click();document.querySelector('#connection-state').click();return {done:true}})()"
		if n == 41 {
			js = "(()=>{document.querySelector('#more-button').click();document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));return {done:true}})()"
		}
		if _, e := h.eval(js); e != nil {
			return e
		}
		d, e := h.dom()
		if e != nil {
			return e
		}
		return h.require(d["menuHidden"] == true && d["checked"] == "false" && f.count("service start") == 0, "menu changed connection or stayed open")
	case 42:
		d, e := h.eval("(()=>{const b=document.querySelector('#connection-switch');const a=b.getBoundingClientRect();b.focus();const z=b.getBoundingClientRect();const hit=document.elementFromPoint(z.x+z.width/2,z.y+z.height/2);const style=getComputedStyle(b);return {hit:hit===b||b.contains(hit),pointer:style.pointerEvents,visible:style.visibility!=='hidden'&&style.display!=='none'&&Number(style.opacity)>0,same:a.x===z.x&&a.y===z.y&&a.width===z.width&&a.height===z.height,focused:document.activeElement===b}})()")
		if e != nil {
			return e
		}
		if e = h.require(d["same"] == true && d["focused"] == true && d["hit"] == true && d["pointer"] != "none" && d["visible"] == true, "switch moved, was invisible, or its center was intercepted"); e != nil {
			return e
		}
		if e = h.click(1); e != nil {
			return e
		}
		return h.settled(true)
	case 43:
		d, e := h.dom()
		if e != nil {
			return e
		}
		if e = h.require(d["label"] == "Connect Dotway", "wrong OFF label"); e != nil {
			return e
		}
		if e = h.click(1); e != nil {
			return e
		}
		if e = h.settled(true); e != nil {
			return e
		}
		d, e = h.dom()
		if e != nil {
			return e
		}
		return h.require(d["label"] == "Disconnect Dotway", "wrong ON label")
	case 44:
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.callSeen("service start"); e != nil {
			return e
		}
		d, e := h.dom()
		if e != nil {
			return e
		}
		if e = h.require(d["busy"] == "true" && d["disabled"] == false, "pending switch cannot cancel"); e != nil {
			return e
		}
		f.change(func() { f.HoldStart = false })
		return h.settled(true)
	case 45, 46:
		before := f.count("status")
		if e := h.wait("two observed idle status polls", func() bool { return f.count("status") >= before+2 }); e != nil {
			return e
		}
		if e := h.settled(n == 46); e != nil {
			return e
		}
		h.metrics = map[string]int64{"observed_idle_status_polls": int64(f.count("status") - before)}
		return h.require(f.count("service start") == 0 && f.count("service stop") == 0 && f.count("enroll begin") == 0, "idle polling changed connection or enrollment")
	case 47, 48:
		if e := h.reload(); e != nil {
			return e
		}
		if e := h.settled(n == 48); e != nil {
			return e
		}
		return h.require(f.count("service start") == 0 && f.count("service stop") == 0, "renderer reload changed lifecycle")
	case 49, 50:
		if e := h.api("LogoutProfile", 1); e != nil {
			return e
		}
		h.emitRefresh()
		if e := h.render("Stopped", false); e != nil {
			return e
		}
		f.mu.Lock()
		cleared := !f.Enrolled && f.Identity == "" && !f.Running
		f.mu.Unlock()
		if e := h.require(cleared, "logout retained synthetic identity or process"); e != nil {
			return e
		}
		if e := h.click(1); e != nil {
			return e
		}
		if e := h.settled(true); e != nil {
			return e
		}
		f.mu.Lock()
		changed := f.Identity == "fixture-device-new"
		f.mu.Unlock()
		return h.require(changed, "post-logout enrollment did not replace identity")
	}
	return errors.New("unknown case")
}

type qaT009Attempt struct {
	Attempt        int   `json:"attempt"`
	RouteDelayMS   int64 `json:"route_delay_ms"`
	ClickToRouteMS int64 `json:"click_to_route_ms"`
	RouteToUIMS    int64 `json:"route_to_ui_ms"`
	ClickToUIMS    int64 `json:"click_to_ui_ms"`
}

type qaT009Report struct {
	Schema      int             `json:"schema"`
	Task        string          `json:"task"`
	Cohort      string          `json:"cohort"`
	Result      string          `json:"result"`
	ThresholdMS int64           `json:"threshold_ms"`
	Attempts    []qaT009Attempt `json:"attempts"`
	P50MS       int64           `json:"p50_ms"`
	P95MS       int64           `json:"p95_ms"`
	MaxMS       int64           `json:"max_ms"`
	Limitations []string        `json:"limitations"`
}

func qaPercentileMS(values []int64, percentile int) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := (percentile*len(sorted)+99)/100 - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func (h *qaNativeHarness) runT009TruthfulReady(reportPath string) error {
	if !filepath.IsAbs(reportPath) {
		return errors.New("T009 report path must be absolute")
	}
	if err := h.wait("initial frontend", func() bool {
		d, e := h.dom()
		return e == nil && d["ready"] == true
	}); err != nil {
		return err
	}
	if err := h.render("Stopped", false); err != nil {
		return err
	}
	const attemptsRequired = 30
	const thresholdMS int64 = 5000
	attempts := make([]qaT009Attempt, 0, attemptsRequired)
	totals := make([]int64, 0, attemptsRequired)
	for i := 1; i <= attemptsRequired; i++ {
		delay := time.Duration(120+(i%5)*20) * time.Millisecond
		h.fixture.mu.Lock()
		h.fixture.RouteReadyDelay = delay
		h.fixture.RouteReadyAt = time.Time{}
		h.fixture.mu.Unlock()

		clickAt := time.Now()
		if err := h.click(1); err != nil {
			return fmt.Errorf("attempt %d click: %w", i, err)
		}
		routeDeadline := time.Now().Add(2 * time.Second)
		var routeAt time.Time
		for time.Now().Before(routeDeadline) {
			d, domErr := h.dom()
			routeAt = h.fixture.routeReadyTime()
			if routeAt.IsZero() && domErr == nil && d["state"] == "Connected" {
				return fmt.Errorf("attempt %d false Ready rendered before synthetic routed tools proof", i)
			}
			if !routeAt.IsZero() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if routeAt.IsZero() {
			return fmt.Errorf("attempt %d synthetic routed tools proof deadline", i)
		}

		var uiReadyAt time.Time
		if err := h.wait("truthful native Ready", func() bool {
			d, e := h.dom()
			if e == nil && d["state"] == "Connected" && d["checked"] == "true" {
				uiReadyAt = time.Now()
				return true
			}
			return false
		}); err != nil {
			return fmt.Errorf("attempt %d: %w", i, err)
		}
		clickToRoute := routeAt.Sub(clickAt).Milliseconds()
		routeToUI := uiReadyAt.Sub(routeAt).Milliseconds()
		clickToUI := uiReadyAt.Sub(clickAt).Milliseconds()
		if routeToUI < 0 {
			return fmt.Errorf("attempt %d Ready preceded route proof by %dms", i, -routeToUI)
		}
		if clickToUI >= thresholdMS {
			return fmt.Errorf("attempt %d Ready latency %dms exceeds strict <5s threshold", i, clickToUI)
		}
		attempts = append(attempts, qaT009Attempt{
			Attempt: i, RouteDelayMS: delay.Milliseconds(), ClickToRouteMS: clickToRoute,
			RouteToUIMS: routeToUI, ClickToUIMS: clickToUI,
		})
		totals = append(totals, clickToUI)

		if err := h.click(1); err != nil {
			return fmt.Errorf("attempt %d disconnect click: %w", i, err)
		}
		if err := h.settled(false); err != nil {
			return fmt.Errorf("attempt %d disconnect: %w", i, err)
		}
	}
	h.fixture.mu.Lock()
	h.fixture.RouteReadyDelay = 0
	h.fixture.mu.Unlock()
	maxMS := int64(0)
	for _, value := range totals {
		if value > maxMS {
			maxMS = value
		}
	}
	report := qaT009Report{
		Schema: 1, Task: "T009-175", Cohort: "windows-hidden-native-click-to-truthful-ready-synthetic-route",
		Result: "PASS", ThresholdMS: thresholdMS, Attempts: attempts,
		P50MS: qaPercentileMS(totals, 50), P95MS: qaPercentileMS(totals, 95), MaxMS: maxMS,
		Limitations: []string{
			"Hidden native Windows WebView2 and production frontend/UIService/ConnectionManager are real; CLI, profile and routed-tools proof are isolated synthetic fixtures.",
			"No Production enrollment, installed Dotway replacement, Windows service mutation, trusted physical input or real Gateway network fault is exercised.",
			"This cohort proves native UI propagation after synthetic routed-tools proof; Agent-Gateway route_ready_v1 is qualified separately by loopback protocol tests.",
		},
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(reportPath, append(data, '\n'), 0600); err != nil {
		return err
	}
	h.metrics = map[string]int64{
		"attempts": attemptsRequired, "threshold_ms": thresholdMS,
		"p50_ms": report.P50MS, "p95_ms": report.P95MS, "max_ms": report.MaxMS,
	}
	return nil
}

func qaBindingID(method string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte("main.UIService." + method))
	return h.Sum32()
}
func qaRegisterProductBindingIDs() {
	// go test gives package-main types a library import path. Preserve the exact
	// production binding IDs without changing either product frontend or methods.
	typ := reflect.TypeOf((*UIService)(nil))
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		application.RegisterBindingMethodID(m.Func.Interface(), qaBindingID(m.Name))
	}
}
func qaRunOwnedChild(cmd *exec.Cmd) ([]byte, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(job)
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err = cmd.Start(); err != nil {
		return out.Bytes(), err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return out.Bytes(), err
	}
	err = windows.AssignProcessToJobObject(job, handle)
	windows.CloseHandle(handle)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return out.Bytes(), err
	}
	err = cmd.Wait()
	// Closing this case-owned job also reaps any remaining WebView/helper child.
	return out.Bytes(), err
}

func TestNativeSwitchCase(t *testing.T) {
	t009Mode := os.Getenv("DOTWAY_NATIVE_QA_T009") == "1"
	raw := os.Getenv("DOTWAY_NATIVE_QA_CASE")
	if raw == "" {
		t.Skip("only launched by TestNativeSwitch50")
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > len(qaNames) {
		t.Fatal("invalid case")
	}
	dir := os.Getenv("DOTWAY_NATIVE_QA_CASE_DIR")
	if dir == "" {
		t.Fatal("case dir is required")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		t.Fatal(err)
	}
	defer windows.CoUninitialize()
	qaRegisterProductBindingIDs()
	started := time.Now()
	record := qaRecord{ID: fmt.Sprintf("W%02d", n), Name: qaNames[n-1], Result: "FAIL", Layer: "hidden-native-WebView2 + product frontend/UIService/ConnectionManager + synthetic CLI"}
	f := qaNewFixture(n)
	if t009Mode {
		record.ID = "T009-175"
		record.Name = "truthful_ready_latency_30_native_synthetic_route"
		f.State = "stopped"
		f.Enrolled = true
		f.Wanted = false
		f.Running = false
		f.Installed = true
		f.Enabled = true
		f.Identity = "fixture-device-t009"
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 24)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	token := hex.EncodeToString(nonce)
	server := &http.Server{Handler: f.handler(token), ReadHeaderTimeout: 2 * time.Second}
	go server.Serve(listener)
	defer server.Close()
	t.Setenv("DOTWAY_NATIVE_QA_CONTROL", "http://"+listener.Addr().String())
	t.Setenv("DOTWAY_NATIVE_QA_TOKEN", token)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	controller, err := agentctl.New(agentctl.Config{AgentPath: exe, StateDir: filepath.Join(dir, "fixture-state"), ServerURL: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	prefs := &PreferenceStore{path: filepath.Join(dir, "preferences.json"), current: defaultPreferences()}
	replies := make(chan qaReply, 64)
	assets := application.AssetFileServerFS(frontendAssets)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__qa/native-switch-result" {
			assets.ServeHTTP(w, r)
			return
		}
		if r.Method != "POST" || r.Header.Get("X-Dotway-QA-Nonce") != token {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		var reply qaReply
		if json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&reply) != nil {
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		select {
		case replies <- reply:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "report queue full", http.StatusServiceUnavailable)
		}
	})
	app := application.New(application.Options{
		Name: "Dotway Native Switch QA", Description: "Isolated native renderer regression fixture",
		Assets:  application.AssetOptions{Handler: handler},
		Windows: application.WindowsOptions{DisableQuitOnLastWindowClosed: true, WebviewUserDataPath: filepath.Join(dir, "webview")},
	})
	wm := NewWindowManager(app, prefs)
	w := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "qa-main", Title: "Dotway hidden regression", Width: 420, Height: 560,
		URL: "/?window=main", Hidden: true, DisableResize: true,
		Windows: application.WindowsWindow{HiddenOnTaskbar: true},
	})
	// Keep the hidden window out of WindowManager so mode changes cannot focus,
	// show or center a native window. The actual frontend still changes view.
	ui := NewUIService(app, controller, prefs, wm, "0.2.0-qa", "http://127.0.0.1", "http://127.0.0.1")
	ui.connections = agentctl.NewConnectionManager(controller, func(result agentctl.ConnectionResult) {
		app.Event.Emit("dotway:enrollment", EnrollmentEvent{OK: result.Err == nil, Message: result.Message()})
	})
	app.RegisterService(application.NewService(ui))
	h := &qaNativeHarness{app: app, window: w, ui: ui, fixture: f, replies: replies, resultNonce: token}
	ready := make(chan struct{})
	var once sync.Once
	w.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) { once.Do(func() { close(ready) }) })
	done := make(chan error, 1)
	go func() {
		var runErr error
		select {
		case <-ready:
			if t009Mode {
				runErr = h.runT009TruthfulReady(filepath.Join(dir, "t009-results.json"))
			} else {
				runErr = h.run(n)
			}
		case <-time.After(20 * time.Second):
			runErr = errors.New("hidden native runtime did not become ready")
		}
		if runErr == nil {
			record.Result = "PASS"
		} else {
			record.Error = runErr.Error()
		}
		record.Interaction = "native DOM observation and production UI event handlers"
		if t009Mode {
			record.Interaction = "30 native DOM switch attempts; synthetic routed-tools proof; production UIService/ConnectionManager"
		} else {
			switch n {
			case 15, 16:
				record.Interaction = "direct UIService idempotence requests with native DOM assertions"
			case 33, 34:
				record.Interaction = "initial DOM switch then direct UIService duplicate requests with native DOM assertions"
			case 35, 36:
				record.Interaction = "direct UIService alternating requests with native DOM assertions"
			case 49, 50:
				record.Interaction = "direct UIService logout then DOM enrollment and native DOM assertions"
			}
		}
		record.Metrics = h.metrics
		record.DOM = h.last
		record.DurationMS = time.Since(started).Milliseconds()
		f.mu.Lock()
		record.Identity = f.Identity
		record.Calls = map[string]int{}
		for k, v := range f.Calls {
			record.Calls[k] = v
		}
		f.mu.Unlock()
		data, _ := json.MarshalIndent(record, "", "  ")
		if e := os.WriteFile(filepath.Join(dir, "result.json"), append(data, '\n'), 0600); e != nil && runErr == nil {
			runErr = e
		}
		done <- runErr
		app.Quit()
	}()
	if err = app.Run(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("native test exited before result")
	}
}
func TestNativeSwitch50(t *testing.T) {
	dir := os.Getenv("DOTWAY_NATIVE_QA_OUT")
	if dir == "" {
		t.Skip("set DOTWAY_NATIVE_QA_OUT to an isolated QA output directory")
	}
	if len(qaNames) != 50 {
		t.Fatalf("expected exactly 50 unique cases, got %d", len(qaNames))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rows := []qaRecord{}
	for i, name := range qaNames {
		n := i + 1
		caseDir := filepath.Join(dir, fmt.Sprintf("W%02d", n))
		if err = os.Mkdir(caseDir, 0700); err != nil {
			t.Fatalf("output case directory must be new: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestNativeSwitchCase$", "-test.timeout=60s", "-test.v")
		cmd.Env = append(os.Environ(), "DOTWAY_NATIVE_QA_CASE="+strconv.Itoa(n), "DOTWAY_NATIVE_QA_CASE_DIR="+caseDir)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		output, runErr := qaRunOwnedChild(cmd)
		cancel()
		_ = os.WriteFile(filepath.Join(caseDir, "native.log"), output, 0600)
		row := qaRecord{ID: fmt.Sprintf("W%02d", n), Name: name, Result: "FAIL", Layer: "hidden-native-WebView2 + product frontend/UIService/ConnectionManager + synthetic CLI"}
		raw, readErr := os.ReadFile(filepath.Join(caseDir, "result.json"))
		if readErr == nil {
			if e := json.Unmarshal(raw, &row); e != nil {
				row.Error = e.Error()
			}
		}
		if runErr != nil {
			row.Result = "FAIL"
			row.Error = strings.TrimSpace(row.Error + "; child: " + runErr.Error())
		}
		if readErr != nil {
			row.Error = strings.TrimSpace(row.Error + "; report: " + readErr.Error())
		}
		rows = append(rows, row)
		data, _ := json.MarshalIndent(map[string]any{
			"schema": 1, "host_os": "windows", "cases": rows, "planned_case_count": 50,
			"coverage":    "Native hidden WebView2; same embedded product frontend and UIService/ConnectionManager; controller subprocess contract uses synthetic CLI.",
			"limitations": []string{"No trusted physical mouse/keyboard input, native tray click, OS reboot/login, real Gateway auth or real Windows service is exercised.", "View-mode DOM is exercised; native window show/focus/resize is intentionally not invoked.", "Every case owns isolated preferences, WebView cache and fixture state; real user enrollment and registry are untouched."},
		}, "", "  ")
		if err = os.WriteFile(filepath.Join(dir, "results.json"), append(data, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s %s %s %dms\n", row.ID, row.Result, row.Name, row.DurationMS)
	}
	failed := 0
	for _, r := range rows {
		if r.Result != "PASS" {
			failed++
		}
	}
	if failed > 0 {
		t.Fatalf("%d of 50 native fixture cases failed; inspect results.json", failed)
	}
}

// qaLiveBackend permits only existing-registration ON/OFF operations.
// Enrollment, repair/install and logout are rejected before any side effect.
type qaLiveBackend struct {
	controller *agentctl.Controller
	origin     string
}

func (b qaLiveBackend) Status(ctx context.Context) (agentctl.Status, error) {
	return b.controller.Status(ctx)
}
func (b qaLiveBackend) Up(ctx context.Context, signingIn func(bool)) (bool, error) {
	s, e := b.controller.Status(ctx)
	if e != nil {
		return false, e
	}
	if s.NeedsEnrollment() {
		return false, errors.New("LIVE BLOCKED: approved authentication is required")
	}
	if strings.TrimSuffix(s.Gateway, "/") != strings.TrimSuffix(b.origin, "/") {
		return false, errors.New("LIVE BLOCKED: profile Gateway differs from the explicit UAT origin")
	}
	if !s.Service.Installed || !s.Service.Enabled || s.Service.Manager != "windows-user-startup" || s.NeedsCore() {
		return false, errors.New("LIVE BLOCKED: registration changes are forbidden")
	}
	return b.controller.Up(ctx, signingIn)
}
func (b qaLiveBackend) Down(ctx context.Context) error { return b.controller.Down(ctx) }
func (b qaLiveBackend) LogoutProfile(context.Context) error {
	return errors.New("LIVE BLOCKED: logout is forbidden")
}

func qaLiveProfileHashes(dir string) (map[string]string, error) {
	hashes := map[string]string{}
	for _, name := range []string{"identity.pem", "pairing.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("profile hash %s: %w", name, err)
		}
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:])
	}
	return hashes, nil
}
func qaLiveRegistration(agent, state, origin string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, "Software\\Dotway\\Agent", registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	for name, want := range map[string]string{"BinaryPath": agent, "StateDir": state, "ServerURL": origin} {
		got, _, e := key.GetStringValue(name)
		if e != nil {
			return fmt.Errorf("registration %s: %w", name, e)
		}
		same := strings.EqualFold(filepath.Clean(got), filepath.Clean(want))
		if name == "ServerURL" {
			same = strings.TrimSuffix(got, "/") == strings.TrimSuffix(want, "/")
		}
		if !same {
			return fmt.Errorf("LIVE BLOCKED: registration %s does not match explicitly supplied value", name)
		}
	}
	return nil
}

// A LIVE run must not inherit a job whose lifetime can kill the real Core.
// Query only: never escape a job or alter its limits. A non-kill inner job
// cannot prove that an outer nested job is safe, so any membership blocks LIVE.
func qaLiveJobSafety() (map[string]any, error) {
	details := map[string]any{"query": "current process job membership"}
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
	var inJob int32
	ok, _, callErr := proc.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&inJob)))
	if ok == 0 {
		return details, fmt.Errorf("LIVE job membership query: %w", callErr)
	}
	details["in_job"] = inJob != 0
	if inJob == 0 {
		return details, nil
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	if err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return details, fmt.Errorf("LIVE BLOCKED: inherited Windows job limits cannot be verified: %w", err)
	}
	kill := info.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE != 0
	details["current_job_kill_on_close"] = kill
	if kill {
		return details, errors.New("LIVE BLOCKED: inherited Windows job uses kill-on-close")
	}
	return details, errors.New("LIVE BLOCKED: inherited Windows job is present; outer job lifetime cannot be verified")
}

type qaLiveOutcome struct {
	Steps []map[string]any
	Err   error
}

// Only LIVE needs cancellation of native evaluation during unconditional
// cleanup. The fixture50 evaluator and all 50 assertions remain unchanged.
func (h *qaNativeHarness) liveEval(ctx context.Context, expression string) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.seq++
	id := strconv.Itoa(h.seq)
	quotedID, _ := json.Marshal(id)
	nonce, _ := json.Marshal(h.resultNonce)
	code := "(async()=>{const reply={id:" + string(quotedID) + "};try{const value=await (" + expression + ");reply.value=JSON.stringify(value);}catch(e){reply.error=String(e);}await fetch('/__qa/native-switch-result',{method:'POST',headers:{'Content-Type':'application/json','X-Dotway-QA-Nonce':" + string(nonce) + "},body:JSON.stringify(reply)});})()"
	h.window.ExecJS(code)
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-h.replies:
			if result.ID != id {
				continue
			}
			if result.Error != "" {
				return nil, errors.New(result.Error)
			}
			var value map[string]any
			if err := json.Unmarshal([]byte(result.Value), &value); err != nil {
				return nil, err
			}
			return value, nil
		case <-timer.C:
			return nil, errors.New("LIVE native JavaScript result deadline")
		}
	}
}

// The scenario owns its DOM/steps exclusively and returns them through a
// channel. Only the test goroutine writes the report, including cleanup paths.
func qaRunLiveScenario(ctx context.Context, h *qaNativeHarness, ready <-chan struct{}, controller *agentctl.Controller) qaLiveOutcome {
	steps := []map[string]any{}
	dom := func(probe context.Context) (map[string]any, error) {
		d, err := h.liveEval(probe, qaDOMExpression)
		if err == nil {
			h.last = d
		}
		return d, err
	}
	wait := func(description string, predicate func(context.Context) bool) error {
		step, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for {
			if err := step.Err(); err != nil {
				return fmt.Errorf("LIVE %s: %w", description, err)
			}
			if predicate(step) {
				return nil
			}
			select {
			case <-step.Done():
				return fmt.Errorf("LIVE %s: %w", description, step.Err())
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	settle := func(wanted bool) error {
		label := "Stopped"
		if wanted {
			label = "Connected"
		}
		return wait("settled "+label, func(step context.Context) bool {
			d, err := dom(step)
			return err == nil && d["state"] == label && d["checked"] == strconv.FormatBool(wanted) &&
				d["disabled"] == false && d["busy"] == "false" && !h.ui.connections.State().Pending
		})
	}
	recordStep := func(name string, began time.Time, clicked bool) error {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		status, err := controller.Status(probe)
		if err != nil {
			return err
		}
		steps = append(steps, map[string]any{
			"step": name, "duration_ms": time.Since(began).Milliseconds(),
			"core": status, "dom": h.last, "switch_clicked": clicked,
			"at": time.Now().UTC().Format(time.RFC3339Nano),
		})
		return nil
	}
	turn := func(wanted bool, name string) error {
		began := time.Now()
		d, err := dom(ctx)
		if err != nil {
			return err
		}
		checked, ok := d["checked"].(string)
		if !ok {
			return errors.New("LIVE switch state unavailable")
		}
		clicked := checked != strconv.FormatBool(wanted)
		if clicked {
			if _, err = h.liveEval(ctx, "(()=>{document.querySelector('#connection-switch').click();return {clicked:true}})()"); err != nil {
				return err
			}
		}
		if err = settle(wanted); err != nil {
			return err
		}
		return recordStep(name, began, clicked)
	}
	reload := func(wanted bool, name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		began := time.Now()
		marker := strconv.FormatInt(time.Now().UnixNano(), 10)
		h.window.SetURL("/?window=main&nativeQA=" + marker)
		if err := wait("new frontend document", func(step context.Context) bool {
			d, err := dom(step)
			url, _ := d["url"].(string)
			return err == nil && d["ready"] == true && strings.Contains(url, "nativeQA="+marker)
		}); err != nil {
			return err
		}
		if err := settle(wanted); err != nil {
			return err
		}
		return recordStep(name, began, false)
	}
	run := func() error {
		timer := time.NewTimer(20 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
		case <-timer.C:
			return errors.New("LIVE hidden native runtime deadline")
		}
		if err := wait("frontend", func(step context.Context) bool { d, err := dom(step); return err == nil && d["ready"] == true }); err != nil {
			return err
		}
		if err := turn(false, "DOM OFF preserves pairing"); err != nil {
			return err
		}
		if err := reload(false, "reload remains OFF"); err != nil {
			return err
		}
		if err := turn(true, "DOM ON reaches Connected"); err != nil {
			return err
		}
		if err := reload(true, "reload remains ON"); err != nil {
			return err
		}
		if err := turn(false, "second DOM OFF"); err != nil {
			return err
		}
		return turn(true, "final DOM ON")
	}
	err := run()
	return qaLiveOutcome{Steps: steps, Err: err}
}

func TestNativeSwitchLive(t *testing.T) {
	agent, state, origin, out := os.Getenv("DOTWAY_NATIVE_QA_LIVE_AGENT"), os.Getenv("DOTWAY_NATIVE_QA_LIVE_STATE"), os.Getenv("DOTWAY_NATIVE_QA_LIVE_ORIGIN"), os.Getenv("DOTWAY_NATIVE_QA_LIVE_OUT")
	if agent == "" {
		t.Skip("LIVE disabled: explicit installed Core/state/UAT origin/output required")
	}
	if !filepath.IsAbs(agent) || !filepath.IsAbs(state) || !filepath.IsAbs(out) || strings.TrimSuffix(origin, "/") != "https://mcp-uat.trydotway.com" {
		t.Fatal("LIVE requires absolute paths and the explicit existing UAT origin")
	}
	if strings.HasPrefix(strings.ToLower(filepath.Clean(out))+string(os.PathSeparator), strings.ToLower(filepath.Clean(state))+string(os.PathSeparator)) {
		t.Fatal("LIVE output must be outside user profile state")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(out, 0700); err != nil {
		t.Fatalf("LIVE output must be new: %v", err)
	}
	report := map[string]any{
		"schema": 1, "result": "BLOCKED", "layer": "hidden native WebView2 + product frontend/UIService/ConnectionManager + actual installed Core and Windows registration",
		"started_at": time.Now().UTC().Format(time.RFC3339Nano), "origin": origin,
		"budgets_seconds": map[string]int{"scenario": 120, "native_service_shutdown": 35, "manager_drain": 35, "scenario_join": 2, "guarded_restore": 30, "recommended_test_timeout": 300},
		"limitations":     []string{"No physical input, tray action, reboot/login, registration repair, logout or enrollment.", "Native UI and real Core/service state are verified; external connector readiness is a separate acceptance check."},
	}
	save := func() error {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "live-result.json"), append(data, '\n'), 0600)
	}
	block := func(err error) {
		report["reason"] = err.Error()
		if writeErr := save(); writeErr != nil {
			t.Fatal(writeErr)
		}
		t.Skip("LIVE BLOCKED: " + err.Error())
	}
	if deadline, ok := t.Deadline(); ok {
		remaining := time.Until(deadline)
		report["test_deadline_remaining_seconds"] = int(remaining.Seconds())
		if remaining < 4*time.Minute {
			block(errors.New("LIVE requires at least four minutes remaining; invoke with -test.timeout=5m"))
			return
		}
	}
	job, err := qaLiveJobSafety()
	report["job_preflight"] = job
	if err != nil {
		block(err)
		return
	}
	if err = qaLiveRegistration(agent, state, origin); err != nil {
		block(err)
		return
	}
	before, err := qaLiveProfileHashes(state)
	if err != nil {
		block(err)
		return
	}
	report["profile_sha256_before"] = before
	controller, err := agentctl.New(agentctl.Config{AgentPath: agent, StateDir: state, ServerURL: origin})
	if err != nil {
		block(err)
		return
	}
	probe, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	initial, err := controller.Status(probe)
	cancel()
	if err != nil {
		block(err)
		return
	}
	report["initial_core_status"] = initial
	if initial.NeedsEnrollment() {
		block(errors.New("existing profile is auth_required, revoked or not enrolled"))
		return
	}
	if strings.TrimSuffix(initial.Gateway, "/") != strings.TrimSuffix(origin, "/") {
		block(errors.New("profile Gateway differs from the explicitly supplied UAT origin"))
		return
	}
	if !initial.Service.Installed || !initial.Service.Enabled || initial.Service.Manager != "windows-user-startup" {
		block(errors.New("existing enabled Windows per-user registration is required"))
		return
	}
	binary, err := os.Open(agent)
	if err != nil {
		block(err)
		return
	}
	digest := sha256.New()
	_, err = io.Copy(digest, binary)
	binary.Close()
	if err != nil {
		block(err)
		return
	}
	report["installed_core_sha256"] = hex.EncodeToString(digest.Sum(nil))
	report["result"] = "FAIL"
	if err = save(); err != nil {
		t.Fatal(err)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	comReady := false
	defer func() {
		if comReady {
			windows.CoUninitialize()
		}
	}()

	// Activate recovery only after every read-only preflight passes. This
	// also covers COM/setup and app.Run errors, before COM uninitialization.
	guarded := qaLiveBackend{controller: controller, origin: origin}
	var manager *agentctl.ConnectionManager
	var scenarioCancel context.CancelFunc
	var scenarioDone chan qaLiveOutcome
	var runErr error
	defer func() {
		if scenarioCancel != nil {
			scenarioCancel()
		}
		report["cleanup_started_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		drain, drainCancel := context.WithTimeout(context.Background(), 35*time.Second)
		var drainErr error
		if manager != nil {
			// Closed rejects queued/new DOM requests; accepted OFF/start must
			// finish before direct recovery is allowed to begin.
			drainErr = manager.Shutdown(drain)
		}
		drainCancel()
		report["manager_drained"] = drainErr == nil
		if drainErr != nil {
			report["manager_shutdown_error"] = drainErr.Error()
			runErr = errors.Join(runErr, fmt.Errorf("LIVE manager drain: %w", drainErr))
		}
		if scenarioDone != nil {
			select {
			case outcome := <-scenarioDone:
				report["steps"] = outcome.Steps
				runErr = errors.Join(runErr, outcome.Err)
			case <-time.After(2 * time.Second):
				runErr = errors.Join(runErr, errors.New("LIVE scenario did not stop after cancellation"))
			}
		} else if runErr == nil {
			runErr = errors.New("LIVE scenario did not start")
		}

		restore, restoreCancel := context.WithTimeout(context.Background(), 30*time.Second)
		status := func() (agentctl.Status, error) {
			query, queryCancel := context.WithTimeout(restore, 5*time.Second)
			defer queryCancel()
			return controller.Status(query)
		}
		current, statusErr := status()
		report["guarded_restore_used"] = false
		if drainErr != nil {
			report["restore_skipped"] = "pending manager work did not drain; a direct Start could race late OFF"
		} else if statusErr != nil || !current.Connected() {
			report["guarded_restore_used"] = true
			if _, restoreErr := guarded.Up(restore, nil); restoreErr != nil {
				report["restore_error"] = restoreErr.Error()
				runErr = errors.Join(runErr, fmt.Errorf("LIVE guarded restore: %w", restoreErr))
			}
			for restore.Err() == nil {
				current, statusErr = status()
				if statusErr == nil && current.Connected() {
					break
				}
				select {
				case <-restore.Done():
				case <-time.After(150 * time.Millisecond):
				}
			}
		}
		restoreCancel()
		report["final_core_status"] = current
		connected := statusErr == nil && current.Connected()
		report["finished_connected"] = connected
		if statusErr != nil {
			report["final_status_error"] = statusErr.Error()
		}
		if !connected {
			runErr = errors.Join(runErr, errors.New("LIVE did not finish Connected"))
		}
		after, hashErr := qaLiveProfileHashes(state)
		report["profile_sha256_after"] = after
		unchanged := hashErr == nil && before["identity.pem"] == after["identity.pem"] && before["pairing.json"] == after["pairing.json"]
		report["profile_hashes_unchanged"] = unchanged
		if hashErr != nil {
			report["profile_hash_error"] = hashErr.Error()
		}
		if !unchanged {
			runErr = errors.Join(runErr, errors.New("LIVE pairing/identity hashes changed or became unreadable"))
		}
		if runErr == nil {
			report["result"] = "PASS"
		} else {
			report["result"] = "FAIL"
			report["error"] = runErr.Error()
		}
		report["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if writeErr := save(); writeErr != nil {
			runErr = errors.Join(runErr, writeErr)
		}
		if runErr != nil {
			t.Error(runErr)
		}
	}()

	if err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil {
		runErr = err
		return
	}
	comReady = true
	qaRegisterProductBindingIDs()
	nonceRaw := make([]byte, 24)
	if _, err = rand.Read(nonceRaw); err != nil {
		runErr = err
		return
	}
	nonce := hex.EncodeToString(nonceRaw)
	replies := make(chan qaReply, 64)
	assetFS := application.AssetFileServerFS(frontendAssets)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__qa/native-switch-result" {
			assetFS.ServeHTTP(w, r)
			return
		}
		if r.Method != "POST" || r.Header.Get("X-Dotway-QA-Nonce") != nonce {
			http.Error(w, "denied", 403)
			return
		}
		var reply qaReply
		if json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&reply) != nil {
			http.Error(w, "bad report", 400)
			return
		}
		select {
		case replies <- reply:
			w.WriteHeader(204)
		default:
			http.Error(w, "report queue full", 503)
		}
	})
	prefs := &PreferenceStore{path: filepath.Join(out, "preferences.json"), current: defaultPreferences()}
	app := application.New(application.Options{Name: "Dotway Native Live QA", Assets: application.AssetOptions{Handler: handler}, Windows: application.WindowsOptions{DisableQuitOnLastWindowClosed: true, WebviewUserDataPath: filepath.Join(out, "webview")}})
	wm := NewWindowManager(app, prefs)
	w := app.Window.NewWithOptions(application.WebviewWindowOptions{Name: "qa-live", Title: "Dotway hidden live smoke", Width: 420, Height: 560, Hidden: true, DisableResize: true, URL: "/?window=main", Windows: application.WindowsWindow{HiddenOnTaskbar: true}})
	ui := NewUIService(app, controller, prefs, wm, "0.2.0-qa", "https://uat.trydotway.com", origin)
	manager = agentctl.NewConnectionManager(guarded, func(r agentctl.ConnectionResult) {
		app.Event.Emit("dotway:enrollment", EnrollmentEvent{OK: r.Err == nil, Message: r.Message()})
	})
	ui.connections = manager
	app.RegisterService(application.NewService(ui))
	h := &qaNativeHarness{app: app, window: w, ui: ui, replies: replies, resultNonce: nonce}
	ready := make(chan struct{})
	var once sync.Once
	w.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) { once.Do(func() { close(ready) }) })
	scenario, cancelScenario := context.WithTimeout(context.Background(), 120*time.Second)
	scenarioCancel = cancelScenario
	scenarioDone = make(chan qaLiveOutcome, 1)
	appReturned := make(chan struct{})
	go func() {
		scenarioDone <- qaRunLiveScenario(scenario, h, ready, controller)
		select {
		case <-appReturned:
			return
		default:
			if app.Context().Err() == nil {
				app.Quit()
			}
		}
	}()
	err = app.Run()
	close(appReturned)
	if err != nil {
		runErr = fmt.Errorf("LIVE native app: %w", err)
	}
}
