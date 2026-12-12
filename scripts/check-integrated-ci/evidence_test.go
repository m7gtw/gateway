package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildRecord() map[string]any {
	return map[string]any{
		"commit": sha, "version": "1.2.3-rc.1", "index_digest": "sha256:" + strings.Repeat("a", 64),
		"sums_sha256": strings.Repeat("b", 64), "sbom_source_sha256": strings.Repeat("c", 64),
		"archive_sha256": map[string]string{"linux/amd64": strings.Repeat("d", 64), "linux/arm64": strings.Repeat("e", 64)},
		"sbom_sha256":    map[string]string{"linux/amd64": strings.Repeat("f", 64), "linux/arm64": strings.Repeat("1", 64)},
	}
}
func writeJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRecordCLI(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "record.json")
	dest := filepath.Join(dir, "outputs")
	args := []string{"record", "--sha", sha, "--version", "1.2.3-rc.1", "--record", path, "--github-output", dest}
	writeJSON(t, path, buildRecord())
	var summary bytes.Buffer
	if err := execute(context.Background(), args, &summary); err != nil {
		t.Fatal(err)
	}
	lines, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"index-digest": "sha256:" + strings.Repeat("a", 64), "sums-sha256": strings.Repeat("b", 64), "sbom-source-sha256": strings.Repeat("c", 64), "amd64-sha256": strings.Repeat("d", 64), "arm64-sha256": strings.Repeat("e", 64), "sbom-linux-amd64-sha256": strings.Repeat("f", 64), "sbom-linux-arm64-sha256": strings.Repeat("1", 64)}
	if strings.Count(string(lines), "\n") != len(want) {
		t.Fatal("wrong output count")
	}
	for name, value := range want {
		if !strings.Contains(string(lines), name+"="+value+"\n") || !strings.Contains(summary.String(), name+": "+value+"\n") {
			t.Fatal(name)
		}
	}
	for _, key := range []string{"commit", "version", "index_digest", "archive_sha256", "sbom_sha256", "sums_sha256", "sbom_source_sha256"} {
		for _, bad := range []any{nil, "wrong", map[string]string{"linux/amd64": strings.Repeat("2", 64)}} {
			record := buildRecord()
			record[key] = bad
			writeJSON(t, path, record)
			if err := execute(context.Background(), args, io.Discard); err == nil {
				t.Fatalf("accepted %s=%v", key, bad)
			}
		}
	}
	for _, bad := range []string{"[1]", "{}", "{", "null"} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := execute(context.Background(), args, io.Discard); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	after, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(lines, after) {
		t.Fatal("a refusal wrote outputs", err)
	}
	if err := execute(context.Background(), []string{"record", "--sha", "HEAD"}, io.Discard); err == nil {
		t.Fatal("accepted abbreviated SHA")
	}
	if _, err := recordOutputs(path, sha, "01.2.3"); err == nil {
		t.Fatal("accepted invalid version")
	}
}

func TestCandidateReleaseEvidence(t *testing.T) {
	const repo = "example/gateway"
	for _, bad := range []string{"", "stale success", "new run during read", "rerun during read", "candidate marker", "wrong repository", "empty page", "wrong attempt after approval", "API failed", "duplicate marker", "missing CI", "failed platform"} {
		t.Run(bad, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "outputs")
			summary := filepath.Join(dir, "summary")
			t.Setenv("GITHUB_STEP_SUMMARY", summary)
			r := completedRun()
			r.Attempt = 2
			r.Event = "pull_request"
			r.Branch = "candidate"
			if bad == "wrong repository" {
				r.Repo.Name = "fork/gateway"
			}
			var all []candidateJob
			for i, name := range strings.FieldsFunc(strings.TrimSpace(jobInventory), func(r rune) bool { return r == '\n' }) {
				j := candidateJob{job: job{ID: int64(i + 100), RunID: r.ID, Attempt: 1, Name: name, result: result{"completed", "success"}}}
				if name == hygieneJob {
					for _, label := range []string{"Secret scan (history, index and working tree)", "actionlint"} {
						j.Steps = append(j.Steps, struct {
							Name string
							result
						}{label, result{"completed", "success"}})
					}
				}
				if name == "CI" {
					if bad == "missing CI" {
						continue
					}
					j.Attempt = 2
					if bad != "candidate marker" {
						step := struct {
							Name string
							result
						}{"Confirm the full release candidate", result{"completed", "success"}}
						j.Steps = append(j.Steps, step)
						baseMarker := step
						baseMarker.Name = "Qualified changes for PR 7 on " + strings.Repeat("b", 40) + " at " + sha
						j.Steps = append(j.Steps, baseMarker)
						if bad == "duplicate marker" {
							j.Steps = append(j.Steps, step)
						}
					}
				}
				if name == "Release scan and SBOM (linux/arm64)" && bad == "failed platform" {
					j.Conclusion = "failure"
				}
				all = append(all, j)
			}
			var reads int
			api := func(endpoint string, dst any) error {
				var payload any
				switch endpoint {
				case "repos/example/gateway/commits/" + sha + "/pulls?per_page=100":
					ref := func(branch, commit string) map[string]any {
						return map[string]any{"ref": branch, "sha": commit, "repo": map[string]string{"full_name": repo}}
					}
					payload = [][]any{{map[string]any{"number": 7, "base": ref("main", strings.Repeat("b", 40)), "head": ref("candidate", sha), "merged_at": "2026-12-10T10:10:00Z", "merge_commit_sha": sha}}}
				case "repos/example/gateway/actions/workflows/ci.yml/runs?branch=candidate&event=pull_request&head_sha=" + sha + "&per_page=100":
					reads++
					items := []run{r}
					if bad == "rerun during read" && reads == 2 {
						items[0].Attempt++
					}
					if bad == "stale success" || (bad == "new run during read" && reads == 2) {
						next := r
						next.ID++
						next.Status = "queued"
						next.Conclusion = ""
						items = append(items, next)
					}
					payload = []any{map[string]any{"workflow_runs": items}}
					if bad == "empty page" {
						payload = []any{map[string]any{}}
					}
				case "repos/example/gateway/actions/runs/23/jobs?filter=all&per_page=100":
					if bad == "API failed" {
						return errors.New("unavailable")
					}
					payload = []any{map[string]any{"jobs": all}}
				default:
					t.Fatalf("unexpected endpoint %s", endpoint)
				}
				data, err := json.Marshal(payload)
				if err != nil {
					return err
				}
				return json.Unmarshal(data, dst)
			}
			expected := "23/2"
			if bad == "wrong attempt after approval" {
				expected = "23/1"
			}
			args := []string{"candidate", "--repository", repo, "--base", strings.Repeat("b", 40), "--branches", "main", "--sha", sha, "--github-output", dest, "--expect", expected}
			err := releaseEvidence(api, args, io.Discard)
			if bad != "" {
				if err == nil {
					t.Fatal("accepted stale or incomplete evidence")
				}
				for _, p := range []string{summary, dest} {
					if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("wrote output on refusal", p, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			contents, err := os.ReadFile(dest)
			if err != nil || string(contents) != "run-id=23\nreceipt=23/2\n" {
				t.Fatal(string(contents), err)
			}
			message, err := os.ReadFile(summary)
			if err != nil || !strings.Contains(string(message), "candidate pull request run 23") {
				t.Fatal(string(message), err)
			}
		})
	}
}
