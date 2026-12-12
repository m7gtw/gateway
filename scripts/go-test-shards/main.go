package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
)

const coverageEnv = "GATEWAY_GO_COVERAGE_DIR"
const deniedFlag = "-ldflags=-X=main.gatewayNetworkDenied=1"

var timeoutFlag = regexp.MustCompile(`^[1-9][0-9]{0,2}m$`)

func checkGOFLAGS(value string) error {
	forbidden := []string{"run", "skip", "list", "fuzz", "bench", "count", "timeout", "shuffle", "short", "args"}
	check := func(s string) error {
		name, _, _ := strings.Cut(strings.TrimLeft(s, "-"), "=")
		if slices.Contains(forbidden, strings.TrimPrefix(name, "test.")) {
			return errors.New("GOFLAGS must not override gate test selection or execution")
		}
		return nil
	}
	// Go accepts a quoted leading field. Also check shell-style quoted forms
	// used by existing callers, before allowing build flags to reach go test.
	for _, f := range strings.Fields(value) {
		if err := check(f); err != nil {
			return err
		}
	}
	var field strings.Builder
	var quote rune
	escaped := false
	for _, r := range value {
		switch {
		case escaped:
			field.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				field.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case unicode.IsSpace(r):
			if err := check(field.String()); err != nil {
				return err
			}
			field.Reset()
		default:
			field.WriteRune(r)
		}
	}
	if quote != 0 || escaped {
		return errors.New("malformed GOFLAGS")
	}
	return check(field.String())
}

type runner struct {
	dir            string
	wrapper        *builtWrapper
	stdout, stderr io.Writer
}

func (r runner) command(args ...string) *exec.Cmd {
	var cmd *exec.Cmd
	if r.wrapper == nil {
		cmd = exec.Command("go", args...) // #nosec G204 -- fixed go subcommands and flags, package and function names validated in discover.
		cmd.Dir = r.dir
	} else {
		wrapped := []string{"go", args[0]}
		if args[0] == "test" {
			wrapped = append(wrapped, deniedFlag)
		}
		cmd = r.wrapper.command(context.Background(), r.dir, append(wrapped, args[1:]...)...)
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	}
	cmd.Stderr = r.stderr
	return cmd
}
func (r runner) output(args ...string) ([]byte, error) { return r.command(args...).Output() }

func (r *runner) prove(ctx context.Context, directory string) (err error) {
	binary := filepath.Join(directory, "denynet")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/denynet") // #nosec G204 -- fixed target in a private temporary directory.
	build.Dir = r.dir
	build.Stdout = r.stdout
	build.Stderr = r.stderr
	if err := runQualification(ctx, build); err != nil {
		return fmt.Errorf("build network denial: %w", err)
	}
	wrapper, err := openWrapper(directory)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, wrapper.file.Close())
		}
	}()
	proof := wrapper.command(ctx, r.dir, "-prove")
	proof.Stderr = r.stderr
	var data bytes.Buffer
	proof.Stdout = &data
	if err := runQualification(ctx, proof); err != nil {
		return fmt.Errorf("network denial is not proven: %w", err)
	}
	if !bytes.HasPrefix(data.Bytes(), []byte("network denial proven")) {
		return errors.New("missing network denial proof")
	}
	_, err = r.stdout.Write(data.Bytes())
	if err != nil {
		return err
	}
	r.wrapper = wrapper
	return nil
}

func coverageDir(name string) error {
	if name == "" {
		return nil
	}
	if !filepath.IsAbs(name) {
		return errors.New("coverage directory must be absolute")
	}
	volume := filepath.VolumeName(name) + string(filepath.Separator)
	relative, err := filepath.Rel(volume, name)
	if err != nil || !filepath.IsLocal(relative) {
		return errors.New("invalid coverage path")
	}
	root, err := os.OpenRoot(volume)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(relative, 0700); err != nil {
		return err
	}
	info, err := root.Lstat(relative)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("coverage path must be a directory, not a link")
	}
	dir, err := root.Open(relative)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(1)
	if err != nil && err != io.EOF {
		return err
	}
	if len(entries) > 0 {
		return errors.New("coverage directory must be empty")
	}
	return nil
}
func runGroups(inv inventory, flags []string, coverage string, out io.Writer, run func([]string) error) error {
	args := func(profile string) []string {
		argv := append([]string{"test"}, flags...)
		if coverage != "" {
			argv = append(argv, "-coverprofile="+filepath.Join(coverage, profile+".out"))
		}
		return argv
	}
	if len(inv.Packages) > 0 {
		if err := run(append(args("packages"), inv.Packages...)); err != nil {
			return err
		}
	}
	for i, names := range inv.Groups {
		n, total := i+1, len(inv.Groups)
		if inv.Numbers != nil {
			n = (*inv.Numbers)[i]
			total = *inv.Total
		}
		fmt.Fprintf(out, "Go gateway group %d/%d: %d runnable functions\n", n, total, len(names))
		escaped := make([]string, len(names))
		for i, name := range names {
			escaped[i] = regexp.QuoteMeta(name)
		}
		argv := append(args(fmt.Sprintf("gateway-%03d", n)), "-run", "^("+strings.Join(escaped, "|")+")$", gateway)
		if err := run(argv); err != nil {
			return err
		}
	}
	return nil
}
func exitCode(err error) int {
	var failure *exec.ExitError
	if errors.As(err, &failure) {
		if status := failure.ExitCode(); status >= 0 {
			return status
		}
		if status, ok := failure.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
	}
	return 1
}
func execute(args []string, root string, out, diag io.Writer) int {
	fs := flag.NewFlagSet("go-test-shards", flag.ContinueOnError)
	fs.SetOutput(diag)
	race := fs.Bool("race", false, "use the race detector")
	count := fs.String("count", "", "override test count with one")
	timeout := fs.String("timeout", "", "whole minutes, such as 60m")
	shardArg := fs.String("shard", "", "select part K/N")
	list := fs.Bool("list", false, "print the plan")
	onlyArg := fs.String("plan", "", "path of a go_unit selection")
	deny := fs.Bool("deny-network", false, "run Go commands in the proven network wrapper")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	supplied := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { supplied[f.Name] = true })
	if fs.NArg() != 0 || supplied["count"] && *count != "1" || supplied["timeout"] && !timeoutFlag.MatchString(*timeout) {
		fs.Usage()
		return 2
	}
	var part shard
	var err error
	if supplied["shard"] {
		part, err = parseShard(*shardArg)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
	}
	fail := func(err error) int { fmt.Fprintf(diag, "Go test grouping failed: %v\n", err); return 1 }
	if err := checkGOFLAGS(os.Getenv("GOFLAGS")); err != nil {
		return fail(err)
	}
	var only map[string]bool
	if supplied["plan"] {
		b, err := readInput(*onlyArg)
		if err != nil {
			return fail(err)
		}
		only, err = selection(b)
		if err != nil {
			return fail(err)
		}
		if only != nil && supplied["shard"] {
			return fail(errors.New("a package selection and a shard do not combine"))
		}
	}
	r := runner{dir: root, stdout: out, stderr: diag}
	if *deny {
		scratch, err := os.MkdirTemp("", "denynet-")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(scratch)
		if *list {
			r.stdout = diag
		}
		if err = r.prove(context.Background(), scratch); err != nil {
			return fail(err)
		}
		defer r.wrapper.file.Close()
	}
	var flags []string
	if *race {
		flags = append(flags, "-race")
	}
	if *count == "1" {
		flags = append(flags, "-count=1")
	}
	inv, err := discover(r.output, flags, only)
	if err != nil {
		return fail(err)
	}
	if only != nil {
		// Keep stdout machine-readable in list mode.
		log := out
		if *list {
			log = diag
		}
		msg := ""
		if len(inv.Groups) > 0 {
			msg = " and the gateway package"
		}
		fmt.Fprintf(log, "Go round: %d selected packages%s\n", len(inv.Packages), msg)
	}
	if part.count > 0 {
		w, err := readWeights(filepath.Join(root, "scripts/go-test-times.json"))
		if err != nil {
			return fail(err)
		}
		inv, err = assign(inv, part, w)
		if err != nil {
			return fail(err)
		}
	}
	if *list {
		if err := json.NewEncoder(out).Encode(inv); err != nil {
			return fail(err)
		}
		return 0
	}
	coverage := os.Getenv(coverageEnv)
	if err := coverageDir(coverage); err != nil {
		return fail(err)
	}
	if *timeout != "" {
		flags = append(flags, "-timeout="+*timeout)
	}
	err = runGroups(inv, flags, coverage, out, func(args []string) error { cmd := r.command(args...); cmd.Stdout = out; return cmd.Run() })
	if err != nil {
		fmt.Fprintln(diag, err)
		return exitCode(err)
	}
	return 0
}
func main() {
	root := os.Getenv("M7GTW_TEST_SHARDS_ROOT")
	if root == "" {
		root = "."
	}
	if len(os.Args) > 1 && os.Args[1] == "postgres" {
		os.Exit(postgresMain(os.Args[2:], root, os.Stdout, os.Stderr))
	}
	os.Exit(execute(os.Args[1:], root, os.Stdout, os.Stderr))
}
