//go:build !unix

package main

import "os/exec"

// POSIX process groups are unavailable on these hosts. Keep CommandContext's
// direct process cancellation and the same bounded pipe drain.
func ownCommand(_ *exec.Cmd) func() error { return func() error { return nil } }
