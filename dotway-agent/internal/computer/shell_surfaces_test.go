package computer

import (
	"context"
	"testing"
)

func TestShellSurfacesDefaultMasked(t *testing.T) {
	ctx := context.Background()
	if shellSurfacesVisible(ctx) {
		t.Fatal("shell surfaces must be masked without an explicit policy")
	}
	if !shellSurfacesVisible(WithShellSurfaces(ctx, true)) {
		t.Fatal("visible policy was not applied")
	}
	if shellSurfacesVisible(WithShellSurfaces(WithShellSurfaces(ctx, true), false)) {
		t.Fatal("a later masked policy must win")
	}
}

func TestWindowsShellSurfaceRequiresSystemExplorer(t *testing.T) {
	explorer := ScopeIdentity("windows", `c:\windows\explorer.exe`)
	shell := Window{PID: 42, ScopeID: explorer, ProcessName: "explorer.exe"}
	for _, class := range []string{"Shell_TrayWnd", "Shell_SecondaryTrayWnd", "Progman", "WorkerW"} {
		if !windowsShellSurface(class, shell, explorer) {
			t.Fatalf("%s owned by the system Explorer was not a shell surface", class)
		}
	}
	impostor := shell
	impostor.ScopeID = ScopeIdentity("windows", `c:\users\x\explorer.exe`)
	elevated := shell
	elevated.Elevated = true
	for name, c := range map[string]struct {
		class    string
		w        Window
		explorer string
	}{
		"other class":             {"CabinetWClass", shell, explorer},
		"borrowed class":          {"Shell_TrayWnd", impostor, explorer},
		"elevated":                {"Progman", elevated, explorer},
		"no pid":                  {"Progman", Window{ScopeID: explorer}, explorer},
		"unknown system root":     {"Progman", shell, ""},
		"unidentified window":     {"Progman", Window{PID: 42}, explorer},
		"empty class":             {"", shell, explorer},
		"case differs from Win32": {"shell_traywnd", shell, explorer},
	} {
		if windowsShellSurface(c.class, c.w, c.explorer) {
			t.Fatalf("%s was revealed as a shell surface", name)
		}
	}
}

func TestX11ShellSurfaceRequiresVerifiedDockOwner(t *testing.T) {
	panel := Window{PID: 7, ScopeID: "x11:/usr/bin/xfce4-panel", ProcessName: "xfce4-panel"}
	if !x11ShellSurface(true, panel) {
		t.Fatal("verified dock window was not a shell surface")
	}
	for name, c := range map[string]struct {
		typed bool
		w     Window
	}{
		"normal window": {false, panel},
		"unverified":    {true, Window{}},
		"root owned":    {true, Window{PID: 7, ScopeID: "x", ProcessName: "panel", Elevated: true}},
		"dotway agent":  {true, Window{PID: 7, ScopeID: "x", ProcessName: "dotway-agent"}},
		"dotway app":    {true, Window{PID: 7, ScopeID: "x", ProcessName: "Dotway-Desktop.exe"}},
	} {
		if x11ShellSurface(c.typed, c.w) {
			t.Fatalf("%s was revealed as a shell surface", name)
		}
	}
}

func TestDarwinShellSurfaceKeepsFinderWindowsMasked(t *testing.T) {
	if !darwinShellSurface(darwinDockPath, 20, 9, 1) || !darwinShellSurface(darwinDockPath, -2147483624, 9, 1) {
		t.Fatal("Dock bar or desktop picture was not a shell surface")
	}
	if !darwinShellSurface(darwinFinderPath, darwinDesktopIconLevel, 9, 1) {
		t.Fatal("Finder desktop-icon layer was not a shell surface")
	}
	for name, c := range map[string]struct {
		path       string
		layer, pid int
	}{
		"finder window":  {darwinFinderPath, 0, 9},
		"finder panel":   {darwinFinderPath, 3, 9},
		"other app":      {"/Applications/Notes.app/Contents/MacOS/Notes", -2147483624, 9},
		"lookalike dock": {"/tmp/Dock.app/Contents/MacOS/Dock", 20, 9},
		"no pid":         {darwinDockPath, 20, 0},
		"self":           {darwinDockPath, 20, 1},
	} {
		if darwinShellSurface(c.path, c.layer, c.pid, 1) {
			t.Fatalf("%s was revealed as a shell surface", name)
		}
	}
}
