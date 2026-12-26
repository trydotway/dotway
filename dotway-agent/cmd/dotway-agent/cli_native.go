package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	platformservice "dotway.dev/agent/internal/service"
)

// updateCommand is what a person types to get another version.
func (c *cli) updateCommand(version string) string {
	if c.store.Command() != "" {
		return "dotway update"
	}
	return "npm install -g dotway@" + version
}

// upWithNewest makes "dotway up" on an installed copy start with the newest
// version. Without a network, or when the download fails, this version goes on.
func (c *cli) upWithNewest(args []string) (done bool, err error) {
	ctx, cancel := context.WithTimeout(c.ctx, 4*time.Second)
	status, err := findUpdate(ctx, buildinfo.Version)
	cancel()
	if err != nil || !c.canUpdateTo(status.Latest) {
		return false, nil
	}
	err = c.selfUpdate(status.Latest, append([]string{"up"}, args...)...)
	if err == nil || errors.Is(err, errReported) || c.ctx.Err() != nil {
		return true, err
	}
	c.term.Println(c.term.Paint(cliui.Muted, trf("Dotway %s could not be installed: %s", status.Latest, err)))
	return false, nil
}

// selfUpdate downloads another version of the installed "dotway" and lets that
// one run a command. When that fails, the former version comes back: the core
// already put the former Agent back.
func (c *cli) selfUpdate(version string, args ...string) error {
	progress := cliui.NewProgress(c.term)
	progress.Start(trf("Downloading Dotway %s…", version))
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Minute)
	defer cancel()
	update, err := c.store.UpdateCommand(ctx, npmRegistry, version)
	progress.Close()
	if err != nil {
		return err
	}
	command := exec.Command(update.Program, args...) // gets Ctrl+C from the terminal itself
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, c.out, os.Stderr
	err = command.Run()
	if err == nil || command.ProcessState != nil && command.ProcessState.ExitCode() == 130 {
		update.Keep() // done, or stopped by the person
		if err != nil {
			return context.Canceled
		}
		return nil
	}
	if update.Restore() == nil {
		c.term.Println(trf("The dotway command is version %s again.", buildinfo.Version))
	}
	return errReported
}

// removeHint tells how to remove the command itself.
func (c *cli) removeHint() string {
	path := c.store.Command()
	switch {
	case path == "":
		return "npm uninstall -g dotway"
	case runtime.GOOS == "windows":
		return `Remove-Item -Recurse "` + filepath.Dir(path) + `"`
	}
	return `rm -r "` + filepath.Dir(path) + `"`
}

// usedAsCommand reports whether a person has the "dotway" command here, apart
// from the App at appDir.
func (c *cli) usedAsCommand(appDir string) bool {
	names := []string{"dotway"}
	if runtime.GOOS == "windows" {
		names = []string{"dotway.exe", "dotway.cmd"}
	}
	folders := append(filepath.SplitList(os.Getenv("PATH")), filepath.Join(c.store.Home, "cli"))
	for _, folder := range folders {
		for _, name := range names {
			path := filepath.Join(folder, name)
			info, err := os.Stat(path)
			if folder == "" || err != nil || info.IsDir() {
				continue
			}
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				path = resolved
			}
			if !strings.EqualFold(filepath.Dir(path), appDir) {
				return true
			}
		}
	}
	return false
}

// appRemoved runs when the App is uninstalled. The Agent the App set up must
// not keep this computer connected, unless the command line uses it as well.
// The sign-in stays, like after "dotway uninstall".
func (c *cli) appRemoved(args []string) error {
	if len(args) != 0 {
		return usageError{"this command has no options"}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if c.usedAsCommand(filepath.Dir(self)) {
		return nil
	}
	release, err := c.store.Lock(c.ctx, lockWait)
	if err != nil {
		return lockError(err)
	}
	defer release()
	profile, err := c.controller(nil).Profile(c.ctx, "", "")
	if err != nil || !profile.Registered() {
		return err
	}
	if profile.Owner != control.OwnerCLI && !strings.EqualFold(profile.BinaryPath, self) {
		return nil // another installation
	}
	backend := cliBackend{c}
	if err = backend.StopService(); err == nil {
		err = backend.managed(platformservice.Uninstall)
	}
	if err != nil {
		return err
	}
	return c.store.Remove()
}

// canUpdateTo reports whether this program can replace itself with a version.
func (c *cli) canUpdateTo(version string) bool {
	return c.store.Command() != "" && newerThan(version, buildinfo.Version)
}
