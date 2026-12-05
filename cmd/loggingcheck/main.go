// loggingcheck is a deterministic source gate; it never starts the gateway.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/m7gtw/gateway/internal/loggingcheck"
)

func main() {
	root := flag.String("root", ".", "gateway source directory")
	flag.Parse()
	findings, err := loggingcheck.Tree(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Logging ownership scan failed:", err)
		os.Exit(1)
	}
	for _, finding := range findings {
		fmt.Fprintln(os.Stderr, finding.String())
	}
	if len(findings) != 0 {
		os.Exit(1)
	}
	fmt.Println("HTTP failure logging ownership PASS")
}
