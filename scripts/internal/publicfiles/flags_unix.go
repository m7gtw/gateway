//go:build unix

package publicfiles

import "syscall"

const nonblock = syscall.O_NONBLOCK
