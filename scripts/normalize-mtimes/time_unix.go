//go:build unix

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const nonblock = unix.O_NONBLOCK

func setTime(root *os.Root, name string, ns int64) error {
	dir, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	when := unix.NsecToTimespec(ns)
	return unix.UtimesNanoAt(int(dir.Fd()), filepath.Base(name), []unix.Timespec{when, when}, unix.AT_SYMLINK_NOFOLLOW)
}
