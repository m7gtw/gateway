//go:build unix

package main

import "syscall"

const readFlags = syscall.O_NONBLOCK
