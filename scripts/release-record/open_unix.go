//go:build unix

package main

import "syscall"

// A FIFO substituted between stat and open must never wait for a writer.
const readFlags = syscall.O_NONBLOCK
