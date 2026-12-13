//go:build windows

package service

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/windows/registry"
)

func registeredConfig(ctx context.Context) (Config, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, err
	}
	cfg, err := installedConfig()
	if errors.Is(err, registry.ErrNotExist) {
		return Config{}, os.ErrNotExist
	}
	return cfg, err
}
