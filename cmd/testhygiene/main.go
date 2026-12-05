// testhygiene is a deterministic source gate over the Go tests; it never
// runs them. See internal/testhygiene for what it refuses.
package main

import (
	"flag"
	"os"

	"github.com/m7gtw/gateway/internal/testhygiene"
)

func main() {
	root := flag.String("root", ".", "gateway source directory")
	lower := flag.Bool("lower", false, "lower the time.Sleep budget to the current counts; refused while any file is over its budget")
	flag.Parse()
	os.Exit(testhygiene.Run(*root, *lower, os.Stdout, os.Stderr))
}
