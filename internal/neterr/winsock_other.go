//go:build !windows

package neterr

import "syscall"

// Outside Windows the POSIX values are what the sockets report.
var winsock = map[syscall.Errno]syscall.Errno{}
