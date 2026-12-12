// Command check-release-version verifies the release declarations, deploy pins
// and, after tagging, the published release record.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"unicode/utf8"
)

const next = "release/next-version"
const versionRE = `[0-9]+\.[0-9]+\.[0-9]+(?:-rc\.[0-9]+)?`

var validVersion = regexp.MustCompile("^" + versionRE + "$")

func pattern(expr string) *regexp.Regexp {
	return regexp.MustCompile("(?m)" + strings.ReplaceAll(expr, "{version}", "("+versionRE+")"))
}

var declarations = []struct {
	path string
	re   *regexp.Regexp
}{
	{"deploy/npx/package.json", nil},
	{"cmd/gateway/command.go", pattern(`^\s*version\s*=\s*"{version}"`)},
	{"api/openapi.yaml", pattern(`^  version: {version}$`)},
	{"deploy/helm/gateway/Chart.yaml", pattern(`^version: {version}$`)},
	{"deploy/helm/gateway/Chart.yaml", pattern(`^appVersion: {version}$`)},
}

var pinPatterns = []*regexp.Regexp{
	pattern(`ghcr\.io/m7gtw/gateway:{version}\b`),
	pattern("charts/gateway`? (?:--version )?{version}\\b"),
	pattern(`git checkout v{version}\b`),
	pattern(`\bVERSION={version}\b`),
	pattern("`(?:gateway_version|image_tag|chart_version)` \\| `{version}`"),
	pattern(`"product":"m7gtw","version":"{version}"`),
	pattern(`^\s*tag: {version}$`),
}
var terraformPin = pattern(`variable "(?:gateway_version|image_tag|chart_version)" \{[^}]*?default\s*=\s*"{version}"`)

func read(root *os.Root, path string) (string, error) {
	data, err := root.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s: invalid UTF-8", path)
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), nil
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- fixed Git subcommands; the version embedded in the tag is validated before invocation.
	cmd.Dir = dir
	return cmd.Output()
}

func checkPins(root *os.Root, version string) ([]string, error) {
	var problems []string
	for _, decl := range declarations {
		body, err := read(root, decl.path)
		if errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, "declared: "+decl.path+" is missing")
			continue
		}
		if err != nil {
			return nil, err
		}
		found := ""
		if decl.re == nil {
			var pkg map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &pkg); err != nil {
				return nil, fmt.Errorf("%s: %w", decl.path, err)
			}
			if raw, ok := pkg["version"]; ok {
				if err := json.Unmarshal(raw, &found); err != nil {
					return nil, fmt.Errorf("%s version: %w", decl.path, err)
				}
			}
		} else if m := decl.re.FindStringSubmatch(body); m != nil {
			found = m[1]
		}
		if found == "" {
			found = "no version"
		}
		if found != version {
			problems = append(problems, fmt.Sprintf("declared: %s states %s, %s declares %s", decl.path, found, next, version))
		}
	}
	files, err := git(root.Name(), "ls-files", "-z", "--", "README.md", "docs/*.md", "deploy/*", ".do/*")
	if err != nil {
		return nil, err
	}
	for file := range bytes.SplitSeq(bytes.TrimSuffix(files, []byte{0}), []byte{0}) {
		path := string(file)
		if path == "" {
			continue
		}
		info, err := root.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := root.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(data) {
			continue
		}
		body := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
		scan := func(re *regexp.Regexp) {
			for _, m := range re.FindAllStringSubmatchIndex(body, -1) {
				if pin := body[m[2]:m[3]]; pin != version {
					line := strings.Count(body[:m[0]], "\n") + 1
					problems = append(problems, fmt.Sprintf("pin: %s:%d names %s, %s declares %s", path, line, pin, next, version))
				}
			}
		}
		for _, re := range pinPatterns {
			scan(re)
		}
		if strings.HasSuffix(path, ".tf") {
			scan(terraformPin)
		}
	}
	return problems, nil
}

func checkRecord(root *os.Root, version string) ([]string, string, error) {
	_, err := git(root.Name(), "rev-parse", "-q", "--verify", "refs/tags/v"+version)
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() == 1 {
		return nil, "not tagged yet", nil
	}
	if err != nil {
		return nil, "", err
	}
	body, err := read(root, "RELEASED.md")
	if err != nil {
		return nil, "", err
	}
	var problems []string
	if !regexp.MustCompile(`(?m)^## ` + regexp.QuoteMeta(version) + ` \(`).MatchString(body) {
		problems = append(problems, fmt.Sprintf("recorded: v%s is tagged but RELEASED.md has no section for %s (skills/release/SKILL.md, step 11)", version, version))
	}
	post := "site/landing/src/content/blog/en/m7gtw-" + strings.ReplaceAll(version, ".", "-") + ".md"
	body, err = read(root, post)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		problems = append(problems, fmt.Sprintf("recorded: v%s is tagged but its release post %s is missing (step 12)", version, post))
	case err != nil:
		return nil, "", err
	case regexp.MustCompile(`(?m)^draft: true$`).MatchString(body):
		problems = append(problems, fmt.Sprintf("recorded: the release post of %s is still a draft (step 12)", version))
	}
	return problems, "recorded", nil
}

func run(dir string, args []string, out, diag io.Writer) int {
	if len(args) > 1 || (len(args) == 1 && args[0] != "--recorded") {
		fmt.Fprintln(diag, "usage: go run ./scripts/check-release-version [--recorded]")
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(diag, err); return 1 }
	path, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fail(err)
	}
	root, err := os.OpenRoot(strings.TrimSuffix(string(path), "\n"))
	if err != nil {
		return fail(err)
	}
	defer root.Close()
	body, err := read(root, next)
	if errors.Is(err, fs.ErrNotExist) {
		return fail(fmt.Errorf("%s is missing", next))
	}
	if err != nil {
		return fail(err)
	}
	version := strings.TrimSpace(body)
	if !validVersion.MatchString(version) {
		return fail(fmt.Errorf("%s holds %q, not a version", next, version))
	}
	var problems []string
	message := "declared and pinned everywhere"
	if len(args) == 1 {
		problems, message, err = checkRecord(root, version)
	} else {
		problems, err = checkPins(root, version)
	}
	if err != nil {
		return fail(err)
	}
	if len(problems) > 0 {
		for _, problem := range problems {
			fmt.Fprintln(diag, problem)
		}
		fmt.Fprintf(diag, "release version: %d problem(s); a release bumps every place at once (skills/release/SKILL.md, step 1)\n", len(problems))
		return 1
	}
	fmt.Fprintf(out, "release version: %s %s\n", version, message)
	return 0
}

func main() { os.Exit(run(".", os.Args[1:], os.Stdout, os.Stderr)) }
