package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The shell's only "go run" is the release-assets CLI. Reuse the already
// compiled test binary so subprocesses exercise the actual verifier.
func TestSignerToolProcess(t *testing.T) {
	if os.Getenv("RELEASE_ASSET_TEST_PROCESS") != "1" {
		return
	}
	for i, s := range os.Args {
		if s == "--" {
			if err := run(os.Args[i+1:], os.Stdout, os.Stderr); err != nil {
				fmt.Fprintln(os.Stderr, "release-assets:", err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(2)
}

const identity = "https://github.com/owner/repo/.github/workflows/release.yml@refs/tags/v1.2.3"
const issuer = "https://token.actions.githubusercontent.com"
const recorder = `#!/bin/sh
printf '%s\037' "$@" >> "$COSIGN_LOG"; printf '\n' >> "$COSIGN_LOG"
command=$1; shift
while [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; shift; done
case "$command" in
 sign-blob) basename "$1" > "$bundle" ;;
 verify-blob) [ "$(cat "$bundle")" = "$(basename "$1")" ] ;;
esac
`

type signer struct {
	fixture
	bin, cosign, log, final string
}

func makeSigner(t *testing.T) signer {
	t.Helper()
	f := setup(t)
	s := signer{fixture: f, bin: filepath.Join(f.dir, "tools"), log: filepath.Join(f.dir, "cosign.log")}
	s.cosign = filepath.Join(s.bin, "cosign")
	put(t, s.cosign, []byte(recorder))
	must(t, os.Chmod(s.cosign, 0700))
	goCmd := filepath.Join(s.bin, "go")
	put(t, goCmd, []byte(`#!/bin/sh
[ "$1" = run ] && [ "$2" = ./scripts/release-assets ] || exit 2
shift 2
exec "$FIXTURE_TOOL" -test.run='^TestSignerToolProcess$' -- "$@"
`))
	must(t, os.Chmod(goCmd, 0700))
	var err error
	s.final, _, err = finalize(f.scope(t), sample, f.sums, f.sbom, checksum(get(t, f.sbom)))
	must(t, err)
	return s
}
func (s signer) sign(t *testing.T, mode, v, sum string, env ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	script, err := filepath.Abs("../../scripts/sign-release-assets.sh")
	must(t, err)
	args := []string{script, mode, s.out, v}
	if sum != "" {
		args = append(args, sum)
	}
	cmd := exec.CommandContext(ctx, "sh", args...)
	self, err := os.Executable()
	must(t, err)
	cmd.Env = append([]string{"PATH=" + s.bin + ":/usr/bin:/bin", "COSIGN_LOG=" + s.log, "HOME=" + s.dir, "TMPDIR=" + s.dir, "FIXTURE_TOOL=" + self, "RELEASE_ASSET_TEST_PROCESS=1", "SIGN_RETRY_DELAY=0"}, env...)
	data, err := cmd.CombinedOutput()
	return string(data), err
}
func (s signer) calls(t *testing.T) [][]string {
	t.Helper()
	b, err := os.ReadFile(s.log)
	if os.IsNotExist(err) {
		return nil
	}
	must(t, err)
	var calls [][]string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		calls = append(calls, strings.Split(strings.TrimSuffix(l, "\x1f"), "\x1f"))
	}
	return calls
}
func times(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	out := map[string]int64{}
	for _, e := range entries {
		info, err := e.Info()
		must(t, err)
		out[e.Name()] = info.ModTime().UnixNano()
	}
	return out
}
func TestKeylessSigningAndIdempotence(t *testing.T) {
	s := makeSigner(t)
	text, err := s.sign(t, "keyless", sample, s.final, "CERTIFICATE_IDENTITY="+identity)
	must(t, err)
	if !strings.Contains(text, "7 signed, 0 already signed, all verified") {
		t.Fatal(text)
	}
	calls := s.calls(t)
	if len(calls) != 16 || len(calls[0]) != 5 || !slices.Equal(calls[0][:4], []string{"signing-config", "create", "--with-default-rekor-v2", "--out"}) {
		t.Fatal(calls)
	}
	names := signedNames(sample)
	verify := []string{"verify-blob", "--certificate-identity", identity, "--certificate-oidc-issuer", issuer}
	for i, name := range names {
		p := filepath.Join(s.out, name)
		if !slices.Equal(calls[1+i], []string{"sign-blob", "--yes", "--signing-config", calls[0][4], "--bundle", p + ".sigstore.json", p}) || !slices.Equal(calls[8+i], append(slices.Clone(verify), "--bundle", p+".sigstore.json", p)) {
			t.Fatal(name, calls)
		}
	}
	if !slices.Equal(calls[15], append(slices.Clone(verify), "--bundle", filepath.Join(s.out, names[6]+".sigstore.json"), filepath.Join(s.out, openAPI(sample)))) {
		t.Fatal("missing inverse verification")
	}
	for _, c := range calls {
		if slices.Contains(c, "--key") {
			t.Fatal(c)
		}
	}
	rows, err := record(s.scope(t), sample)
	must(t, err)
	if len(rows) != 16 {
		t.Fatal(rows)
	}
	before := times(t, s.out)
	must(t, os.Remove(s.log))
	text, err = s.sign(t, "keyless", sample, s.final, "CERTIFICATE_IDENTITY="+identity)
	must(t, err)
	if !strings.Contains(text, "0 signed, 7 already signed") || !reflect.DeepEqual(before, times(t, s.out)) {
		t.Fatal("rerun modified signed release", text)
	}
	for _, c := range s.calls(t) {
		if c[0] == "sign-blob" || c[0] == "signing-config" {
			t.Fatal(c)
		}
	}
}
func TestRehearsalSignatureArguments(t *testing.T) {
	s := makeSigner(t)
	text, err := s.sign(t, "rehearsal", sample, s.final, "COSIGN_KEY=private.key", "COSIGN_PUBLIC_KEY=public.pub")
	if err != nil {
		t.Fatal(text, err)
	}
	calls := s.calls(t)
	if len(calls) != 16 || !slices.Equal(calls[0][:2], []string{"signing-config", "create"}) {
		t.Fatal(calls)
	}
	for _, c := range calls[1:8] {
		if c[0] != "sign-blob" || !slices.Equal(c[1:4], []string{"--yes", "--key", "private.key"}) || !slices.Contains(c, "--signing-config") {
			t.Fatal(c)
		}
	}
	for _, c := range calls[8:] {
		if c[0] != "verify-blob" || !slices.Contains(c, "--key") || !slices.Contains(c, "public.pub") || slices.Contains(c, "--certificate-identity") || !slices.Contains(c, "--insecure-ignore-tlog=true") {
			t.Fatal(c)
		}
	}
}
func TestSigningFailures(t *testing.T) {
	for _, kind := range []string{"invalid bundle", "inverse", "sign", "verify", "changed artifacts", "unfinished artifacts"} {
		t.Run(kind, func(t *testing.T) {
			s := makeSigner(t)
			expected := ""
			sum := s.final
			bundle := filepath.Join(s.out, sumsName+".sigstore.json")
			switch kind {
			case "invalid bundle":
				put(t, bundle, []byte("someone else's\n"))
				expected = "has a signature that does not verify"
			case "inverse":
				put(t, s.cosign, []byte(`#!/bin/sh
command=$1; shift
while [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; shift; done
[ "$command" = sign-blob ] && echo x > "$bundle"
exit 0
`))
				expected = "verified a file it was not made for"
			case "sign":
				put(t, s.cosign, []byte("#!/bin/sh\n[ \"$1\" = sign-blob ] && exit 1\nexit 0\n"))
			case "verify":
				put(t, s.cosign, []byte(`#!/bin/sh
command=$1; shift
while [ "$#" -gt 1 ]; do [ "$1" = --bundle ] && bundle=$2; shift; done
[ "$command" = sign-blob ] && echo x > "$bundle" && exit 0
[ "$command" = signing-config ] && exit 0
exit 1
`))
				expected = "does not verify"
			case "changed artifacts":
				put(t, filepath.Join(s.out, openAPI(sample)), []byte("changed"))
				expected = "differs from its line"
			case "unfinished artifacts":
				newdir := filepath.Join(s.dir, "new")
				_, err := pack(s.root, s.bins, s.root, newdir, sample, epoch)
				must(t, err)
				s.out = newdir
				sum = s.sums
				expected = "does not list the SBOM"
			}
			txt, err := s.sign(t, "keyless", sample, sum, "CERTIFICATE_IDENTITY="+identity)
			if err == nil || !strings.Contains(txt, expected) {
				t.Fatal(txt, err)
			}
			if kind == "invalid bundle" && !bytes.Equal(get(t, bundle), []byte("someone else's\n")) {
				t.Fatal("replaced invalid bundle")
			}
			if strings.HasSuffix(kind, "artifacts") && len(s.calls(t)) != 0 {
				t.Fatal("signed unverified inputs")
			}
		})
	}
}
func TestSigningArgumentsFailBeforeCosign(t *testing.T) {
	s := makeSigner(t)
	keyless := []string{"CERTIFICATE_IDENTITY=" + identity}
	cases := []struct {
		mode, v, sum string
		env          []string
		msg          string
	}{
		{"keyless", sample, s.final, nil, "CERTIFICATE_IDENTITY"}, {"keyless", sample, s.final, []string{"CERTIFICATE_IDENTITY=" + strings.Replace(identity, "refs/tags/v1.2.3", "refs/heads/main", 1)}, "refs/tags/v1.2.3"},
		{"keyless", sample, s.final, []string{"CERTIFICATE_IDENTITY=" + strings.Replace(identity, "v1.2.3", "v1.2.4", 1)}, "refs/tags/v1.2.3"}, {"keyless", sample, s.final, []string{"CERTIFICATE_IDENTITY=" + strings.Replace(identity, "release.yml", "other.yml", 1)}, "refs/tags/v1.2.3"},
		{"keyless", sample, s.final, []string{keyless[0], "COSIGN_KEY=k"}, "keyless"}, {"keyless", "1.2.3;x", s.final, keyless, "invalid version"}, {"key", sample, s.final, keyless, "keyless or rehearsal"}, {"rehearsal", sample, s.final, nil, "COSIGN_KEY"}, {"rehearsal", sample, s.final, []string{"COSIGN_KEY=k"}, "COSIGN_PUBLIC_KEY"}, {"keyless", sample, "", keyless, "usage:"}, {"keyless", sample, strings.Repeat("0", 64), keyless, "digest the build job recorded"}, {"keyless", sample, "x", keyless, "digest the build job recorded"}}
	for _, tc := range cases {
		txt, err := s.sign(t, tc.mode, tc.v, tc.sum, tc.env...)
		if err == nil || !strings.Contains(txt, tc.msg) || len(s.calls(t)) != 0 {
			t.Fatalf("expected %q with no signing: %s; %v", tc.msg, txt, err)
		}
	}
}
