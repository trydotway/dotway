package tools

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"dotway.dev/agent/internal/computer"
	"golang.org/x/sys/windows"
)

// Only the launched process and its job-owned descendants can be selected.
func readbackWindowInJob(pid int, job windows.Handle) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var inJob int32
	ok, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob").Call(uintptr(h), uintptr(job), uintptr(unsafe.Pointer(&inJob)))
	return ok != 0 && inJob != 0
}

// Explicit, isolated Windows desktop QA only. No account, service, credential
// or permission UI is used. The user must complete any normal browser welcome
// screen in a dedicated QA profile; the test does not bypass it.
func TestNativeBrowserNamedReadback(t *testing.T) {
	exe := os.Getenv("DOTWAY_NATIVE_READBACK_BROWSER")
	if exe == "" {
		t.Skip("set DOTWAY_NATIVE_READBACK_BROWSER on an idle authorized Windows desktop")
	}
	profile := os.Getenv("DOTWAY_NATIVE_READBACK_PROFILE")
	owned := profile == ""
	if owned {
		var err error
		profile, err = os.MkdirTemp("", "dotway-named-readback-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(profile)
	} else {
		// Explicit, dedicated, already-owner-approved profile only. Never
		// read or change profile preferences from this test.
		if !filepath.IsAbs(profile) || filepath.Base(profile) != "readback-profile" && filepath.Base(profile) != "firefox-profile" {
			t.Fatal("not a dedicated readback QA profile")
		}
		if s, e := os.Stat(profile); e != nil || !s.IsDir() {
			t.Fatal("dedicated profile not found")
		}
	}
	title := fmt.Sprintf("Dotway QA named readback %d", os.Getpid())
	var page strings.Builder
	fmt.Fprintf(&page, `<!doctype html><html lang="en"><title>%s</title>
<style>body{font:16px sans-serif} input{display:block;width:400px;height:28px;margin:4px} .deep{padding:0;border:0}</style>
<h1>Local synthetic form</h1><input aria-label="Shallow field" value="synthetic shallow">`, title)
	for i := 0; i < 28; i++ {
		fmt.Fprintf(&page, `<section class="deep" role="group" aria-label="Nested group %d">`, i)
	}
	page.WriteString(`<input aria-label="Name" value="Synthetic Dotway">
<input aria-label="Server URL" id="qa-server-url" value="https://example.invalid/mcp">
<input aria-label="Duplicate field" value="first synthetic"><input aria-label="Duplicate field" value="second synthetic">
<input type="password" aria-label="Protected field" value="synthetic-protected">`)
	for range 28 {
		page.WriteString("</section>")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page.String()))
	})}
	go server.Serve(listener)
	defer server.Close()
	url := "http://" + listener.Addr().String() + "/"
	app := filepath.Base(exe)
	args := []string{"--user-data-dir=" + profile, "--window-size=1000,800", "--window-position=80,60", "--new-window", url}
	if strings.EqualFold(app, "firefox.exe") {
		args = []string{"-no-remote", "-profile", profile, "-width", "1000", "-height", "800", "-new-window", url}
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	cmd := exec.Command(exe, args...)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	err = windows.AssignProcessToJobObject(job, handle)
	windows.CloseHandle(handle)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	defer func() { _ = windows.TerminateJobObject(job, 0); _ = cmd.Wait() }()

	backend := computer.New()
	v := &visionRuntime{backend: backend, scopes: deviceGrant{}}
	var id string
	for until := time.Now().Add(20 * time.Second); id == "" && time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		if w, e := backend.(computer.WindowFinder).FindWindow(t.Context(), computer.AppTarget{App: app}, title); e == nil {
			// An unrelated window with same title is never selected.
			if w.WindowID != "" && readbackWindowInJob(w.PID, job) {
				id = w.WindowID
			}
		}
	}
	if id == "" {
		t.Fatal("dedicated synthetic browser window did not open (profile must be closed before test)")
	}
	_, state, _ := runV2(t, v, map[string]any{"contract": 2, "actions": []any{
		map[string]any{"type": "activate", "window_id": id},
		map[string]any{"type": "wait_for", "condition": map[string]any{"text_visible": "Server URL"}, "timeout_ms": 10000},
	}, "observe": map[string]any{"mode": "none"}})
	if state["status"] != "ready" {
		t.Fatalf("synthetic page not readable (owner welcome screen or UIA unavailable): %v", state["code"])
	}

	query := func(name string, depth, limit int) map[string]any {
		return map[string]any{"role": "edit", "name": name, "max_depth": depth, "limit": limit, "expected_window_id": id}
	}
	find := func(args map[string]any) ([]map[string]any, error) {
		r, e := v.desktopFindElements(t.Context(), args)
		if e != nil {
			return nil, e
		}
		return r.(map[string]any)["structuredContent"].(map[string]any)["elements"].([]map[string]any), nil
	}
	for _, field := range []struct{ name, value string }{
		{"Name", "Synthetic Dotway"}, {"Server URL", "https://example.invalid/mcp"},
	} {
		rows, e := find(query(field.name, 64, 2))
		if e != nil || len(rows) != 1 {
			t.Fatalf("exact field %q did not resolve once: %d / %v", field.name, len(rows), e)
		}
		ref := rows[0]["element_ref"].(string)
		_, result, _ := runV2(t, v, map[string]any{"contract": 2, "actions": []any{map[string]any{
			"type": "verify", "condition": map[string]any{"value_equals": map[string]any{"element_ref": ref, "value": field.value}},
		}}, "observe": map[string]any{"mode": "none"}})
		if result["status"] != "ready" {
			t.Fatalf("exact field %q verification failed: %v", field.name, result["code"])
		}
		t.Logf("%s exact value verification PASS", field.name)
	}
	if rows, e := find(query("Protected field", 64, 2)); e != nil || len(rows) != 0 {
		t.Fatalf("protected field discovery returned data: %d / %v", len(rows), e)
	}
	if _, e := find(query("Duplicate field", 64, 1)); e == nil {
		t.Fatal("ambiguous exact edit truncated to first")
	}
	rows, e := find(query("Duplicate field", 64, 2))
	if e != nil || len(rows) != 2 {
		t.Fatalf("duplicate disclosure must show ambiguity: %d / %v", len(rows), e)
	}
	for _, row := range rows {
		if _, e := v.desktopReadValue(t.Context(), map[string]any{"element_ref": row["element_ref"]}); e == nil {
			t.Fatal("ambiguous reference returned value")
		}
	}
	wrong := query("Server URL", 64, 2)
	wrong["expected_window_id"] = strings.Repeat("f", 32)
	if _, e := find(wrong); e == nil {
		t.Fatal("wrong native window assertion accepted")
	}
}
