// Command check-integrated-ci requires successful push CI on the tagged commit.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var errNoPush = errors.New("no push CI")

const privateJob = "Personal data and other products' names (private lists)"

const workflowPath = ".github/workflows/ci.yml"

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	commitPattern     = regexp.MustCompile(`^[a-f0-9]{40}$`)
	branchPattern     = regexp.MustCompile(`^(main|release/(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$`)
)

type result struct{ Status, Conclusion string }

func (r result) passed() bool { return r.Status == "completed" && r.Conclusion == "success" }

type run struct {
	Attempt     int `json:"run_attempt"`
	ID          int64
	Event, Path string
	Branch      string `json:"head_branch"`
	SHA         string `json:"head_sha"`
	Repo        struct {
		Name string `json:"full_name"`
	} `json:"head_repository"`
	result
}
type job struct {
	ID      int64
	Attempt int `json:"run_attempt"`
	Name    string
	RunID   int64 `json:"run_id"`
	result
}
type query func(string, any) error

func github(ctx context.Context) query {
	return func(endpoint string, dst any) error {
		// All callers construct repository-relative GET endpoints; API-derived
		// branch names are query encoded. End option parsing before the endpoint.
		if !strings.HasPrefix(endpoint, "repos/") || strings.ContainsAny(endpoint, "\r\n\x00") {
			return errors.New("unexpected GitHub API endpoint")
		}
		cmd := exec.CommandContext(ctx, "gh", "api", "--paginate", "--slurp", "--", endpoint) // #nosec G204 G702 -- fixed executable and flags; one repository-relative argument after --, never shell input.
		raw, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("read GitHub Actions metadata: %w", err)
		}
		return json.Unmarshal(raw, dst)
	}
}
func verify(api query, repository, sha, branch string) (int64, error) {
	if !repositoryPattern.MatchString(repository) || !commitPattern.MatchString(sha) || !branchPattern.MatchString(branch) {
		return 0, errors.New("expected repository, full commit SHA and main or release branch")
	}
	prefix := "repos/" + repository + "/actions/"
	values := url.Values{"head_sha": {sha}, "branch": {branch}, "event": {"push"}, "per_page": {"100"}}
	var runs []struct {
		Runs []run `json:"workflow_runs"`
	}
	if err := api(prefix+"workflows/ci.yml/runs?"+values.Encode(), &runs); err != nil {
		return 0, err
	}
	if len(runs) == 0 {
		return 0, errors.New("missing response page for push CI")
	}
	var latest run
	for _, page := range runs {
		if page.Runs == nil {
			return 0, errors.New("missing workflow_runs list in push CI response")
		}
		for _, r := range page.Runs {
			if r.Event == "push" && r.Path == workflowPath && r.Branch == branch && r.SHA == sha && r.Repo.Name == repository && r.ID > latest.ID {
				latest = r
			}
		}
	}
	if latest.ID == 0 {
		return 0, fmt.Errorf("%w for %s on %s", errNoPush, sha, branch)
	}
	if !latest.passed() {
		return 0, fmt.Errorf("integrated CI run %d on %s: %s %s", latest.ID, branch, latest.Status, latest.Conclusion)
	}
	var jobs []struct{ Jobs []job }
	if err := api(prefix+"runs/"+strconv.FormatInt(latest.ID, 10)+"/jobs?filter=latest&per_page=100", &jobs); err != nil {
		return 0, err
	}
	required := map[string]int{"CI": 0, privateJob: 0}
	for _, p := range jobs {
		for _, j := range p.Jobs {
			if _, needed := required[j.Name]; needed {
				if j.RunID != latest.ID || !j.passed() {
					return 0, fmt.Errorf("integrated job %q is not verified", j.Name)
				}
				required[j.Name]++
			}
		}
	}
	for name, count := range required {
		if count != 1 {
			return 0, fmt.Errorf("expected one successful integrated job %q, found %d", name, count)
		}
	}
	return latest.ID, nil
}
func integrationBranches(branches string) ([]string, error) {
	names := strings.Split(branches, ",")
	if len(names) > 2 || (len(names) == 2 && (names[0] != "main" || !strings.HasPrefix(names[1], "release/"))) {
		return nil, errors.New("unexpected integration branches")
	}
	for _, name := range names {
		if !branchPattern.MatchString(name) {
			return nil, errors.New("invalid integration branch")
		}
	}
	return names, nil
}
func verifyEligible(api query, repo, sha, branches string, out io.Writer) error {
	names, err := integrationBranches(branches)
	if err != nil {
		return err
	}
	var receipts []string
	for _, branch := range names {
		id, err := verify(api, repo, sha, branch)
		if errors.Is(err, errNoPush) {
			continue
		}
		if err != nil {
			return err
		}
		receipts = append(receipts, fmt.Sprintf("Integrated push verified on %s at %s: https://github.com/%s/actions/runs/%d", branch, sha, repo, id))
	}
	if len(receipts) == 0 {
		return fmt.Errorf("%w for %s on %s", errNoPush, sha, branches)
	}
	_, err = fmt.Fprintln(out, strings.Join(receipts, "\n"))
	return err
}

func execute(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && (args[0] == "candidate" || args[0] == "record") {
		return releaseEvidence(github(ctx), args, out)
	}
	f := flag.NewFlagSet("check-integrated-ci", flag.ContinueOnError)
	base := f.String("candidate-base", "", "verify full PR qualification against this pre-push base")
	scope := f.String("surface", "", "verify a scoped PR against a protected main base")
	repo := f.String("repository", "", "GitHub owner/repository")
	sha := f.String("sha", "", "tagged commit")
	branches := f.String("branches", "", "eligible integration branches from Git ancestry")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *scope != "" {
		if *base == "" || *branches != "main" || (*scope != "docs" && *scope != "landing" && *scope != "console" && *scope != "backend" && *scope != "record") {
			return errors.New("invalid surface qualification request")
		}
		r, err := integratedRange(github(ctx), *repo, *base, *sha, *branches, *scope)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, r.ID)
		return err
	}
	if *base != "" {
		id, err := qualifiedPR(github(ctx), *repo, *base, *sha, *branches)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id)
		return err
	}
	return verifyEligible(github(ctx), *repo, *sha, *branches, out)
}
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := execute(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
