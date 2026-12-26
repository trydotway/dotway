package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
)

const badgeLocaleFile = "badge-language.json"

type badgePreference struct {
	Binding string `json:"binding"`
	Locale  string `json:"locale"`
}

// Never share a preference between two enrollments, including on the same PC.
// No account ID, ticket, or other authorization material is stored here.
func badgeBinding(dir, server, device string) string {
	p, err := LoadPairing(dir)
	if err != nil || p.Server != server || p.DeviceID != device || (p.ApprovalStatus != "" && p.ApprovalStatus != "approved") {
		return ""
	}
	raw, _ := json.Marshal([]string{p.Server, p.DeviceID, p.RequestID, p.OwnerBinding, p.EnrollmentBinding})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readBadgePreference(dir, binding string) string {
	if binding == "" {
		return ""
	}
	var pref badgePreference
	raw, err := os.ReadFile(filepath.Join(dir, badgeLocaleFile))
	if err != nil || len(raw) > 512 || json.Unmarshal(raw, &pref) != nil || pref.Binding != binding || (pref.Locale != "en" && pref.Locale != "vi") {
		return ""
	}
	return pref.Locale
}

// Only status text is localized. A task title remains the operator's original
// metadata. The UI thread reads an atomic flag and never waits on IO.
type badgeLanguage struct {
	vietnamese atomic.Bool
	binding    string
}

func (s *session) initBadgeLanguage() {
	dir := s.runner.config.StateDir
	s.language.binding = badgeBinding(dir, s.runner.config.ServerURL, s.runner.identity.DeviceID)
	locale := readBadgePreference(dir, s.language.binding)
	if locale == "" {
		if def, err := DefaultStateDir(); err == nil && filepath.Clean(dir) == filepath.Clean(def) {
			if base, err := os.UserConfigDir(); err == nil {
				var prefs struct {
					Language string `json:"language"`
				}
				raw, err := os.ReadFile(filepath.Join(base, "dotway", "ui-preferences.json"))
				if err == nil && len(raw) <= 65536 && json.Unmarshal(raw, &prefs) == nil && prefs.Language == "vi-VN" {
					locale = "vi"
				}
			}
		}
	}
	s.language.vietnamese.Store(locale == "vi")
}

func (s *session) applyBadgeLanguage(locale string) {
	if locale != "en" && locale != "vi" {
		return
	}
	dir := s.runner.config.StateDir
	key := s.language.binding
	if key == "" || badgeBinding(dir, s.runner.config.ServerURL, s.runner.identity.DeviceID) != key {
		return
	}
	s.language.vietnamese.Store(locale == "vi")
	if readBadgePreference(dir, key) != locale {
		// A failed cache write cannot interrupt Computer Use or Stop.
		if err := atomicWriteJSON(filepath.Join(dir, badgeLocaleFile), badgePreference{Binding: key, Locale: locale}, 0600); err != nil && s.runner.config.Logger != nil {
			s.runner.config.Logger.Print("could not persist badge language")
		}
	}
}
