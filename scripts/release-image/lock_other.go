//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package main

import "os"

// These systems do not ship a release toolchain. Claim the commit section
// exclusively; a leftover marker after a forced shutdown fails closed.
func lockOutput(root *os.Root) (func(), error) {
	const lock = ".release-image-publishing"
	if err := root.Mkdir(lock, 0700); err != nil {
		return nil, err
	}
	return func() { root.Remove(lock) }, nil
}
