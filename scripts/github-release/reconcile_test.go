package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResumeVerifiedRelease(t *testing.T) {
	for _, tc := range []struct {
		name        string
		timeout, ok bool
	}{
		{"existing", false, true}, {"long-notes", false, true}, {"successful-create", true, true}, {"success-with-divergent-file", true, false}, {"uncertain-create", true, true}, {"missing-after-timeout", true, false}, {"missing-asset", false, false}, {"wrong-size", true, false}, {"wrong-digest", false, false}, {"absent-digest", false, false}, {"uploading", false, false}, {"duplicate", false, false}, {"wrong-title", false, false}, {"wrong-body", false, false}, {"draft", false, false}, {"wrong-tag", false, false}, {"prerelease", false, false}, {"wrong-sha", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "signed")
			if tc.name == "long-notes" {
				put(t, filepath.Join(f.root, "release", "notes", tag+".md"), []byte(strings.Repeat("release notes ", 8000)))
			}
			body, err := cli(t, forbidden(t), f.command("body")...)
			if err != nil {
				t.Fatal(err)
			}
			release := map[string]any{"id": 123, "tag_name": tag, "name": "m7gtw 1.2.3", "body": body, "draft": false, "prerelease": false}
			var rows []map[string]any
			for name, hash := range f.files {
				st, err := os.Stat(filepath.Join(f.dir, name))
				if err != nil {
					t.Fatal(err)
				}
				rows = append(rows, map[string]any{"name": name, "digest": "sha256:" + hash, "size": st.Size(), "state": "uploaded"})
			}
			rev := revision
			switch tc.name {
			case "missing-asset":
				rows = rows[1:]
			case "wrong-size":
				rows[0]["size"] = 1
			case "wrong-digest", "success-with-divergent-file":
				rows[0]["digest"] = "sha256:" + strings.Repeat("0", 64)
			case "absent-digest":
				delete(rows[0], "digest")
			case "uploading":
				rows[0]["state"] = "starter"
			case "duplicate":
				rows[1] = rows[0]
			case "wrong-title":
				release["name"] = "other"
			case "wrong-body":
				release["body"] = body + " "
			case "wrong-tag":
				release["tag_name"] = "v2.0.0"
			case "draft":
				release["draft"] = true
			case "prerelease":
				release["prerelease"] = true
			case "wrong-sha":
				rev = strings.Repeat("f", 40)
			}
			var writes, checks int
			asJSON := func(v any) (string, string, error) { b, err := json.Marshal(v); return string(b), "", err }
			gh := func(ctx context.Context, args ...string) (string, string, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("unbounded API operation")
				}
				switch {
				case slices.Equal(args, []string{"release", "view", tag, "--repo", repo, "--json", "tagName"}):
					if tc.timeout {
						return "", "release not found", errors.New("exit 1")
					}
					return asJSON(map[string]string{"tagName": tag})
				case args[0] == "release" && args[1] == "create":
					writes++
					if tc.name == "successful-create" || tc.name == "success-with-divergent-file" {
						return "https://example.invalid/success", "", nil
					}
					return "", "", context.DeadlineExceeded
				case slices.Equal(args, []string{"api", "repos/" + repo + "/git/ref/tags/" + tag}):
					checks++
					return asJSON(map[string]any{"ref": "refs/tags/" + tag, "object": map[string]string{"type": "commit", "sha": rev}})
				case slices.Equal(args, []string{"api", "repos/" + repo + "/releases/tags/" + tag, "--jq", "{id,tag_name,name,body,draft,prerelease}"}):
					if tc.name == "missing-after-timeout" {
						return "", "", errors.New("not found")
					}
					return asJSON(release)
				case slices.Equal(args, []string{"api", "repos/" + repo + "/releases/123/assets?per_page=100", "--jq", "[.[]|{name,size,state,digest}]"}):
					return asJSON(rows)
				default:
					t.Fatal("unexpected mutation or read", args)
					return "", "", nil
				}
			}
			out, err := cli(t, gh, append(f.command("create"), "--resume-verified", "--assets", f.dir, "--commit", revision, "--record-sha256", f.save(t))...)
			if (err == nil) != tc.ok || (out != "") != tc.ok || writes != map[bool]int{true: 1, false: 0}[tc.timeout] || checks != writes+1 {
				t.Fatal(out, err, writes, checks)
			}
		})
	}
}
func TestResumeNeedsAllPublishedInputs(t *testing.T) {
	f := newFixture(t, "signed")
	args := append(f.command("create"), "--resume-verified", "--assets", f.dir, "--commit", revision, "--record-sha256", f.save(t))
	for _, opt := range []string{"--record", "--assets", "--commit", "--record-sha256"} {
		i := slices.Index(args, opt)
		short := slices.Delete(slices.Clone(args), i, i+2)
		if err := run(t.Context(), short, forbidden(t), io.Discard, io.Discard); err == nil {
			t.Fatal(opt)
		}
	}
}
