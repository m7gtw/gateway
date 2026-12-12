// Command render-quota-development renders the opt-in quota profile from its
// public inputs, in a fresh directory, with the same kubectl as the base.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const maxFile = 1 << 20
const maxTotal = 4 << 20

var inputs = []string{"kustomization.yaml", "config/gateway.yaml", "deploy/base/namespace.yaml", "deploy/base/gateway.yaml", "deploy/datastore/kustomization.yaml", "deploy/datastore/postgres.yaml"}
var flags = []string{"budget_limits", "tpm_limits", "quota_management", "quota_streaming", "quota_native_protocols", "quota_embeddings", "quota_media", "quota_finance", "quota_video"}

var kustomizations = map[string][]string{
	"kustomization.yaml":                  {"apiVersion: kustomize.config.k8s.io/v1beta1", "kind: Kustomization", "namespace: m7gtw", "resources:", "- deploy/base/gateway.yaml", "- deploy/datastore", "configMapGenerator:", "- name: gateway-config", "files:", "- gateway.yaml=config/gateway.yaml"},
	"deploy/datastore/kustomization.yaml": {"apiVersion: kustomize.config.k8s.io/v1beta1", "kind: Kustomization", "namespace: m7gtw", "resources:", "- postgres.yaml"},
}

// Open each parent against its directory handle. Compare identities before
// reading, so a concurrent replacement never supplies an unreviewed file.
func publicFile(root *os.Root, name string) ([]byte, error) {
	first, rest, nested := strings.Cut(name, "/")
	info, err := root.Lstat(first)
	if err != nil {
		return nil, err
	}
	if nested {
		if !info.IsDir() {
			return nil, fmt.Errorf("expected a local directory: %s", first)
		}
		dir, err := root.OpenRoot(first)
		if err != nil {
			return nil, err
		}
		defer dir.Close()
		opened, err := dir.Stat(".")
		if err != nil {
			return nil, err
		}
		if !os.SameFile(info, opened) {
			return nil, errors.New("profile input directory changed")
		}
		return publicFile(dir, rest)
	}
	if !info.Mode().IsRegular() || info.Size() > maxFile {
		return nil, fmt.Errorf("expected a bounded regular file: %s", first)
	}
	f, err := root.OpenFile(first, os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("profile input changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFile {
		return nil, errors.New("profile input exceeds size limit")
	}
	return data, nil
}

func validate(name string, data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("invalid UTF-8 in %s", name)
	}
	var lines []string
	for _, line := range strings.FieldsFunc(string(data), func(r rune) bool {
		return strings.ContainsRune("\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029", r)
	}) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if !slices.Equal(lines, kustomizations[name]) {
		return fmt.Errorf("%s changed: review the local references and generators", name)
	}
	return nil
}

func normalizeLines(data []byte) []byte {
	return bytes.ReplaceAll(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
}

func enable(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8 in gateway config")
	}
	data = normalizeLines(data)
	for _, flag := range flags {
		decl := regexp.MustCompile("(?m)^  " + flag + "[[:space:]]*:")
		value := regexp.MustCompile("(?m)^(  " + flag + ": )false([\\t ]*(?:#[^\\r\\n]*)?)$")
		if len(decl.FindAllIndex(data, 2)) != 1 || !value.Match(data) {
			return nil, fmt.Errorf("default config must disable %s exactly once", flag)
		}
		data = value.ReplaceAll(data, []byte("${1}true${2}"))
	}
	return data, nil
}

func stage(root *os.Root, dest string, limit int) error {
	total := 0
	for _, name := range inputs {
		data, err := publicFile(root, name)
		if err != nil {
			return err
		}
		total += len(data)
		if total > limit {
			return errors.New("public profile exceeds total input size limit")
		}
		if _, ok := kustomizations[name]; ok {
			if err := validate(name, data); err != nil {
				return err
			}
		}
		if name == "config/gateway.yaml" {
			data, err = enable(data)
			if err != nil {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Join(dest, path.Dir(name)), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dest, name), data, 0600); err != nil {
			return err
		}
	}
	return nil
}

func render(ctx context.Context, root *os.Root) ([]byte, error) {
	folder, err := os.MkdirTemp("", "gateway-quota-profile-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(folder)
	if err := stage(root, folder, maxTotal); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", "kustomize", ".")
	cmd.Dir = folder
	return cmd.Output()
}

func profileRoot() (*os.Root, error) {
	// go run can be invoked outside the checkout. For a trimmed or moved
	// binary, use the module containing the caller's working directory.
	if _, source, _, ok := runtime.Caller(0); ok && filepath.IsAbs(source) {
		if info, err := os.Stat(source); err == nil && info.Mode().IsRegular() {
			return os.OpenRoot(filepath.Join(filepath.Dir(source), "../.."))
		}
	}
	module, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(string(module))
	if filepath.Base(name) != "go.mod" {
		return nil, errors.New("cannot locate the gateway checkout")
	}
	return os.OpenRoot(filepath.Dir(name))
}

func run(args []string, out, stderr io.Writer) int {
	check := slices.Equal(args, []string{"--check"})
	if len(args) != 0 && !check {
		if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
			fmt.Fprintln(out, "usage: render-quota-development [--check]")
			return 0
		}
		fmt.Fprintln(stderr, "unrecognized arguments: expected [--check]")
		return 2
	}
	root, err := profileRoot()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer root.Close()
	data, err := render(context.Background(), root)
	if err != nil {
		fmt.Fprintf(stderr, "Quota development rendering failed: %v\n", err)
		return 1
	}
	if check {
		_, err = fmt.Fprintln(out, "Quota development profile verified (public inputs, explicit flags, Kustomize hashes)")
	} else {
		_, err = out.Write(data)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
