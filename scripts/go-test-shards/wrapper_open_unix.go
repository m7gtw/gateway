//go:build unix

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Open the fixed leaf relative to the private directory. Never traverse a
// substituted symlink or wait for a writer on a substituted FIFO.
func openBuiltFile(root *os.Root) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), "denynet", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(root.Name(), "denynet")), nil // #nosec G115 -- Openat returns a valid nonnegative descriptor on success.
}
