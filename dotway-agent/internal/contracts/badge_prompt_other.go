//go:build !linux || android || !cgo || !pipewire

package contracts

const waylandBuild = false

func waylandBadgePrompt() bool { return false }
