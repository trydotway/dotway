//go:build unix

package policy

import "syscall"

// openNonblock keeps an open of a name that was swapped for a FIFO or device
// from stalling before the handle is checked (T069-05). It has no effect on
// reads from the regular files that pass the check.
const openNonblock = syscall.O_NONBLOCK
