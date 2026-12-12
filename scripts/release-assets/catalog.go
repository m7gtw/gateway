// Command release-assets packages and verifies the gateway's downloadable files.
package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

const product = "m7gtw"
const sumsName = "SHA256SUMS"
const maxBinary int64 = 1 << 30
const maxDocument int64 = 32 << 20

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$`)

type target struct{ system, arch string }

var targets = []target{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "amd64"}, {"darwin", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"}}

func (t target) platform() string { return t.system + "-" + t.arch }
func (t target) binary() string {
	if t.system == "windows" {
		return "gateway.exe"
	}
	return "gateway"
}
func (t target) top(version string) string { return product + "-" + version + "-" + t.platform() }
func (t target) archive(version string) string {
	ext := ".tar.gz"
	if t.system == "windows" {
		ext = ".zip"
	}
	return t.top(version) + ext
}
func openAPI(version string) string  { return product + "-" + version + "-openapi.yaml" }
func sbomName(version string) string { return product + "-" + version + "-sbom.cdx.json" }

type sourceFile struct{ source, inside string }

var notices = []sourceFile{{"LICENSE", "LICENSE"}, {"ee/LICENSE", "ee/LICENSE"}, {"internal/gateway/third_party/codex/LICENSE", "third_party/codex/LICENSE"}, {"internal/gateway/third_party/codex/NOTICE", "third_party/codex/NOTICE"}, {"internal/gateway/third_party/codex/SOURCE.json", "third_party/codex/SOURCE.json"}}
var editions = []sourceFile{{"config/gateway.yaml", "config/gateway.yaml"}, {"config/edition-defaults.json", "config/edition-defaults.json"}}

//go:embed README.txt.tmpl
var readme string

func (t target) instructions(v string) string {
	s := strings.NewReplacer("{version}", v, "{goos}", t.system, "{goarch}", t.arch, "{binary}", t.binary(), "{binary:<28}", fmt.Sprintf("%-28s", t.binary())).Replace(readme)
	if t.system == "windows" {
		return strings.ReplaceAll(s, "\n", "\r\n")
	}
	return s
}
func validVersion(v string) error {
	if !versionPattern.MatchString(v) {
		return fmt.Errorf("%q is not a release version (X.Y.Z or X.Y.Z-rc.N)", v)
	}
	return nil
}
func builtNames(v string) []string {
	names := []string{openAPI(v)}
	for _, t := range targets {
		names = append(names, t.archive(v))
	}
	slices.Sort(names)
	return names
}
func signedNames(v string) []string {
	names := []string{sumsName}
	for _, t := range targets {
		names = append(names, t.archive(v))
	}
	slices.Sort(names)
	return names
}
func checksum(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func fileHash(f io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func regular(root *os.Root, name string, limit int64) (*os.File, int64, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, 0, fmt.Errorf("%s is not a nonempty regular file within the size limit", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, 0, err
	}
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) || info.Size() != current.Size() {
		f.Close()
		return nil, 0, fmt.Errorf("%s changed", name)
	}
	return f, info.Size(), nil
}
func readSmall(root *os.Root, name string, limit int64) ([]byte, error) {
	f, n, err := regular(root, name, limit)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != n {
		return nil, fmt.Errorf("%s changed", name)
	}
	return data, nil
}
func sumText(digests map[string]string) []byte {
	var text strings.Builder
	for _, name := range sortedKeys(digests) {
		fmt.Fprintf(&text, "%s  %s\n", digests[name], name)
	}
	return []byte(text.String())
}
func sortedKeys[T any](m map[string]T) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
