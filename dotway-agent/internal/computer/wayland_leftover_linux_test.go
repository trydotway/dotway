//go:build linux && !android

package computer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Found on a real GNOME: with the screen blank the portal cannot open a remote
// desktop session, so it kept the consent that the person had taken back.
func TestTakenBackWhileTheScreenIsLocked(t *testing.T) {
	s := newControlStage(t)
	_ = s.ask(s.desk, s.input, both).Close()
	dir := filepath.Dir(s.input.File)
	s.portal.setResponse("CreateSession", 2)
	forgetWaylandInput(t.Context(), s.desk, s.input.File)
	if _, err := os.Stat(s.input.File); err == nil {
		t.Fatal("Dotway can still use it")
	}
	if now := s.seen(); now.remembered != 1 || ShareLeftovers(dir) != 1 {
		t.Fatalf("%d in the desktop, %d noted", now.remembered, ShareLeftovers(dir))
	}
	info, err := os.Stat(filepath.Join(dir, shareLeftoverFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(err, info)
	}
	// Still locked. Another one that is taken back then joins it, once.
	if left := forgetLeftovers(t.Context(), s.desk, dir); left != 1 {
		t.Fatal(left)
	}
	again := screenShareRecord{Scope: screenShareScope, Token: "0f0e0d0c-0000"}
	for range 2 {
		dropShareToken(t.Context(), nil, dir, again)
	}
	if ShareLeftovers(dir) != 2 {
		t.Fatal(ShareLeftovers(dir))
	}
	// Nobody can use what is noted there.
	if _, err := s.picture(t.Context(), s.input, nil, nil); err == nil {
		t.Fatal("a picture after it was taken back")
	}
	s.portal.setResponse("CreateSession", 0)
	if left := forgetLeftovers(t.Context(), s.desk, dir); left != 0 {
		t.Fatal(left)
	}
	if now := s.seen(); now.remembered != 0 || now.dialogs != 1 {
		t.Fatalf("%+v", now)
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Fatalf("left: %v", files)
	}
}

func TestLeftoversAreReadOnlyIfPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, shareLeftoverFile)
	good := `[{"input":true,"token":"0f0e0d0c-0000"},{"input":true,"token":"not a token"}]`
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ShareLeftovers(dir); got != 1 {
		t.Fatal(got)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ShareLeftovers(dir); got != 0 {
		t.Fatal("somebody else could have written it")
	}
	if got := ShareLeftovers(filepath.Join(dir, "none")); got != 0 {
		t.Fatal(got)
	}
	var many []shareLeftover
	for range 3 * shareLeftoverLimit {
		many = append(many, shareLeftover{Token: strings.Repeat("a", 64)})
	}
	if err := writeLeftovers(dir, many); err != nil || ShareLeftovers(dir) != shareLeftoverLimit {
		t.Fatal(err, ShareLeftovers(dir))
	}
}
