//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"errors"
	"os"
	"syscall"
)

// The directory has a stable inode even as its modules are added. The kernel
// drops the lock at process exit, including termination without a defer.
func lockEE(root *os.Root) (func() error, error) {
	dir, err := root.Open("ee")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	return dir.Close, nil
}
