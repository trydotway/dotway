//go:build !unix

package policy

// openNonblock is zero where opening a file system name cannot block on a
// FIFO (Windows has no FIFOs in directories).
const openNonblock = 0
