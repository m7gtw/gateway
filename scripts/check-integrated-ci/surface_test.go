package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScopedPushEvidence(t *testing.T) {
	const repo = "org/gateway"
	base := strings.Repeat("b", 40)
	type object = map[string]any
	for _, scope := range []string{"docs", "landing", "console", "backend", "record"} {
		for _, bad := range []string{"", "absent surface verdict", "wrong base", "missing matrix validation", "missing mandatory job", "not a release proof"} {
			t.Run(scope+"/"+bad, func(t *testing.T) {
				ref := func(name, id string) object { return object{"ref": name, "sha": id, "repo": object{"full_name": repo}} }
				pr := object{"number": 8, "base": ref("main", base), "head": ref("feature", sha), "merged_at": "2026-12-12T12:00:00Z", "merge_commit_sha": sha}
				r := object{"run_attempt": 1, "id": 77, "head_repository": object{"full_name": repo}, "head_sha": sha, "head_branch": "feature", "path": workflowPath, "event": "pull_request", "status": "completed", "conclusion": "success"}
				marker := "Qualified surface for PR 8 on " + base + " at " + sha
				if bad == "wrong base" {
					marker = "Qualified surface for PR 8 on " + sha + " at " + sha
				}
				var steps []object
				for _, name := range []string{marker, "Every job passed or was not selected", "Verify the members of each selected matrix", "Record and enforce the delivery time budget"} {
					status := "success"
					if (bad == "absent surface verdict" && name == marker) || (bad == "missing matrix validation" && strings.Contains(name, "matrix")) {
						status = "skipped"
					}
					steps = append(steps, object{"name": name, "status": "completed", "conclusion": status})
				}
				jobs := []string{"CI", "What the change can affect", privateJob, "Dependency review", "Semgrep", "Secrets, commit and description rules, actionlint"}
				if scope == "record" {
					steps = append(steps, object{"name": "Verified signed record for PR 8 on " + base + " at " + sha, "status": "completed", "conclusion": "success"})
				}
				extra := map[string][]string{"record": {"Site build", "Browser site 1/1"}, "backend": {"Go tests 1/3", "Go tests 2/3", "Go tests 3/3", "PostgreSQL tests 1/3", "PostgreSQL tests 2/3", "PostgreSQL tests 3/3", "Guards 1", "Guards 2", "Race critical", "Release build", "Security scan 1/2", "Security scan 2/2"}, "docs": {"Site build", "Browser site 1/1"}, "landing": {"Site build", "Browser site 1/2", "Browser site 2/2", "Unit web", "Security scan 1/2", "Security scan 2/2"}, "console": {"Unit console", "Browser console 1/3", "Browser console 2/3", "Browser console 3/3", "Security scan 1/2", "Security scan 2/2", "Release build"}}
				jobs = append(jobs, extra[scope]...)
				if bad == "missing mandatory job" {
					jobs = jobs[:len(jobs)-1]
				}
				var rows []object
				for i, name := range jobs {
					j := object{"name": name, "run_id": 77, "id": int64(100 + i), "run_attempt": 1, "status": "completed", "conclusion": "success"}
					if name == "CI" {
						j["steps"] = steps
					}
					if name == hygieneJob {
						j["steps"] = []object{
							{"name": "Secret scan (history, index and working tree)", "status": "completed", "conclusion": "success"},
							{"name": "actionlint", "status": "completed", "conclusion": "success"},
						}
					}
					rows = append(rows, j)
				}
				api := func(endpoint string, dst any) error {
					var response any
					switch {
					case strings.Contains(endpoint, "/pulls?"):
						response = [][]object{{pr}}
					case strings.Contains(endpoint, "/jobs?"):
						response = []object{{"jobs": rows}}
					case strings.Contains(endpoint, "/workflows/ci.yml/"):
						response = []object{{"workflow_runs": []object{r}}}
					default:
						t.Fatalf("unexpected endpoint %s", endpoint)
					}
					raw, err := json.Marshal(response)
					if err != nil {
						return err
					}
					return json.Unmarshal(raw, dst)
				}
				mode := scope
				if bad == "not a release proof" {
					mode = "release"
				}
				candidate, err := integratedRange(api, repo, base, sha, "main", mode)
				if bad == "" && (err != nil || candidate.ID != 77) || bad != "" && err == nil {
					t.Fatal(candidate, err)
				}
			})
		}
	}
}
