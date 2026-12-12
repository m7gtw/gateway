package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// innerFlag is the Linux wrapper's second stage; macOS has none.
const innerFlag = "-inner"

// profile refuses every outbound connection but loopback (which on macOS
// also covers the host's own interface addresses) and Unix sockets, and
// then the system resolver's socket, so a public name does not resolve; a
// name in /etc/hosts, such as localhost, still does.
const profile = `(version 1)
(allow default)
(deny network-outbound)
(allow network-outbound (remote ip "localhost:*"))
(allow network-outbound (remote unix-socket))
(deny network-outbound (remote unix-socket (path-literal "/private/var/run/mDNSResponder")))`

// deny replaces this process with the command under sandbox-exec; the
// loopback services need no relay.
func deny(argv []string, _ []int, stderr io.Writer) int {
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintln(stderr, "denynet:", err)
		return 1
	}
	err = syscall.Exec("/usr/bin/sandbox-exec", append([]string{"sandbox-exec", "-p", profile, path}, argv[1:]...), os.Environ()) // #nosec G204 G702 -- running the command on its own command line, network denied, is what this test wrapper is for
	fmt.Fprintln(stderr, "denynet: sandbox-exec:", err)
	return 1
}

func inner(_ []string, stderr io.Writer) int {
	fmt.Fprintln(stderr, "denynet: "+innerFlag+" is the Linux wrapper's own stage")
	return 2
}

// namespace is empty: macOS has no network namespaces, and prove relies
// on the unwrapped control instead.
func namespace() string { return "" }

func ownExecutable() (string, error) { return os.Executable() }
