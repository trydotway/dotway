//go:build linux && !server && native_help_qa

package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/bits"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"dotway.dev/desktop/internal/agentctl"
)

// This opt-in native illustration fixture never opens a real Core profile,
// registers a service, approves enrollment, or sends input to the user's display.
// The runner supplies a private Xvfb display, bus and config directories.
func init() {
	if os.Getenv("DOTWAY_NATIVE_HELP_FIXTURE") == "" || len(os.Args) < 2 || strings.HasPrefix(os.Args[1], "-test.") {
		return
	}
	op := os.Args[1]
	if (op == "service" || op == "computer-use") && len(os.Args) > 2 {
		op += " " + os.Args[2]
	}
	path := os.Getenv("DOTWAY_NATIVE_HELP_FIXTURE")
	raw, err := os.ReadFile(path)
	if err != nil {
		os.Exit(95)
	}
	on := strings.TrimSpace(string(raw)) == "on"
	switch op {
	case "status":
		state := "stopped"
		if on {
			state = "ready"
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"enrolled": true, "connection_wanted": on, "gateway": "https://mcp-uat.trydotway.com",
			"lifecycle": map[string]any{"state": state},
			"service":   map[string]any{"installed": true, "enabled": true, "running": on, "manager": "systemd-user"},
		})
	case "diagnostics":
		fmt.Print("{\"version\":\"0.2.0-qa\",\"config\":{\"state\":\"valid\"},\"attention\":[]}")
	case "computer-use status":
		fmt.Print("disabled")
	case "activity":
		fmt.Print("{\"type\":\"dotway-activity-export\",\"schema\":2,\"records\":0}\n")
	case "service start":
		err = os.WriteFile(path, []byte("on\n"), 0600)
	case "service stop":
		err = os.WriteFile(path, []byte("off\n"), 0600)
	default:
		fmt.Fprintln(os.Stderr, "unsupported illustration fixture operation")
		os.Exit(96)
	}
	if err != nil {
		os.Exit(97)
	}
	os.Exit(0)
}

// Preserve the production UIService and frontend. Only the device label uses
// example data, preventing the host's real name from appearing in Help.
type nativeHelpService struct{ *UIService }

func (s *nativeHelpService) Snapshot(ctx context.Context) AppSnapshot {
	v := s.UIService.Snapshot(ctx)
	v.DeviceName = "Demo Computer"
	return v
}

func (s *nativeHelpService) DetailedSnapshot(ctx context.Context) AppSnapshot {
	v := s.UIService.DetailedSnapshot(ctx)
	v.DeviceName = "Demo Computer"
	return v
}

type nativeHelpReply struct {
	ID    string `json:"id"`
	Value string `json:"value"`
	Error string `json:"error"`
}

type nativeHelpHarness struct {
	window  *application.WebviewWindow
	replies chan nativeHelpReply
	token   string
	seq     int
	out     string
	records []map[string]any
}

func (h *nativeHelpHarness) eval(expression string) (map[string]any, error) {
	h.seq++
	id := strconv.Itoa(h.seq)
	quotedID, _ := json.Marshal(id)
	nonce, _ := json.Marshal(h.token)
	code := "(async()=>{const reply={id:" + string(quotedID) + "};try{const value=await (" + expression + ");reply.value=JSON.stringify(value);}catch(e){reply.error=String(e);}await fetch('/__qa/native-help-result',{method:'POST',headers:{'Content-Type':'application/json','X-Dotway-QA-Nonce':" + string(nonce) + "},body:JSON.stringify(reply)});})()"
	h.window.ExecJS(code)
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	for {
		select {
		case reply := <-h.replies:
			if reply.ID != id {
				continue
			}
			if reply.Error != "" {
				return nil, errors.New(reply.Error)
			}
			var value map[string]any
			err := json.Unmarshal([]byte(reply.Value), &value)
			return value, err
		case <-timer.C:
			return nil, errors.New("native Help JavaScript response deadline")
		}
	}
}

const nativeHelpDOM = `(()=>{const b=document.querySelector('#connection-switch');return {ready:!!document.querySelector('.app-window'),state:document.querySelector('#connection-state')?.textContent,checked:b?.getAttribute('aria-checked'),busy:b?.getAttribute('aria-busy'),device:document.querySelector('#device-meta')?.textContent,mode:document.querySelector('.main-window')?.getAttribute('data-view'),tab:document.querySelector('[data-tab].active')?.getAttribute('data-tab'),heading:document.querySelector('.settings-section-header')?.textContent.trim(),toast:document.querySelector('#toast')?.className,activity:document.querySelector('#activity-log')?.textContent}})()`

func (h *nativeHelpHarness) wait(description string, predicate func(map[string]any) bool) (map[string]any, error) {
	deadline := time.Now().Add(20 * time.Second)
	var last map[string]any
	for time.Now().Before(deadline) {
		value, err := h.eval(nativeHelpDOM)
		if err != nil {
			return nil, err
		}
		last = value
		if predicate(value) {
			return value, nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	return last, fmt.Errorf("native Help state %s did not settle: %v", description, last)
}

func (h *nativeHelpHarness) capture(file, title string, dom map[string]any) error {
	// This is only the runner-owned display; no user display is consulted.
	tree, err := exec.Command("xwininfo", "-root", "-tree").Output()
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^\s*(0x[0-9a-fA-F]+) "` + regexp.QuoteMeta(title) + `"(?:\s|:)`)
	matches := re.FindAllStringSubmatch(string(tree), -1)
	if len(matches) != 1 {
		return fmt.Errorf("expected one owned %s window, got %d", title, len(matches))
	}
	if _, err := h.eval("(async()=>{await document.fonts.ready;await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));return {paintScheduled:true}})()"); err != nil {
		return err
	}
	xwd := filepath.Join(h.out, strings.TrimSuffix(file, ".png")+".xwd")
	deadline := time.Now().Add(5 * time.Second)
	for {
		time.Sleep(250 * time.Millisecond)
		if data, err := exec.Command("xwd", "-silent", "-id", matches[0][1], "-out", xwd).CombinedOutput(); err != nil {
			return fmt.Errorf("capture native window: %w: %s", err, data)
		}
		err := nativeHelpEncodePNG(xwd, filepath.Join(h.out, file))
		if errors.Is(err, errNativeHelpPaintPending) && time.Now().Before(deadline) {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	_ = os.Remove(xwd)
	h.records = append(h.records, map[string]any{"file": file, "window": title, "dom": dom})
	return nil
}

var errNativeHelpPaintPending = errors.New("native Help frame has not painted")

// Encode the Xvfb TrueColor dump losslessly using the Go standard library;
// this does not crop, redraw, mask, or otherwise alter the native pixels.
func nativeHelpEncodePNG(source, target string) error {
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if len(raw) < 100 {
		return errors.New("short XWD capture")
	}
	var header [25]uint32
	for i := range header {
		header[i] = binary.BigEndian.Uint32(raw[i*4 : i*4+4])
	}
	width, height, stride := int(header[4]), int(header[5]), int(header[12])
	start := int(header[0]) + int(header[19])*12
	if header[1] != 7 || header[2] != 2 || (header[3] != 24 && header[3] != 32) || header[11] != 32 || header[13] != 4 ||
		width < 1 || width > 4096 || height < 1 || height > 4096 || stride < width*4 ||
		start < 100 || start+stride*height > len(raw) {
		return errors.New("unsupported native TrueColor XWD format")
	}
	var order binary.ByteOrder = binary.LittleEndian
	if header[7] == 1 {
		order = binary.BigEndian
	} else if header[7] != 0 {
		return errors.New("invalid XWD byte order")
	}
	channel := func(pixel, mask uint32) uint8 {
		if mask == 0 {
			return 0
		}
		shift := bits.TrailingZeros32(mask)
		return uint8(((pixel & mask) >> shift) * 255 / (mask >> shift))
	}
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			offset := start + y*stride + x*4
			pixel := order.Uint32(raw[offset : offset+4])
			canvas.SetNRGBA(x, y, color.NRGBA{R: channel(pixel, header[14]), G: channel(pixel, header[15]), B: channel(pixel, header[16]), A: 255})
		}
	}
	// DOM readiness precedes the first compositor frame. Our fixture has a
	// fixed dark theme; require its painted titlebar and visible title glyphs.
	corner := canvas.NRGBAAt(5, 5)
	bright := 0
	for y := 5; y < 42; y++ {
		for x := 12; x < 200; x++ {
			c := canvas.NRGBAAt(x, y)
			if int(c.R)+int(c.G)+int(c.B) > 500 {
				bright++
			}
		}
	}
	if int(corner.R)+int(corner.G)+int(corner.B) > 288 || bright < 50 {
		return errNativeHelpPaintPending
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	encodeErr := png.Encode(out, canvas)
	return errors.Join(encodeErr, out.Close())
}

func (h *nativeHelpHarness) click(selector string) error {
	quoted, _ := json.Marshal(selector)
	_, err := h.eval("(()=>{const e=document.querySelector(" + string(quoted) + ");if(!e)throw new Error('missing control');e.click();return {clicked:true}})()")
	return err
}

func (h *nativeHelpHarness) run(wm *WindowManager) error {
	dom, err := h.wait("OFF", func(v map[string]any) bool {
		return v["state"] == "Stopped" && v["checked"] == "false" && v["device"] == "Demo Computer · UAT"
	})
	if err != nil {
		return err
	}
	if err = h.capture("connection-off.png", "Dotway", dom); err != nil {
		return err
	}
	if err = h.click("#connection-switch"); err != nil {
		return err
	}
	dom, err = h.wait("Connected", func(v map[string]any) bool {
		return v["state"] == "Connected" && v["checked"] == "true" && v["busy"] == "false" && !strings.Contains(fmt.Sprint(v["toast"]), "visible")
	})
	if err != nil {
		return err
	}
	// The standard toast auto-hides; wait for it without modifying the frontend.
	time.Sleep(3500 * time.Millisecond)
	if err = h.capture("connection-on.png", "Dotway", dom); err != nil {
		return err
	}
	if err = h.click("#more-button"); err != nil {
		return err
	}
	if err = h.click("[data-menu=advanced]"); err != nil {
		return err
	}
	dom, err = h.wait("Advanced", func(v map[string]any) bool {
		return v["mode"] == "advanced" && strings.Contains(fmt.Sprint(v["activity"]), "Demo Computer")
	})
	if err != nil {
		return err
	}
	if err = h.capture("advanced-view.png", "Dotway", dom); err != nil {
		return err
	}
	if err = h.click("#more-button"); err != nil {
		return err
	}
	if err = h.click("[data-menu=settings]"); err != nil {
		return err
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		wm.mu.Lock()
		settings := wm.settings
		wm.mu.Unlock()
		if settings != nil {
			h.window = settings
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, item := range []struct{ tab, file string }{
		{"general", "general-settings.png"}, {"updates", "updates-settings.png"}, {"privacy", "privacy-settings.png"}, {"diagnostics", "diagnostics.png"},
	} {
		if item.tab != "general" {
			if err = h.click("[data-tab=" + item.tab + "]"); err != nil {
				return err
			}
		}
		dom, err = h.wait(item.tab, func(v map[string]any) bool {
			return v["tab"] == item.tab && v["heading"] != nil && v["heading"] != ""
		})
		if err != nil {
			return err
		}
		if item.tab == "general" {
			got, err := h.eval(`(()=>({language:document.querySelector('#language')?.value,show:document.querySelector('#show-window')?.checked,theme:document.querySelector('#theme')?.value,duplicate:!!document.querySelector('#auto-updates,#channel'),startup:!!document.querySelector('#connect-startup'),launch:!!document.querySelector('#launch-login')}))()`)
			if err != nil || got["language"] != "en-US" || got["show"] != false || got["theme"] != "dark" || got["duplicate"] != false || got["startup"] != true || got["launch"] != true {
				return fmt.Errorf("RC7 native General controls: %v (%v)", got, err)
			}
			if err = h.click("#show-window"); err != nil {
				return err
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				got, err = h.eval(`(()=>({show:document.querySelector('#show-window')?.checked}))()`)
				if err == nil && got["show"] == true && wm.prefs.Get().ShowWindowOnStartup {
					break
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("RC7 native startup preference did not persist: %v", err)
				}
				time.Sleep(100 * time.Millisecond)
			}
			if err = h.click("#show-window"); err != nil {
				return err
			}
			deadline = time.Now().Add(5 * time.Second)
			for wm.prefs.Get().ShowWindowOnStartup {
				if time.Now().After(deadline) {
					return errors.New("RC7 native startup preference did not restore")
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		if item.tab == "updates" {
			got, err := h.eval(`(()=>({auto:document.querySelector('#updates-auto')?.checked,channel:document.querySelector('#updates-channel')?.value,check:!!document.querySelector('#check-updates'),release:!!document.querySelector('#open-releases')}))()`)
			if err != nil || got["auto"] != true || got["channel"] != "stable" || got["check"] != true || got["release"] != true {
				return fmt.Errorf("RC7 native Updates controls: %v (%v)", got, err)
			}
		}
		if err = h.capture(item.file, "Dotway Settings", dom); err != nil {
			return err
		}
	}
	return nil
}

func TestMain(m *testing.M) {
	if os.Getenv("DOTWAY_NATIVE_HELP_OUT") == "" {
		os.Exit(m.Run())
	}
	// GTK and Wails pin their initial native thread. Go testing normally calls
	// tests on another goroutine, so this opt-in native run belongs in TestMain.
	watchdog := time.AfterFunc(90*time.Second, func() { os.Exit(98) })
	if err := runNativeHelpLinux(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	watchdog.Stop()
	fmt.Println("PASS native Help capture")
	os.Exit(0)
}

func runNativeHelpLinux() error {
	out := os.Getenv("DOTWAY_NATIVE_HELP_OUT")
	if os.Getenv("DOTWAY_NATIVE_HELP_PRIVATE_DISPLAY") != "1" || os.Getenv("DISPLAY") == "" || os.Getenv("XAUTHORITY") == "" {
		return errors.New("private authenticated display is required")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		return err
	}
	fixture := filepath.Join(out, "fixture-state")
	if err := os.WriteFile(fixture, []byte("off\n"), 0600); err != nil {
		return err
	}
	if err := os.Setenv("DOTWAY_NATIVE_HELP_FIXTURE", fixture); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	typ := reflect.TypeOf((*nativeHelpService)(nil))
	for i := 0; i < typ.NumMethod(); i++ {
		method := typ.Method(i)
		hash := fnv.New32a()
		_, _ = hash.Write([]byte("main.UIService." + method.Name))
		application.RegisterBindingMethodID(method.Func.Interface(), hash.Sum32())
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	controller, err := agentctl.New(agentctl.Config{AgentPath: exe, StateDir: filepath.Join(out, "unused-profile"), ServerURL: "https://mcp-uat.trydotway.com"})
	if err != nil {
		return err
	}
	prefs := &PreferenceStore{path: filepath.Join(out, "preferences.json"), current: defaultPreferences()}
	prefs.current.Theme = ThemeDark
	nonce := make([]byte, 24)
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	token := hex.EncodeToString(nonce)
	replies := make(chan nativeHelpReply, 32)
	assets := application.AssetFileServerFS(frontendAssets)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__qa/native-help-result" {
			assets.ServeHTTP(w, r)
			return
		}
		if r.Method != "POST" || r.Header.Get("X-Dotway-QA-Nonce") != token {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		var reply nativeHelpReply
		if json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&reply) != nil {
			http.Error(w, "invalid report", http.StatusBadRequest)
			return
		}
		select {
		case replies <- reply:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "queue full", http.StatusServiceUnavailable)
		}
	})
	app := application.New(application.Options{
		Name: "Dotway Native Help Fixture", Description: "Private native documentation capture",
		Assets: application.AssetOptions{Handler: handler},
		Linux:  application.LinuxOptions{ProgramName: "dotway-native-help-qa"},
	})
	wm := NewWindowManager(app, prefs)
	window := wm.CreateMain()
	ui := NewUIService(app, controller, prefs, wm, "0.2.0-qa", "https://portal-uat.trydotway.com", "https://mcp-uat.trydotway.com")
	app.RegisterService(application.NewService(&nativeHelpService{UIService: ui}))
	h := &nativeHelpHarness{window: window, replies: replies, token: token, out: out}
	ready := make(chan struct{})
	var once sync.Once
	window.OnWindowEvent(events.Common.WindowRuntimeReady, func(*application.WindowEvent) { once.Do(func() { close(ready) }) })
	done := make(chan error, 1)
	go func() {
		var runErr error
		select {
		case <-ready:
			runErr = h.run(wm)
		case <-time.After(25 * time.Second):
			runErr = errors.New("native Help runtime did not become ready")
		}
		record := map[string]any{
			"schema": 1, "kind": "native-help-illustration", "live_gateway_acceptance": false,
			"renderer": "Linux GTK4 + WebKitGTK 6 + Wails v3", "fixture": "synthetic Core CLI and example device label",
			"product_frontend_modified": false, "os_input_used": false, "images": h.records,
		}
		if runErr != nil {
			record["error"] = runErr.Error()
		}
		raw, _ := json.MarshalIndent(record, "", "  ")
		if e := os.WriteFile(filepath.Join(out, "capture-provenance.json"), append(raw, '\n'), 0600); e != nil && runErr == nil {
			runErr = e
		}
		done <- runErr
		app.Quit()
	}()
	if err = app.Run(); err != nil {
		return err
	}
	select {
	case err = <-done:
		if err != nil {
			return err
		}
	case <-time.After(3 * time.Second):
		return errors.New("native Help capture stopped before completion")
	}
	return nil
}
