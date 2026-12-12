// Command check-task-ids checks the Git range, branch names and PR titles.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

var objectID = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

func history(dir, rev string) ([]string, int, error) {
	if strings.TrimSpace(rev) == "" {
		return nil, 0, errors.New("an empty commit range")
	}
	// Neither the message body nor a ref supplied by a PR can introduce a
	// Git option. NUL delimits fields and permits other control bytes in prose.
	cmd := publicfiles.Git(dir, "log", "-z", "--format=%H%x00%B", "--end-of-options", rev, "--")
	raw, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		message := err.Error()
		if errors.As(err, &exit) {
			message = strings.TrimSpace(string(exit.Stderr))
		}
		rs := []rune(message)
		if len(rs) > 300 {
			message = string(rs[len(rs)-300:])
		}
		return nil, 0, fmt.Errorf("git log %s failed: %s", rev, message)
	}
	if len(raw) == 0 {
		return nil, 0, nil
	}
	fields := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	if len(fields)%2 != 0 {
		return nil, 0, errors.New("incomplete Git message")
	}
	var findings []string
	for i := 0; i < len(fields); i += 2 {
		if !objectID.Match(fields[i]) {
			return nil, 0, errors.New("invalid Git object name")
		}
		for line, s := range publicfiles.Lines(string(fields[i+1])) {
			for _, id := range publicfiles.TaskIDs(s) {
				findings = append(findings, fmt.Sprintf("commit %.12s: message line %d: %s", fields[i], line+1, id))
			}
		}
	}
	return findings, len(fields) / 2, nil
}

func run(args []string, out, diag io.Writer) int {
	fs := flag.NewFlagSet("check-task-ids", flag.ContinueOnError)
	fs.SetOutput(diag)
	root := fs.String("root", ".", "checkout containing the commit range")
	var commits *string
	var branches, titles []string
	fs.Func("commits", "commit range", func(s string) error { commits = &s; return nil })
	fs.Func("branch", "branch name", func(s string) error { branches = append(branches, s); return nil })
	fs.Func("title", "pull request title", func(s string) error { titles = append(titles, s); return nil })
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		return 2
	}
	if commits == nil && len(branches) == 0 && len(titles) == 0 {
		fmt.Fprintln(diag, "task IDs: nothing to check; give --commits RANGE, --branch NAME or --title TEXT")
		return 2
	}
	var found, counts []string
	if commits != nil {
		hits, count, err := history(*root, *commits)
		if err != nil {
			fmt.Fprintln(diag, "task IDs: no verdict:", err)
			return 2
		}
		found = append(found, hits...)
		counts = append(counts, fmt.Sprintf("%d commit(s)", count))
	}
	for _, group := range []struct {
		name, detail, unit string
		values             []string
	}{{"branch", "branch name", "branch name(s)", branches}, {"title", "pull request title", "title(s)", titles}} {
		for _, s := range group.values {
			if strings.TrimSpace(s) == "" {
				fmt.Fprintf(diag, "task IDs: no verdict: an empty %s\n", group.detail)
				return 2
			}
			for _, id := range publicfiles.TaskIDs(s) {
				label := s
				if group.name == "title" {
					label = fmt.Sprintf("%q", s)
				}
				found = append(found, fmt.Sprintf("%s %s: %s", group.name, label, id))
			}
		}
		if len(group.values) > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", len(group.values), group.unit))
		}
	}
	if len(found) > 0 {
		fmt.Fprintln(diag, strings.Join(found, "\n"))
		fmt.Fprintf(diag, "task IDs: %d finding(s); a commit message, branch name or title describes the change, never a tracker entry (reword the commit or the title, rename the branch)\n", len(found))
		return 1
	}
	fmt.Fprintf(out, "task IDs OK (%s)\n", strings.Join(counts, ", "))
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
