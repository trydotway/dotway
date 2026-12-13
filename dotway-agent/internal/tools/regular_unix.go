//go:build !windows

package tools

import "syscall"

// Reject FIFOs after opening without waiting for another process to open them.
const nonblockingRead = syscall.O_NONBLOCK
