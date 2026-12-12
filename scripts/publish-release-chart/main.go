// Command publish-release-chart packages the chart, verifies that it renders
// the release image and publishes the verified package to GHCR.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$`)
var ownerPattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)

const localImage = `image:
  # The tag scripts/build-image.sh and Compose produce. No image is published:
  # build it, then load it into the cluster or push it to your registry and
  # set repository plus digest (operations guide, "The image").
  repository: gateway
  tag: local
`
const publishedImage = `image:
  # The release image this chart was published with (its appVersion). Set
  # digest to pin it, or repository and tag for your own registry.
  repository: %s
  tag: ""
`

func prepare(root, work, image string) (string, error) {
	chart := filepath.Join(work, "gateway")
	if err := os.CopyFS(chart, os.DirFS(filepath.Join(root, "deploy", "helm", "gateway"))); err != nil {
		return "", err
	}
	path := filepath.Join(chart, "values.yaml")
	values, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if bytes.Count(values, []byte(localImage)) != 1 {
		return "", errors.New("the image block of values.yaml changed; update the release packager")
	}
	err = os.WriteFile(path, bytes.Replace(values, []byte(localImage), []byte(fmt.Sprintf(publishedImage, image)), 1), 0644)
	return chart, err
}

func helm(diag io.Writer, args ...string) ([]byte, error) {
	cmd := exec.Command("helm", args...)
	cmd.Stderr = diag
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm %s: %w", args[0], err)
	}
	return out, nil
}

func publish(root, owner, version, out string, dry bool, stdout, diag io.Writer) error {
	work, err := os.MkdirTemp("", "release-chart-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	image := "ghcr.io/" + owner + "/gateway"
	chart, err := prepare(root, work, image)
	if err != nil {
		return err
	}
	if _, err := helm(diag, "lint", chart); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}

	// Package in the fresh directory so an earlier run's archive can never
	// satisfy the check for this run. Promote the checked file atomically.
	staged, err := os.MkdirTemp(out, ".helm-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staged)
	if _, err := helm(diag, "package", chart, "--version", version, "--app-version", version, "--destination", staged); err != nil {
		return err
	}
	name := "gateway-" + version + ".tgz"
	pkg := filepath.Join(staged, name)
	if err := reproduciblePackage(pkg); err != nil {
		return err
	}
	rendered, err := helm(diag, "template", "probe", pkg, "--set", "database.bundled.enabled=true")
	if err != nil {
		return err
	}
	expected := image + ":" + version
	match := false
	for line := range strings.SplitSeq(string(rendered), "\n") {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "image: ")
		if ok && (value == expected || value == `"`+expected+`"`) {
			match = true
			break
		}
	}
	if !match {
		return fmt.Errorf("the packaged chart does not render %s", expected)
	}
	dest := filepath.Join(out, name)
	// Expose the checked package before registry access so a failed push
	// still leaves the local artifact. Concurrent publishers replace this
	// name atomically and push using their own verified package.
	ready := filepath.Join(staged, "verified.tgz")
	if err := os.Link(pkg, ready); err != nil {
		return err
	}
	if err := os.Rename(ready, dest); err != nil {
		return err
	}
	if !dry {
		if err := pushVerified(pkg, "ghcr.io/"+owner+"/charts", version, diag); err != nil {
			return err
		}
	}
	if dry {
		fmt.Fprintln(stdout, dest)
	} else {
		fmt.Fprintf(stdout, "verified oci://ghcr.io/%s/charts/gateway:%s\n", owner, version)
	}
	return nil
}

func run(root string, args []string, stdout, diag io.Writer) int {
	if (len(args) != 3 && len(args) != 4) || (len(args) == 4 && args[3] != "--dry-run") {
		fmt.Fprintln(diag, "usage: publish-release-chart <owner> <version> <out-dir> [--dry-run]")
		return 2
	}
	owner := strings.ToLower(args[0])
	if !ownerPattern.MatchString(owner) || !versionPattern.MatchString(args[1]) || args[2] == "" {
		fmt.Fprintln(diag, "publish-release-chart: invalid owner, release version or output directory")
		return 2
	}
	if err := publish(root, owner, args[1], args[2], len(args) == 4, stdout, diag); err != nil {
		fmt.Fprintln(diag, "publish-release-chart:", err)
		return 1
	}
	return 0
}
func main() { os.Exit(run(".", os.Args[1:], os.Stdout, os.Stderr)) }
