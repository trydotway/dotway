package updateflow

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/service"
)

func digest(raw []byte) string {
	sum := sha512.Sum512(raw)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func TestValidTarget(t *testing.T) {
	good := digest(nil)
	for _, c := range []struct {
		old, new, digest string
		want             bool
	}{
		{"2.0.0-rc.32", "2.0.0-rc.33", good, true},
		{"2.0.0-rc.32", "2.0.0", good, true},
		{"2.0.0", "2.1.0-rc.1", good, false}, // a stable version stays stable
		{"2.0.0-rc.32", "2.0.0-rc.31", good, false},
		{"2.0.0-rc.32", "2.0.0-rc.32", good, false},
		{"2.0.0-rc.32-wlqa9b", "2.0.0-rc.33", good, false}, // private build
		{"2.0.0-rc.32", "2.0.0-rc.33-x", good, false},
		{"2.0.0-rc.32", "2.0.0-rc.33", "sha512-notvalid", false},
		{"2.0.0-rc.32", "2.0.0-rc.33", "", false},
		{"2.0.0-rc.32", "../../evil", good, false},
	} {
		if ValidTarget(c.old, c.new, c.digest) != c.want {
			t.Errorf("%q -> %q (%q) is not %v", c.old, c.new, c.digest, c.want)
		}
	}
}

const (
	oldVersion = "2.0.0-rc.32"
	newVersion = "2.0.0-rc.33"
)

func sampleID(c string) string { return strings.Repeat(c, 32) }

func sample(id string) Record {
	return Record{ID: id, Device: "pc1", Gateway: "https://gateway.test", Source: SourcePortal, Previous: oldVersion, Target: newVersion,
		Integrity: digest([]byte("root")), PlatformIntegrity: digest([]byte("platform"))}
}

func TestBeginIsOneUpdateForAllWays(t *testing.T) {
	s := cliruntime.Store{Home: t.TempDir()}
	launched := 0
	launch := func(Record) error { launched++; return nil }
	first, err := Begin(s, sample(sampleID("a")), launch)
	if err != nil || first.State != StateAccepted || launched != 1 {
		t.Fatal(first, err, launched)
	}
	// The same click again, for example after a lost answer.
	if again, err := Begin(s, sample(sampleID("a")), launch); err != nil || again.ID != first.ID || launched != 1 {
		t.Fatal(again, err, launched)
	}
	changed := sample(sampleID("a"))
	changed.Target = "2.0.0-rc.34"
	if _, err = Begin(s, changed, launch); !errors.Is(err, ErrInvalid) {
		t.Fatal("an id moved to another version", err)
	}
	// The badge or a chat meanwhile.
	other := sample(sampleID("b"))
	other.Source = SourceBadge
	if running, err := Begin(s, other, launch); !errors.Is(err, ErrRunning) || running.ID != first.ID || launched != 1 {
		t.Fatal(running, err, launched)
	}
	first.State = StateFailed
	if _, err = Save(s, first); err != nil {
		t.Fatal(err)
	}
	if next, err := Begin(s, other, launch); err != nil || next.ID != other.ID || launched != 2 {
		t.Fatal(next, err, launched)
	}
	for _, change := range []func(*Record){
		func(r *Record) { r.ID = "../evil" }, func(r *Record) { r.Source = "elsewhere" }, func(r *Record) { r.Device = "" },
	} {
		r := sample(sampleID("c"))
		change(&r)
		if _, err = Begin(s, r, launch); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	older := sample(sampleID("d"))
	older.Target = "2.0.0-rc.31"
	if _, err = Begin(s, older, launch); !errors.Is(err, ErrNotNewer) {
		t.Fatal(err)
	}
}

func TestBeginReportsAProcessThatDoesNotStart(t *testing.T) {
	s := cliruntime.Store{Home: t.TempDir()}
	r, err := Begin(s, sample(sampleID("a")), func(Record) error { return errors.New("no systemd") })
	if err != nil || r.State != StateFailed || r.Code != CodeStart {
		t.Fatal(r, err)
	}
}

func TestSettledEndsAnUpdateWithoutAProcess(t *testing.T) {
	s := cliruntime.Store{Home: t.TempDir()}
	r, _ := Begin(s, sample(sampleID("a")), func(Record) error { return nil })
	if Settled(s, r).State != StateAccepted {
		t.Fatal("a new update was ended")
	}
	r.Updated = time.Now().Add(-time.Minute)
	release, err := s.LockUpdate()
	if err != nil {
		t.Fatal(err)
	}
	if Settled(s, r).State != StateAccepted {
		t.Fatal("a process that still works was ended")
	}
	release()
	if got := Settled(s, r); got.State != StateFailed || got.Code != CodeInterrupted {
		t.Fatal(got)
	}
}

func TestRequestIsTakenOnceAndNotLate(t *testing.T) {
	s := cliruntime.Store{Home: t.TempDir()}
	if _, ok := TakeRequest(s); ok {
		t.Fatal("request out of nothing")
	}
	want := Request{ID: sampleID("a"), Version: newVersion, Integrity: "i", PlatformIntegrity: "p"}
	if err := WriteRequest(s, want); err != nil {
		t.Fatal(err)
	}
	got, ok := TakeRequest(s)
	if !ok || got.ID != want.ID || got.Version != want.Version {
		t.Fatal(got, ok)
	}
	if _, ok = TakeRequest(s); ok {
		t.Fatal("taken twice")
	}
	got.At = time.Now().Add(-time.Hour)
	raw, _ := json.Marshal(got)
	if err := os.WriteFile(requestPath(s), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok = TakeRequest(s); ok {
		t.Fatal("an old wish came true")
	}
}

func TestOldRecordsAreForgotten(t *testing.T) {
	s := cliruntime.Store{Home: t.TempDir()}
	for i := range 25 {
		r := sample(fmt.Sprintf("%032x", i))
		r.State = StateFailed
		if _, err := Create(s, r); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(ids(s)); got != 20 {
		t.Fatal(got)
	}
	if last, ok := Latest(s, "pc1", "https://gateway.test"); !ok || last.ID != fmt.Sprintf("%032x", 24) {
		t.Fatal(last)
	}
	if _, ok := Latest(s, "pc2", "https://gateway.test"); ok {
		t.Fatal("the update of another device")
	}
}

// world is GitHub and npm with one release whose program is a shell script.
type world struct {
	*httptest.Server
	released   bool
	deprecated bool
	root       []byte
	archive    []byte
}

func newWorld(t *testing.T) *world {
	if runtime.GOOS == "windows" {
		t.Skip("the program of this test is a shell script")
	}
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	files := tar.NewWriter(zip)
	program := "#!/bin/sh\necho dotway " + newVersion + "\n"
	_ = files.WriteHeader(&tar.Header{Name: "package/bin/dotway", Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg})
	_, _ = files.Write([]byte(program))
	_ = files.Close()
	_ = zip.Close()
	w := &world{released: true, root: []byte("root"), archive: packed.Bytes()}
	w.Server = httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		switch {
		case name == "releases/v"+newVersion+"/SHA256SUMS" && w.released:
			http.Redirect(out, r, "https://storage.test/", http.StatusFound)
		case name == "dotway/"+newVersion:
			about := map[string]any{"name": "dotway", "version": newVersion, "dist": map[string]any{"integrity": digest(w.root)}}
			if w.deprecated {
				about["deprecated"] = "withdrawn"
			}
			_ = json.NewEncoder(out).Encode(about)
		case strings.HasPrefix(name, "@trydotway/cli-") && strings.HasSuffix(name, "/"+newVersion):
			base := strings.TrimSuffix(name, "/"+newVersion)
			_ = json.NewEncoder(out).Encode(map[string]any{"version": newVersion, "dist": map[string]any{"integrity": digest(w.archive), "tarball": w.URL + "/" + base + "/-/file.tgz"}})
		case strings.HasSuffix(name, "/-/file.tgz"):
			_, _ = out.Write(w.archive)
		default:
			http.NotFound(out, r)
		}
	}))
	t.Cleanup(w.Close)
	return w
}

func (w *world) worker(t *testing.T, restored bool, result error) (worker, *string) {
	store := cliruntime.Store{Home: t.TempDir()}
	ran := new(string)
	return worker{store: store, registry: w.URL, releases: w.URL + "/releases/",
		managed: func(context.Context) (service.Registration, error) {
			return service.Registration{Installed: true}, nil
		},
		finish: func(_ context.Context, program string, _ service.Registration) (bool, error) {
			*ran = program
			return restored, result
		}}, ran
}

func accept(t *testing.T, w worker, release *world) Record {
	t.Helper()
	former := buildinfo.Version
	buildinfo.Version = oldVersion
	t.Cleanup(func() { buildinfo.Version = former })
	r := sample(sampleID("a"))
	r.Integrity, r.PlatformIntegrity = digest(release.root), digest(release.archive)
	r, err := Begin(w.store, r, func(Record) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func putCommand(t *testing.T, s cliruntime.Store) string {
	t.Helper()
	path := filepath.Join(s.Home, "cli", "dotway")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorkerInstalls(t *testing.T) {
	release := newWorld(t)
	w, ran := release.worker(t, false, nil)
	command := putCommand(t, w.store)
	r := accept(t, w, release)
	if err := w.run(r.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := Read(w.store, r.ID)
	if got.State != StateSucceeded || got.Code != "" || *ran != command {
		t.Fatal(got, *ran)
	}
	if raw, _ := os.ReadFile(command); !strings.Contains(string(raw), newVersion) {
		t.Fatal("the dotway command stayed old")
	}
	if left, _ := filepath.Glob(filepath.Join(w.store.Home, "updates", ".stage-*")); len(left) != 0 {
		t.Fatal("staging left behind", left)
	}
	// An accepted update is used once.
	if err := w.run(r.ID); err == nil {
		t.Fatal("the same consent installed twice")
	}
}

// Installed by npm or by the App: their own file stays, the Agent is updated.
func TestWorkerWithoutACommandOfItsOwn(t *testing.T) {
	release := newWorld(t)
	w, ran := release.worker(t, false, nil)
	r := accept(t, w, release)
	if err := w.run(r.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(*ran, ".stage-") {
		t.Fatal(*ran)
	}
	if _, err := os.Stat(filepath.Join(w.store.Home, "cli")); !os.IsNotExist(err) {
		t.Fatal("a dotway command appeared")
	}
}

func TestWorkerGoesBack(t *testing.T) {
	release := newWorld(t)
	w, _ := release.worker(t, true, errors.New("did not connect"))
	command := putCommand(t, w.store)
	r := accept(t, w, release)
	if err := w.run(r.ID); err == nil {
		t.Fatal("no error")
	}
	if got, _ := Read(w.store, r.ID); got.State != StateRolledBack || got.Code != CodeConnect {
		t.Fatal(got)
	}
	if raw, _ := os.ReadFile(command); string(raw) != "old" {
		t.Fatalf("%q", raw)
	}
}

func TestWorkerRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*world, *worker, *Record)
		code   string
	}{
		"not on GitHub":    {func(w *world, _ *worker, _ *Record) { w.released = false }, CodeNotPublished},
		"another root":     {func(w *world, _ *worker, _ *Record) { w.root = []byte("other") }, CodeIntegrity},
		"withdrawn on npm": {func(w *world, _ *worker, _ *Record) { w.deprecated = true }, CodeIntegrity},
		"another platform": {func(w *world, _ *worker, _ *Record) { w.archive = append([]byte{}, w.archive[:len(w.archive)-1]...) }, CodeIntegrity},
		"not our Agent": {func(_ *world, w *worker, _ *Record) {
			w.managed = func(context.Context) (service.Registration, error) { return service.Registration{}, errors.New("app") }
		}, CodeUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			release := newWorld(t)
			w, ran := release.worker(t, false, nil)
			r := accept(t, w, release)
			tc.change(release, &w, &r)
			err := w.run(r.ID)
			got, _ := Read(w.store, r.ID)
			if err == nil || got.State != StateFailed || got.Code != tc.code || *ran != "" {
				t.Fatal(got, err, *ran)
			}
		})
	}
}

func TestWorkerNeedsAFreshConsent(t *testing.T) {
	release := newWorld(t)
	w, ran := release.worker(t, false, nil)
	r := accept(t, w, release)
	path, _ := recordPath(w.store, r.ID)
	r.Updated = time.Now().Add(-2 * time.Minute)
	raw, _ := json.Marshal(r)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.run(r.ID); err == nil || *ran != "" {
		t.Fatal("an old consent was used", err)
	}
	if err := w.run("../evil"); err == nil {
		t.Fatal("invalid id")
	}
}

func TestResultOfTheNewVersion(t *testing.T) {
	got := resultOf(strings.NewReader("{\"event\":\"step\",\"id\":\"start\",\"state\":\"done\"}\nnoise\n{\"event\":\"result\",\"ok\":false,\"code\":\"connect_timeout\",\"restored\":true}\n"))
	if got == nil || got.OK || !got.Restored || got.Code != "connect_timeout" {
		t.Fatal(got)
	}
	if resultOf(strings.NewReader("Dotway is the newest version\n")) != nil {
		t.Fatal("a result out of text")
	}
}
