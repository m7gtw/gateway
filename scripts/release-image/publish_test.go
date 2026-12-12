package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run the native verifier in the recording publisher's subprocess. All
// registry operations and the anonymous listing probe are local stand-ins.
func TestPublishVerifierProcess(t *testing.T) {
	if os.Getenv("TEST_RELEASE_IMAGE_PROCESS") != "1" {
		return
	}
	for n, arg := range os.Args {
		if arg == "--" {
			if err := run(os.Args[n+1:], sourceRoot(), os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	t.Fatal("fixture expected the release command after --")
}
func TestPublishVisibility(t *testing.T) {
	for _, tc := range []struct {
		visibility   string
		listed       bool
		code, probes int
		push         bool
	}{
		{"private", false, 0, 2, true}, {"private", true, 1, 1, false}, {"public", true, 0, 0, true}, {"unset", false, 2, 0, false}, {"", false, 2, 0, false}, {"internal", false, 2, 0, false}, {"Public", false, 2, 0, false}} {
		t.Run(fmt.Sprintf("%q-%t", tc.visibility, tc.listed), func(t *testing.T) {
			work := t.TempDir()
			image := filepath.Join(work, "image")
			must(t, os.Mkdir(image, 0700))
			layout := makeImage(t, "amd64", "arm64")
			archive := filepath.Join(image, "image.oci.tar")
			writeLayout(t, archive, layout.entries)
			_, err := invoke(t, "split", archive, image)
			must(t, err)
			bin := filepath.Join(work, "bin")
			must(t, os.Mkdir(bin, 0700))
			must(t, os.WriteFile(filepath.Join(bin, "go"), []byte(`#!/bin/sh
set -eu
[ "$1" = run ] && [ "$2" = ./scripts/release-image ] || exit 80
shift 2
case "$1" in
  private)
    echo private >> "$WORK/probes"
    if [ "$LISTED" = true ]; then echo 'the package is public' >&2; exit 1; fi ;;
  verify) exec "$NATIVE_TEST" -test.run='^TestPublishVerifierProcess$' -- "$@" ;;
  *) exit 80 ;;
esac
`), 0700))
			must(t, os.WriteFile(filepath.Join(bin, "crane"), []byte(`#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$WORK/crane"
case "$1" in
 digest)
  if [ -f "$WORK/pushed" ]; then cat "$WORK/pushed"; exit 0; fi
  echo "Error: GET https://ghcr.io/v2/owner/gateway/manifests/0.0.2: MANIFEST_UNKNOWN: manifest unknown" >&2
  exit 1 ;;
 push) printf '%s\n' "$EXPECTED" > "$WORK/pushed"; echo "$3@$EXPECTED" ;;
 *) exit 80 ;;
esac
`), 0700))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", filepath.Join(sourceRoot(), "scripts", "publish-release-image.sh"), image, "ghcr.io/owner/gateway", "0.0.2", layout.index)
			self, err := os.Executable()
			must(t, err)
			cmd.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + work, "TMPDIR=" + work, "NATIVE_TEST=" + self, "WORK=" + work, "EXPECTED=" + layout.index, "TEST_RELEASE_IMAGE_PROCESS=1", fmt.Sprintf("LISTED=%t", tc.listed)}
			if tc.visibility != "unset" {
				cmd.Env = append(cmd.Env, "REPOSITORY_VISIBILITY="+tc.visibility)
			}
			var stdout, stderr strings.Builder
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err = cmd.Run()
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			if cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("exit %v: %s", err, stderr.String())
			}
			readLog := func(name string) string {
				b, err := os.ReadFile(filepath.Join(work, name))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return string(b)
			}
			if strings.Count(readLog("probes"), "private\n") != tc.probes || strings.Contains(readLog("crane"), "push ") != tc.push {
				t.Fatal("unexpected registry contract")
			}
			if tc.push && !strings.HasSuffix(stdout.String(), layout.index+"\n") {
				t.Fatal(stdout.String())
			}
			if tc.code != 0 && readLog("crane") != "" {
				t.Fatal("registry called on failure")
			}
			if tc.code == 2 && !strings.Contains(stderr.String(), "REPOSITORY_VISIBILITY") {
				t.Fatal(stderr.String())
			}
			if tc.code == 1 && !strings.Contains(stderr.String(), "the package is public") {
				t.Fatal(stderr.String())
			}
		})
	}
}
func TestWorkflowSuppliesVerifiedVisibility(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(sourceRoot(), ".github", "workflows", "release.yml"))
	must(t, err)
	_, publish, found := strings.Cut(string(raw), "\n  publish:\n")
	if !found {
		t.Fatal("missing publish")
	}
	var signing, push string
	for _, step := range strings.Split(publish, "\n      - ") {
		if strings.HasPrefix(step, "id: signing") {
			signing = step
		}
		if strings.HasPrefix(step, "name: Push the scanned index") {
			push = step
		}
	}
	both, otherwise, ok := strings.Cut(signing, "else")
	if !ok || !strings.Contains(both, `[ "$EVENT_VISIBILITY" = public ] && [ "$live" = public ]`) || !strings.Contains(both, `echo "visibility=public"`) || strings.Contains(otherwise, "visibility=public") || !strings.Contains(otherwise, `echo "visibility=private"`) || !strings.Contains(signing, `live=$(gh api "repos/$REPO" --jq .visibility)`) || strings.Contains(signing, "|| true") || !strings.Contains(push, "REPOSITORY_VISIBILITY: "+"$"+"{{ steps.signing.outputs.visibility }}") {
		t.Fatal("push visibility contract changed")
	}
}
func TestVerifierRequiresPublisherFileDigest(t *testing.T) {
	dir := t.TempDir()
	img := makeImage(t, "amd64", "arm64")
	path := filepath.Join(dir, "image.tar")
	out := filepath.Join(dir, "out")
	writeLayout(t, path, img.entries)
	text, err := invoke(t, "split", path, out)
	must(t, err)
	var fields map[string]any
	must(t, json.Unmarshal([]byte(text), &fields))
	for _, kind := range []string{"missing", "wrong"} {
		if kind == "missing" {
			delete(fields, "archive_sha256")
		} else {
			fields["archive_sha256"] = strings.Repeat("0", 64)
		}
		record := filepath.Join(out, "image.json")
		must(t, os.WriteFile(record, fixtureJSON(t, fields), 0600))
		if err := run([]string{"verify", path, img.index, "--record", record, "--require-archive-digest"}, sourceRoot(), io.Discard); err == nil {
			t.Fatal(kind)
		}
	}
}
