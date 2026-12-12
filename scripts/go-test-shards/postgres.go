package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const pgName = "gateway PostgreSQL tests"

type dbPart struct {
	pkg, binary string
	names       []string
}

type postgresRunner struct {
	runner
	ctx     context.Context
	scratch *os.Root
	jobs    int
	shard   shard
	timeout string
}

// Only the private, proven wrapper and fixed Go commands or test binaries
// built here can be started. The command never goes through a shell.
func (r *postgresRunner) child(dir, binary string, args ...string) *exec.Cmd {
	workdir := filepath.Join(r.dir, dir)
	if r.wrapper != nil {
		cmd := r.wrapper.command(r.ctx, workdir, append([]string{binary}, args...)...)
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
		return cmd
	}
	cmd := exec.CommandContext(r.ctx, binary, args...) // #nosec G204 -- fixed go compiler or a test executable built in this runner's private directory.
	cmd.Dir = workdir
	return cmd
}

func (r *postgresRunner) prepare() ([]dbPart, error) {
	var parts []dbPart
	packages := postgresPackages(r.shard)
	if r.shard.count > 0 {
		extra := ""
		if len(packages) > 1 {
			extra = " and " + strings.Join(packages[1:], ", ")
		}
		fmt.Fprintf(r.stdout, "%s: shard %d/%d: a share of %s's tests%s\n", pgName, r.shard.index, r.shard.count, gatewayDB, extra)
	}
	for i, pkg := range packages {
		binary := filepath.Join(r.scratch.Name(), fmt.Sprintf("package-%d.test", i))
		build := r.child(".", "go", "test", "-c", "-o", binary, pkg)
		build.Stdout = r.stdout
		build.Stderr = r.stderr
		if err := runQualification(r.ctx, build); err != nil {
			return nil, fmt.Errorf("the test binary of %s did not build: %w", pkg, err)
		}
		list := r.child(pkg, binary, "-test.list", runnable)
		list.Stderr = r.stderr
		var inventory bytes.Buffer
		list.Stdout = &inventory
		if err := runQualification(r.ctx, list); err != nil {
			return nil, fmt.Errorf("test inventory for %s: %w", pkg, err)
		}
		names := records(inventory.Bytes())
		slices.Sort(names)
		if len(names) == 0 {
			return nil, fmt.Errorf("empty inventory for %s", pkg)
		}
		for j, n := range names {
			if !token.IsIdentifier(n) || !(strings.HasPrefix(n, "Test") || strings.HasPrefix(n, "Fuzz") || strings.HasPrefix(n, "Example")) || j > 0 && names[j-1] == n {
				return nil, fmt.Errorf("invalid or duplicate test inventory for %s", pkg)
			}
		}
		switch pkg {
		case moneyPackage:
			var missing []string
			for _, n := range moneyTests {
				if _, ok := slices.BinarySearch(names, n); !ok {
					missing = append(missing, n)
				}
			}
			if len(missing) > 0 {
				slices.Sort(missing)
				return nil, fmt.Errorf("money-path tests missing from %s: %s", pkg, strings.Join(missing, ", "))
			}
			names = slices.Clone(moneyTests)
			slices.Sort(names)
		case gatewayDB:
			names = share(names, r.shard)
			if len(names) == 0 {
				return nil, fmt.Errorf("shard %d/%d has none of %s's tests to run", r.shard.index, r.shard.count, pkg)
			}
			count := min(len(names), r.jobs)
			for k := 1; k <= count; k++ {
				parts = append(parts, dbPart{pkg, binary, share(names, shard{k, count})})
			}
			continue
		}
		parts = append(parts, dbPart{pkg, binary, names})
	}
	return parts, nil
}

func logName(index int) string { return fmt.Sprintf("part-%d.log", index+1) }

func (r *postgresRunner) runPart(index int, part dbPart) error {
	log, err := r.scratch.OpenFile(logName(index), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// prepare accepted Go identifiers only, which have no regexp metacharacters.
	pattern := "^(" + strings.Join(part.names, "|") + ")$"
	cmd := r.child(part.pkg, part.binary, "-test.count=1", "-test.timeout="+r.timeout, "-test.run", pattern)
	cmd.Stdout = log
	cmd.Stderr = log
	return errors.Join(runQualification(r.ctx, cmd), log.Close())
}

var failureLine = regexp.MustCompile(`^(--- FAIL|FAIL|panic:|\s+\S+_test\.go:\d+:)`)

func reportFailure(log io.Reader, index int, out io.Writer) error {
	fmt.Fprintf(out, "--- part %d: failures\n", index+1)
	reader := bufio.NewReader(log)
	var tail [60]string
	count := 0
	timedOut := false
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			tail[count%len(tail)] = line
			count++
			switch {
			case failureLine.MatchString(line):
				fmt.Fprintln(out, line)
				timedOut = strings.HasPrefix(line, "panic: test timed out")
			case timedOut && strings.TrimSpace(line) != "":
				fmt.Fprintln(out, line)
			default:
				timedOut = false
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return err
			}
			break
		}
	}
	fmt.Fprintf(out, "--- part %d: last 60 lines\n", index+1)
	for i := max(0, count-len(tail)); i < count; i++ {
		fmt.Fprintln(out, tail[i%len(tail)])
	}
	return nil
}

func (r *postgresRunner) run(parts []dbPart) error {
	total, later := 0, 0
	for _, p := range parts {
		total += len(p.names)
		if slices.Contains(storePackages, p.pkg) {
			later++
		}
	}
	fmt.Fprintf(r.stdout, "%s: %d runnable functions in %d parallel parts, then %d\n", pgName, total, len(parts)-later, later)
	start := time.Now()
	var failed []int
	for _, storeWave := range []bool{false, true} {
		results := make([]chan error, len(parts))
		for i, p := range parts {
			if slices.Contains(storePackages, p.pkg) != storeWave {
				continue
			}
			results[i] = make(chan error, 1)
			go func() { results[i] <- r.runPart(i, p) }()
		}
		for i, done := range results {
			if done == nil {
				continue
			}
			result := "ok"
			if err := <-done; err != nil {
				result = "FAILED"
				failed = append(failed, i)
				fmt.Fprintf(r.stderr, "%s: part %d: %v\n", pgName, i+1, err)
			}
			fmt.Fprintf(r.stdout, "%s: part %d/%d %s (%s, %d functions, %.0fs)\n", pgName, i+1, len(parts), result, parts[i].pkg, len(parts[i].names), time.Since(start).Seconds())
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
	}
	for _, i := range failed {
		log, err := r.scratch.Open(logName(i))
		if err != nil {
			return err
		}
		if err := errors.Join(reportFailure(log, i, r.stdout), log.Close()); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return errors.New("one or more parts failed")
	}
	return nil
}

func postgresExecute(ctx context.Context, args []string, root string, out, diag io.Writer) int {
	flags := flag.NewFlagSet("postgres", flag.ContinueOnError)
	flags.SetOutput(diag)
	jobs := flags.String("jobs", strconv.Itoa(min(runtime.NumCPU(), 4)), "parallel gateway parts, between 1 and 16")
	timeout := flags.String("timeout", "20m", "per-part deadline in whole minutes")
	deny := flags.Bool("deny-network", false, "deny outbound network except loopback and owned services")
	shardArg := flags.String("shard", "", "share K/N of the step")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	n, err := strconv.Atoi(*jobs)
	if err != nil || n < 1 || n > 16 || !timeoutFlag.MatchString(*timeout) || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	var s shard
	var specified bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "shard" {
			specified = true
		}
	})
	if specified {
		s, err = parseShard(*shardArg)
		if err != nil || s.count > 16 {
			fmt.Fprintln(diag, "shard must be K/N with 1 <= K <= N <= 16")
			return 2
		}
	}
	var missing []string
	for _, name := range databaseEnv {
		if os.Getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(diag, "%s: %s is not set; run through scripts/with-test-services.py\n", pgName, strings.Join(missing, ", "))
		return 2
	}
	fail := func(err error) int { fmt.Fprintf(diag, "%s: %v\n", pgName, err); return 1 }
	if err := checkGOFLAGS(os.Getenv("GOFLAGS")); err != nil {
		return fail(err)
	}
	dir, err := os.MkdirTemp("", "gateway-postgres-")
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return fail(err)
	}
	scratch, err := os.OpenRoot(dir)
	if err != nil {
		return fail(err)
	}
	defer scratch.Close()
	r := postgresRunner{runner: runner{dir: root, stdout: out, stderr: diag}, ctx: ctx, scratch: scratch, jobs: n, shard: s, timeout: *timeout}
	if *deny {
		if err := r.prove(ctx, dir); err != nil {
			return fail(err)
		}
		defer r.wrapper.file.Close()
	}
	parts, err := r.prepare()
	if err != nil {
		return fail(err)
	}
	if err := r.run(parts); err != nil {
		return fail(err)
	}
	return 0
}

func postgresMain(args []string, root string, out, diag io.Writer) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan int, 1)
	go func() { done <- postgresExecute(ctx, args, root, out, diag) }()
	select {
	case status := <-done:
		return status
	case sig := <-signals:
		cancel()
		<-done
		return 128 + int(sig.(syscall.Signal))
	}
}
