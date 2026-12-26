package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

type ViewMode string

const (
	ViewModeDefault  ViewMode = "default"
	ViewModeAdvanced ViewMode = "advanced"
)

func (v ViewMode) valid() bool {
	return v == ViewModeDefault || v == ViewModeAdvanced
}

type Theme string

const (
	ThemeSystem Theme = "system"
	ThemeDark   Theme = "dark"
	ThemeLight  Theme = "light"
)

func (t Theme) valid() bool {
	return t == ThemeSystem || t == ThemeDark || t == ThemeLight
}

type UIPreferences struct {
	Language                  string     `json:"language"`
	ViewMode                  ViewMode   `json:"viewMode"`
	Theme                     Theme      `json:"theme"`
	AdvancedViewEnabled       bool       `json:"advancedViewEnabled"`
	LaunchAtLogin             bool       `json:"launchAtLogin"`
	ShowWindowOnStartup       bool       `json:"showWindowOnStartup"`
	CheckUpdatesAutomatically bool       `json:"checkUpdatesAutomatically"`
	UpdateChannel             string     `json:"updateChannel"`
	ScopeDefaults             [24]string `json:"scopeDefaults,omitzero"`
}

// UIPreferenceChanges carries only the fields edited by a window.
type UIPreferenceChanges struct {
	Language                  *string   `json:"language,omitempty"`
	ViewMode                  *ViewMode `json:"viewMode,omitempty"`
	Theme                     *Theme    `json:"theme,omitempty"`
	AdvancedViewEnabled       *bool     `json:"advancedViewEnabled,omitempty"`
	LaunchAtLogin             *bool     `json:"launchAtLogin,omitempty"`
	ShowWindowOnStartup       *bool     `json:"showWindowOnStartup,omitempty"`
	CheckUpdatesAutomatically *bool     `json:"checkUpdatesAutomatically,omitempty"`
	UpdateChannel             *string   `json:"updateChannel,omitempty"`
}

func defaultPreferences() UIPreferences {
	return UIPreferences{
		Language:                  "en-US",
		ViewMode:                  ViewModeDefault,
		Theme:                     ThemeSystem,
		AdvancedViewEnabled:       true,
		LaunchAtLogin:             true,
		ShowWindowOnStartup:       false,
		CheckUpdatesAutomatically: !microsoftStoreEdition,
		UpdateChannel:             "stable",
	}
}

func validatePreferences(p UIPreferences) (UIPreferences, error) {
	if p.Language == "" {
		p.Language = "en-US"
	}
	if p.Language != "en-US" && p.Language != "vi-VN" {
		return UIPreferences{}, fmt.Errorf("unsupported language %q", p.Language)
	}
	if !p.ViewMode.valid() {
		return UIPreferences{}, fmt.Errorf("unsupported view mode %q", p.ViewMode)
	}
	if !p.Theme.valid() {
		return UIPreferences{}, fmt.Errorf("unsupported theme %q", p.Theme)
	}
	// Migrate the former QA channel without changing the user's update choice.
	if p.UpdateChannel == "qa" {
		p.UpdateChannel = "rc"
	}
	switch p.UpdateChannel {
	case "stable", "rc":
	default:
		return UIPreferences{}, fmt.Errorf("unsupported update channel %q", p.UpdateChannel)
	}
	if !p.AdvancedViewEnabled && p.ViewMode == ViewModeAdvanced {
		p.ViewMode = ViewModeDefault
	}
	return p, nil
}

type PreferenceStore struct {
	mu      sync.RWMutex
	path    string
	current UIPreferences
}

func NewPreferenceStore() (*PreferenceStore, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user config directory: %w", err)
	}
	s := &PreferenceStore{
		path:    filepath.Join(dir, "dotway", "ui-preferences.json"),
		current: defaultPreferences(),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *PreferenceStore) Get() UIPreferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

func (s *PreferenceStore) Update(changes UIPreferenceChanges) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.current
	if changes.Language != nil {
		next.Language = *changes.Language
	}
	if changes.ViewMode != nil {
		next.ViewMode = *changes.ViewMode
	}
	if changes.Theme != nil {
		next.Theme = *changes.Theme
	}
	if changes.AdvancedViewEnabled != nil {
		next.AdvancedViewEnabled = *changes.AdvancedViewEnabled
	}
	if changes.LaunchAtLogin != nil {
		next.LaunchAtLogin = *changes.LaunchAtLogin
	}
	if changes.ShowWindowOnStartup != nil {
		next.ShowWindowOnStartup = *changes.ShowWindowOnStartup
	}
	if changes.CheckUpdatesAutomatically != nil {
		next.CheckUpdatesAutomatically = *changes.CheckUpdatesAutomatically
	}
	if changes.UpdateChannel != nil {
		next.UpdateChannel = *changes.UpdateChannel
	}
	next, err := validatePreferences(next)
	if err != nil || next == s.current {
		return false, err
	}
	if err := s.persistLocked(next); err != nil {
		return false, err
	}
	s.current = next
	return true, nil
}

func (s *PreferenceStore) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read preferences: %w", err)
	}
	// Overlay persisted fields on defaults so new preferences migrate safely.
	p := defaultPreferences()
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("decode preferences: %w", err)
	}
	p, err = validatePreferences(p)
	if err != nil {
		return fmt.Errorf("validate preferences: %w", err)
	}
	for i, key := range p.ScopeDefaults {
		if !validScopePreference(key) {
			p.ScopeDefaults[i] = ""
		}
	}
	s.current = p
	return nil
}

func (s *PreferenceStore) persistLocked(p UIPreferences) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create preference directory: %w", err)
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("encode preferences: %w", err)
	}
	raw = append(raw, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write temporary preferences: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace preferences: %w", err)
	}
	return nil
}

func validScopePreference(key string) bool {
	if len(key) != 64 {
		return false
	}
	_, err := hex.DecodeString(key)
	return err == nil
}

// rememberScope saves a display preference. It has no connection to the
// Agent's volatile grant store and cannot approve or extend a grant.
func (s *PreferenceStore) rememberScope(key string, remember bool) error {
	if !validScopePreference(key) {
		return errors.New("invalid Computer Use preference")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.current
	index := slices.Index(next.ScopeDefaults[:], key)
	if remember && index < 0 {
		index = slices.Index(next.ScopeDefaults[:], "")
		if index < 0 {
			copy(next.ScopeDefaults[:], next.ScopeDefaults[1:])
			index = len(next.ScopeDefaults) - 1
		}
		next.ScopeDefaults[index] = key
	} else if !remember && index >= 0 {
		copy(next.ScopeDefaults[index:], next.ScopeDefaults[index+1:])
		next.ScopeDefaults[len(next.ScopeDefaults)-1] = ""
	} else {
		return nil
	}
	if err := s.persistLocked(next); err != nil {
		return err
	}
	s.current = next
	return nil
}
