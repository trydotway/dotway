//go:build !windows

package service

import "errors"

func runGuard([]string) error {
	return errors.New("the service manager of this system starts the Agent again")
}
