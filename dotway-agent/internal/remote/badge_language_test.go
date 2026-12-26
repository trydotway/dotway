package remote

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBadgeLanguageBoundCache(t *testing.T) {
	dir := t.TempDir()
	p := Pairing{Server: "https://example.test", DeviceID: "pc123456789012345678", RequestID: "one", ApprovalStatus: "approved", OwnerBinding: "owner1"}
	save := func() {
		t.Helper()
		if err := SavePairing(dir, p); err != nil {
			t.Fatal(err)
		}
	}
	save()
	start := func() *session {
		s := &session{runner: &Runner{config: Config{StateDir: dir, ServerURL: p.Server}, identity: Identity{DeviceID: p.DeviceID}}}
		s.initBadgeLanguage()
		return s
	}
	s := start()
	if s.language.vietnamese.Load() {
		t.Fatal("unknown language should default to English")
	}
	s.applyBadgeLanguage("vi")
	s.applyBadgeLanguage("fr")
	if !s.language.vietnamese.Load() || !start().language.vietnamese.Load() {
		t.Fatal("missing live or offline Vietnamese")
	}
	s.applyBadgeLanguage("en")
	if s.language.vietnamese.Load() || start().language.vietnamese.Load() {
		t.Fatal("live or offline English not applied")
	}
	s.applyBadgeLanguage("vi")
	p.RequestID = "two"
	p.OwnerBinding = "owner2"
	save()
	n := start()
	if n.language.vietnamese.Load() {
		t.Fatal("previous enrollment leaked")
	}
	n.applyBadgeLanguage("en")
	s.applyBadgeLanguage("vi")
	if readBadgePreference(dir, n.language.binding) != "en" {
		t.Fatal("stale session changed cache")
	}
	if err := os.WriteFile(filepath.Join(dir, badgeLocaleFile), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if start().language.vietnamese.Load() {
		t.Fatal("corrupted cache accepted")
	}
}
