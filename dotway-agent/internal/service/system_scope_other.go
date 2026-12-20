//go:build !linux

package service

import "context"

func preflightSystemInstall() error    { return ErrSystemServiceUnsupported }
func installSystem(SystemConfig) error { return ErrSystemServiceUnsupported }
func startSystem() error               { return ErrSystemServiceUnsupported }
func stopSystem() error                { return ErrSystemServiceUnsupported }
func uninstallSystem() error           { return ErrSystemServiceUnsupported }
func statusSystem() (Status, error) {
	return Status{Manager: "unsupported-system-service"}, ErrSystemServiceUnsupported
}
func currentSystemRegistration(context.Context) (SystemRegistration, error) {
	return SystemRegistration{Schema: 1, Scope: "system"}, ErrSystemServiceUnsupported
}
