// timeoutcheck is a deterministic source gate over the gateway, the store
// and the Enterprise modules: no fixed timeout outside a named helper or a
// reviewed exception, and a baseline of today's debt that only shrinks. See
// internal/timeoutcheck. With -codemod it rewrites the console and admin
// API database steps it can prove to the admin helper.
package main

import (
	"flag"
	"os"

	"github.com/m7gtw/gateway/internal/timeoutcheck"
)

func main() {
	root := flag.String("root", ".", "gateway source directory")
	write := flag.Bool("write-baseline", false, "rewrite "+timeoutcheck.BaselineFile+" to the current findings; refused while a finding is new")
	grow := flag.Bool("allow-growth", false, "with -write-baseline, record new findings too (only when the check is born or a reviewer accepts the debt)")
	codemod := flag.Bool("codemod", false, "rewrite context.WithTimeout(r.Context(), d) in console and admin API handlers whose context reaches only the store to the admin helper; prints a diff unless -apply")
	apply := flag.Bool("apply", false, "with -codemod, write the rewritten files")
	helper := flag.String("helper", timeoutcheck.DefaultCodemod.Helper, "with -codemod, the Server method the gateway's admin steps use")
	eeHelper := flag.String("ee-helper", timeoutcheck.DefaultCodemod.EEHelper, "with -codemod, the host method the Enterprise modules' admin steps use")
	refusals := flag.Bool("refusals", false, "with -codemod, list every refused site with its reason")
	flag.Parse()
	if *codemod {
		opts := timeoutcheck.CodemodOptions{Helper: *helper, EEHelper: *eeHelper, Apply: *apply, ListRefusals: *refusals}
		os.Exit(timeoutcheck.RunCodemod(*root, opts, os.Stdout, os.Stderr))
	}
	os.Exit(timeoutcheck.Run(*root, timeoutcheck.Options{WriteBaseline: *write, AllowGrowth: *grow}, os.Stdout, os.Stderr))
}
