//go:build darwin

package service

import (
	"context"
	"errors"
)

func registeredConfig(context.Context) (Config, error) {
	return Config{}, errors.New("registered profile discovery is supported on Windows and Linux")
}
