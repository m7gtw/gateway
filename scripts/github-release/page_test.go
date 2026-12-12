package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const tag = "v1.2.3"
const repo = "m7gtw/gateway"
const revision = "0123456789abcdef0123456789abcdef01234567"
const identity = "https://github.com/m7gtw/gateway/.github/workflows/release.yml@refs/tags/v1.2.3"
const approvedNotes = "# Maintenance release\n\n- Reviewed changes.\n"

type fixture struct {
	root, record, dir string
	doc               map[string]any
	files             map[string]string
}

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
func newFixture(t *testing.T, inventory string) fixture {
	t.Helper()
	root := t.TempDir()
	f := fixture{root: root, record: filepath.Join(root, "record.json"), dir: filepath.Join(root, "assets"), files: map[string]string{}}
	for _, d := range []string{filepath.Join(root, "release", "notes"), f.dir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(root, "release", "notes", tag+".md"), []byte(approvedNotes))
	put(t, filepath.Join(root, "CHANGELOG.md"), []byte("## [Unreleased]\n\n- next\n\n## [1.2.30]\n\n- other\n\n## [1.2.3] - 2026-01-01\n\n- stable\n"))
	digest := func(n string) string { return "sha256:" + strings.Repeat(n, 64) }
	f.doc = map[string]any{"version": "1.2.3", "commit": revision, "image": "ghcr.io/m7gtw/gateway:1.2.3", "index_digest": digest("0"), "platforms": map[string]any{"linux/amd64": map[string]string{"manifest_digest": digest("1")}, "linux/arm64": map[string]string{"manifest_digest": digest("2")}}, "chart": map[string]string{"reference": "oci://ghcr.io/m7gtw/charts/gateway:1.2.3", "digest": digest("3")}}
	if inventory != "" {
		names := []string{"m7gtw-1.2.3-openapi.yaml", "m7gtw-1.2.3-sbom.cdx.json"}
		signed := inventory == "signed"
		for _, suffix := range []string{"SHA256SUMS", "linux-arm64.tar.gz", "linux-amd64.tar.gz", "darwin-arm64.tar.gz", "darwin-amd64.tar.gz", "windows-arm64.zip", "windows-amd64.zip"} {
			n := suffix
			if suffix != "SHA256SUMS" {
				n = "m7gtw-1.2.3-" + suffix
			}
			names = append(names, n)
			if signed {
				names = append(names, n+".sigstore.json")
			}
		}
		var entries []map[string]any
		for _, n := range names {
			content := []byte("fixture bytes for " + n + "\n")
			put(t, filepath.Join(f.dir, n), content)
			f.files[n] = sum(content)
			entries = append(entries, map[string]any{"name": n, "sha256": f.files[n], "size": len(content)})
		}
		f.doc["assets"] = map[string]any{"signed": signed, "certificate_identity": identity, "files": entries}
	}
	f.save(t)
	return f
}
func (f fixture) save(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(f.doc)
	if err != nil {
		t.Fatal(err)
	}
	put(t, f.record, raw)
	return sum(raw)
}
func forbidden(t *testing.T) gitHub {
	t.Helper()
	return func(context.Context, ...string) (string, string, error) {
		t.Fatal("unexpected gh invocation")
		return "", "", nil
	}
}
func cli(t *testing.T, gh gitHub, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), args, gh, &out, io.Discard)
	return out.String(), err
}
func (f fixture) command(cmd string) []string {
	return []string{cmd, "--root", f.root, "--repo", repo, "--tag", tag, "--record", f.record}
}
func TestTagAndNotes(t *testing.T) {
	f := newFixture(t, "")
	for _, v := range []string{tag, "v1.2.3-rc.2"} {
		out, err := cli(t, forbidden(t), "check", "--tag", v)
		if err != nil || out != v[1:]+"\n" {
			t.Fatalf("%s: %q %v", v, out, err)
		}
	}
	for _, v := range []string{"", "1.2.3", "v1.2", "v1.2.3-rc.0", "v1.2.3-rc.01", "v1.2.3-rc.1", "v1.2.3\n", "v1.2.3-alpha.1", "v1.2.3+1", "v1.2.3/evil"} {
		if _, err := cli(t, forbidden(t), "check", "--final-only", "--tag", v); err == nil {
			t.Fatal(v)
		}
	}
	show := func(v, want string) {
		out, err := cli(t, forbidden(t), "body", "--root", f.root, "--tag", v)
		if err != nil || out != want {
			t.Errorf("notes for %s = %q (%v), wanted %q", v, out, err, want)
		}
	}
	show(tag, approvedNotes)
	put(t, filepath.Join(f.root, "release", "notes", tag+".md"), []byte(" \r\n"))
	show(tag, "- stable\n")
	show("v2.0.0", "- next\n")
	put(t, filepath.Join(f.root, "CHANGELOG.md"), nil)
	show("v2.0.0", "No change is recorded in CHANGELOG.md for this release.\n")
}
func TestPage(t *testing.T) {
	for _, mode := range []string{"", "signed", "unsigned"} {
		t.Run("assets-"+mode, func(t *testing.T) {
			f := newFixture(t, mode)
			args := f.command("body")
			if mode != "" {
				args = append(args, "--assets", f.dir)
			}
			out, err := cli(t, forbidden(t), args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(out, approvedNotes+"\n## Digests") {
				t.Fatal(out)
			}
			for i, name := range []string{"Image index", "linux/amd64", "linux/arm64", "Helm chart"} {
				if !strings.Contains(out, "| "+name+" |") || !strings.Contains(out, "sha256:"+strings.Repeat(fmt.Sprint(i), 64)) {
					t.Fatal(name)
				}
			}
			if mode == "" {
				if strings.Contains(out, "Downloads") || !strings.HasSuffix(out, "|\n") {
					t.Fatal(out)
				}
				return
			}
			var downloadRows []string
			for name, digest := range f.files {
				row := "| `" + name + "` | `" + digest + "` |"
				if strings.Contains(out, row) == strings.HasSuffix(name, ".sigstore.json") {
					t.Fatal(row)
				}
				if !strings.HasSuffix(name, ".sigstore.json") {
					downloadRows = append(downloadRows, row)
				}
			}
			slices.Sort(downloadRows)
			if len(downloadRows) != 9 || !strings.Contains(out, strings.Join(downloadRows, "\n")) {
				t.Fatal("missing or unordered download rows")
			}
			if !strings.Contains(out, install) || !strings.Contains(out, "sha256sum --check --ignore-missing SHA256SUMS") {
				t.Fatal(out)
			}
			for _, part := range []string{"cosign verify-blob --bundle SHA256SUMS.sigstore.json", "--certificate-identity " + identity, "--certificate-oidc-issuer " + issuer + " SHA256SUMS", "gh attestation verify m7gtw-1.2.3-linux-amd64.tar.gz --repo " + repo} {
				if strings.Contains(out, part) != (mode == "signed") {
					t.Fatal(part)
				}
			}
			if strings.Contains(out, "not signed") != (mode == "unsigned") {
				t.Fatal(out)
			}
		})
	}
}
func TestRefuseLocalInputsBeforeGH(t *testing.T) {
	bad := map[string]func(*testing.T, fixture, map[string]any, []map[string]any){
		"missing chart": func(_ *testing.T, f fixture, _ map[string]any, _ []map[string]any) { delete(f.doc, "chart") },
		"bad index": func(_ *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			f.doc["index_digest"] = "sha256:bad"
		},
		"missing platform": func(_ *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			delete(f.doc["platforms"].(map[string]any), "linux/amd64")
		},
		"wrong version": func(_ *testing.T, f fixture, _ map[string]any, _ []map[string]any) { f.doc["version"] = "0.0.1" },
		"wrong commit": func(_ *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			f.doc["commit"] = strings.Repeat("0", 40)
		},
		"missing files": func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) { delete(a, "files") },
		"empty":         func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) { a["files"] = []string{} },
		"traversal":     func(_ *testing.T, _ fixture, _ map[string]any, e []map[string]any) { e[0]["name"] = "../SHA256SUMS" },
		"zero size":     func(_ *testing.T, _ fixture, _ map[string]any, e []map[string]any) { e[0]["size"] = 0 },
		"bad hash":      func(_ *testing.T, _ fixture, _ map[string]any, e []map[string]any) { e[0]["sha256"] = "no" },
		"duplicate":     func(_ *testing.T, _ fixture, _ map[string]any, e []map[string]any) { e[1] = e[0] },
		"missing sums": func(_ *testing.T, _ fixture, a map[string]any, e []map[string]any) {
			a["files"] = slices.DeleteFunc(e, func(v map[string]any) bool { return v["name"] == "SHA256SUMS" })
		},
		"missing signature": func(_ *testing.T, _ fixture, a map[string]any, e []map[string]any) {
			a["files"] = slices.DeleteFunc(e, func(v map[string]any) bool { return v["name"] == "SHA256SUMS.sigstore.json" })
		},
		"flag false": func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) { a["signed"] = false },
		"flag text":  func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) { a["signed"] = "true" },
		"wrong repo": func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) {
			a["certificate_identity"] = strings.Replace(identity, repo, "other/gateway", 1)
		},
		"wrong tag": func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) {
			a["certificate_identity"] = identity + "-rc.1"
		},
		"no identity": func(_ *testing.T, _ fixture, a map[string]any, _ []map[string]any) { delete(a, "certificate_identity") },
		"extra entry": func(t *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			put(t, filepath.Join(f.dir, "extra"), nil)
		},
		"changed bytes": func(t *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			p := filepath.Join(f.dir, "SHA256SUMS")
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			b[0] ^= 1
			put(t, p, b)
		},
		"short file": func(t *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			put(t, filepath.Join(f.dir, "SHA256SUMS"), nil)
		},
		"missing file": func(t *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			if err := os.Remove(filepath.Join(f.dir, "SHA256SUMS")); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, f fixture, _ map[string]any, _ []map[string]any) {
			p := filepath.Join(f.dir, "SHA256SUMS")
			dst := filepath.Join(f.root, "other")
			if err := os.Rename(p, dst); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dst, p); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, change := range bad {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "signed")
			a := f.doc["assets"].(map[string]any)
			change(t, f, a, a["files"].([]map[string]any))
			sha := f.save(t)
			if _, err := cli(t, forbidden(t), append(f.command("create"), "--assets", f.dir, "--commit", revision, "--record-sha256", sha)...); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}
func TestRecordBoundary(t *testing.T) {
	f := newFixture(t, "signed")
	for _, sha := range []string{"", strings.Repeat("0", 64), strings.ToUpper(f.save(t)), "sha256:" + f.save(t)} {
		if _, err := cli(t, forbidden(t), append(f.command("create"), "--assets", f.dir, "--record-sha256", sha)...); err == nil {
			t.Fatal("accepted", sha)
		}
	}
	for _, args := range [][]string{f.command("create"), {"create", "--root", f.root, "--repo", repo, "--tag", tag, "--assets", f.dir}, {"body", "--root", f.root, "--tag", tag, "--record-sha256", strings.Repeat("0", 64)}} {
		if _, err := cli(t, forbidden(t), args...); err == nil {
			t.Fatal(args)
		}
	}
	orig, err := os.ReadFile(f.record)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{append([]byte{0xff}, orig...), bytes.Replace(orig, []byte("\"chart\":"), []byte("\"chart\":{},\"chart\":"), 1), bytes.Replace(orig, []byte("\"chart\":"), []byte("\"Chart\":"), 1), append(slices.Clone(orig), []byte("{}")...)} {
		put(t, f.record, raw)
		if _, err := cli(t, forbidden(t), append(f.command("body"), "--record-sha256", sum(raw))...); err == nil {
			t.Fatal("accepted malformed record")
		}
	}
	put(t, f.record, []byte{0xff})
	if _, err := cli(t, forbidden(t), append(f.command("body"), "--record-sha256", sum(orig))...); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatal("digest must be checked before decoding", err)
	}
}
