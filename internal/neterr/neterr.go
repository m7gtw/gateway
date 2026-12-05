// Package neterr classifies socket errors the same way on every platform.
//
// On Windows, Winsock reports WSAECONNREFUSED (10061) and its siblings, which
// are not the values of syscall.ECONNREFUSED and friends there, so a plain
// errors.Is against the POSIX names silently misses them and a refused
// connection is reported as a generic failure.
package neterr

import (
	"errors"
	"syscall"
)

// Is reports whether err is target, also matching the Winsock equivalent of
// a POSIX socket errno on Windows.
func Is(err error, target syscall.Errno) bool {
	if errors.Is(err, target) {
		return true
	}
	if alt, ok := winsock[target]; ok {
		return errors.Is(err, alt)
	}
	return false
}

// Refused reports a refused connection.
func Refused(err error) bool { return Is(err, syscall.ECONNREFUSED) }

// Unreachable reports a refused connection or an unreachable host or network.
func Unreachable(err error) bool {
	return Refused(err) || Is(err, syscall.EHOSTUNREACH) || Is(err, syscall.ENETUNREACH)
}
