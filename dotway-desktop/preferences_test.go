package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestDefaultPreferencesAreSafeAndCompact(t *testing.T) {
	p := defaultPreferences()
	if p.ViewMode != ViewModeDefault {
		t.Fatalf("default view mode = %q, want %q", p.ViewMode, ViewModeDefault)
	}
	if p.Theme != ThemeSystem {
		t.Fatalf("default theme = %q, want %q", p.Theme, ThemeSystem)
	}
	if !p.AdvancedViewEnabled {
		t.Fatal("advanced view should be available while default remains the startup view")
	}
	if p.UpdateChannel != "stable" {
		t.Fatalf("default update channel = %q, want stable", p.UpdateChannel)
	}
}

func TestValidatePreferencesFailsClosed(t *testing.T) {
	base := defaultPreferences()
	tests := []struct {
		name string
		edit func(*UIPreferences)
	}{
		{"view", func(p *UIPreferences) { p.ViewMode = "other" }},
		{"theme", func(p *UIPreferences) { p.Theme = "neon" }},
		{"language", func(p *UIPreferences) { p.Language = "unsupported" }},
		{"channel", func(p *UIPreferences) { p.UpdateChannel = "nightly" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.edit(&p)
			if _, err := validatePreferences(p); err == nil {
				t.Fatal("invalid preference was accepted")
			}
		})
	}
}

func TestDisablingAdvancedViewFallsBackToDefault(t *testing.T) {
	p := defaultPreferences()
	p.ViewMode = ViewModeAdvanced
	p.AdvancedViewEnabled = false
	got, err := validatePreferences(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.ViewMode != ViewModeDefault {
		t.Fatalf("view mode = %q, want default", got.ViewMode)
	}
}

func TestPreferenceUpdatesComposeAndPersist(t *testing.T) {
	store := &PreferenceStore{
		path:    filepath.Join(t.TempDir(), "desktop.json"),
		current: defaultPreferences(),
	}
	dark, advanced := ThemeDark, ViewModeAdvanced
	updates := []UIPreferenceChanges{{Theme: &dark}, {ViewMode: &advanced}}
	var wg sync.WaitGroup
	for _, update := range updates {
		wg.Go(func() {
			if changed, err := store.Update(update); !changed || err != nil {
				t.Errorf("update changed = %t, error = %v", changed, err)
			}
		})
	}
	wg.Wait()

	loaded := &PreferenceStore{path: store.path}
	if err := loaded.load(); err != nil {
		t.Fatal(err)
	}
	if got := loaded.Get(); got.Theme != dark || got.ViewMode != advanced {
		t.Fatalf("persisted preferences lost a window edit: %+v", got)
	}

	disable := false
	if changed, err := store.Update(UIPreferenceChanges{AdvancedViewEnabled: &disable}); !changed || err != nil {
		t.Fatalf("disable advanced view changed = %t, error = %v", changed, err)
	}
	if got := store.Get(); got.Theme != dark || got.AdvancedViewEnabled || got.ViewMode != ViewModeDefault {
		t.Fatalf("unexpected preferences after disabling advanced view: %+v", got)
	}

	invalid := Theme("invalid")
	before := store.Get()
	if changed, err := store.Update(UIPreferenceChanges{Theme: &invalid}); changed || err == nil || store.Get() != before {
		t.Fatalf("invalid edit changed = %t, error = %v", changed, err)
	}
}

func TestStartupDefaultsAndLegacyMigration(t *testing.T) {
	p := defaultPreferences()
	if !p.LaunchAtLogin || p.ShowWindowOnStartup || p.CheckUpdatesAutomatically != !microsoftStoreEdition {
		t.Fatalf("unexpected startup defaults: %+v", p)
	}
	path := filepath.Join(t.TempDir(), "preferences.json")
	raw := []byte(`{"language":"en-US","theme":"dark","viewMode":"default","updateChannel":"qa","advancedViewEnabled":true}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	store := &PreferenceStore{path: path, current: defaultPreferences()}
	if err := store.load(); err != nil {
		t.Fatal(err)
	}
	got := store.Get()
	if got.UpdateChannel != "rc" || !got.LaunchAtLogin || got.ShowWindowOnStartup || got.Theme != ThemeDark {
		t.Fatalf("unexpected migrated preferences: %+v", got)
	}
	vi := "vi-VN"
	yes := true
	if _, err := store.Update(UIPreferenceChanges{Language: &vi, ShowWindowOnStartup: &yes}); err != nil {
		t.Fatal(err)
	}
	if err := store.load(); err != nil {
		t.Fatal(err)
	}
	if got := store.Get(); got.Language != vi || !got.ShowWindowOnStartup {
		t.Fatalf("persisted settings lost: %+v", got)
	}
}
