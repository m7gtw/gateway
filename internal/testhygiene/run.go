package testhygiene

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Run scans root and prints the verdict; it returns the process exit
// status. With lower, it first rewrites the budget to the current counts,
// which only ever lowers it: it refuses while any file is over its budget.
func Run(root string, lower bool, stdout, stderr io.Writer) int {
	budget, err := ReadBudget(root)
	if err != nil {
		fmt.Fprintln(stderr, "Test hygiene scan failed:", err)
		return 1
	}
	report, err := Tree(root, budget)
	if err != nil {
		fmt.Fprintln(stderr, "Test hygiene scan failed:", err)
		return 1
	}
	if lower {
		over := false
		for file, count := range report.Sleeps {
			if count > budget[file] {
				fmt.Fprintf(stderr, "%s: %d time.Sleep calls, budget %d: the budget only shrinks\n", file, count, budget[file])
				over = true
			}
		}
		if over {
			return 1
		}
		if err := os.WriteFile(filepath.Join(root, BudgetFile), EncodeBudget(report.Sleeps), 0o644); err != nil { // #nosec G306 -- the budget file is versioned in the repository, as public as the source
			fmt.Fprintln(stderr, "Test hygiene budget write failed:", err)
			return 1
		}
		if report, err = Tree(root, report.Sleeps); err != nil {
			fmt.Fprintln(stderr, "Test hygiene scan failed:", err)
			return 1
		}
	}
	for _, finding := range report.Findings {
		fmt.Fprintln(stderr, finding.String())
	}
	if len(report.Findings) != 0 {
		return 1
	}
	total := 0
	for _, count := range report.Sleeps {
		total += count
	}
	fmt.Fprintf(stdout, "Go test hygiene PASS: %d files, %d time.Sleep calls in %d files within budget, no service skip, no assertion-less test, no fake server holding a request without a deadline\n", report.Files, total, len(report.Sleeps))
	return 0
}
