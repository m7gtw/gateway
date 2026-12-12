package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

func checkedSBOM(file, want string) ([]byte, error) {
	scope, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer scope.Close()
	raw, err := readSmall(scope, filepath.Base(file), maxDocument)
	if want != "" && (err != nil || checksum(raw) != want) {
		return nil, fmt.Errorf("%s differs from the digest the scan job stated", file)
	}
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	var format string
	var components []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["bomFormat"], &format) != nil || format != "CycloneDX" || json.Unmarshal(fields["components"], &components) != nil || len(components) == 0 {
		return nil, fmt.Errorf("%s is not a CycloneDX SBOM with components", file)
	}
	return raw, nil
}
func finalize(root *os.Root, v, want, file, stated string) (string, bool, error) {
	if err := validVersion(v); err != nil {
		return "", false, err
	}
	name := sbomName(v)
	listed, digest, err := readSums(root)
	if err != nil {
		return "", false, err
	}
	oldSBOM, final := listed[name]
	if digest != want {
		if !final {
			return "", false, errors.New("SHA256SUMS differs from the digest the build job recorded")
		}
		delete(listed, name)
		before := checksum(sumText(listed))
		listed[name] = oldSBOM
		if before != want {
			return "", false, errors.New("SHA256SUMS differs from the digest the build job recorded")
		}
	}
	data, err := checkedSBOM(file, stated)
	if err != nil {
		return "", false, err
	}
	expected := checksum(data)
	// A process can exit after linking the SBOM but before committing SHA256SUMS.
	// Only that exact authenticated file may complete the pending update.
	orphan := ""
	if !final {
		info, err := root.Lstat(name)
		switch {
		case err == nil:
			if !info.Mode().IsRegular() {
				return "", false, errors.New("the assets directory holds something that is not a plain file")
			}
			prior, err := readSmall(root, name, maxDocument)
			if err != nil || checksum(prior) != expected {
				return "", false, errors.New("the assets already carry another SBOM")
			}
			orphan = name
		case !errors.Is(err, fs.ErrNotExist):
			return "", false, err
		}
	}
	if _, _, err := verify(root, v, digest, false, orphan); err != nil {
		return "", false, err
	}
	if final {
		if expected != oldSBOM {
			return "", false, errors.New("the assets already carry another SBOM")
		}
		return digest, false, nil
	}
	// The CLI supplies a directory of artifacts. Keep temporary files in a
	// private sibling, outside the exact inventory which readers verify.
	parent, err := os.OpenRoot(filepath.Dir(root.Name()))
	if err != nil {
		return "", false, err
	}
	defer parent.Close()
	stage := ".release-final-" + rand.Text()
	if err := parent.Mkdir(stage, 0700); err != nil {
		return "", false, err
	}
	defer parent.RemoveAll(stage)
	stageRoot, err := parent.OpenRoot(stage)
	if err != nil {
		return "", false, err
	}
	defer stageRoot.Close()
	if err := stageRoot.WriteFile(name, data, 0600); err != nil {
		return "", false, err
	}
	listed[name] = expected
	text := sumText(listed)
	if err := stageRoot.WriteFile(sumsName, text, 0600); err != nil {
		return "", false, err
	}
	dest := filepath.Base(root.Name())
	if orphan == "" {
		if err := parent.Link(filepath.Join(stage, name), filepath.Join(dest, name)); err != nil {
			return "", false, err
		}
	}
	if err := parent.Rename(filepath.Join(stage, sumsName), filepath.Join(dest, sumsName)); err != nil {
		return "", false, err
	}
	return checksum(text), true, nil
}

type evidence struct {
	Name string `json:"name"`
	SHA  string `json:"sha256"`
	Size int64  `json:"size"`
}

func record(root *os.Root, v, want string) ([]evidence, error) {
	listed, sums, err := verify(root, v, want, true, "")
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var names, found []string
	for _, e := range entries {
		names = append(names, e.Name())
		if strings.HasSuffix(e.Name(), ".sigstore.json") {
			found = append(found, e.Name())
		}
	}
	var expected []string
	for _, n := range signedNames(v) {
		expected = append(expected, n+".sigstore.json")
	}
	slices.Sort(expected)
	if len(found) > 0 && !slices.Equal(expected, found) {
		return nil, errors.New("the signatures are incomplete: every archive and the checksums, or none")
	}
	var out []evidence
	for _, n := range names {
		f, size, err := regular(root, n, archiveLimit)
		if err != nil {
			return nil, err
		}
		h, err := fileHash(f)
		f.Close()
		if err != nil {
			return nil, err
		}
		if (n == sumsName && h != sums) || (listed[n] != "" && h != listed[n]) {
			return nil, fmt.Errorf("%s changed while writing the record", n)
		}
		out = append(out, evidence{n, h, size})
	}
	return out, nil
}
