// A complete candidate PR can supply the repeated tests of an exact fast-forward.
// The caller independently checks the protected ref and single-parent Git range.
package main

import (
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

//go:embed candidate-jobs.txt
var jobInventory string

type prRef struct {
	SHA, Ref string
	Repo     struct {
		Name string `json:"full_name"`
	}
}
type candidatePR struct {
	Number     int
	Head, Base prRef
	MergedAt   string `json:"merged_at"`
	MergeSHA   string `json:"merge_commit_sha"`
}
type candidateJob struct {
	job
	Steps []struct {
		Name string
		result
	}
}

func qualifiedPR(api query, repo, base, head, branch string) (int64, error) {
	if !repositoryPattern.MatchString(repo) || !commitPattern.MatchString(head) || !commitPattern.MatchString(base) || head == base || branch != "main" {
		return 0, errors.New("invalid protected main range")
	}
	r, err := integratedCandidate(api, repo, base, head, branch)
	return r.ID, err
}

func integratedCandidate(api query, repo, base, head, branches string) (run, error) {
	return integratedRange(api, repo, base, head, branches, "release")
}

const hygieneJob = "Secrets, commit and description rules, actionlint"

func integratedRange(api query, repo, base, head, branches, scope string) (run, error) {
	if !repositoryPattern.MatchString(repo) || !commitPattern.MatchString(head) || !commitPattern.MatchString(base) || head == base {
		return run{}, errors.New("invalid candidate range")
	}
	names, err := integrationBranches(branches)
	if err != nil {
		return run{}, err
	}
	prefix := "repos/" + repo + "/"
	var pages [][]candidatePR
	if err := api(prefix+"commits/"+head+"/pulls?per_page=100", &pages); err != nil {
		return run{}, err
	}
	var pr candidatePR
	for _, page := range pages {
		for _, p := range page {
			if p.Number <= 0 || p.MergedAt == "" || !slices.Contains(names, p.Base.Ref) || p.Base.SHA != base || p.Base.Repo.Name != repo || p.Head.Repo.Name != repo || p.Head.Ref == "" || p.Head.SHA != head || p.MergeSHA != head {
				continue
			}
			if pr.Number != 0 {
				return run{}, errors.New("multiple matching integrated pull requests")
			}
			pr = p
		}
	}
	if pr.Number == 0 {
		return run{}, errors.New("no merged pull request for the exact commit")
	}
	marker := fmt.Sprintf("Qualified changes for PR %d on %s at %s", pr.Number, base, head)
	var jobs, receipts []string
	if scope == "release" {
		jobs = strings.Split(strings.TrimSpace(jobInventory), "\n")
		receipts = []string{"Confirm the full release candidate", marker}
	} else {
		if branches != "main" {
			return run{}, errors.New("surface reuse requires main")
		}
		jobs = []string{"CI", "What the change can affect", privateJob, "Dependency review", "Semgrep", hygieneJob}
		switch scope {
		case "record":
			// The trusted reconstruction checks both records and every site input.
		case "docs":
			jobs = append(jobs, "Site build", "Browser site 1/1")
		case "landing":
			jobs = append(jobs, "Site build", "Browser site 1/2", "Browser site 2/2", "Unit web", "Security scan 1/2", "Security scan 2/2")
		case "backend":
			jobs = append(jobs, "Go tests 1/3", "Go tests 2/3", "Go tests 3/3", "PostgreSQL tests 1/3", "PostgreSQL tests 2/3", "PostgreSQL tests 3/3", "Guards 1", "Guards 2", "Race critical", "Release build", "Security scan 1/2", "Security scan 2/2")
		case "console":
			jobs = append(jobs, "Unit console", "Browser console 1/3", "Browser console 2/3", "Browser console 3/3", "Security scan 1/2", "Security scan 2/2", "Release build")
		default:
			return run{}, errors.New("unknown surface")
		}
		receipts = []string{"Every job passed or was not selected", "Verify the members of each selected matrix", "Record and enforce the delivery time budget", fmt.Sprintf("Qualified surface for PR %d on %s at %s", pr.Number, base, head)}
		if scope == "record" {
			receipts = append(receipts, fmt.Sprintf("Verified signed record for PR %d on %s at %s", pr.Number, base, head))
		}
	}
	return candidateEvidence(api, repo, head, pr.Head.Ref, jobs, receipts)
}

// candidateEvidence selects the newest candidate for this exact source. The
// branch restriction and base receipt are needed when reusing a PR after merge.
func candidateEvidence(api query, repo, head, branch string, requiredJobs, requiredSteps []string) (run, error) {
	if !repositoryPattern.MatchString(repo) || !commitPattern.MatchString(head) {
		return run{}, errors.New("invalid candidate repository or commit")
	}
	prefix := "repos/" + repo + "/"
	values := url.Values{"event": {"pull_request"}, "head_sha": {head}, "per_page": {"100"}}
	values.Set("branch", branch)
	latest, err := latestCandidate(api, prefix+"actions/workflows/ci.yml/runs?"+values.Encode(), repo, head, branch)
	if err != nil {
		return run{}, err
	}
	var jobs []struct{ Jobs []candidateJob }
	if err := api(prefix+"actions/runs/"+strconv.FormatInt(latest.ID, 10)+"/jobs?filter=all&per_page=100", &jobs); err != nil {
		return run{}, err
	}
	// A completed rerun can inherit jobs from earlier attempts. Only the newest
	// execution of each named job may supply a verdict.
	latestJobs := map[string]candidateJob{}
	for _, page := range jobs {
		if page.Jobs == nil {
			return run{}, errors.New("missing candidate job list")
		}
		for _, j := range page.Jobs {
			if j.ID <= 0 || j.Attempt <= 0 || j.Attempt > latest.Attempt || j.RunID != latest.ID {
				return run{}, errors.New("inconsistent candidate job")
			}
			prior := latestJobs[j.Name]
			if j.Attempt > prior.Attempt || j.Attempt == prior.Attempt && j.ID > prior.ID {
				latestJobs[j.Name] = j
			}
		}
	}
	for _, name := range requiredJobs {
		if !latestJobs[name].passed() {
			return run{}, fmt.Errorf("missing successful candidate job %q", name)
		}
	}
	if latestJobs["CI"].Attempt != latest.Attempt {
		return run{}, errors.New("aggregate result is from an earlier attempt")
	}
	if err := requireSteps(latestJobs[hygieneJob], []string{"Secret scan (history, index and working tree)", "actionlint"}); err != nil {
		return run{}, err
	}
	if err := requireSteps(latestJobs["CI"], requiredSteps); err != nil {
		return run{}, err
	}
	fresh, err := latestCandidate(api, prefix+"actions/workflows/ci.yml/runs?"+values.Encode(), repo, head, branch)
	if err != nil {
		return run{}, err
	}
	if fresh != latest {
		return run{}, errors.New("candidate run changed while reading its jobs")
	}
	return latest, nil
}

func requireSteps(job candidateJob, names []string) error {
	for _, name := range names {
		count := 0
		for _, step := range job.Steps {
			if step.Name == name {
				if !step.passed() {
					return fmt.Errorf("unsuccessful candidate step %q", name)
				}
				count++
			}
		}
		if count != 1 {
			return fmt.Errorf("missing or ambiguous candidate step %q", name)
		}
	}
	return nil
}

func latestCandidate(api query, endpoint, repo, head, branch string) (run, error) {
	var runs []struct {
		Runs []run `json:"workflow_runs"`
	}
	if err := api(endpoint, &runs); err != nil {
		return run{}, err
	}
	var latest run
	for _, page := range runs {
		if page.Runs == nil {
			return run{}, errors.New("missing candidate run list")
		}
		for _, r := range page.Runs {
			if r.Event == "pull_request" && r.Path == workflowPath && r.Repo.Name == repo && r.SHA == head && r.Branch != "" && r.Branch == branch && r.ID > latest.ID {
				latest = r
			}
		}
	}
	if latest.ID == 0 || latest.Attempt <= 0 || !latest.passed() {
		return run{}, errors.New("latest candidate run did not pass")
	}
	return latest, nil
}
