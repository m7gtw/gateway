// The release promotes the existing PR artifacts only after verifying their
// run and the commit, version and digest claims of the downloaded record.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
var versionPattern = regexp.MustCompile("^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)(-rc\\.[1-9][0-9]*)?$")

type output struct{ key, value string }

func recordOutputs(path, sha, version string) ([]output, error) {
	if !versionPattern.MatchString(version) {
		return nil, errors.New("expected a release version")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	const recordLimit = 1 << 20
	if !info.Mode().IsRegular() || info.Size() > recordLimit {
		return nil, errors.New("expected a bounded regular build record")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, recordLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > recordLimit {
		return nil, errors.New("build record exceeds size limit")
	}
	// Match the producer's exact JSON keys, including case.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var commit, builtVersion, index, sums, source string
	var archives, sboms map[string]string
	for key, dst := range map[string]any{"commit": &commit, "version": &builtVersion, "index_digest": &index, "sums_sha256": &sums, "sbom_source_sha256": &source, "archive_sha256": &archives, "sbom_sha256": &sboms} {
		if err := json.Unmarshal(fields[key], dst); err != nil {
			return nil, fmt.Errorf("invalid build record field %s: %w", key, err)
		}
	}
	if commit != sha || builtVersion != version {
		return nil, errors.New("build record does not match the release commit and version")
	}
	digest, ok := strings.CutPrefix(index, "sha256:")
	if !ok || !digestPattern.MatchString(digest) {
		return nil, errors.New("invalid image index digest")
	}
	values := []output{{"sums-sha256", sums}, {"sbom-source-sha256", source}}
	for _, arch := range []string{"amd64", "arm64"} {
		values = append(values, output{arch + "-sha256", archives["linux/"+arch]}, output{"sbom-linux-" + arch + "-sha256", sboms["linux/"+arch]})
	}
	for _, item := range values {
		if !digestPattern.MatchString(item.value) {
			return nil, fmt.Errorf("invalid %s", item.key)
		}
	}
	return slices.Insert(values, 0, output{"index-digest", index}), nil
}

func appendText(path, text string) error {
	if path == "" {
		return nil
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("expected a regular Actions output file")
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, text)
	return errors.Join(writeErr, file.Close())
}

func releaseEvidence(api query, args []string, out io.Writer) error {
	command := args[0]
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	sha := f.String("sha", "", "release commit")
	dest := f.String("github-output", "", "append verified outputs to the Actions file")
	var repo, record, version, expected, base, branches string
	if command == "candidate" {
		f.StringVar(&base, "base", "", "single parent of the tagged candidate")
		f.StringVar(&branches, "branches", "", "eligible protected integration branches")
		f.StringVar(&repo, "repository", "", "GitHub owner/repository")
		f.StringVar(&expected, "expect", "", "require this previously verified run ID and attempt (ID/ATTEMPT)")
	} else {
		f.StringVar(&record, "record", "", "release build record")
		f.StringVar(&version, "version", "", "declared version without v")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || !commitPattern.MatchString(*sha) {
		return errors.New("expected a full commit SHA and no positional arguments")
	}
	var outputs []output
	var summary strings.Builder
	if command == "candidate" {
		r, err := integratedCandidate(api, repo, base, *sha, branches)
		if err != nil {
			return err
		}
		receipt := fmt.Sprintf("%d/%d", r.ID, r.Attempt)
		if expected != "" && expected != receipt {
			return errors.New("qualified run or attempt changed after approval was requested")
		}
		outputs = []output{{"run-id", strconv.FormatInt(r.ID, 10)}, {"receipt", receipt}}
		fmt.Fprintf(&summary, "Release evidence for %s: every required job passed in candidate pull request run %d (attempt %d). https://github.com/%s/actions/runs/%d\n", *sha, r.ID, r.Attempt, repo, r.ID)
	} else {
		var err error
		outputs, err = recordOutputs(record, *sha, version)
		if err != nil {
			return err
		}
		for _, item := range outputs {
			fmt.Fprintf(&summary, "%s: %s\n", item.key, item.value)
		}
	}
	var lines strings.Builder
	for _, item := range outputs {
		fmt.Fprintf(&lines, "%s=%s\n", item.key, item.value)
	}
	if command == "candidate" {
		if err := appendText(os.Getenv("GITHUB_STEP_SUMMARY"), summary.String()); err != nil {
			return err
		}
	}
	if err := appendText(*dest, lines.String()); err != nil {
		return err
	}
	_, err := io.WriteString(out, summary.String())
	return err
}
