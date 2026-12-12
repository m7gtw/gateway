//go:build unix

package main

import "syscall"

// Opening a FIFO substituted after stat must not block the signer.
const regularReadFlags = syscall.O_NONBLOCK
