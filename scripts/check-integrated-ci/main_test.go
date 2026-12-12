package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const privateJob = "Personal data and other products' names (private lists)"
const sha = "0000000000000000000000000000000000000001"

func completedRun() run {
	r := run{ID: 23, Event: "push", SHA: sha, Path: workflowPath, Branch: "main", result: result{Status: "completed", Conclusion: "success"}}
	r.Repo.Name = "example/gateway"
	return r
}
func completedJobs() []job {
	return []job{{Name: "CI", RunID: 23, result: result{Status: "completed", Conclusion: "success"}}, {Name: privateJob, RunID: 23, result: result{Status: "completed", Conclusion: "success"}}}
}
func fixture(t *testing.T, runs []run, jobs []job) query {
	t.Helper()
	return func(endpoint string, dst any) error {
		var pages any
		switch endpoint {
		case "repos/example/gateway/actions/workflows/ci.yml/runs?branch=main&event=push&head_sha=" + sha + "&per_page=100":
			pages = []any{map[string]any{"workflow_runs": runs}}
		case "repos/example/gateway/actions/runs/23/jobs?filter=latest&per_page=100":
			pages = []any{map[string]any{"jobs": jobs[:len(jobs)/2]}, map[string]any{"jobs": jobs[len(jobs)/2:]}}
		default:
			return errors.New("unexpected GitHub endpoint: " + endpoint)
		}
		b, err := json.Marshal(pages)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, dst)
	}
}
func TestOnlyVerifiedPushPermitsRelease(t *testing.T) {
	ok := completedRun()
	jobs := completedJobs()
	id, err := verify(fixture(t, []run{ok}, jobs), "example/gateway", sha, "main")
	if err != nil || id != ok.ID {
		t.Fatal(id, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*run)
	}{
		{"pull request", func(r *run) { r.Event = "pull_request" }}, {"dispatch", func(r *run) { r.Event = "workflow_dispatch" }},
		{"other SHA", func(r *run) { r.SHA = strings.Repeat("d", 40) }}, {"different branch", func(r *run) { r.Branch = "release/1.0" }},
		{"fork", func(r *run) { r.Repo.Name = "other/gateway" }}, {"other workflow", func(r *run) { r.Path = ".github/workflows/daily.yml" }},
		{"queued", func(r *run) { r.Status = "queued" }}, {"failed", func(r *run) { r.Conclusion = "failure" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ok
			tc.change(&r)
			if _, err := verify(fixture(t, []run{r}, jobs), "example/gateway", sha, "main"); err == nil {
				t.Fatal("accepted unverified push")
			}
		})
	}
	latest := ok
	latest.ID++
	latest.Conclusion = "failure"
	if _, err := verify(fixture(t, []run{ok, latest}, jobs), "example/gateway", sha, "main"); err == nil {
		t.Fatal("older success masked latest failed push")
	}
}
func TestRequiredPushJobs(t *testing.T) {
	for _, tc := range []struct {
		name string
		jobs func([]job) []job
	}{
		{"missing", func(j []job) []job { return j[:1] }}, {"duplicate", func(j []job) []job { return append(j, j[0]) }},
		{"wrong run", func(j []job) []job { j[1].RunID++; return j }}, {"skipped", func(j []job) []job { j[1].Conclusion = "skipped"; return j }}, {"aggregate failed", func(j []job) []job { j[0].Conclusion = "failure"; return j }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := verify(fixture(t, []run{completedRun()}, tc.jobs(completedJobs())), "example/gateway", sha, "main"); err == nil {
				t.Fatal("accepted invalid jobs")
			}
		})
	}
}
func TestValidationBeforeGitHub(t *testing.T) {
	noAPI := func(string, any) error { t.Fatal("queried GitHub"); return nil }
	for _, tc := range [][3]string{{"../gateway", sha, "main"}, {"example/gateway", sha[:7], "main"}, {"example/gateway", sha, "release/01.2"}, {"example/gateway", sha, "topic"}} {
		if _, err := verify(noAPI, tc[0], tc[1], tc[2]); err == nil {
			t.Fatal(tc)
		}
	}
}

func TestMaintenanceAndMain(t *testing.T) {
	for _, tc := range []struct {
		main, maintenance string
		ok                bool
	}{
		{"", "success", true}, {"success", "", true}, {"success", "success", true}, {"", "", false}, {"failure", "success", false}, {"success", "failure", false},
	} {
		api := func(endpoint string, dst any) error {
			if strings.Contains(endpoint, "/jobs?") {
				return fixture(t, nil, completedJobs())(endpoint, dst)
			}
			branch := "main"
			status := tc.main
			if strings.Contains(endpoint, "branch=release%2F1.2") {
				branch = "release/1.2"
				status = tc.maintenance
			}
			records := []run{}
			if status != "" {
				r := completedRun()
				r.Branch = branch
				r.Conclusion = status
				records = append(records, r)
			}
			data, err := json.Marshal([]any{map[string]any{"workflow_runs": records}})
			if err != nil {
				return err
			}
			return json.Unmarshal(data, dst)
		}
		var out strings.Builder
		err := verifyEligible(api, "example/gateway", sha, "main,release/1.2", &out)
		if (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc, err)
		}
		if !tc.ok && out.Len() != 0 {
			t.Fatal("wrote partial proof")
		}
	}
}

func TestMalformedHistoryBlocksFallback(t *testing.T) {
	for _, raw := range []string{"[]", "[{}]", "[{\"workflow_runs\":null}]"} {
		api := func(endpoint string, dst any) error { return json.Unmarshal([]byte(raw), dst) }
		err := verifyEligible(api, "example/gateway", sha, "main,release/1.2", new(strings.Builder))
		if err == nil || errors.Is(err, errNoPush) {
			t.Fatal("malformed response looked like an empty branch", raw)
		}
	}
}
