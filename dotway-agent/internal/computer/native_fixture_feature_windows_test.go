//go:build windows

package computer

func nativeFixtureWGCGateEnabled() bool { return wgcEnabled() }
