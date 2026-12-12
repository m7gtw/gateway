package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/m7gtw/gateway/scripts/internal/featurecatalog"
)

// catalogIDs reads a supplied source tree while the caller runs the command
// from the checkout containing the tool. The release gate also uses this on
// historical snapshots and small, independently constructed repositories.
func catalogIDs(args []string, out, diag io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(diag, "usage: catalog-ids SOURCE_DIRECTORY")
		return 2
	}
	root, err := os.OpenRoot(args[0])
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer root.Close()
	flags, _, err := featurecatalog.Read(root.FS(), 1)
	if err == nil {
		err = json.NewEncoder(out).Encode(slices.Sorted(maps.Keys(flags)))
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	return 0
}
