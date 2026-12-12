package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
)

func run(ctx context.Context, args []string, gh gitHub, out, diag io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected check, body or create")
	}
	cmd := args[0]
	if cmd != "check" && cmd != "body" && cmd != "create" {
		return errors.New("unknown release command")
	}
	var opt options
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(diag)
	fs.StringVar(&opt.tag, "tag", "", "release tag")
	fs.StringVar(&opt.root, "root", "", "release notes checkout")
	if cmd != "check" {
		fs.StringVar(&opt.repo, "repo", os.Getenv("GITHUB_REPOSITORY"), "repository owner/name")
		fs.StringVar(&opt.record, "record", "", "release record")
		fs.StringVar(&opt.assets, "assets", "", "asset directory")
		fs.StringVar(&opt.recordSHA, "record-sha256", "", "digest of the release record")
		fs.StringVar(&opt.commit, "commit", "", "expected tag commit")
	}
	if cmd == "create" {
		fs.BoolVar(&opt.resume, "resume-verified", false, "accept an identical, fully published release when resuming")
	}
	if cmd != "body" {
		fs.BoolVar(&opt.final, "final-only", false, "require final tag")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	var missing string
	fs.Visit(func(f *flag.Flag) {
		if (f.Name == "commit" || f.Name == "record-sha256") && f.Value.String() == "" {
			missing = f.Name
		}
	})
	if missing != "" {
		return fmt.Errorf("--%s cannot be empty", missing)
	}
	return execute(ctx, gh, cmd, opt, out)
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], commandGH, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "github-release:", err)
		os.Exit(1)
	}
}
