//go:build !darwin

package computer

import "context"

func SystemPermissionsManaged() bool { return false }
func HeldSystemPermissions() (SystemPermissions, error) {
	return SystemPermissions{}, ErrUnavailable
}
func ProbeSystemPermissions(context.Context) (SystemPermissions, error) {
	return SystemPermissions{}, ErrUnavailable
}
func RequestSystemPermission(context.Context, SystemPermission) (bool, error) {
	return false, ErrUnavailable
}
func OpenSystemPermission(context.Context, SystemPermission) error {
	return ErrUnavailable
}
