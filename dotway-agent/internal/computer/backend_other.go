//go:build (!linux || android) && !windows && !darwin

package computer

func New() Backend { return nil }
