package main

import (
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseOriginPair(t *testing.T) {
	for _, tc := range []struct {
		gateway, portal, wantGateway, wantPortal string
		valid                                    bool
	}{
		{"", "", "", "", true},
		{" https://MCP-UAT.trydotway.com/ ", "https://uat.trydotway.com/", "https://mcp-uat.trydotway.com", "https://uat.trydotway.com", true},
		{"https://mcp.example", "", "", "", false},
		{"", "https://portal.example", "", "", false},
		{"http://mcp.example", "https://portal.example", "", "", false},
		{"https://user:secret@mcp.example", "https://portal.example", "", "", false},
		{"https://mcp.example/path", "https://portal.example", "", "", false},
		{"https://mcp.example?x=y", "https://portal.example", "", "", false},
		{"https://mcp.example?", "https://portal.example", "", "", false},
		{"https://mcp.example#fragment", "https://portal.example", "", "", false},
		{"https://mcp.example", "https://:443", "", "", false},
	} {
		gateway, portal, err := releaseOrigins(tc.gateway, tc.portal)
		if (err == nil) != tc.valid || (tc.valid && (gateway != tc.wantGateway || portal != tc.wantPortal)) {
			t.Errorf("origins %q/%q = %q/%q, %v", tc.gateway, tc.portal, gateway, portal, err)
		}
	}
}

func TestReleaseEnvironmentIsExplicitAndExportScoped(t *testing.T) {
	source := t.TempDir()
	dir := filepath.Join(source, "dotway-desktop")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "zz_release_environment.go")
	if err := stageReleaseOrigins(source, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unconfigured build wrote defaults")
	}
	if err := stageReleaseOrigins(source, "https://mcp-uat.example", "https://uat.example"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), path, raw, parser.AllErrors); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`releaseGatewayOrigin = "https://mcp-uat.example"`, `releasePortalOrigin = "https://uat.example"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("generated source missing %s", want)
		}
	}
	if err := stageReleaseOrigins(source, "https://different.example", "https://different-portal.example"); err == nil {
		t.Fatal("overwrote an existing source file")
	}
	again, err := os.ReadFile(path)
	if err != nil || string(again) != string(raw) {
		t.Fatal("existing environment source changed")
	}
}

// GNOME matches a window with the menu entry, and so with its name and icon, by
// one id. Both parts of Dotway that open a window have to use it.
func TestLinuxWindowsBelongToTheLauncher(t *testing.T) {
	const id = "app.dotway.desktop"
	root := filepath.Join("..", "..", "..")
	for name, want := range map[string]string{
		"dotway-desktop/build/linux/dotway.desktop":                    "\nStartupWMClass=" + id + "\n",
		"dotway-desktop/wails_main.go":                                 `ApplicationID: "` + id + `"`,
		"dotway-agent/internal/computer/wayland_badge_window_linux.go": `badgeAppID  = "` + id + `"`,
	} {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || !strings.Contains(string(raw), want) {
			t.Errorf("%s does not say %q: %v", name, want, err)
		}
	}
}

func TestLinuxLauncherContainsMatchingIcon(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	launcherPath := filepath.Join(source, "dotway-desktop", "build", "linux", "dotway.desktop")
	iconPath := filepath.Join(source, filepath.FromSlash(appIcon))
	for _, dir := range []string{filepath.Dir(launcherPath), filepath.Dir(iconPath)} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	launcher := "[Desktop Entry]\nType=Application\nName=Dotway\nExec=/usr/lib/dotway/dotway\nIcon=dotway\nTerminal=false\nStartupWMClass=app.dotway.desktop\n"
	if err := os.WriteFile(launcherPath, []byte(launcher), 0644); err != nil {
		t.Fatal(err)
	}
	artwork := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	artwork.SetNRGBA(16, 16, color.NRGBA{R: 250, G: 146, B: 5, A: 255})
	f, err := os.Create(iconPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, artwork); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stageLinuxLauncher(source, root); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "usr", "share", "applications", "dotway.desktop"))
	if err != nil || string(got) != launcher {
		t.Fatalf("launcher changed: %s, %v", got, err)
	}
	installed, err := os.Open(filepath.Join(root, "usr", "share", "pixmaps", "dotway.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer installed.Close()
	config, err := png.DecodeConfig(installed)
	if err != nil || config.Width != 256 || config.Height != 256 {
		t.Fatalf("icon config: %+v, %v", config, err)
	}
}
