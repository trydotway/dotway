package cliruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const testVersion = "9.9.9-rc.1"

// The test binary stands in for the Agent when it is started as "version".
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		switch os.Getenv("CLIRUNTIME_TEST_MODE") {
		case "broken":
			os.Exit(3)
		case "other":
			fmt.Println("dotway-agent 0.0.1")
		default:
			fmt.Println("dotway-agent " + testVersion)
		}
		return
	}
	os.Exit(m.Run())
}

func TestInstallIsVerifiedAndReused(t *testing.T) {
	store := Store{Home: filepath.Join(t.TempDir(), "home with space")}
	path, err := store.Install(t.Context(), testVersion)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := store.Current(testVersion)
	if err != nil || planned != path || !store.Owns(path) {
		t.Fatalf("path %q planned %q owns %v err %v", path, planned, store.Owns(path), err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// A reused copy is not started again, so a broken environment is harmless.
	t.Setenv("CLIRUNTIME_TEST_MODE", "broken")
	if again, err := store.Install(t.Context(), testVersion); err != nil || again != path {
		t.Fatalf("reinstall: %q %v", again, err)
	}
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("identical runtime was rewritten")
	}
}

func TestInstallRejectsARuntimeThatDoesNotStart(t *testing.T) {
	for _, mode := range []string{"broken", "other"} {
		store := Store{Home: t.TempDir()}
		t.Setenv("CLIRUNTIME_TEST_MODE", mode)
		if path, err := store.Install(t.Context(), testVersion); err == nil {
			t.Fatalf("%s runtime accepted at %s", mode, path)
		}
		if left := store.Installed(); len(left) != 0 {
			t.Fatalf("%s runtime left behind: %v", mode, left)
		}
	}
}

func TestInstallRepairsADamagedCopy(t *testing.T) {
	store := Store{Home: t.TempDir()}
	path, err := store.Install(t.Context(), testVersion)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("damaged"), 0o755); err != nil {
		t.Fatal(err)
	}
	if again, err := store.Install(t.Context(), testVersion); err != nil || again != path {
		t.Fatalf("repair: %q %v", again, err)
	}
	if sum, _ := fileChecksum(path); !strings.HasPrefix(filepath.Base(filepath.Dir(path)), testVersion+"-"+sum[:12]) {
		t.Fatal("damaged runtime was kept")
	}
}

func TestOwns(t *testing.T) {
	store := Store{Home: filepath.Join(t.TempDir(), ".dotway")}
	for path, want := range map[string]bool{
		filepath.Join(store.Home, "runtime", "2.0.0-abc", binaryName()): true,
		filepath.Join(store.Home, "bin", binaryName()):                  true,
		filepath.Join(store.Home, "bin"):                                false,
		filepath.Join(store.Home, "runtime-other", binaryName()):        false,
		filepath.Join(store.Home, "runtime", "..", "..", binaryName()):  false,
		filepath.Join(filepath.Dir(store.Home), "Dotway", binaryName()): false,
	} {
		if got := store.Owns(path); got != want {
			t.Errorf("Owns(%s)=%v", path, got)
		}
	}
}

func TestPruneAndRemoveKeepEverythingElse(t *testing.T) {
	store := Store{Home: t.TempDir()}
	var paths []string
	for i, name := range []string{"1.0.0-a", "1.0.1-b", "1.0.2-c"} {
		path := filepath.Join(store.runtimes(), name, binaryName())
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(path, stamp, stamp)
		paths = append(paths, path)
	}
	other := filepath.Join(store.Home, "logs", "keep.log")
	_ = os.MkdirAll(filepath.Dir(other), 0o700)
	_ = os.WriteFile(other, nil, 0o600)

	store.Prune(paths[2], paths[1], "")
	if got := store.Installed(); len(got) != 2 || got[0] != paths[2] || got[1] != paths[1] {
		t.Fatalf("after prune: %v", got)
	}
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	if len(store.Installed()) != 0 {
		t.Fatal("runtime remains")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("remove deleted a file it does not own")
	}
}

func TestLockExcludesASecondHolder(t *testing.T) {
	store := Store{Home: t.TempDir()}
	release, err := store.Lock(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Lock(t.Context(), 0); !errors.Is(err, ErrBusy) {
		t.Fatalf("second lock: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = store.Lock(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
	release()
	if release, err = store.Lock(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	release()
}

func TestOpenRejectsAHomeTheServiceCannotUse(t *testing.T) {
	t.Setenv("DOTWAY_HOME", "relative")
	if _, err := Open(); err == nil {
		t.Fatal("relative DOTWAY_HOME accepted")
	}
	if runtime.GOOS == "linux" {
		t.Setenv("DOTWAY_HOME", "/tmp/dotway")
		if _, err := Open(); err == nil {
			t.Fatal("DOTWAY_HOME in /tmp accepted")
		}
	}
}
