// A complete candidate PR can supply the repeated tests of an exact fast-forward.
// The caller independently checks the protected ref and single-parent Git range.
package main

import (
	_ "embed"
	"errors"
	"fmt"
	"net/url"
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
	prefix := "repos/" + repo + "/"
	var pages [][]candidatePR
	if err := api(prefix+"commits/"+head+"/pulls?per_page=100", &pages); err != nil {
		return 0, err
	}
	var pr candidatePR
	for _, page := range pages {
		for _, p := range page {
			if p.Number <= 0 || p.MergedAt == "" || p.Base.Ref != branch || p.Base.Repo.Name != repo || p.Head.Repo.Name != repo || p.Head.Ref == "" || p.Head.SHA != head || p.MergeSHA != head {
				continue
			}
			if pr.Number != 0 {
				return 0, errors.New("multiple matching integrated pull requests")
			}
			pr = p
		}
	}
	if pr.Number == 0 {
		return 0, errors.New("no merged pull request for the exact commit")
	}
	values := url.Values{"event": {"pull_request"}, "head_sha": {head}, "branch": {pr.Head.Ref}, "per_page": {"100"}}
	var runs []struct {
		Runs []run `json:"workflow_runs"`
	}
	if err := api(prefix+"actions/workflows/ci.yml/runs?"+values.Encode(), &runs); err != nil {
		return 0, err
	}
	var latest run
	for _, page := range runs {
		if page.Runs == nil {
			return 0, errors.New("missing candidate run list")
		}
		for _, r := range page.Runs {
			if r.Event == "pull_request" && r.Path == workflowPath && r.Repo.Name == repo && r.SHA == head && r.Branch == pr.Head.Ref && r.ID > latest.ID {
				latest = r
			}
		}
	}
	if latest.ID == 0 || latest.Attempt <= 0 || !latest.passed() {
		return 0, errors.New("latest candidate run did not pass")
	}
	marker := fmt.Sprintf("Qualified changes for PR %d on %s at %s", pr.Number, base, head)
	var jobs []struct{ Jobs []candidateJob }
	if err := api(prefix+"actions/runs/"+strconv.FormatInt(latest.ID, 10)+"/jobs?filter=all&per_page=100", &jobs); err != nil {
		return 0, err
	}
	// A completed rerun can inherit jobs from earlier attempts. Only the newest
	// execution of each named job may supply a verdict.
	latestJobs := map[string]candidateJob{}
	for _, page := range jobs {
		if page.Jobs == nil {
			return 0, errors.New("missing candidate job list")
		}
		for _, j := range page.Jobs {
			if j.ID <= 0 || j.Attempt <= 0 || j.Attempt > latest.Attempt || j.RunID != latest.ID {
				return 0, errors.New("inconsistent candidate job")
			}
			prior := latestJobs[j.Name]
			if j.Attempt > prior.Attempt || j.Attempt == prior.Attempt && j.ID > prior.ID {
				latestJobs[j.Name] = j
			}
		}
	}
	for _, name := range strings.Split(strings.TrimSpace(jobInventory), "\n") {
		if !latestJobs[name].passed() {
			return 0, fmt.Errorf("missing successful candidate job %q", name)
		}
	}
	if latestJobs["CI"].Attempt != latest.Attempt {
		return 0, errors.New("aggregate result is from an earlier attempt")
	}
	for _, required := range []string{marker, "Confirm the full release candidate"} {
		matches := 0
		for _, step := range latestJobs["CI"].Steps {
			if step.Name == required && step.passed() {
				matches++
			}
		}
		if matches != 1 {
			return 0, fmt.Errorf("missing candidate receipt %q", required)
		}
	}
	var fresh []run
	if err := api(prefix+"actions/runs/"+strconv.FormatInt(latest.ID, 10), &fresh); err != nil {
		return 0, err
	}
	if len(fresh) != 1 || fresh[0] != latest {
		return 0, errors.New("candidate run changed while reading its jobs")
	}
	return latest.ID, nil
}
