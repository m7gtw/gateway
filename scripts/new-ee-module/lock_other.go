//go:build !darwin && !dragonfly && !freebsd && !illumos && !linux && !netbsd && !openbsd && !windows

package main

import "os"

// On systems without the native lock primitives, a private directory
// serializes local generators. Removing this empty directory after a crash
// requires confirming that the old generator has exited.
func lockEE(root *os.Root) (func() error, error) {
	const name = "ee/.new-ee-module.lock"
	if err := root.Mkdir(name, 0700); err != nil {
		return nil, err
	}
	return func() error { return root.Remove(name) }, nil
}
