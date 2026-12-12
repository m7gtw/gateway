package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func jobs(t *testing.T, name string) map[string]string {
	t.Helper()
	data := string(get(t, "../../.github/workflows/"+name+".yml"))
	_, tail, ok := strings.Cut(data, "\njobs:\n")
	if !ok {
		t.Fatal("missing jobs")
	}
	heads := regexp.MustCompile(`(?m)^  ([a-z][a-z-]*):\n`).FindAllStringSubmatchIndex(tail, -1)
	out := map[string]string{}
	for i, h := range heads {
		end := len(tail)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		out[tail[h[2]:h[3]]] = tail[h[0]:end]
	}
	return out
}
func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Fatalf("missing workflow contract %q", p)
		}
	}
}
func number(t *testing.T, pattern, s string) int {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(s)
	if m == nil {
		t.Fatal("missing", pattern)
	}
	v, err := strconv.Atoi(m[1])
	must(t, err)
	return v
}
func step(t *testing.T, steps []string, needle string) int {
	t.Helper()
	for i, s := range steps {
		if strings.Contains(s, needle) {
			return i
		}
	}
	t.Fatalf("missing step %s", needle)
	return -1
}

func TestBuildAndScanWorkflow(t *testing.T) {
	ci, release := jobs(t, "ci"), jobs(t, "release")
	build, pack := ci["release-binaries"], ci["release-pack"]
	contains(t, build, "goos: [linux, darwin, windows]", `RELEASE_BINARIES_GOOS=$GOOS_ONLY RELEASE_TRUST_KEYS=release/licensing/trust-keys.json scripts/build-release-binaries.sh "$RUNNER_TEMP/binaries" "$version"`)
	contains(t, pack, `RELEASE_BINARIES_FROM="$RUNNER_TEMP/executables" RELEASE_TRUST_KEYS=release/licensing/trust-keys.json scripts/build-release-binaries.sh "$RUNNER_TEMP/assets" "$version"`, `[ "$got" = "$want" ]`)
	contains(t, build, "package-manager-cache: false")
	contains(t, pack, "compression-level: 0")
	if strings.Contains(pack, "actions/setup-node") {
		t.Fatal("packing the compiled binaries does not use Node")
	}
	for _, system := range []string{"linux", "darwin", "windows"} {
		contains(t, build, fmt.Sprintf("%s-sha256: ${{ steps.build.outputs.%s-sha256 }}", system, system))
		contains(t, pack, fmt.Sprintf("%s_SHA256: ${{ needs.release-binaries.outputs.%s-sha256 }}", strings.ToUpper(system), system))
	}
	for _, job := range []string{build, pack} {
		contains(t, job, "permissions:\n      contents: read\n    outputs:", "ref: ${{ github.event.pull_request.head.sha || github.sha }}", "version=$(go run ./scripts/release-image next)", "cache: false")
		if strings.Contains(job, "actions/cache") || strings.Contains(job, "environment:") {
			t.Fatal("release build gained cache or environment")
		}
	}
	pin := regexp.MustCompile(`^(?:[\w.-]+/[\w./-]+@[0-9a-f]{40}|\./\.github/actions/[\w-]+)$`)
	for _, flow := range []map[string]string{ci, release} {
		for name, job := range flow {
			if strings.Contains(job, "scripts/build-release-binaries.sh") != (name == "release-binaries" || name == "release-pack") {
				t.Fatal("extra build", name)
			}
			for _, m := range regexp.MustCompile(`uses: (\S+)`).FindAllStringSubmatch(job, -1) {
				if !pin.MatchString(m[1]) {
					t.Fatal("unfixed action", m[1])
				}
			}
		}
	}
	scan := ci["release-scan"]
	contains(t, scan, "needs: [release-image, release-pack, scanner-tools]", "SUMS_SHA256: ${{ needs.release-pack.outputs.sums-sha256 }}", `--release-assets "$RUNNER_TEMP/assets" --release-assets-sha256 "$SUMS_SHA256" --release-arch "${ARCHIVE#linux-}"`, "fail-fast: true", `cp test-results/security/sbom-source.cdx.json "$RUNNER_TEMP/evidence/sbom-source.cdx.json"`, "sbom-source-sha256: ${{ steps.scan.outputs.sbom-source-sha256 }}")
	rows := regexp.MustCompile(`archive: (\S+)`).FindAllStringSubmatch(scan, -1)
	if len(rows) != 2 || rows[0][1] != "linux-amd64" || rows[1][1] != "linux-arm64" {
		t.Fatal("scan platforms")
	}
	_, rest, ok := strings.Cut(scan, `if [ "$ARCHIVE" = linux-amd64 ]; then`)
	if !ok {
		t.Fatal("missing source SBOM leg")
	}
	keep, _, ok := strings.Cut(rest, "\n          fi")
	if !ok || strings.Count(scan, "sbom-source-sha256=") != 1 {
		t.Fatal("ambiguous SBOM producer")
	}
	contains(t, keep, `sha256sum < "$RUNNER_TEMP/evidence/sbom-source.cdx.json"`, `echo "sbom-source-sha256=$sbom" >> "$GITHUB_OUTPUT"`)
	contains(t, build, "go-version-file: go.mod")
	toolchain := regexp.MustCompile(`(?m)^toolchain go(\S+)$`).FindStringSubmatch(string(get(t, "../../go.mod")))
	images := regexp.MustCompile(`(?m)^FROM .*\bgolang:([0-9.]+)-alpine@sha256:`).FindAllStringSubmatch(string(get(t, "../../Dockerfile")), -1)
	if len(toolchain) != 2 || len(images) != 1 || images[0][1] != toolchain[1] {
		t.Fatal("binary/image toolchains diverged")
	}
}
func TestPromotionAndReleasePageWorkflow(t *testing.T) {
	release := jobs(t, "release")
	publish, page := release["publish"], release["release-page"]
	contains(t, publish, "needs: [version, evidence]", "environment: release", "SUMS_SHA256: ${{ needs.evidence.outputs.sums-sha256 }}", "final-sums-sha256: ${{ steps.assets.outputs.sums-sha256 }}", "record-sha256: ${{ steps.stated.outputs.record-sha256 }}")
	if strings.Count(publish, "run-id: ${{ needs.evidence.outputs.run-id }}") != 1 || strings.Contains(publish, "go build") {
		t.Fatal("artifact provenance or unexpected rebuild")
	}
	steps := strings.Split(publish, "\n      - ")[1:]
	final := step(t, steps, "release-assets finalize")
	push := step(t, steps, "Push the scanned index")
	chart := step(t, steps, "scripts/publish-release-chart.sh")
	sign := step(t, steps, "scripts/sign-release-assets.sh keyless")
	attest := step(t, steps, "subject-checksums:")
	record := step(t, steps, "release-assets record")
	upload := step(t, steps, "name: release-assets")
	if !(final < push && push < sign && sign < chart && chart < attest && attest < record && record < upload) {
		t.Fatal("release steps reordered")
	}
	contains(t, steps[final], `--sums-sha256 "$SUMS_SHA256"`, `--sbom "$RUNNER_TEMP/evidence/sbom-source.cdx.json" --sbom-sha256 "$SBOM_SHA256"`, "SBOM_SHA256: ${{ needs.evidence.outputs.sbom-source-sha256 }}")
	for _, i := range []int{sign, attest} {
		contains(t, steps[i], "if: steps.signing.outputs.sign == 'true'")
	}
	contains(t, steps[sign], "CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}", `scripts/sign-release-assets.sh keyless "$RUNNER_TEMP/assets" "$VERSION" "$FINAL_SUMS_SHA256"`, "FINAL_SUMS_SHA256: ${{ steps.assets.outputs.sums-sha256 }}")
	contains(t, steps[attest], "actions/attest-build-provenance@", "subject-checksums: ${{ runner.temp }}/assets/SHA256SUMS")
	contains(t, steps[record], `--sums-sha256 "$FINAL_SUMS_SHA256" > "$RUNNER_TEMP/assets.json"`, "FINAL_SUMS_SHA256: ${{ steps.assets.outputs.sums-sha256 }}")
	before, _, _ := strings.Cut(steps[record], "run:")
	if strings.Contains(before, "if:") {
		t.Fatal("conditional release record")
	}
	stated := step(t, steps, "id: stated")
	if stated != len(steps)-3 {
		t.Fatal("record digest not taken last")
	}
	for i, s := range steps {
		if i != stated && strings.Contains(s, "record/release.json") && !strings.Contains(s, "upload-artifact") && i >= stated {
			t.Fatal("changed stated record")
		}
	}
	contains(t, steps[stated], `sha256sum < "$RUNNER_TEMP/record/release.json"`)
	contains(t, steps[len(steps)-2], "name: release-assets")
	contains(t, steps[len(steps)-1], "name: release-record")
	files := number(t, `retention-days: (\d+)`, steps[len(steps)-2])
	recordDays := number(t, `retention-days: (\d+)`, steps[len(steps)-1])
	if files < 90 || recordDays != files {
		t.Fatal("release artifacts expire too early")
	}
	for name, job := range release {
		if strings.Contains(job, "contents: write") != (name == "release-page") {
			t.Fatal("unexpected release write permission", name)
		}
	}
	contains(t, page, "needs: [version, publish]", "pattern: '{release-assets,release-record}'", `--assets "$RUNNER_TEMP/published/release-assets"`, "RECORD_SHA256: ${{ needs.publish.outputs.record-sha256 }}", "FINAL_SUMS_SHA256: ${{ needs.publish.outputs.final-sums-sha256 }}", "VERSION: ${{ needs.version.outputs.version }}", `--record "$RUNNER_TEMP/published/release-record/release.json" --record-sha256 "$RECORD_SHA256"`)
	verify := strings.Index(page, "release-assets verify --assets \"$RUNNER_TEMP/published/release-assets\" --version \"$VERSION\" \\\n            --sums-sha256 \"$FINAL_SUMS_SHA256\" --final")
	create := strings.Index(page, "go run ./scripts/github-release create")
	if verify < 0 || create < 0 || verify >= create {
		t.Fatal("release page uses unverified assets")
	}
	if number(t, `timeout-minutes: (\d+)`, page)*60 <= 120+number(t, `const uploadTimeoutSeconds = (\d+)`, string(get(t, "../../scripts/github-release/publish.go"))) {
		t.Fatal("runner may interrupt release upload")
	}
	// The new native commands run only after the pinned Go setup in each job.
	for _, job := range []string{publish, page} {
		seq := strings.Split(job, "\n      - ")
		where := step(t, seq, "actions/setup-go@")
		if !slices.ContainsFunc(seq[where+1:], func(s string) bool { return strings.Contains(s, "go run ./scripts/release-assets") }) {
			t.Fatal("missing pinned Go before asset verifier")
		}
	}
}
