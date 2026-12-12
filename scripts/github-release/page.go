// Command github-release verifies and renders the page for a gateway release.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxText int64 = 8 << 20
const issuer = "https://token.actions.githubusercontent.com"
const install = "https://m7gtw.com/docs/start/install-binary/"

var tagRE = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)(-rc\.[1-9][0-9]*)?$`)
var shaRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
var fileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func versionOf(tag string, final bool) (string, error) {
	m := tagRE.FindStringSubmatch(tag)
	if m == nil {
		return "", fmt.Errorf("%q is not a release tag (vX.Y.Z or vX.Y.Z-rc.N)", tag)
	}
	if final && m[2] != "" {
		return "", fmt.Errorf("%s is a release candidate; only a final vX.Y.Z is accepted here", tag)
	}
	return tag[1:], nil
}
func validRepo(s string) bool {
	if !repoRE.MatchString(s) {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}
func sum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func openChecked(root *os.Root, name string, before fs.FileInfo) (*os.File, error) {
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file: %s", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		f.Close()
		return nil, errors.New("release input changed while opening")
	}
	return f, nil
}
func regularBytes(root *os.Root, name string) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxText {
		return nil, fmt.Errorf("invalid file %s", name)
	}
	f, err := openChecked(root, name, info)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxText+1))
	if err != nil {
		return nil, err
	}
	if len(data) > int(maxText) {
		return nil, fmt.Errorf("file too large: %s", name)
	}
	return data, nil
}
func textFile(root *os.Root, name string) ([]byte, error) {
	data, err := regularBytes(root, name)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8 or size in %s", name)
	}
	return data, nil
}
func notes(root *os.Root, tag string) (string, error) {
	v, err := versionOf(tag, false)
	if err != nil {
		return "", err
	}
	normalize := func(b []byte) string { return strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(b)) }
	raw, err := textFile(root, filepath.Join("release", "notes", tag+".md"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if s := normalize(raw); strings.TrimSpace(s) != "" {
		return s, nil
	}
	raw, err = textFile(root, "CHANGELOG.md")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	lines := strings.Split(normalize(raw), "\n")
	for _, section := range []string{v, "Unreleased"} {
		rx := regexp.MustCompile(`^## \[` + regexp.QuoteMeta(section) + `\](?: - [0-9]{4}-[0-9]{2}-[0-9]{2})?$`)
		for i, line := range lines {
			if !rx.MatchString(strings.TrimRightFunc(line, unicode.IsSpace)) {
				continue
			}
			end := i + 1
			for end < len(lines) && !strings.HasPrefix(lines[end], "## [") {
				end++
			}
			if body := strings.TrimSpace(strings.Join(lines[i+1:end], "\n")); body != "" {
				return body + "\n", nil
			}
			break
		}
	}
	return "No change is recorded in CHANGELOG.md for this release.\n", nil
}

type fileEntry struct {
	Name, SHA string
	Size      int64
}
type releaseAssets struct {
	Files    []fileEntry
	Signed   bool
	Identity string
}
type digestRow struct{ Name, Reference, Digest string }
type releaseRecord struct {
	rows            []digestRow
	assets          *releaseAssets
	version, commit string
}
type object map[string]json.RawMessage

func objectOf(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	result := object{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok || result[key] != nil {
			return nil, errors.New("invalid or duplicate record field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data in release record")
	}
	return result, nil
}
func stringField(fields object, key string) string {
	var s string
	if json.Unmarshal(fields[key], &s) != nil {
		return ""
	}
	return s
}
func safeRef(ref string) bool {
	return ref != "" && !strings.ContainsAny(ref, "`|\n\r") && !strings.ContainsFunc(ref, unicode.IsControl)
}
func validDigest(d string) bool { return strings.HasPrefix(d, "sha256:") && shaRE.MatchString(d[7:]) }
func expectedNames(v string, signed bool) []string {
	prefix := "m7gtw-" + v + "-"
	names := []string{"SHA256SUMS", prefix + "openapi.yaml", prefix + "sbom.cdx.json"}
	if signed {
		names = append(names, "SHA256SUMS.sigstore.json")
	}
	for _, system := range []string{"linux", "darwin", "windows"} {
		ext := ".tar.gz"
		if system == "windows" {
			ext = ".zip"
		}
		for _, arch := range []string{"amd64", "arm64"} {
			name := prefix + system + "-" + arch + ext
			names = append(names, name)
			if signed {
				names = append(names, name+".sigstore.json")
			}
		}
	}
	slices.Sort(names)
	return names
}
func readAssets(raw []byte, repo, tag string) (*releaseAssets, error) {
	o, err := objectOf(raw)
	if err != nil {
		return nil, err
	}
	var a releaseAssets
	if !bytes.Equal(o["signed"], []byte("true")) && !bytes.Equal(o["signed"], []byte("false")) {
		return nil, errors.New("invalid signed flag")
	}
	a.Signed = bytes.Equal(o["signed"], []byte("true"))
	if a.Signed {
		a.Identity = stringField(o, "certificate_identity")
		tail := "/.github/workflows/release.yml@refs/tags/" + tag
		owner, ok := strings.CutSuffix(strings.TrimPrefix(a.Identity, "https://github.com/"), tail)
		if !strings.HasPrefix(a.Identity, "https://github.com/") || !ok || !validRepo(owner) || repo != "" && owner != repo {
			return nil, errors.New("the signing identity is not the release workflow at this tag and repository")
		}
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(o["files"], &entries); err != nil || len(entries) > 16 {
		return nil, errors.New("invalid release file inventory")
	}
	var names []string
	for _, entry := range entries {
		f, err := objectOf(entry)
		if err != nil {
			return nil, err
		}
		e := fileEntry{Name: stringField(f, "name"), SHA: stringField(f, "sha256")}
		if json.Unmarshal(f["size"], &e.Size) != nil || e.Size <= 0 || !fileRE.MatchString(e.Name) || !shaRE.MatchString(e.SHA) {
			return nil, errors.New("a release file's name, digest or size is missing or malformed")
		}
		names = append(names, e.Name)
		a.Files = append(a.Files, e)
	}
	slices.Sort(names)
	if !slices.Equal(names, expectedNames(tag[1:], a.Signed)) {
		return nil, errors.New("the record must list exactly the release downloads and their corresponding signatures")
	}
	slices.SortFunc(a.Files, func(x, y fileEntry) int { return strings.Compare(x.Name, y.Name) })
	return &a, nil
}
func loadRecord(file, want, repo, tag, commit string) (*releaseRecord, error) {
	if file == "" {
		if want != "" {
			return nil, errors.New("--record-sha256 needs --record")
		}
		return nil, nil
	}
	parent, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	raw, err := regularBytes(parent, filepath.Base(file))
	if err != nil {
		return nil, err
	}
	if want != "" && (!shaRE.MatchString(want) || sum(raw) != want) {
		return nil, errors.New("release record differs from the digest the publish job stated")
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 in release record")
	}
	o, err := objectOf(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid release record: %w", err)
	}
	r := &releaseRecord{version: stringField(o, "version"), commit: stringField(o, "commit")}
	if (o["version"] != nil && r.version != tag[1:]) || (commit != "" && r.commit != commit) {
		return nil, errors.New("record carries another release version or commit")
	}
	image := stringField(o, "image")
	r.rows = append(r.rows, digestRow{"Image index", image, stringField(o, "index_digest")})
	platforms, err := objectOf(o["platforms"])
	if err != nil || len(platforms) != 2 {
		return nil, errors.New("release record must name both platform manifests")
	}
	for _, name := range []string{"linux/amd64", "linux/arm64"} {
		p, err := objectOf(platforms[name])
		if err != nil {
			return nil, fmt.Errorf("missing platform %s", name)
		}
		r.rows = append(r.rows, digestRow{name, image, stringField(p, "manifest_digest")})
	}
	chart, err := objectOf(o["chart"])
	if err != nil {
		return nil, err
	}
	r.rows = append(r.rows, digestRow{"Helm chart", stringField(chart, "reference"), stringField(chart, "digest")})
	for _, row := range r.rows {
		if !validDigest(row.Digest) || !safeRef(row.Reference) {
			return nil, errors.New("a release digest or reference is missing or malformed")
		}
	}
	if data, exists := o["assets"]; exists {
		r.assets, err = readAssets(data, repo, tag)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}
func render(notes string, r *releaseRecord, repo string) string {
	if r == nil {
		return notes
	}
	var b strings.Builder
	b.WriteString(notes)
	if !strings.HasSuffix(notes, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString("\n## Digests\n\n| Item | Reference | Digest |\n| --- | --- | --- |\n")
	for _, s := range r.rows {
		fmt.Fprintf(&b, "| %s | `%s` | `%s` |\n", s.Name, s.Reference, s.Digest)
	}
	a := r.assets
	if a == nil {
		return b.String()
	}
	fmt.Fprintf(&b, "\n## Downloads\n\nThe gateway as one executable with the console embedded, for Linux, macOS and Windows on amd64 and arm64. It needs a PostgreSQL you provide: see [install from a release binary](%s).\n\n| File | SHA-256 |\n| --- | --- |\n", install)
	example := ""
	for _, e := range a.Files {
		if !strings.HasSuffix(e.Name, ".sigstore.json") {
			fmt.Fprintf(&b, "| `%s` | `%s` |\n", e.Name, e.SHA)
			if strings.HasSuffix(e.Name, "-linux-amd64.tar.gz") {
				example = e.Name
			}
		}
	}
	b.WriteString("\nVerify a download before running it, from the directory that holds it and `SHA256SUMS`:\n\n```sh\nsha256sum --check --ignore-missing SHA256SUMS   # macOS: shasum -a 256 --check --ignore-missing SHA256SUMS\n")
	if a.Signed {
		fmt.Fprintf(&b, "cosign verify-blob --bundle SHA256SUMS.sigstore.json \\\n  --certificate-identity %s \\\n  --certificate-oidc-issuer %s SHA256SUMS\n", a.Identity, issuer)
		if repo != "" {
			fmt.Fprintf(&b, "gh attestation verify %s --repo %s\n", example, repo)
		}
		b.WriteString("```\n\n`SHA256SUMS` and each archive are signed keyless by the release workflow at this tag (`<file>.sigstore.json`, cosign 3 or later), and every listed file has a build provenance attestation.\n")
	} else {
		b.WriteString("```\n\nThis release's files are not signed.\n")
	}
	return b.String()
}
