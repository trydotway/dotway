//go:build !linux

package browser

import "context"

// CanInstall is false: Windows and macOS come with a browser.
func CanInstall() bool { return false }

func Install(context.Context, string, func(int)) error { return ErrNoBrowser }
