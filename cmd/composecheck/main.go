// composecheck is the Compose misconfiguration check of the security gate;
// it reads files and never starts a container.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/m7gtw/gateway/internal/composecheck"
)

type generatedFlag map[string]string

func (g generatedFlag) String() string { return "" }

func (g generatedFlag) Set(v string) error {
	name, file, ok := strings.Cut(v, "=")
	if !ok || name == "" || file == "" {
		return fmt.Errorf("want NAME=FILE")
	}
	g[name] = file
	return nil
}

func main() {
	root := flag.String("root", ".", "gateway source directory")
	report := flag.String("json", "", "also write the verdict as JSON to this file")
	files := flag.String("files", "", "the project's file inventory, NUL-separated paths relative to root (git ls-files -z)")
	generated := generatedFlag{}
	flag.Var(generated, "generated", "NAME=FILE: check FILE as the generated Compose file shipped as NAME (repeatable)")
	flag.Parse()
	if *files == "" {
		fmt.Fprintln(os.Stderr, "Compose check failed: -files is required")
		os.Exit(2)
	}
	inventory, err := os.ReadFile(*files) // #nosec G304 -- an explicit path the gate passes on its own command line
	if err != nil {
		fmt.Fprintln(os.Stderr, "Compose check failed:", err)
		os.Exit(2)
	}
	docs := map[string][]byte{}
	for name, file := range generated {
		body, err := os.ReadFile(file) // #nosec G304 -- an explicit path the gate passes on its own command line
		if err != nil {
			fmt.Fprintln(os.Stderr, "Compose check failed:", err)
			os.Exit(2)
		}
		docs[name] = body
	}
	res, err := composecheck.Run(*root, inventory, docs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Compose check failed:", err)
		os.Exit(2)
	}
	if *report != "" {
		body, err := json.MarshalIndent(res, "", "  ")
		if err == nil {
			err = os.WriteFile(*report, append(body, '\n'), 0o600) // #nosec G703 -- the report path the gate passes on its own command line
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Compose check failed:", err)
			os.Exit(2)
		}
	}
	for _, f := range res.Unjustified {
		fmt.Fprintln(os.Stderr, f.String())
	}
	for _, s := range res.Stale {
		fmt.Fprintf(os.Stderr, "%s: stale exception for %s in %s: accepts %d, found %d\n",
			composecheck.ExceptionsFile, s.Rule, s.Place, s.Accepted, s.Found)
	}
	for _, p := range res.StaleExclude {
		fmt.Fprintf(os.Stderr, "%s: stale exclusion: %s does not exist\n", composecheck.ExceptionsFile, p)
	}
	if !res.Passed() {
		fmt.Fprintf(os.Stderr, "Compose misconfiguration check FAILED: fix the file, or accept the finding in %s with its statement\n", composecheck.ExceptionsFile)
		os.Exit(1)
	}
	fmt.Printf("Compose misconfiguration check PASS: %d files, %d accepted findings, %d excluded tooling files\n",
		len(res.Files), len(res.Accepted), len(res.Excluded))
}
