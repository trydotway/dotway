//go:build !windows

package computer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Synthetic fixtures only: executables are inert scripts that are never run,
// and launches go through a recording fake.

func fixtureExe(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/false\n"), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func fixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func canonical(t *testing.T, p string) string {
	t.Helper()
	c, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type linuxFixture struct {
	user, sys, bin string
	cfg            linuxDesktopConfig
}

func newLinuxFixture(t *testing.T) linuxFixture {
	base := t.TempDir()
	f := linuxFixture{user: filepath.Join(base, "user", "applications"), sys: filepath.Join(base, "sys", "applications"), bin: filepath.Join(base, "bin")}
	for _, d := range []string{f.user, f.sys, f.bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.cfg = linuxDesktopConfig{Dirs: []string{f.user, f.sys}, SearchPath: []string{f.bin}, MaxEntries: 64}
	return f
}

func entry(name, exec string, extra ...string) string {
	lines := []string{"[Desktop Entry]", "Type=Application", "Name=" + name}
	if exec != "" {
		lines = append(lines, "Exec="+exec)
	}
	return strings.Join(append(lines, extra...), "\n") + "\n"
}

func TestDesktopLinuxResolverBindsOneExecutable(t *testing.T) {
	f := newLinuxFixture(t)
	exe := fixtureExe(t, f.bin, "fixture-sheets", 0o755)
	fixtureFile(t, f.user, "fixture-sheets.desktop", entry("Fixture Sheets", exe+" --calc %U", "Name[vi]=Bang tinh", "TryExec=fixture-sheets", "StartupWMClass=fixture-sheets", "[Desktop Action New]", "Exec=sh -c 'never parsed'"))
	want := canonical(t, exe)
	for _, query := range []string{"Fixture Sheets", "fixture sheets", "fixture-sheets", "FIXTURE-SHEETS.desktop"} {
		got, err := resolveLinuxDesktopApp(t.Context(), query, f.cfg)
		if err != nil || got.Path != want || got.EntryID != "fixture-sheets.desktop" || got.Identity != ScopeIdentity("x11", want) ||
			got.StartupWMClass != "fixture-sheets" || len(got.Args) != 1 || got.Args[0] != "--calc" {
			t.Fatalf("%q resolved %+v, %v", query, got, err)
		}
	}
	for _, query := range []string{"Bang tinh", "Sheets", "fixture"} {
		if _, err := resolveLinuxDesktopApp(t.Context(), query, f.cfg); !errors.Is(err, ErrAppNotFound) {
			t.Fatalf("%q must not match a localized or partial name: %v", query, err)
		}
	}
}

func TestDesktopLinuxResolverPrecedenceHiddenAndDepth(t *testing.T) {
	f := newLinuxFixture(t)
	sysExe := fixtureExe(t, f.bin, "sys-editor", 0o755)
	userExe := fixtureExe(t, f.bin, "user-editor", 0o755)
	fixtureFile(t, f.sys, "editor.desktop", entry("Editor", sysExe))
	fixtureFile(t, f.user, "editor.desktop", entry("Editor", userExe))
	got, err := resolveLinuxDesktopApp(t.Context(), "editor", f.cfg)
	if err != nil || got.Path != canonical(t, userExe) {
		t.Fatalf("higher-precedence entry must shadow the lower one: %+v, %v", got, err)
	}
	fixtureFile(t, f.sys, "notes.desktop", entry("Notes", sysExe))
	fixtureFile(t, f.user, "notes.desktop", entry("Notes", userExe, "Hidden=true"))
	if _, err := resolveLinuxDesktopApp(t.Context(), "notes", f.cfg); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("Hidden entry must remove the lower entry: %v", err)
	}
	if _, err := resolveLinuxDesktopApp(t.Context(), "Notes", f.cfg); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("Hidden entry must remove the name too: %v", err)
	}
	fixtureFile(t, f.sys, "vendor/tool.desktop", entry("Vendor Tool", sysExe))
	if got, err := resolveLinuxDesktopApp(t.Context(), "vendor-tool", f.cfg); err != nil || got.EntryID != "vendor-tool.desktop" {
		t.Fatalf("subdirectory desktop file ID: %+v, %v", got, err)
	}
	fixtureFile(t, f.sys, "a/b/deep.desktop", entry("Deep Tool", sysExe))
	if _, err := resolveLinuxDesktopApp(t.Context(), "Deep Tool", f.cfg); !errors.Is(err, ErrAppNotFound) {
		t.Fatalf("entries deeper than one subdirectory must not be scanned: %v", err)
	}
}

func TestDesktopLinuxResolverFailsClosed(t *testing.T) {
	decoyPath := t.TempDir()
	fixtureExe(t, decoyPath, "decoy", 0o755)
	t.Setenv("PATH", decoyPath)
	for _, tc := range []struct {
		name    string
		content func(exe string) string
		want    error
	}{
		{"positional literal argument", func(e string) string { return entry("Fixture App", e+" workbook.ods %U") }, ErrAppUnverifiable},
		{"quoted program", func(e string) string { return entry("Fixture App", `"`+e+`" %U`) }, ErrAppUnverifiable},
		{"shell command", func(string) string { return entry("Fixture App", "sh -c 'fixture'") }, ErrAppUnverifiable},
		{"command separator", func(e string) string { return entry("Fixture App", e+";true") }, ErrAppUnverifiable},
		{"substitution", func(e string) string { return entry("Fixture App", e+" $(id)") }, ErrAppUnverifiable},
		{"environment assignment", func(e string) string { return entry("Fixture App", "env A=1 "+e) }, ErrAppUnverifiable},
		{"escape", func(e string) string { return entry("Fixture App", e+`\s%U`) }, ErrAppUnverifiable},
		{"terminal", func(e string) string { return entry("Fixture App", e, "Terminal=true") }, ErrAppUnverifiable},
		{"no display helper", func(e string) string { return entry("Fixture App", e, "NoDisplay=true") }, ErrAppUnverifiable},
		{"dbus only", func(string) string { return entry("Fixture App", "", "DBusActivatable=true") }, ErrAppUnverifiable},
		{"missing TryExec", func(e string) string { return entry("Fixture App", e, "TryExec=not-installed") }, ErrAppUnverifiable},
		{"relative path", func(string) string { return entry("Fixture App", "bin/fixture-app") }, ErrAppUnverifiable},
		{"PATH-only program", func(string) string { return entry("Fixture App", "decoy") }, ErrAppUnverifiable},
		{"duplicate key", func(e string) string { return entry("Fixture App", e, "Exec="+e) }, ErrAppUnverifiable},
		{"malformed line", func(e string) string { return entry("Fixture App", e, "this line has no separator") }, ErrAppUnverifiable},
		{"oversized entry", func(e string) string {
			return entry("Fixture App", e, "Comment="+strings.Repeat("x", maxDesktopEntryLine-16), strings.Repeat("#"+strings.Repeat("y", 1000)+"\n", 70))
		}, ErrAppUnverifiable},
		{"overlong line", func(e string) string {
			return entry("Fixture App", e, "Comment="+strings.Repeat("x", maxDesktopEntryLine+1))
		}, ErrAppUnverifiable},
		{"link entry", func(e string) string {
			return strings.Replace(entry("Fixture App", e), "Type=Application", "Type=Link", 1)
		}, ErrAppNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLinuxFixture(t)
			exe := fixtureExe(t, f.bin, "fixture-app", 0o755)
			fixtureFile(t, f.user, "fixture-app.desktop", tc.content(exe))
			got, err := resolveLinuxDesktopApp(t.Context(), "Fixture App", f.cfg)
			if !errors.Is(err, tc.want) || got.Path != "" {
				t.Fatalf("resolved %+v, %v; want %v", got, err, tc.want)
			}
		})
	}
	t.Run("non-executable program", func(t *testing.T) {
		f := newLinuxFixture(t)
		exe := fixtureExe(t, f.bin, "fixture-app", 0o644)
		fixtureFile(t, f.user, "fixture-app.desktop", entry("Fixture App", exe))
		if _, err := resolveLinuxDesktopApp(t.Context(), "Fixture App", f.cfg); !errors.Is(err, ErrAppUnverifiable) {
			t.Fatalf("non-executable program accepted: %v", err)
		}
	})
}

func TestDesktopLinuxResolverAmbiguityAndBounds(t *testing.T) {
	f := newLinuxFixture(t)
	a := fixtureExe(t, f.bin, "app-a", 0o755)
	b := fixtureExe(t, f.bin, "app-b", 0o755)
	fixtureFile(t, f.user, "one.desktop", entry("Shared Name", a))
	fixtureFile(t, f.sys, "two.desktop", entry("Shared Name", b))
	if _, err := resolveLinuxDesktopApp(t.Context(), "Shared Name", f.cfg); !errors.Is(err, ErrAppAmbiguous) {
		t.Fatalf("two executables for one name must be ambiguous: %v", err)
	}
	// Two entries that resolve to the same canonical executable are one app.
	link := filepath.Join(f.bin, "app-a-link")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, f.sys, "two.desktop", entry("Shared Name", link))
	if got, err := resolveLinuxDesktopApp(t.Context(), "Shared Name", f.cfg); err != nil || got.Path != canonical(t, a) || got.EntryID != "one.desktop" {
		t.Fatalf("same canonical executable: %+v, %v", got, err)
	}
	// One eligible and one refused match fail closed.
	fixtureFile(t, f.sys, "two.desktop", entry("Shared Name", b+" --flag value"))
	if _, err := resolveLinuxDesktopApp(t.Context(), "Shared Name", f.cfg); !errors.Is(err, ErrAppUnverifiable) {
		t.Fatalf("a refused matching entry must fail closed: %v", err)
	}
	f.cfg.MaxEntries = 1 // two entries exist
	if _, err := resolveLinuxDesktopApp(t.Context(), "Shared Name", f.cfg); !errors.Is(err, ErrAppUnverifiable) {
		t.Fatalf("entry scan bound must fail closed: %v", err)
	}
	for _, q := range []string{"", "a/b", "..", "x\x00y", " lead", "trail ", "a:b"} {
		if _, err := resolveLinuxDesktopApp(t.Context(), q, f.cfg); !errors.Is(err, ErrAppNotFound) {
			t.Fatalf("invalid query %q: %v", q, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := resolveLinuxDesktopApp(ctx, "Shared Name", f.cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled resolution: %v", err)
	}
}

func TestDesktopApprovedLaunchGate(t *testing.T) {
	f := newLinuxFixture(t)
	exe := fixtureExe(t, f.bin, "fixture-sheets", 0o755)
	fixtureFile(t, f.user, "fixture-sheets.desktop", entry("Fixture Sheets", exe+" %F"))
	res, err := resolveLinuxDesktopApp(t.Context(), "Fixture Sheets", f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	var launched []string
	var launchedArgs [][]string
	launch := func(_ context.Context, path string, args []string) error {
		launched = append(launched, path)
		launchedArgs = append(launchedArgs, append([]string(nil), args...))
		return nil
	}
	res.Args = []string{"--calc"}
	if _, err := launchApprovedApp(t.Context(), res, func(string) bool { return false }, launch); !errors.Is(err, ErrScopeDenied) || len(launched) != 0 {
		t.Fatalf("unapproved identity launched: %v %v", err, launched)
	}
	id, err := launchApprovedApp(t.Context(), res, func(id string) bool { return id == ScopeIdentity("x11", canonical(t, exe)) }, launch)
	if err != nil || id != res.Identity || len(launched) != 1 || launched[0] != canonical(t, exe) ||
		len(launchedArgs) != 1 || len(launchedArgs[0]) != 1 || launchedArgs[0][0] != "--calc" {
		t.Fatalf("approved launch: %v %v %v %v", id, err, launched, launchedArgs)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := launchApprovedApp(ctx, res, nil, launch); !errors.Is(err, context.Canceled) || len(launched) != 1 {
		t.Fatalf("canceled launch dispatched: %v %v", err, launched)
	}
	if id, err := launchApprovedApp(t.Context(), res, nil, func(context.Context, string, []string) error { return errors.New("boom") }); err == nil || id != "" {
		t.Fatal("failed launch reported success")
	}
	if _, err := launchApprovedApp(t.Context(), resolvedDesktopApp{Path: exe}, nil, launch); !errors.Is(err, ErrAppUnverifiable) || len(launched) != 1 {
		t.Fatalf("identity-less resolution launched: %v", err)
	}
}

// ---------------------------------------------------------------- macOS

func xmlPlist(pairs map[string]any) string {
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n<plist version=\"1.0\">\n<dict>\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "\t<key>%s</key>\n", k)
		switch v := pairs[k].(type) {
		case bool:
			if v {
				b.WriteString("\t<true/>\n")
			} else {
				b.WriteString("\t<false/>\n")
			}
		case string:
			fmt.Fprintf(&b, "\t<string>%s</string>\n", v)
		}
	}
	b.WriteString("\t<key>CFBundleDocumentTypes</key>\n\t<array><dict><key>x</key><string>y</string></dict></array>\n</dict>\n</plist>\n")
	return b.String()
}

// binaryPlist encodes a flat dictionary of ASCII strings and booleans.
func binaryPlist(pairs map[string]any) []byte {
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var objects [][]byte
	str := func(s string) []byte {
		if len(s) < 15 {
			return append([]byte{0x50 | byte(len(s))}, s...)
		}
		return append([]byte{0x5F, 0x10, byte(len(s))}, s...)
	}
	n := len(keys)
	dict := []byte{0xD0 | byte(n)}
	for i := range keys {
		dict = append(dict, byte(1+i))
	}
	for i := range keys {
		dict = append(dict, byte(1+n+i))
	}
	objects = append(objects, dict)
	for _, k := range keys {
		objects = append(objects, str(k))
	}
	for _, k := range keys {
		switch v := pairs[k].(type) {
		case bool:
			if v {
				objects = append(objects, []byte{0x09})
			} else {
				objects = append(objects, []byte{0x08})
			}
		case string:
			objects = append(objects, str(v))
		}
	}
	out := []byte("bplist00")
	var offsets []uint16
	for _, o := range objects {
		offsets = append(offsets, uint16(len(out)))
		out = append(out, o...)
	}
	table := len(out)
	for _, o := range offsets {
		out = binary.BigEndian.AppendUint16(out, o)
	}
	trailer := make([]byte, 32)
	trailer[6], trailer[7] = 2, 1
	binary.BigEndian.PutUint64(trailer[8:], uint64(len(objects)))
	binary.BigEndian.PutUint64(trailer[16:], 0)
	binary.BigEndian.PutUint64(trailer[24:], uint64(table))
	return append(out, trailer...)
}

func fixtureBundle(t *testing.T, root, rel string, info []byte, exe string, mode os.FileMode) string {
	t.Helper()
	bundle := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Join(bundle, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), info, 0o644); err != nil {
		t.Fatal(err)
	}
	if exe != "" {
		fixtureExe(t, filepath.Join(bundle, "Contents", "MacOS"), exe, mode)
	}
	return bundle
}

func sheetsInfo(id, name string) map[string]any {
	return map[string]any{"CFBundleIdentifier": id, "CFBundleName": name, "CFBundleDisplayName": name + " Display",
		"CFBundleExecutable": "FixtureApp", "CFBundlePackageType": "APPL", "LSUIElement": false}
}

func TestDesktopDarwinResolverBindsOneBundle(t *testing.T) {
	apps, home := t.TempDir(), t.TempDir()
	cfg := darwinAppConfig{Dirs: []string{apps, home}, MaxBundles: 64}
	sheets := fixtureBundle(t, apps, "Fixture Sheets.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.sheets", "Fixture Sheets"))), "FixtureApp", 0o755)
	fixtureBundle(t, sheets, "Contents/Helpers/Helper.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.helper", "Fixture Sheets"))), "FixtureApp", 0o755)
	want := canonical(t, sheets)
	for _, q := range []string{"dev.dotway.fixture.sheets", "DEV.DOTWAY.FIXTURE.SHEETS", "Fixture Sheets", "fixture sheets display"} {
		got, err := resolveDarwinApp(t.Context(), q, cfg)
		if err != nil || got.Path != want || got.BundleID != "dev.dotway.fixture.sheets" || got.Identity != DarwinAppScopeID("dev.dotway.fixture.sheets") {
			t.Fatalf("%q resolved %+v, %v", q, got, err)
		}
	}
	if DarwinAppScopeID("DEV.Dotway.Fixture.Sheets") != DarwinAppScopeID("dev.dotway.fixture.sheets") {
		t.Fatal("bundle identity must ignore case")
	}
	group := fixtureBundle(t, apps, "Office Group/Fixture Calc.app", binaryPlist(sheetsInfo("dev.dotway.fixture.calc", "Fixture Calc")), "FixtureApp", 0o755)
	if got, err := resolveDarwinApp(t.Context(), "dev.dotway.fixture.calc", cfg); err != nil || got.Path != canonical(t, group) {
		t.Fatalf("binary plist in a group folder: %+v, %v", got, err)
	}
	fixtureBundle(t, apps, "a/b/Deep.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.deep", "Deep"))), "FixtureApp", 0o755)
	for _, q := range []string{"dev.dotway.fixture.deep", "dev.dotway.fixture.helper", "Sheets", "Fixture"} {
		if _, err := resolveDarwinApp(t.Context(), q, cfg); !errors.Is(err, ErrAppNotFound) {
			t.Fatalf("%q must not resolve (deep, nested or partial): %v", q, err)
		}
	}
}

func TestDesktopDarwinResolverFailsClosed(t *testing.T) {
	t.Run("duplicate copies", func(t *testing.T) {
		apps, home := t.TempDir(), t.TempDir()
		info := []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.sheets", "Fixture Sheets")))
		fixtureBundle(t, apps, "Fixture Sheets.app", info, "FixtureApp", 0o755)
		fixtureBundle(t, home, "Fixture Sheets.app", info, "FixtureApp", 0o755)
		if _, err := resolveDarwinApp(t.Context(), "dev.dotway.fixture.sheets", darwinAppConfig{Dirs: []string{apps, home}}); !errors.Is(err, ErrAppAmbiguous) {
			t.Fatalf("two copies of one bundle ID must be ambiguous: %v", err)
		}
	})
	t.Run("same name different bundles", func(t *testing.T) {
		apps := t.TempDir()
		fixtureBundle(t, apps, "One.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.one", "Shared"))), "FixtureApp", 0o755)
		fixtureBundle(t, apps, "Two.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.two", "Shared"))), "FixtureApp", 0o755)
		if _, err := resolveDarwinApp(t.Context(), "Shared", darwinAppConfig{Dirs: []string{apps}}); !errors.Is(err, ErrAppAmbiguous) {
			t.Fatalf("one name for two bundles must be ambiguous: %v", err)
		}
	})
	for _, tc := range []struct {
		name string
		info func() []byte
		exe  string
		mode os.FileMode
	}{
		{"agent application", func() []byte {
			i := sheetsInfo("dev.dotway.fixture.app", "Fixture App")
			i["LSUIElement"] = true
			return []byte(xmlPlist(i))
		}, "FixtureApp", 0o755},
		{"background only string", func() []byte {
			i := sheetsInfo("dev.dotway.fixture.app", "Fixture App")
			i["LSBackgroundOnly"] = "1"
			return []byte(xmlPlist(i))
		}, "FixtureApp", 0o755},
		{"not an application", func() []byte {
			i := sheetsInfo("dev.dotway.fixture.app", "Fixture App")
			i["CFBundlePackageType"] = "BNDL"
			return []byte(xmlPlist(i))
		}, "FixtureApp", 0o755},
		{"invalid bundle identifier", func() []byte { return []byte(xmlPlist(sheetsInfo("bad id", "Fixture App"))) }, "FixtureApp", 0o755},
		{"executable path escape", func() []byte {
			i := sheetsInfo("dev.dotway.fixture.app", "Fixture App")
			i["CFBundleExecutable"] = "../FixtureApp"
			return []byte(xmlPlist(i))
		}, "FixtureApp", 0o755},
		{"missing executable", func() []byte { return []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.app", "Fixture App"))) }, "", 0},
		{"non-executable", func() []byte { return []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.app", "Fixture App"))) }, "FixtureApp", 0o644},
		{"malformed XML", func() []byte { return []byte("<plist><dict><key>CFBundleName</key>") }, "FixtureApp", 0o755},
		{"entity declaration", func() []byte {
			return []byte(`<?xml version="1.0"?><!DOCTYPE plist [<!ENTITY x "y">]><plist><dict><key>CFBundleIdentifier</key><string>dev.dotway.fixture.app</string></dict></plist>`)
		}, "FixtureApp", 0o755},
		{"truncated binary", func() []byte { return binaryPlist(sheetsInfo("dev.dotway.fixture.app", "Fixture App"))[:40] }, "FixtureApp", 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apps := t.TempDir()
			fixtureBundle(t, apps, "Fixture App.app", tc.info(), tc.exe, tc.mode)
			got, err := resolveDarwinApp(t.Context(), "Fixture App", darwinAppConfig{Dirs: []string{apps}})
			if !errors.Is(err, ErrAppUnverifiable) || got.Path != "" {
				t.Fatalf("resolved %+v, %v", got, err)
			}
		})
	}
	t.Run("executable symlink outside bundle", func(t *testing.T) {
		apps, outside := t.TempDir(), t.TempDir()
		bundle := fixtureBundle(t, apps, "Fixture App.app", []byte(xmlPlist(sheetsInfo("dev.dotway.fixture.app", "Fixture App"))), "", 0)
		target := fixtureExe(t, outside, "elsewhere", 0o755)
		if err := os.Symlink(target, filepath.Join(bundle, "Contents", "MacOS", "FixtureApp")); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveDarwinApp(t.Context(), "Fixture App", darwinAppConfig{Dirs: []string{apps}}); !errors.Is(err, ErrAppUnverifiable) {
			t.Fatalf("escaping executable accepted: %v", err)
		}
	})
	t.Run("bundle scan bound", func(t *testing.T) {
		apps := t.TempDir()
		for i := 0; i < 3; i++ {
			fixtureBundle(t, apps, fmt.Sprintf("App%d.app", i), []byte(xmlPlist(sheetsInfo(fmt.Sprintf("dev.dotway.fixture.app%d", i), fmt.Sprintf("App %d", i)))), "FixtureApp", 0o755)
		}
		if _, err := resolveDarwinApp(t.Context(), "App 1", darwinAppConfig{Dirs: []string{apps}, MaxBundles: 2}); !errors.Is(err, ErrAppUnverifiable) {
			t.Fatalf("bundle scan bound must fail closed: %v", err)
		}
	})
}
