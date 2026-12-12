//go:build !unix && !windows

package main

import (
	"errors"
	"os"
	"time"
)

const nonblock = 0

func setTime(root *os.Root, name string, ns int64) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("this platform cannot set a symbolic link's own time")
	}
	when := time.Unix(0, ns)
	return root.Chtimes(name, when, when)
}
