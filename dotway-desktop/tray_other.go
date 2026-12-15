//go:build !linux

package main

func canReopenFromTray() bool { return true }
