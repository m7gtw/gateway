//go:build !linux && !darwin

package main

import (
	"fmt"
	"os"
)

// A platform without a denial the gate can prove refuses to run anything.
func main() {
	fmt.Fprintln(os.Stderr, "denynet: no network denial on this platform")
	os.Exit(1)
}
