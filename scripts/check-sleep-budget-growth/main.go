// Command check-sleep-budget-growth requires a reason in Git history when
// the repository raises its per-file test sleep budget.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const budgetPath = "scripts/test-sleep-budget.json"
const trailer = "Sleep-Budget-Growth"

func git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed Git subcommands; the explicit ref uses --end-of-options and ranges use resolved commit IDs.
	cmd.Dir = root
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func base(root string, getenv func(string) string) (string, error) {
	explicit := strings.TrimSpace(getenv("GATEWAY_PARITY_BASE_REF"))
	if explicit != "" {
		sha, err := git(root, "rev-parse", "--verify", "-q", "--end-of-options", explicit+"^{commit}")
		if err != nil {
			return "", fmt.Errorf("GATEWAY_PARITY_BASE_REF=%s does not resolve to a commit", explicit)
		}
		return sha, nil
	}
	refs := []string{"origin/main"}
	if target := getenv("GITHUB_BASE_REF"); target != "" {
		refs = append([]string{"origin/" + target}, refs...)
	}
	for _, ref := range refs {
		if _, err := git(root, "rev-parse", "--verify", "-q", ref+"^{commit}"); err != nil {
			continue
		}
		sha, err := git(root, "merge-base", "HEAD", ref)
		if err != nil {
			return "", fmt.Errorf("HEAD shares no history with %s", ref)
		}
		return sha, nil
	}
	return "", fmt.Errorf("no origin/main and no GATEWAY_PARITY_BASE_REF")
}

func counts(data []byte) (map[string]int64, error) {
	var entries map[string]*int64
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, fmt.Errorf("missing budget object")
	}
	values := make(map[string]int64, len(entries))
	for name, n := range entries {
		if n == nil || *n < 0 {
			return nil, fmt.Errorf("invalid count for %s", name)
		}
		values[name] = *n
	}
	return values, nil
}

func check(root string, getenv func(string) string) (string, error) {
	ci := getenv("GITHUB_ACTIONS") == "true"
	_, err := git(root, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	prefix, prefixErr := git(root, "rev-parse", "--show-prefix")
	if err != nil || prefixErr != nil {
		if ci {
			return "", fmt.Errorf("cannot read HEAD: is this a git checkout with its history?")
		}
		return "no git history: the budget is not compared with a base", nil
	}
	sha, err := base(root, getenv)
	if err != nil {
		if ci {
			return "", fmt.Errorf("no base commit for the sleep budget: %w", err)
		}
		return "sleep budget not compared: " + err.Error(), nil
	}
	short := sha[:12]
	path := prefix + budgetPath
	listed, err := git(root, "ls-tree", "--name-only", sha, "--", ":(top)"+path)
	if err != nil {
		return "", fmt.Errorf("git could not read the tree of the base %s", short)
	}
	if listed == "" {
		return fmt.Sprintf("%s is absent at the base %s: nothing to compare", budgetPath, short), nil
	}
	old, oldErr := git(root, "show", sha+":"+path)
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer checkout.Close()
	current, readErr := checkout.ReadFile(budgetPath)
	before, baseErr := counts([]byte(old))
	now, nowErr := counts(current)
	if oldErr != nil || readErr != nil || baseErr != nil || nowErr != nil {
		return "", fmt.Errorf("%s is unreadable at the base %s or in the working tree", budgetPath, short)
	}
	var changed []string
	for name, count := range now {
		if count > before[name] {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return "sleep budget not grown since " + short, nil
	}
	slices.Sort(changed)
	for i, name := range changed {
		changed[i] = fmt.Sprintf("%s %d -> %d", name, before[name], now[name])
	}
	log, err := git(root, "log", "--no-merges", "--format=%(trailers:key="+trailer+",valueonly,separator=%x20)", sha+"..HEAD", "--", ":(top)"+path)
	if err != nil {
		return "", fmt.Errorf("git could not read the commits since the base %s", short)
	}
	var reasons []string
	for line := range strings.SplitSeq(log, "\n") {
		if reason := strings.TrimSpace(line); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	lines := strings.Join(changed, ", ")
	if len(reasons) == 0 {
		return "", fmt.Errorf("time.Sleep budget raised since %s by no commit with a '%s: <reason>' trailer: %s; wait on the condition instead (testing/synctest, a channel, bounded polling)", short, trailer, lines)
	}
	slices.Sort(reasons)
	return fmt.Sprintf("sleep budget raised since %s under %s (%s): %s", short, trailer, strings.Join(slices.Compact(reasons), "; "), lines), nil
}

// A gateway checkout can live inside a larger Git working tree. Locate
// the module that owns this checker, then let Git supply its tree prefix.
func projectRoot(dir string) (string, error) {
	current, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if info, err := os.Stat(filepath.Join(current, "scripts", "check-sleep-budget-growth", "main.go")); err == nil && info.Mode().IsRegular() {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	// go run with an absolute filename also works from outside the checkout.
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		if _, err := os.Stat(file); err == nil {
			return filepath.Dir(filepath.Dir(filepath.Dir(file))), nil
		}
	}
	return "", fmt.Errorf("cannot locate the gateway checkout")
}

func main() {
	root, err := projectRoot(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	note, err := check(root, os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(note)
}
