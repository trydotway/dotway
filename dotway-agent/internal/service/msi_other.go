//go:build !windows

package service

import "errors"

func AdoptMachineInstallation() error { return errors.New("Windows installation required") }
