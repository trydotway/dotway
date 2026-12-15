package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSanitizeRedactsCredentials(t *testing.T) {
	raw := "Authorization: Bearer abc123\nCookie: sid=xyz\n{\"password\":\"hunter2\",\"access_token\":\"tok\"}"
	safe := sanitize(raw, maxOutput)
	for _, secret := range []string{"abc123", "sid=xyz", "hunter2", `"tok"`} {
		if strings.Contains(safe, secret) {
			t.Fatalf("sanitized output contains %q: %s", secret, safe)
		}
	}
	if !strings.Contains(safe, "[REDACTED]") {
		t.Fatalf("sanitized output contains no redaction marker: %s", safe)
	}
}

func TestSimultaneousLeaseAcquisitionHasOneWinner(t *testing.T) {
	runtime := New(Config{Enabled: true, WriteEnabled: true, LockTTL: time.Minute})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, actor := range []string{"chatgpt", "claude"} {
		wg.Add(1)
		go func(actor string) {
			defer wg.Done()
			_, err := runtime.Session("acquire", "", actor)
			results <- err
		}(actor)
	}
	wg.Wait()
	close(results)
	successes := 0
	failures := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("successes=%d failures=%d", successes, failures)
	}
}

func TestCDPExistingChromeEndToEnd(t *testing.T) {
	endpoint, stopChrome := launchTestChrome(t)
	defer stopChrome()
	server := xrayTestServer()
	defer server.Close()

	runtime := New(Config{
		Enabled:      true,
		WriteEnabled: true,
		CDPEndpoint:  endpoint,
		LockTTL:      time.Minute,
	})
	defer runtime.Close()

	acquired, err := runtime.Session("acquire", "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	sessionID := acquired["structuredContent"].(map[string]any)["session_id"].(string)

	if _, err := runtime.Navigate(context.Background(), server.URL, sessionID, "alice"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := runtime.Snapshot(context.Background(), "", 20, true)
	if err != nil {
		t.Fatal(err)
	}
	snapshotText := resultText(snapshot)
	for _, expected := range []string{`heading "Demo"`, `textbox "Email"`, `button "Save"`, "[box="} {
		if !strings.Contains(snapshotText, expected) {
			t.Fatalf("snapshot missing %q:\n%s", expected, snapshotText)
		}
	}

	emailRef := findRef(t, runtime, "textbox")
	if _, err := runtime.Inspect(context.Background(), emailRef, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Fill(context.Background(), emailRef, "Email", "qa@example.test", false, false, sessionID, "alice"); err != nil {
		t.Fatal(err)
	}

	if _, err := runtime.Snapshot(context.Background(), "", 20, false); err != nil {
		t.Fatal(err)
	}
	saveRef := findRef(t, runtime, "Save")
	if _, err := runtime.Click(context.Background(), saveRef, "Save", "left", false, sessionID, "alice"); err != nil {
		t.Fatal(err)
	}
	afterClick, err := runtime.Snapshot(context.Background(), "", 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resultText(afterClick), "Saved qa@example.test") {
		t.Fatalf("click/fill state not reflected:\n%s", resultText(afterClick))
	}

	consoleResult := runtime.Console("debug", true)
	consoleText := resultText(consoleResult)
	if strings.Contains(consoleText, "console-secret") || !strings.Contains(consoleText, "[REDACTED]") {
		t.Fatalf("console redaction failed: %s", consoleText)
	}
	networkResult := runtime.Network(false, "/api")
	networkText := resultText(networkResult)
	if strings.Contains(networkText, "network-secret") || !strings.Contains(networkText, "/api") {
		t.Fatalf("network metadata/redaction failed: %s", networkText)
	}

	created, err := runtime.Tabs(context.Background(), "new", -1, server.URL+"?tab=2", sessionID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if created["structuredContent"].(map[string]any)["created"] != true {
		t.Fatalf("unexpected create result: %#v", created)
	}
	tabs, err := runtime.Tabs(context.Background(), "list", -1, "", sessionID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	newIndex := tabIndexWithURL(t, tabs, "tab=2")
	if _, err := runtime.Tabs(context.Background(), "select", newIndex, "", sessionID, "alice"); err != nil {
		t.Fatal(err)
	}
	// A tab can be listed at the destination URL before navigation commits.
	// Require the selected tab and its content, including after an initial blank page.
	ready, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	for {
		selectedSnapshot, err := runtime.Snapshot(ready, "", 20, false)
		if err != nil {
			t.Fatal(err)
		}
		text := resultText(selectedSnapshot)
		if strings.Contains(text, "tab=2") && strings.Contains(text, "Demo") {
			break
		}
		select {
		case <-ready.Done():
			t.Fatalf("selected tab snapshot is wrong: %s", text)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if _, err := runtime.Tabs(context.Background(), "close", newIndex, "", sessionID, "alice"); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	if _, err := runtime.Snapshot(cancelled, "", 20, false); err == nil {
		t.Fatal("expected canceled snapshot to fail")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("canceled snapshot took %s", elapsed)
	}
}

func TestCDPDisconnectReconnect(t *testing.T) {
	endpoint, stopChrome := launchTestChrome(t)
	defer stopChrome()

	runtime := New(Config{Enabled: true, CDPEndpoint: endpoint, LockTTL: time.Minute})
	if _, err := runtime.Snapshot(context.Background(), "", 5, false); err != nil {
		t.Fatal(err)
	}
	runtime.Close()
	if _, err := runtime.Snapshot(context.Background(), "", 5, false); err != nil {
		t.Fatalf("reconnect failed: %v", err)
	}
	runtime.Close()
}

func xrayTestServer() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html>
<html><body>
<h1>Demo</h1>
<label>Email <input id="email" aria-label="Email"></label>
<button id="save" onclick="document.getElementById('result').textContent='Saved '+document.getElementById('email').value">Save</button>
<div id="result"></div>
<script>
console.log('Authorization: Bearer console-secret');
fetch('/api?token=network-secret');
</script>
</body></html>`))
	})
	return httptest.NewServer(mux)
}

func launchTestChrome(t *testing.T) (string, func()) {
	t.Helper()
	executable := os.Getenv("DOTWAY_TEST_CHROME")
	if executable == "" {
		var err error
		executable, err = exec.LookPath("google-chrome")
		if err != nil {
			executable, err = exec.LookPath("chromium")
		}
		if err != nil {
			t.Skip("Chrome is required for CDP integration tests")
		}
	} else {
		if !filepath.IsAbs(executable) {
			t.Fatal("DOTWAY_TEST_CHROME must name an absolute executable path")
		}
		info, err := os.Stat(executable)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("DOTWAY_TEST_CHROME must name a regular file: %q: %v", executable, err)
		}
		executable, err = exec.LookPath(executable)
		if err != nil {
			t.Fatalf("DOTWAY_TEST_CHROME is not executable: %v", err)
		}
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	var stderr bytes.Buffer
	command := exec.Command(
		executable,
		"--headless=new",
		"--disable-gpu",
		"--disable-background-networking",
		"--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir="+filepath.Join(t.TempDir(), "chrome-profile"),
		"about:blank",
	)
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(exited)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			_ = command.Process.Kill()
			<-exited
		})
	}
	t.Cleanup(stop)

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatalf("Chrome %q exited before CDP startup: %v\nstderr: %s", executable, waitErr, stderr.String())
		default:
		}
		response, err := client.Get(endpoint + "/json/version")
		if err == nil {
			var payload map[string]any
			decodeErr := json.NewDecoder(response.Body).Decode(&payload)
			_ = response.Body.Close()
			if decodeErr == nil && payload["webSocketDebuggerUrl"] != "" {
				return endpoint, stop
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	stop()
	t.Fatalf("Chrome %q CDP did not start: %v\nstderr: %s", executable, waitErr, stderr.String())
	return "", func() {}
}

func resultText(result map[string]any) string {
	content, _ := result["content"].([]any)
	var output strings.Builder
	for _, raw := range content {
		item, _ := raw.(map[string]any)
		if item["type"] == "text" {
			text, _ := item["text"].(string)
			output.WriteString(text)
			output.WriteByte('\n')
		}
	}
	return output.String()
}

func findRef(t *testing.T, runtime *Runtime, query string) string {
	t.Helper()
	result, err := runtime.Find(context.Background(), query, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	matches := result["structuredContent"].(map[string]any)["matches"].([]map[string]any)
	for _, match := range matches {
		if ref, _ := match["ref"].(string); ref != "" {
			return ref
		}
	}
	t.Fatalf("no ref for %q: %#v", query, result)
	return ""
}

func tabIndexWithURL(t *testing.T, result map[string]any, needle string) int {
	t.Helper()
	tabs := result["structuredContent"].(map[string]any)["tabs"].([]map[string]any)
	for index, tab := range tabs {
		if strings.Contains(tab["url"].(string), needle) {
			return index
		}
	}
	t.Fatalf("no tab URL containing %q: %#v", needle, result)
	return -1
}
