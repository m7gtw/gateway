// Command release-record renders the lab's post-publication record from the
// authenticated promotion artifact and the matching GitHub release metadata.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const repo = "m7gtw/gateway"

type releaseSpec struct{ version, tag, releaseURL, identity string }

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func finalRelease(version string) (releaseSpec, error) {
	if len(version) > 80 || !semver.MatchString(version) {
		return releaseSpec{}, errors.New("expected a declared final semantic version")
	}
	tag := "v" + version
	return releaseSpec{version, tag, "https://github.com/" + repo + "/releases/tag/" + tag, "https://github.com/" + repo + "/.github/workflows/release.yml@refs/tags/" + tag}, nil
}

const issuer = "https://token.actions.githubusercontent.com"
const maxInput = 2 << 20

var sha = regexp.MustCompile("^[a-f0-9]{40}$")
var digest = regexp.MustCompile("^sha256:[a-f0-9]{64}$")

type file struct {
	Name          string
	Size          int64
	SHA           string `json:"sha256"`
	State, Digest string
}
type signer struct {
	Signed   bool
	Identity string `json:"certificate_identity"`
	Issuer   string `json:"certificate_oidc_issuer"`
}
type record struct {
	Version, Commit, Image string
	Index                  string `json:"index_digest"`
	Platforms              map[string]struct {
		Manifest string `json:"manifest_digest"`
	}
	Chart struct{ Reference, Digest string }
	signer
	Assets struct {
		Files []file
		signer
	}
}
type page struct {
	Tag               string `json:"tag_name"`
	URL               string `json:"html_url"`
	Draft, Prerelease *bool
	Published         time.Time `json:"published_at"`
	Assets            []file
}

func assetNames(version string) map[string]bool {
	names := map[string]bool{"SHA256SUMS": true, "SHA256SUMS.sigstore.json": true, "m7gtw-" + version + "-openapi.yaml": true, "m7gtw-" + version + "-sbom.cdx.json": true}
	for _, osName := range []string{"linux", "darwin", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			ext := ".tar.gz"
			if osName == "windows" {
				ext = ".zip"
			}
			n := "m7gtw-" + version + "-" + osName + "-" + arch + ext
			names[n] = true
			names[n+".sigstore.json"] = true
		}
	}
	return names
}
func (s releaseSpec) inputs(zipBytes, pageBytes []byte, hash, commit string) (record, page, string, error) {
	var r record
	var p page
	fail := func(msg string) (record, page, string, error) { return r, p, "", errors.New(msg) }
	sum := sha256.Sum256(zipBytes)
	if len(zipBytes) > maxInput || len(pageBytes) > maxInput || !sha.MatchString(commit) || "sha256:"+hex.EncodeToString(sum[:]) != hash {
		return fail("wrong source or promotion artifact digest")
	}
	z, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fail("invalid record ZIP")
	}
	var found bool
	for _, f := range z.File {
		if f.Name != "release.json" {
			continue
		}
		if found || !f.Mode().IsRegular() || f.UncompressedSize64 > maxInput {
			return fail("invalid release.json entry")
		}
		found = true
		rc, e := f.Open()
		if e != nil {
			return fail("record unreadable")
		}
		b, e := io.ReadAll(io.LimitReader(rc, maxInput+1))
		closeErr := rc.Close()
		if e != nil || closeErr != nil || len(b) > maxInput || json.Unmarshal(b, &r) != nil {
			return fail("record invalid")
		}
	}
	if !found || json.Unmarshal(pageBytes, &p) != nil || p.Tag != s.tag || p.URL != s.releaseURL || p.Published.IsZero() || p.Draft == nil || *p.Draft || p.Prerelease == nil || *p.Prerelease {
		return fail("release is not final or page identity differs")
	}
	matches := func(auth signer) bool { return auth.Signed && auth.Identity == s.identity && auth.Issuer == issuer }
	if r.Commit != commit || r.Version != s.version || r.Image != "ghcr.io/"+repo+":"+s.version || r.Chart.Reference != "oci://ghcr.io/m7gtw/charts/gateway:"+s.version || !matches(r.signer) || !matches(r.Assets.signer) {
		return fail("record source, signature or namespace differs")
	}
	ids := map[string]bool{}
	for _, d := range []string{r.Index, r.Chart.Digest, r.Platforms["linux/amd64"].Manifest, r.Platforms["linux/arm64"].Manifest} {
		if !digest.MatchString(d) || ids[d] {
			return fail("missing or repeated OCI digest")
		}
		ids[d] = true
	}
	if len(r.Platforms) != 2 {
		return fail("unexpected platforms")
	}
	names := assetNames(s.version)
	remote := map[string]file{}
	if len(r.Assets.Files) != len(names) || len(p.Assets) != len(names) {
		return fail("incorrect inventory size")
	}
	for _, a := range p.Assets {
		if _, dup := remote[a.Name]; dup || !names[a.Name] || a.Size <= 0 || a.State != "uploaded" || !digest.MatchString(a.Digest) {
			return fail("invalid GitHub asset")
		}
		remote[a.Name] = a
	}
	var sums string
	for _, a := range r.Assets.Files {
		g, ok := remote[a.Name]
		if !ok || g.Size != a.Size || g.Digest != "sha256:"+a.SHA {
			return fail("published bytes differ from promotion record")
		}
		if a.Name == "SHA256SUMS" {
			sums = a.SHA
		}
		delete(remote, a.Name)
	}
	return r, p, sums, nil
}
func (s releaseSpec) render(r record, p page, sums, run, ci string) (string, string) {
	runURL := "https://github.com/" + repo + "/actions/runs/"
	var section strings.Builder
	fmt.Fprintf(&section, "## %s (%s)\n\nSee the [release notes](%s) for changes and upgrade instructions.\n\n", s.version, p.Published.UTC().Format("2006-01-02"), s.releaseURL)
	rows := [][2]string{
		{"Tag and source", s.tag + " on commit `" + r.Commit + "`"},
		{"Image", "`" + r.Image + "`"},
		{"Index digest", "`" + r.Index + "`"},
		{"Platform digests", "linux/amd64 `" + r.Platforms["linux/amd64"].Manifest + "`, linux/arm64 `" + r.Platforms["linux/arm64"].Manifest + "`"},
		{"Helm chart", "`" + r.Chart.Reference + "` (digest `" + r.Chart.Digest + "`)"},
		{"Signature", "`" + s.identity + "`, OIDC issuer `" + issuer + "`"},
		{"Executables", "[Release files](" + s.releaseURL + "), SHA256SUMS SHA-256 `" + sums + "`"},
		{"Gates", "[Candidate CI](" + runURL + ci + ") and [promotion](" + runURL + run + ")"},
	}
	fmt.Fprint(&section, "| Item | Value |\n| --- | --- |\n")
	for _, row := range rows {
		fmt.Fprintf(&section, "| %s | %s |\n", row[0], row[1])
	}
	fmt.Fprintf(&section, "\n```sh\ncosign verify --certificate-identity %s --certificate-oidc-issuer %s -a org.opencontainers.image.version=%s ghcr.io/%s@%s\n```\n\n", s.identity, issuer, s.version, repo, r.Index)
	footer := "The [published release](" + s.releaseURL + ") contains all 16 files. Its SHA256SUMS digest is `" + sums + "`. The [promotion run](" + runURL + run + ") records the signed image and chart.\n"
	return section.String(), footer
}
func readReceipt(root *os.Root, name string) ([]byte, error) {
	before, e := root.Lstat(name)
	if e != nil {
		return nil, e
	}
	if !before.Mode().IsRegular() || before.Size() > maxInput {
		return nil, errors.New("invalid receipt file")
	}
	f, e := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !os.SameFile(st, before) || !st.Mode().IsRegular() || st.Size() > maxInput {
		return nil, errors.New("invalid receipt file")
	}
	b, e := io.ReadAll(io.LimitReader(f, maxInput+1))
	if len(b) > maxInput {
		return nil, errors.New("oversize receipt")
	}
	return b, e
}
func run(args []string) error {
	if len(args) != 8 {
		return errors.New("usage: release-record VERSION ZIP PAGE ZIP_DIGEST SOURCE RELEASE_RUN CANDIDATE_RUN section|footer")
	}
	spec, err := finalRelease(args[0])
	if err != nil {
		return err
	}
	args = args[1:]
	num := regexp.MustCompile("^[1-9][0-9]{0,18}$")
	if !num.MatchString(args[4]) || !num.MatchString(args[5]) || args[4] == args[5] {
		return errors.New("invalid run IDs")
	}
	zipDir, zipName := filepath.Split(args[0])
	pageDir, pageName := filepath.Split(args[1])
	if zipName != "record.zip" || pageName != "page.json" || filepath.Clean(zipDir) != filepath.Clean(pageDir) {
		return errors.New("expected record.zip and page.json in one receipt directory")
	}
	dir, err := os.OpenRoot(filepath.Clean(zipDir))
	if err != nil {
		return err
	}
	defer dir.Close()
	z, err := readReceipt(dir, "record.zip")
	if err != nil {
		return err
	}
	p, err := readReceipt(dir, "page.json")
	if err != nil {
		return err
	}
	r, page, sums, err := spec.inputs(z, p, args[2], args[3])
	if err != nil {
		return err
	}
	section, footer := spec.render(r, page, sums, args[4], args[5])
	switch args[6] {
	case "section":
		fmt.Print(section)
	case "footer":
		fmt.Print(footer)
	default:
		return errors.New("unknown output")
	}
	return nil
}
func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(e.Error()))
		os.Exit(1)
	}
}
