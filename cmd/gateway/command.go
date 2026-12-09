package main

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
)

// version and revision identify the build. The build scripts set version
// from deploy/npx/package.json, and a release can set both with
// -ldflags "-X main.version=... -X main.revision=..."; otherwise version keeps
// the development value shared with the NPX package and revision comes from
// the Go toolchain's VCS stamp, when the build had one. That stamp covers the
// whole Git working tree the build ran in.
var (
	version  = "0.1.0"
	revision = ""
	// modified is "true" or "false" when the builder states it at link time
	// (the image build, which has no .git); empty defers to the VCS stamp.
	modified = ""
)

// commands are the arguments the executable accepts. Each takes no further
// argument, except the explicit migrate/reencrypt forms below; with none, it
// starts the server.
var commands = map[string]bool{"validate": true, "edition": true, "keygen": true, "healthcheck": true, "version": true, "migrate": true, "reencrypt": true, "audit-verify": true}

// productName is what the executable calls itself in help and version
// text. The executable and its commands keep their machine names.
const productName = "m7gtw"

const usage = productName + ", a self-hosted AI gateway\nusage: gateway [validate|edition|keygen|healthcheck|version|migrate [--check]|reencrypt (--check|--apply --offline)|content-rewrap (--check|--apply [--unused-current-key])|native-mfa-reset --principal <id> --apply|source-of-truth (--plan|--apply <digest>)|import-identities --file <path> (--dry-run|--apply)|audit-verify [--expect <seq>:<sha256>] [--expect-anchor <seq>:<sha256>]|topics <command>|antigravity [--serve | -- <agy arguments>]]\n"

// refuseArguments rejects an unknown command or extra arguments before any
// environment is read, so `gateway --help` or a typo never starts the server.
func refuseArguments(args []string, stderr io.Writer) bool {
	if len(args) > 0 && args[0] == "antigravity" {
		if validAntigravityArguments(args) {
			return false
		}
		fmt.Fprint(stderr, antigravityUsage)
		return true
	}
	if len(args) > 0 && args[0] == "topics" {
		if validTopicsArguments(args) {
			return false
		}
		fmt.Fprint(stderr, topicsUsage)
		return true
	}
	if len(args) > 0 && args[0] == "content-rewrap" {
		if validContentRewrapArguments(args) {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) > 0 && args[0] == "native-mfa-reset" {
		if validNativeMFAResetArguments(args) {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) > 0 && args[0] == "source-of-truth" {
		if validSourceOfTruthArguments(args) {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) > 0 && args[0] == "import-identities" {
		if validImportIdentitiesArguments(args) {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) > 0 && args[0] == "reencrypt" {
		if validReencryptArguments(args) {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) > 0 && args[0] == "audit-verify" {
		if _, _, ok := parseAuditExpect(args[1:]); ok {
			return false
		}
		fmt.Fprint(stderr, usage)
		return true
	}
	if len(args) == 0 || (len(args) == 1 && commands[args[0]]) || (len(args) == 2 && args[0] == "migrate" && args[1] == "--check") {
		return false
	}
	fmt.Fprint(stderr, usage)
	return true
}

type buildInfo struct {
	Product  string `json:"product"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
	// Modified is absent when the build carries no VCS stamp: unknown, not clean.
	Modified *bool  `json:"modified,omitempty"`
	Go       string `json:"go"`
	Platform string `json:"platform"`
}

func currentBuild() buildInfo {
	b := buildInfo{Product: productName, Version: version, Revision: revision, Go: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				if b.Revision == "" {
					b.Revision = s.Value
				}
			case "vcs.modified":
				modified := s.Value == "true"
				b.Modified = &modified
			}
		}
	}
	if modified == "true" || modified == "false" {
		linked := modified == "true"
		b.Modified = &linked
	}
	if b.Revision == "" {
		b.Revision = "unknown"
	}
	return b
}

// printVersion writes the build identity as one JSON object; it reads no
// environment or configuration.
func printVersion(stdout, stderr io.Writer) int {
	raw, err := json.Marshal(currentBuild())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s\n", raw); err != nil {
		return 1
	}
	return 0
}
