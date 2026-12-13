package computer

import (
	"context"
	"errors"
	"os/exec"
)

// LaunchApp resolves one application bundle by bundle identifier or exact
// name and asks LaunchServices to open that exact bundle path. No shell is
// involved and no bundle-provided arguments are passed.
func (quartzDesktop) LaunchApp(ctx context.Context, app string) (string, error) {
	resolved, err := resolveDarwinApp(ctx, app, defaultDarwinAppConfig())
	if err != nil {
		return "", err
	}
	return launchApprovedApp(ctx, resolved, nil, launchDarwinBundle)
}

func launchDarwinBundle(ctx context.Context, bundle string, args []string) error {
	if len(args) != 0 {
		return errors.New("macOS bundle launch does not accept desktop-entry arguments")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/open", "-a", bundle)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
