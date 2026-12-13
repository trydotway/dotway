//go:build linux && !android

package computer

import (
	"context"
	"os/exec"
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

func startResolvedExecutable(_ context.Context, path string, args []string) error {
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
