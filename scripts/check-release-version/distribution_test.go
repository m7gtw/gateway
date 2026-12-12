package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func sourceText(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDistributedBuildFlags(t *testing.T) {
	want := map[string]int{"Dockerfile": 1, "scripts/build-gateway.sh": 1, "scripts/package-npx.sh": 2, "scripts/build-release-binaries.sh": 1}
	ldflags := regexp.MustCompile(`-ldflags "([^"]*)"`)
	for name, count := range want {
		source := strings.ReplaceAll(sourceText(t, name), "\\\n", " ")
		seen := 0
		for _, line := range strings.Split(source, "\n") {
			_, build, ok := strings.Cut(line, "go build")
			if !ok || !strings.Contains(build, "./cmd/gateway") {
				continue
			}
			seen++
			m := ldflags.FindStringSubmatch(build)
			if m == nil {
				t.Fatalf("%s: missing ldflags", name)
			}
			words := strings.Fields(m[1])
			if !slices.Contains(words, "-s") || !slices.Contains(words, "-w") || !slices.Contains(words, "main.version=$version") {
				t.Fatalf("%s: %s", name, m[1])
			}
			if name == "Dockerfile" || name == "scripts/build-release-binaries.sh" {
				prefix, _, _ := strings.Cut(build, m[0])
				var opts []string
				for _, w := range strings.Fields(prefix) {
					if strings.HasPrefix(w, "-") {
						opts = append(opts, w)
					}
				}
				slices.Sort(opts)
				stamps := strings.NewReplacer("$GATEWAY_REVISION", "$revision", "$GATEWAY_MODIFIED", "$modified").Replace(m[1])
				if !slices.Equal(opts, []string{"-buildvcs=false", "-trimpath"}) || stamps != "-s -w -X main.version=$version -X main.revision=$revision -X main.modified=$modified" {
					t.Fatalf("%s: %v %q", name, opts, stamps)
				}
			}
		}
		if seen != count {
			t.Errorf("%s: %d gateway builds, want %d", name, seen, count)
		}
	}
	script := sourceText(t, "scripts/build-release-binaries.sh")
	for _, required := range []string{`CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build`, "set -- linux amd64 linux arm64 darwin amd64 darwin arm64 windows amd64 windows arm64"} {
		if !strings.Contains(script, required) {
			t.Error("missing release build setting", required)
		}
	}
	for line := range strings.SplitSeq(script, "\n") {
		line = strings.TrimSpace(line)
		if (strings.HasPrefix(line, "npm --prefix web") || strings.HasPrefix(line, "go run ./cmd/edition") || strings.HasPrefix(line, "CGO_ENABLED=0 GOOS=")) && !strings.HasSuffix(line, ">&2") {
			t.Errorf("command writes to digest stream: %s", line)
		}
	}
}

func trustCatalog(data []byte, official bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	var version int
	var keys map[string]string
	if err := json.Unmarshal(fields["version"], &version); err != nil || version != 1 {
		return fmt.Errorf("invalid catalog version")
	}
	if err := json.Unmarshal(fields["keys"], &keys); err != nil || keys == nil {
		return fmt.Errorf("invalid key map")
	}
	if !official && len(fields) != 2 {
		return fmt.Errorf("unexpected field in source catalog")
	}
	if official != (len(keys) > 0) {
		return fmt.Errorf("unexpected key count")
	}
	for kid, key := range keys {
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`).MatchString(kid) {
			return fmt.Errorf("invalid key identifier")
		}
		b, err := base64.RawURLEncoding.Strict().DecodeString(key)
		if err != nil || len(b) != ed25519.PublicKeySize || base64.RawURLEncoding.EncodeToString(b) != key {
			return fmt.Errorf("invalid Ed25519 public key")
		}
	}
	return nil
}

func TestRejectsMalformedTrustCatalog(t *testing.T) {
	key := base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize))
	valid := `{"version":1,"keys":{"key":"` + key + `"}}`
	for _, data := range []string{
		strings.Replace(valid, "version", "Version", 1), strings.Replace(valid, "keys", "Keys", 1),
		valid + "{}", valid + " trailing", strings.Replace(valid, key, key[:10]+`\n`+key[10:], 1),
	} {
		if err := trustCatalog([]byte(data), true); err == nil {
			t.Errorf("accepted %q", data)
		}
	}
}

func TestReleaseTrustCatalog(t *testing.T) {
	for _, name := range []string{"release/licensing/trust-keys.json", "internal/license/trust-keys.json"} {
		if err := trustCatalog([]byte(sourceText(t, name)), strings.HasPrefix(name, "release/")); err != nil {
			t.Fatal(name, err)
		}
	}
	ci := sourceText(t, ".github/workflows/ci.yml")
	for _, name := range []string{"image", "binaries"} {
		if !strings.Contains(ci, "RELEASE_TRUST_KEYS=release/licensing/trust-keys.json scripts/build-release-"+name+".sh") {
			t.Error("missing release trust catalog for", name)
		}
	}
	if strings.Contains(ci, "cp release/licensing/trust-keys.json") {
		t.Error("CI dirties the checkout before packaging")
	}
	release := sourceText(t, ".github/workflows/release.yml")
	if strings.Contains(release, "scripts/build-release-") {
		t.Fatal("tag rebuilds reviewed artifacts")
	}
	var flow struct {
		Jobs map[string]struct {
			Environment string
			Permissions map[string]string
		}
	}
	if err := yaml.Unmarshal([]byte(release), &flow); err != nil {
		t.Fatal(err)
	}
	if flow.Jobs["publish"].Environment != "release" || flow.Jobs["publish"].Permissions["packages"] != "write" {
		t.Fatal("package publisher must use the release environment")
	}
	for name, job := range flow.Jobs {
		if name != "publish" && job.Permissions["packages"] == "write" {
			t.Error("additional package writer", name)
		}
	}
}

func TestOfficialImageUsesAndRestoresPublicKey(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		root := t.TempDir()
		put(t, root, "scripts/build-release-image.sh", sourceText(t, "scripts/build-release-image.sh"))
		put(t, root, "internal/license/trust-keys.json", `{"version":1,"keys":{}}`)
		put(t, root, "release/licensing/trust-keys.json", `{"version":1,"keys":{"k1":"official"}}`)
		dir := t.TempDir()
		// Exercise the official build, with only the independent splitter stubbed.
		if err := os.WriteFile(filepath.Join(dir, "go"), []byte(`#!/bin/sh
[ "$1" = run ] && [ "$2" = ./scripts/release-image ] && [ "$3" = split ] && [ "$#" -eq 5 ]
`), 0700); err != nil {
			t.Fatal(err)
		}
		seen := filepath.Join(dir, "seen.json")
		docker := filepath.Join(dir, "docker")
		if err := os.WriteFile(docker, []byte("#!/bin/sh\ncp internal/license/trust-keys.json \"$SEEN\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		command(t, root, "init", "-q")
		command(t, root, "add", "-A")
		command(t, root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "base")
		if dirty {
			put(t, root, "stray.txt", "x")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		cmd := exec.CommandContext(ctx, "sh", "scripts/build-release-image.sh", filepath.Join(dir, "out"))
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "SEEN="+seen, "BUILDX_BUILDER=stand-in", "RELEASE_TRUST_KEYS=release/licensing/trust-keys.json")
		log, err := cmd.CombinedOutput()
		cancel()
		used, readErr := os.ReadFile(seen)
		if dirty {
			if err == nil || !bytes.Contains(log, []byte("clean commit")) || !os.IsNotExist(readErr) {
				t.Fatalf("dirty build: %v %v %s", err, readErr, log)
			}
			continue
		}
		if err != nil || readErr != nil || !bytes.Contains(used, []byte("official")) {
			t.Fatalf("clean build: %v %v %s", err, readErr, log)
		}
		status := exec.Command("git", "status", "--porcelain")
		status.Dir = root
		if b, err := status.Output(); err != nil || len(b) != 0 {
			t.Fatalf("build left changes: %s %v", b, err)
		}
	}
}
