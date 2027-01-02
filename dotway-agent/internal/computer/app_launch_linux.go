//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"

	"dotway.dev/agent/internal/userunit"
)

// LaunchApp resolves an XDG desktop entry to one executable and starts that
// exact executable with only the fixed option tokens from the same installed
// desktop entry. Exec metadata never reaches a shell.
func (x11) LaunchApp(ctx context.Context, app string) (string, error) {
	resolved, err := resolveLinuxDesktopApp(ctx, app, defaultLinuxDesktopConfig())
	if err != nil {
		return "", err
	}
	return launchApprovedApp(ctx, resolved, nil, startResolvedExecutable)
}

func startResolvedExecutable(ctx context.Context, path string, args []string) error {
	if userunit.Inside() {
		// The settings of Dotway are not for the app.
		env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "DOTWAY_") })
		err := userunit.Start(ctx, userunit.Program{Path: path, Args: args, Env: env, Description: "App opened by Dotway"})
		if !errors.Is(err, userunit.ErrNoManager) {
			return err
		}
	}
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
