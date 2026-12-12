package main

import (
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/scripts/internal/testsigning"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const imageVersion = "1.2.3"
const imageRepo = "ghcr.io/owner/gateway"

const identity = "https://github.com/owner/repo/.github/workflows/release.yml@refs/tags/v1.2.3"
const issuer = "https://token.actions.githubusercontent.com"

func put(t *testing.T, name string, data []byte) { t.Helper(); must(t, os.WriteFile(name, data, 0600)) }
func get(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	must(t, err)
	return b
}

func TestImageSigning(t *testing.T) {
	tool, err := os.Executable()
	must(t, err)
	fixture := makeImage(t, "amd64", "arm64")
	imageIDs := []string{fixture.index, fixture.manifests["amd64"], fixture.manifests["arm64"]}
	rev := strings.Repeat("a", 40)
	for _, name := range []string{"keyless", "local", "local-bad-sbom", "no-identity", "branch", "other-tag", "wrong-workflow", "foreign-repo", "private-key", "other-registry", "short-sha", "bad-version", "missing-key", "missing-dir", "amd-hash", "arm-hash", "no-hash", "malformed-hash", "bad-index", "bad-arm-manifest", "swapped-manifests", "wrong-index", "missing-approved-index", "external-predicate", "retry", "exhaust", "bad-attempts-zero", "bad-attempts-text", "bad-attempts-negative", "verify-fails", "attest-verify-fails", "amd64-verify-fails", "arm64-verify-fails"} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			bin := filepath.Join(work, "bin")
			img := filepath.Join(work, "image")
			sbom := filepath.Join(work, "sbom")
			log := filepath.Join(work, "log")
			for _, dir := range []string{bin, img, sbom} {
				must(t, os.Mkdir(dir, 0700))
			}
			put(t, filepath.Join(bin, "go"), []byte("#!/bin/sh\n[ \"$1\" = run ] && [ \"$2\" = ./scripts/release-image ] || exit 81\nshift 2\nexec \"$TEST_IMAGE_TOOL\" -test.run=^TestPublishVerifierProcess$ -- \"$@\"\n"))
			must(t, os.Chmod(filepath.Join(bin, "go"), 0700))
			put(t, filepath.Join(bin, "cosign"), []byte(`#!/bin/sh
args=$(printf '%s\037' "$@"); printf '%s\n' "$args" >> "$COSIGN_LOG"
case "$1" in
 sign)
   if [ "$MODE" = keyless ]; then printf tampered > "$WORK/sbom/sbom-linux-amd64.cdx.json"; fi
   if [ "$MODE" = exhaust ]; then exit 7; fi
   if [ "$MODE" = retry ]; then n=$(cat "$WORK/count" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$WORK/count"; [ "$n" -gt 2 ] || exit 1; fi;;
 attest)
   while [ "$1" != --predicate ]; do shift; done
   cp "$2" "$WORK/$(basename "$2").snapshot";;
 verify) [ "$MODE" != verify-fails ] || exit 1;;
 verify-attestation)
   [ "$MODE" != attest-verify-fails ] || exit 1
   if [ -n "${FAULT:-}" ]; then
     case "$4" in *"@$FAULT") exit 9;; esac
     printf '%s' "$4" > "$WORK/verified-sibling"
   fi;;
esac
exit 0
`))
			must(t, os.Chmod(filepath.Join(bin, "cosign"), 0700))
			writeLayout(t, filepath.Join(img, "image.oci.tar"), fixture.entries)
			index, amd, arm := imageIDs[0], imageIDs[1], imageIDs[2]
			if name == "bad-index" {
				index = "sha256:short"
			}
			if name == "bad-arm-manifest" {
				arm = "sha256:short"
			}
			if name == "swapped-manifests" {
				amd, arm = arm, amd
			}
			record := map[string]any{"index_digest": index, "platforms": map[string]any{"linux/amd64": map[string]string{"manifest_digest": amd}, "linux/arm64": map[string]string{"manifest_digest": arm}}}
			raw, err := json.Marshal(record)
			must(t, err)
			put(t, filepath.Join(img, "image.json"), raw)
			hashes := map[string]string{}
			for _, a := range []string{"amd64", "arm64"} {
				content := []byte("SBOM-" + a)
				put(t, filepath.Join(sbom, "sbom-linux-"+a+".cdx.json"), content)
				hashes[a] = strings.TrimPrefix(digestOf(content), "sha256:")
			}
			version, revision, repository := imageVersion, rev, imageRepo
			env := map[string]string{"GITHUB_REPOSITORY": "owner/repo", "CERTIFICATE_IDENTITY": identity, "SBOM_AMD64_SHA256": hashes["amd64"], "SBOM_ARM64_SHA256": hashes["arm64"], "WORK": work, "MODE": name, "PATH": bin + ":/usr/bin:/bin", "HOME": work, "TMPDIR": work, "TEST_IMAGE_TOOL": tool, "TEST_RELEASE_IMAGE_PROCESS": "1", "COSIGN_LOG": log, "SIGN_RETRY_DELAY": "0"}
			want := ""
			switch name {
			case "local", "local-bad-sbom", "missing-key":
				repository = "localhost:5000/gateway"
				env["GITHUB_ACTIONS"] = "true"
				delete(env, "CERTIFICATE_IDENTITY")
				if name != "missing-key" {
					env["COSIGN_KEY"] = "private"
					env["COSIGN_PUBLIC_KEY"] = "public"
				} else {
					want = "COSIGN_KEY"
				}
				if name == "local-bad-sbom" {
					env["SBOM_ARM64_SHA256"] = "x"
					want = "differs"
				}
			case "amd64-verify-fails":
				env["FAULT"] = amd
			case "arm64-verify-fails":
				env["FAULT"] = arm
			case "no-identity":
				delete(env, "CERTIFICATE_IDENTITY")
				want = "CERTIFICATE_IDENTITY"
			case "branch":
				env["CERTIFICATE_IDENTITY"] = strings.Replace(identity, "refs/tags/v1.2.3", "refs/heads/main", 1)
				want = "refs/tags"
			case "other-tag":
				env["CERTIFICATE_IDENTITY"] = identity + "0"
				want = "refs/tags"
			case "wrong-workflow":
				env["CERTIFICATE_IDENTITY"] = strings.Replace(identity, "release.yml", "other.yml", 1)
				want = "refs/tags"
			case "foreign-repo":
				env["GITHUB_REPOSITORY"] = "other/repo"
				want = "repository"
			case "private-key":
				env["COSIGN_KEY"] = "key"
				want = "keyless"
			case "other-registry":
				repository = "registry.example/owner/gateway"
				want = "ghcr.io"
			case "short-sha":
				revision = "abc"
				want = "full commit"
			case "bad-version":
				version = "1.2.3;x"
				want = "invalid version"
			case "missing-dir":
				sbom = filepath.Join(work, "absent")
				want = "missing"
			case "amd-hash":
				env["SBOM_AMD64_SHA256"] = strings.Repeat("0", 64)
				want = "sbom-linux-amd64.cdx.json differs"
			case "arm-hash":
				env["SBOM_ARM64_SHA256"] = strings.Repeat("0", 64)
				want = "sbom-linux-arm64.cdx.json differs"
			case "no-hash":
				delete(env, "SBOM_ARM64_SHA256")
				want = "SBOM_ARM64_SHA256"
			case "malformed-hash":
				env["SBOM_AMD64_SHA256"] = "x"
				want = "sbom-linux-amd64.cdx.json differs"
			case "wrong-index":
				env["INDEX_DIGEST"] = imageIDs[1]
				want = "approved INDEX_DIGEST"
			case "missing-approved-index":
				env["GITHUB_ACTIONS"] = "true"
				delete(env, "INDEX_DIGEST")
				want = "missing approved INDEX_DIGEST"
			case "external-predicate":
				p := filepath.Join(sbom, "sbom-linux-amd64.cdx.json")
				outside := filepath.Join(work, "outside")
				must(t, os.Rename(p, outside))
				must(t, os.Symlink(outside, p))
				want = "invalid sbom"
			case "swapped-manifests":
				want = "platform manifest"
			case "bad-index":
				want = "index digest"
			case "bad-arm-manifest":
				want = "manifest digest"
			case "exhaust":
				env["SIGN_ATTEMPTS"] = "3"
			case "bad-attempts-zero":
				env["SIGN_ATTEMPTS"] = "0"
				want = "SIGN_ATTEMPTS"
			case "bad-attempts-text":
				env["SIGN_ATTEMPTS"] = "bad"
				want = "SIGN_ATTEMPTS"
			case "bad-attempts-negative":
				env["SIGN_ATTEMPTS"] = "-1"
				want = "SIGN_ATTEMPTS"
			}
			script, err := filepath.Abs("../sign-release-image.sh")
			must(t, err)
			cmd := exec.CommandContext(t.Context(), "sh", script, img, repository, version, revision, sbom)
			for k, v := range env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			output, err := cmd.CombinedOutput()
			calls := testsigning.Calls(t, log)
			if want != "" {
				if err == nil || !strings.Contains(string(output), want) || len(calls) != 0 {
					t.Fatal(want, string(output), err, calls)
				}
				return
			}
			var verbs []string
			for _, c := range calls {
				verbs = append(verbs, c[0])
			}
			if name == "exhaust" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 7 || !slices.Equal(verbs, []string{"signing-config", "sign", "sign", "sign"}) || !strings.Contains(string(output), "failed 3 times; giving up") {
					t.Fatal(verbs, err, string(output))
				}
				return
			}
			if strings.HasSuffix(name, "verify-fails") {
				last := "verify"
				if name != "verify-fails" {
					last = "verify-attestation"
				}
				if fault := env["FAULT"]; fault != "" {
					sibling := amd
					if fault == amd {
						sibling = arm
					}
					if string(get(t, filepath.Join(work, "verified-sibling"))) != repository+"@"+sibling {
						t.Fatal("sibling verification did not complete")
					}
				}
				if err == nil || !slices.Contains(verbs, last) {
					t.Fatal(verbs, err)
				}
				return
			}
			if err != nil {
				t.Fatal(string(output), err)
			}
			if name == "retry" {
				if !slices.Equal(verbs[:4], []string{"signing-config", "sign", "sign", "sign"}) || !strings.Contains(string(output), "attempt 2 of 6") {
					t.Fatal(verbs, string(output))
				}
				return
			}
			if len(calls) != 9 {
				t.Fatal(verbs)
			}
			config := calls[0][len(calls[0])-1]
			cfg := []string{"signing-config", "create", "--with-default-rekor-v2", "--out", config}
			writing := []string{"--yes", "--signing-config", config}
			verifying := []string{"--certificate-identity", identity, "--certificate-oidc-issuer", issuer}
			if name == "local" {
				cfg = []string{"signing-config", "create", "--out", config}
				writing = []string{"--yes", "--key", "private", "--signing-config", config}
				verifying = []string{"--key", "public", "--insecure-ignore-tlog=true"}
			}
			var predicted [][]string
			predicted = append(predicted, cfg)
			ann := []string{"-a", "org.opencontainers.image.version=" + version, "-a", "org.opencontainers.image.revision=" + revision}
			sign := append([]string{"sign"}, writing...)
			sign = append(sign, "--recursive")
			sign = append(sign, ann...)
			predicted = append(predicted, append(sign, repository+"@"+index))
			for i, a := range []string{"amd64", "arm64"} {
				n := "sbom-linux-" + a + ".cdx.json"
				private := filepath.Join(filepath.Dir(config), n)
				pred := append([]string{"attest"}, writing...)
				predicted = append(predicted, append(pred, "--type", "cyclonedx", "--predicate", private, repository+"@"+imageIDs[i+1]))
				if string(get(t, filepath.Join(work, n+".snapshot"))) != "SBOM-"+a {
					t.Fatal("wrong attested bytes", a)
				}
			}
			for _, id := range imageIDs {
				verify := append([]string{"verify"}, ann...)
				verify = append(verify, repository+"@"+id)
				predicted = append(predicted, append(verify, verifying...))
			}
			for _, id := range imageIDs[1:] {
				predicted = append(predicted, append([]string{"verify-attestation", "--type", "cyclonedx", repository + "@" + id}, verifying...))
			}
			// Sign the index recursively before any attest or verify. The
			// two independent platforms may finish in either order.
			for i, want := range predicted {
				pos := slices.IndexFunc(calls, func(call []string) bool { return slices.Equal(call, want) })
				if pos < 0 || (i < 2 && pos != i) || (i >= 2 && pos < 2) {
					t.Fatalf("misplaced or absent call %q in %q", want, calls)
				}
			}
			for _, id := range imageIDs[1:] {
				find := func(verb string) int {
					return slices.IndexFunc(calls, func(call []string) bool { return call[0] == verb && slices.Contains(call, repository+"@"+id) })
				}
				if find("attest") >= find("verify-attestation") {
					t.Fatal("verified before attesting", id)
				}
			}
			if _, err := os.Stat(filepath.Dir(config)); !os.IsNotExist(err) {
				t.Fatalf("private signing data retained: %v", err)
			}
		})
	}
}
