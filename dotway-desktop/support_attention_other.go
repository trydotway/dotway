//go:build !windows

package main

import "context"

// Browser title cue is portable; native Taskbar attention is Windows-only.
func watchSupportAttention(context.Context, string) {}
