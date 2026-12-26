//go:build darwin

package service

import "context"

func registeredConfig(ctx context.Context) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, err
	}
	path, err := launchdPath()
	if err != nil {
		return Config{}, err
	}
	raw, err := readRegistrationFile(path)
	if err != nil {
		return Config{}, err
	}
	return parseLaunchdRegistration(raw)
}
