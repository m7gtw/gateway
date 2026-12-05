// Command parameters generates or checks the console's safe definition snapshot.
// It never loads operator configuration, reads ENV selectors or resolves secrets.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"os"
)

func execute(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("parameters", flag.ContinueOnError)
	check := flags.Bool("check", false, "check committed snapshot")
	write := flags.Bool("write", false, "regenerate committed snapshot")
	out := flags.String("out", "web/src/parameterCatalog.generated.json", "snapshot file")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *check && *write {
		return fmt.Errorf("select one parameter snapshot mode")
	}
	data, err := config.ParameterDefinitionsJSON()
	if err != nil {
		return fmt.Errorf("parameter definitions unavailable")
	}
	if *check {
		f, err := os.Open(*out)
		if err != nil {
			return fmt.Errorf("parameter definitions snapshot missing or stale")
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return fmt.Errorf("parameter definitions snapshot missing or stale")
		}
		actual, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
		if err != nil || !bytes.Equal(data, actual) {
			return fmt.Errorf("parameter definitions snapshot missing or stale")
		}
		return nil
	}
	if *write {
		if err := os.WriteFile(*out, data, 0644); err != nil { // #nosec G306 -- generated public documentation, versioned
			return fmt.Errorf("cannot write parameter definitions snapshot")
		}
		return nil
	}
	_, err = stdout.Write(data)
	return err
}
func main() {
	if err := execute(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
