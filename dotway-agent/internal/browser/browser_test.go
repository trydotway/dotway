package browser

import (
	"runtime"
	"testing"
)

func TestHasScreen(t *testing.T) {
	ssh := map[string]string{"SSH_CONNECTION": "10.0.0.2 5 10.0.0.1 22"}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{"SSH_CONNECTION": ssh["SSH_CONNECTION"]}
		for key, value := range extra {
			out[key] = value
		}
		return out
	}
	for _, tc := range []struct {
		goos string
		env  map[string]string
		want bool
	}{
		{"linux", nil, false},
		{"linux", ssh, false},
		{"linux", map[string]string{"DISPLAY": ":0"}, true},
		{"linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, true},
		{"linux", with(map[string]string{"DISPLAY": ":10"}), true},             // VNC started over SSH
		{"linux", with(map[string]string{"DISPLAY": "localhost:10.0"}), false}, // ssh -X
		{"windows", nil, true},
		{"windows", ssh, false},
		{"darwin", map[string]string{"SSH_TTY": "/dev/ttys001"}, false},
	} {
		if got := HasScreen(tc.goos, func(key string) string { return tc.env[key] }); got != tc.want {
			t.Errorf("%s %v: %v", tc.goos, tc.env, got)
		}
	}
}

func TestEditorBrowser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper exists on the remote side only, which is Linux or macOS")
	}
	for value, want := range map[string]bool{
		"/home/a/.vscode-server/bin/1/bin/helpers/browser.sh": true,
		"firefox": false, "/usr/bin/w3m": false, "": false,
	} {
		if got := editorBrowser(func(string) string { return value }) != ""; got != want {
			t.Errorf("%q: %v", value, got)
		}
	}
}
