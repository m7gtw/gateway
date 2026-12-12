package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestImageSigningWorkflow(t *testing.T) {
	text := string(get(t, "../../.github/workflows/release.yml"))
	contains(t, text, "permissions: {}")
	if strings.Contains(text, "write-all") {
		t.Fatal("overbroad permissions")
	}
	release := jobs(t, "release")
	for name, job := range release {
		for _, permission := range []string{"id-token: write", "attestations: write"} {
			if strings.Contains(job, permission) != (name == "publish") {
				t.Fatal(name, permission)
			}
		}
	}
	contains(t, release["publish"], "INDEX_DIGEST: ${{ needs.evidence.outputs.index-digest }}")
	steps := strings.Split(release["publish"], "\n      - ")[1:]
	gate := step(t, steps, "id: signing")
	push := step(t, steps, "Push the scanned index")
	record := step(t, steps, "name: Record the published digest")
	if gate >= push || record-push != 8 {
		t.Fatal(gate, push, record)
	}
	contains(t, steps[gate], `[ "$EVENT_VISIBILITY" = public ] && [ "$live" = public ]`)
	step(t, steps[:push], "pattern: release-scan-*")
	for _, s := range steps[:push+1] {
		if _, run, ok := strings.Cut(s, "run:"); ok && strings.Contains(run, "cosign") {
			t.Fatal("unswitched cosign command")
		}
	}
	gated := steps[push+1 : record]
	seen := map[string]bool{}
	retry := regexp.MustCompile(`if: steps\.(image-provenance-[12])\.outcome == 'failure'`)
	for _, s := range gated {
		if m := retry.FindStringSubmatch(s); m != nil {
			if !seen[m[1]] {
				t.Fatal("retry without gated prerequisite", m[1])
			}
		} else {
			contains(t, s, "if: steps.signing.outputs.sign == 'true'")
		}
		if strings.HasPrefix(s, "id: ") {
			id, _, _ := strings.Cut(s[4:], "\n")
			seen[id] = true
		}
	}
	contains(t, gated[2], "continue-on-error: true")
	if strings.Contains(gated[len(gated)-1], "continue-on-error") {
		t.Fatal("unbounded image provenance failure")
	}
	sign := gated[step(t, gated, "scripts/sign-release-image.sh")]
	step(t, gated, "actions/attest-build-provenance@")
	contains(t, sign, "CERTIFICATE_IDENTITY: ${{ github.server_url }}/${{ github.workflow_ref }}")
	ci := jobs(t, "ci")
	scan := ci["release-scan"]
	contains(t, scan, `image_sbom=$(sha256sum < "$RUNNER_TEMP/evidence/sbom-$ARCHIVE.cdx.json" | cut -d' ' -f1)`, `echo "sbom-$ARCHIVE-sha256=$image_sbom" >> "$GITHUB_OUTPUT"`)
	for _, a := range []string{"amd64", "arm64"} {
		key := "sbom-linux-" + a + "-sha256"
		prefix := "SBOM_" + strings.ToUpper(a) + "_SHA256: ${{ "
		contains(t, scan, key+": ${{ steps.scan.outputs."+key+" }}")
		contains(t, sign, prefix+"needs.evidence.outputs."+key+" }}")
		contains(t, ci["release-build"], prefix+"needs.release-scan.outputs."+key+" }}")
	}
}
