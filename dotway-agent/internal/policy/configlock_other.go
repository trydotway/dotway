//go:build !unix && !windows

package policy

import "errors"

// Configuration writes fail closed where no cross-process lock is available.
func lockConfigFile(string) (func(), error) {
	return nil, errors.New("configuration locking is not supported on this platform")
}
