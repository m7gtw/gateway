// Command ci-changes selects the checks for a Git diff and prints GitHub Actions outputs.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func dependents(text string, changed []string) ([]string, error) {
	users := map[string][]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		names := strings.Fields(line)
		if len(names) == 0 {
			continue
		}
		seen[names[0]] = true
		for _, dep := range names[1:] {
			users[dep] = append(users[dep], names[0])
		}
	}
	queue := slices.Clone(changed)
	affected := map[string]bool{}
	for _, p := range queue {
		if !seen[p] {
			return nil, fmt.Errorf("changed package %q missing from the Go race inventory", p)
		}
		affected[p] = true
	}
	for i := 0; i < len(queue); i++ {
		for _, p := range users[queue[i]] {
			if !affected[p] {
				affected[p] = true
				queue = append(queue, p)
			}
		}
	}
	slices.Sort(queue)
	return slices.Compact(queue), nil
}

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed git executable and subcommands, revisions validated by rev-parse with --end-of-options.
	cmd.Dir = root
	b, err := cmd.Output()
	if e, ok := err.(*exec.ExitError); ok {
		return "", fmt.Errorf("git: %s", strings.TrimSpace(string(e.Stderr)))
	}
	return string(b), err
}

func changed(root, base, head string) ([]string, error) {
	revisions := make([]string, 0, 2)
	for _, name := range []string{base, head} {
		out, err := git(root, "rev-parse", "--verify", "--end-of-options", name+"^{commit}")
		if err != nil {
			return nil, err
		}
		revisions = append(revisions, strings.TrimSpace(out))
	}
	out, err := git(root, "diff", "--name-only", "--no-renames", "-z", strings.Join(revisions, "..."), "--")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

func run(root string, args []string, out, diag io.Writer) int {
	opts := flag.NewFlagSet("ci-changes", flag.ContinueOnError)
	opts.SetOutput(diag)
	record := opts.Bool("verified-record", false, "select a reconstructed release record with identical site inputs")
	languages := opts.Bool("codeql", false, "select CodeQL languages for the changed paths")
	allFiles := opts.Bool("all", false, "select every surface")
	base := opts.String("base", "", "base commit")
	head := opts.String("head", "HEAD", "head commit")
	profile := opts.String("profile", "", "delivery or extended")
	graph := opts.String("race-graph", "", "Go package import graph")
	var packages []string
	if idx := slices.Index(args, "--packages"); idx >= 0 {
		packages = args[idx+1:]
		args = args[:idx]
		if len(packages) == 0 {
			fmt.Fprintln(diag, "--packages needs package names")
			return 2
		}
	}
	if err := opts.Parse(args); err != nil || opts.NArg() != 0 {
		return 2
	}
	if *record && (*allFiles || *profile != "delivery") {
		fmt.Fprintln(diag, "a verified record requires an exact delivery comparison")
		return 1
	}
	if *profile != "" && *profile != "extended" && *profile != "delivery" {
		fmt.Fprintln(diag, "invalid profile")
		return 2
	}
	if *languages && (*profile != "" || *graph != "" || len(packages) > 0) {
		fmt.Fprintln(diag, "--codeql accepts only the Git selection")
		return 2
	}
	if *graph != "" || len(packages) > 0 {
		if *graph == "" || len(packages) == 0 || *allFiles || *base != "" {
			fmt.Fprintln(diag, "the race graph requires --packages alone")
			return 2
		}
		dir, err := os.OpenRoot(filepath.Dir(*graph))
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		defer dir.Close()
		data, err := dir.ReadFile(filepath.Base(*graph))
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		list, err := dependents(string(data), packages)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		if err := json.NewEncoder(out).Encode(map[string][]string{"go_unit": list}); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		return 0
	}
	if *allFiles == (*base != "") {
		fmt.Fprintln(diag, "give --all or --base SHA")
		return 2
	}
	if !*allFiles {
		top, err := git(root, "rev-parse", "--show-toplevel")
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		root = strings.TrimSuffix(top, "\n")
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	defer tree.Close()
	var paths []string
	s := selection{areas: all, race: round(), fuzz: true}
	if !*allFiles {
		paths, err = changed(root, *base, *head)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		if *record {
			if *profile != "delivery" || !recordPaths(paths) {
				fmt.Fprintln(diag, "invalid verified release-record inventory")
				return 1
			}
			paths = nil
		}
		var unknown []string
		s, unknown = selectPaths(paths, func(p string) bool { info, err := tree.Stat(p); return err == nil && info.IsDir() })
		fmt.Fprintf(diag, "ci-changes: %d changed path(s)\n", len(paths))
		for _, p := range unknown {
			fmt.Fprintf(diag, "ci-changes: %q matches no rule: everything runs\n", p)
		}
	}
	if *languages {
		if err := writeCodeQL(out, paths); err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		return 0
	}
	if *profile != "" {
		policy := s.plan(paths, *profile == "extended", func(p string) bool { info, err := tree.Stat(p); return err == nil && info.Mode().IsRegular() })
		if *record {
			policy.Prose = true
			policy.StaticParts = []string{}
			policy.UnitParts = []string{}
		}
		body, err := json.Marshal(policy)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 1
		}
		fmt.Fprintf(out, "policy=%s\n", body)
	}
	race, err := json.Marshal(s.race)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	editorial := len(paths) > 0
	for _, p := range paths {
		editorial = editorial && article.MatchString(p)
	}
	_, err = fmt.Fprintf(out, "go=%t\nconsole=%t\nsite=%t\nbuild=%t\nrace=%s\nrace_packages=%s\nfuzz=%t\neditorial=%t\ncandidate=%t\n", s.areas&areaGo != 0, s.areas&areaConsole != 0, s.areas&areaSite != 0, s.areas&areaBuild != 0, race, strings.Join(s.packages, " "), s.fuzz, editorial, slices.Contains(paths, "release/next-version"))
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	return 0
}

func main() { os.Exit(run(".", os.Args[1:], os.Stdout, os.Stderr)) }
