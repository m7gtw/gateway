package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCandidateReuse(t *testing.T) {
	const repo = "org/gateway"
	base := strings.Repeat("b", 40)
	type object = map[string]any
	for _, bad := range []string{"", "fork", "other base ref", "other base SHA", "native merge", "open PR", "ambiguous PR", "dispatch", "newer pending", "unrelated workflow", "wrong SHA", "other branch", "missing privacy", "unverified Semgrep", "absent secret scan", "skipped marker", "wrong base", "superseded job", "missing release build", "missing run id", "absent list", "missing matrix member", "run changed", "stale CI"} {
		t.Run(bad, func(t *testing.T) {
			ref := func(name, commit string) object {
				return object{"ref": name, "sha": commit, "repo": object{"full_name": repo}}
			}
			pr := object{"number": 7, "base": ref("main", base), "head": ref("candidate", sha), "merged_at": "2026-12-12T10:00:00Z", "merge_commit_sha": sha}
			prs := []object{pr}
			r := object{"run_attempt": 1, "id": 23, "head_repository": object{"full_name": repo}, "head_sha": sha, "head_branch": "candidate", "path": workflowPath, "event": "pull_request", "status": "completed", "conclusion": "success"}
			runs := []object{r}
			step := func(name string) object { return object{"name": name, "status": "completed", "conclusion": "success"} }
			marker := step("Qualified changes for PR 7 on " + base + " at " + sha)
			var jobs []object
			byName := map[string]object{}
			for i, name := range strings.Split(strings.TrimSpace(jobInventory), "\n") {
				jobs = append(jobs, object{"name": name, "run_id": 23, "id": 30 + i, "run_attempt": 1, "status": "completed", "conclusion": "success"})
				byName[name] = jobs[len(jobs)-1]
			}
			byName["CI"]["steps"] = []object{step("Confirm the full release candidate"), marker}
			byName[hygieneJob]["steps"] = []object{step("Secret scan (history, index and working tree)"), step("actionlint")}
			switch bad {
			case "absent secret scan":
				byName[hygieneJob]["steps"] = []object{step("actionlint")}
			case "fork":
				pr["head"].(object)["repo"] = object{"full_name": "fork/gateway"}
			case "other base ref":
				pr["base"].(object)["ref"] = "release/1.0"
			case "other base SHA":
				pr["base"].(object)["sha"] = sha
			case "native merge":
				pr["merge_commit_sha"] = base
			case "open PR":
				pr["merged_at"] = nil
			case "ambiguous PR":
				prs = append(prs, pr)
			case "dispatch":
				r["event"] = "workflow_dispatch"
			case "newer pending":
				again := object{}
				for k, v := range r {
					again[k] = v
				}
				again["id"] = 24
				again["status"] = "queued"
				runs = append(runs, again)
			case "unrelated workflow":
				r["path"] = ".github/workflows/another.yml"
			case "wrong SHA":
				r["head_sha"] = base
			case "other branch":
				r["head_branch"] = "another"
			case "missing privacy":
				byName[privateJob]["status"] = "skipped"
			case "unverified Semgrep":
				byName["Semgrep"]["conclusion"] = "failure"
			case "skipped marker":
				marker["conclusion"] = "skipped"
			case "wrong base":
				marker["name"] = "Qualified changes for PR 7 on " + sha + " at " + sha
			case "superseded job":
				jobs = append(jobs, object{"name": "CI", "run_id": 23, "id": 100, "run_attempt": 2, "status": "completed", "conclusion": "failure"})
			case "missing release build":
				byName["Release build"]["name"] = "Build"
			case "stale CI":
				r["run_attempt"] = 2
			case "missing matrix member":
				byName["Go tests 3/3"]["conclusion"] = "skipped"
			case "missing run id":
				delete(jobs[3], "run_id")
			}
			reads := 0
			api := func(endpoint string, dst any) error {
				var pages any
				switch endpoint {
				case "repos/" + repo + "/commits/" + sha + "/pulls?per_page=100":
					pages = [][]object{prs}
				case "repos/" + repo + "/actions/workflows/ci.yml/runs?branch=candidate&event=pull_request&head_sha=" + sha + "&per_page=100":
					reads++
					if bad == "run changed" && reads == 2 {
						r["run_attempt"] = 2
					}
					pages = []object{{"workflow_runs": runs}}
				case "repos/" + repo + "/actions/runs/23/jobs?filter=all&per_page=100":
					pages = []object{{"jobs": jobs[:1]}, {"jobs": jobs[1:]}}
					if bad == "absent list" {
						pages = []object{{}}
					}
				default:
					t.Fatalf("unexpected endpoint: %s", endpoint)
				}
				raw, err := json.Marshal(pages)
				if err != nil {
					return err
				}
				return json.Unmarshal(raw, dst)
			}
			id, err := qualifiedPR(api, repo, base, sha, "main")
			if bad == "" && (err != nil || id != 23) || bad != "" && err == nil {
				t.Fatalf("got %d %v", id, err)
			}
		})
	}
}
