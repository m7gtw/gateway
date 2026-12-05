//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// markLifelineCloseOnExec keeps a process the gateway starts from holding the
// lifeline; takeParentLifeline calls it before anything else runs.
func markLifelineCloseOnExec(fd int) { syscall.CloseOnExec(fd) }

// inheritedLifeline checks that the inherited descriptor is the readable end
// of a pipe or a connected socket before wrapping it, and marks it
// close-on-exec, so a process the gateway starts never holds it. A write-only
// pipe end or a listening socket would fail the first read, which the watcher
// takes for a gone launcher, so the gateway would drain right after boot.
func inheritedLifeline(fd int) (*os.File, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, fmt.Errorf("is not an open descriptor: %w", err)
	}
	switch uint32(stat.Mode) & syscall.S_IFMT {
	case syscall.S_IFIFO:
	case syscall.S_IFSOCK:
		if _, err := syscall.Getpeername(fd); err != nil {
			return nil, fmt.Errorf("is not a connected socket: %w", err)
		}
	default:
		return nil, errors.New("is not a pipe or socket")
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return nil, fmt.Errorf("is not an open descriptor: %w", err)
	}
	if flags&unix.O_ACCMODE == unix.O_WRONLY {
		return nil, errors.New("is write-only, so it cannot be read")
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), "parent-lifeline"), nil
}
