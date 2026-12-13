package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
)

func run(t *tree, args []string, out, diag io.Writer) error {
	switch {
	case len(args) == 3 && args[0] == "verify-site":
		version, err := declared(t)
		if err != nil {
			return err
		}
		raw, err := read(t.Root, changelog)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return verifySite(ctx, nil, version, args[1], args[2], parseLog(raw))
	case len(args) == 1 && args[0] == "--fix":
		edits, report, err := fix(t)
		if err != nil {
			return err
		}
		if err = apply(t, edits); err != nil {
			return err
		}
		for _, s := range report {
			fmt.Fprintln(out, "release content: dropped the unlinked twin "+s)
		}
		fmt.Fprintf(out, "release content: %d unlinked twin(s) dropped\n", len(report))
	case len(args) == 1 && args[0] == "--record-baseline":
		v, err := declared(t)
		if err != nil {
			return err
		}
		if !finalRE.MatchString(v) {
			return errors.New("only a final release is recorded")
		}
		raw, err := publicfiles.Git(t.Name(), "rev-parse", "--verify", "HEAD^{commit}").Output()
		if err != nil {
			return err
		}
		sha := strings.TrimSpace(string(raw))
		if !commitRE.MatchString(sha) {
			return errors.New("invalid checkout commit")
		}
		ids, err := flags(t)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(baseline{v, sha, ids}, "", " ")
		if err != nil {
			return err
		}
		_, err = t.Lstat(baselineFile)
		exists := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		var old string
		if exists {
			old, err = readRaw(t.Root, baselineFile)
			if err != nil {
				return err
			}
		}
		next := string(data) + "\n"
		if old != next {
			if err = apply(t, []edit{{baselineFile, old, next, exists}}); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "release content: recorded release %s at %.12s with %d flags in %s\n", v, sha, len(ids), baselineFile)
	case len(args) == 2 && args[0] == "publish-posts":
		v := strings.TrimPrefix(args[1], "v")
		edits, report, n, err := publish(t, v)
		if err != nil {
			return err
		}
		if err := t.MkdirAll(blogDir, 0755); err != nil {
			return err
		}
		if err = apply(t, edits); err != nil {
			return err
		}
		for _, s := range report {
			fmt.Fprintln(out, "publish-release-posts: "+s)
		}
		fmt.Fprintf(out, "publish-release-posts: %d feature post(s) of %s; %d file(s) changed", n, v, len(report))
		if len(report) == 0 {
			fmt.Fprint(out, ", nothing to do")
		}
		fmt.Fprintln(out)
	case len(args) == 0 || len(args) == 1 && args[0] == "--release-gate":
		problems, notes, err := check(t, len(args) == 1)
		if err != nil {
			return err
		}
		for _, s := range notes {
			fmt.Fprintln(out, "release content: "+s)
		}
		if len(problems) > 0 {
			for _, s := range problems {
				fmt.Fprintln(diag, "  "+s)
			}
			return fmt.Errorf("%d problem(s)", len(problems))
		}
		fmt.Fprintln(out, "release content: OK")
	default:
		return errors.New("usage: check-release-content [--release-gate | --fix | --record-baseline | publish-posts VERSION | verify-site DEPLOYMENT_URL SHA256SUMS_DIGEST]")
	}
	return nil
}
func openTree(dir string) (*tree, error) {
	name, err := publicfiles.CheckoutRoot(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return &tree{root, map[string]bool{}, map[string]map[string]bool{}}, nil
}
func main() {
	t, err := openTree(".")
	if err == nil {
		err = run(t, os.Args[1:], os.Stdout, os.Stderr)
		err = errors.Join(err, t.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release content:", err)
		os.Exit(1)
	}
}
