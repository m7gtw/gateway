package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reportName = "AI Gateway"
const short = "ai" + "gw"
const long = "ai" + "-gateway"
const under = "ai" + "_gateway"

func inspect(t *testing.T, files map[string]string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	for file, text := range files {
		path := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	code := run([]string{"--root", dir}, &out, &out)
	return code, out.String()
}

func TestSpellingsAndLocations(t *testing.T) {
	for _, sample := range []string{reportName, "Gateway Console", "Ai Gateway", "AI GATEWAY", "AI\nGateway", "AI\n// Gateway", "AI  Gateway", "AI\u00a0Gateway"} {
		for _, path := range []string{"README.md", "web/index.html", "web/src/x.tsx", "cmd/gateway/main.go", "deploy/helm/gateway/Chart.yaml", "docs/quickstart.md"} {
			code, log := inspect(t, map[string]string{path: "# m7gtw\n\nWelcome to " + sample + ".\n"})
			if code != 1 || !strings.Contains(log, path+":3:") || !strings.Contains(log, "1 occurrence(s)") {
				t.Fatal(sample, log)
			}
		}
	}
	for _, text := range []string{"m7gtw is an AI gateway. AI gateways exist.", "AI Gatewayβ", "m7gtw Console"} {
		if code, log := inspect(t, map[string]string{"README.md": text}); code != 0 {
			t.Fatal(log)
		}
	}
}

func TestReleasedSectionsAndOtherProducts(t *testing.T) {
	for _, name := range []string{"CHANGELOG.md", "RELEASED.md"} {
		prefix := "# Releases\n\n## [Unreleased]\n\n"
		heading := "## [0.0.1] - 2026-01-01\n\n"
		for _, tc := range []struct {
			text string
			code int
		}{
			{prefix + heading + "- " + reportName + " starts.", 0},
			{prefix + "- " + reportName + " now.\n" + heading, 1},
			{prefix + heading + "### " + reportName + " 1.0\n", 1},
			{prefix + heading + "- " + long + ":1\n", 1},
		} {
			if code, log := inspect(t, map[string]string{name: tc.text}); code != tc.code {
				t.Fatal(log)
			}
		}
	}
	for _, entry := range counts {
		permitted := "| Example " + reportName + " |\n"
		exact := strings.Repeat(permitted, entry.number)
		for _, tc := range []struct {
			text string
			code int
		}{
			{exact, 0}, {exact + permitted, 1}, {strings.Repeat(permitted, entry.number-1), 1},
			{exact + reportName + " served requests.\n", 1}, {exact + "The " + reportName + " served requests.\n", 1}, {exact + "Why " + reportName + " is faster.\n", 1},
		} {
			if code, log := inspect(t, map[string]string{entry.path: tc.text}); code != tc.code {
				t.Fatal(entry.path, log)
			}
		}
	}
	for _, file := range []string{"internal/config/other_presets.go", "docs/benchmarks/other.md", "docs/providers.md", "docs/benchmarks/kit/scripts/gen.py", "README.md"} {
		if code, log := inspect(t, map[string]string{file: "Example " + reportName}); code != 1 {
			t.Fatal(log)
		}
	}
	if code, log := inspect(t, map[string]string{"docs/benchmarks/kit/gateways/x/definition.json": reportName}); code != 0 {
		t.Fatal(log)
	}
}

func TestMachineForms(t *testing.T) {
	for _, s := range []string{
		short + ".list.v1", strings.ToUpper(short) + "_TOKEN", "ai" + "gtw", long, under + "_prompts", "3-" + "proxy", "P3" + "Proxy",
		"3-" + "Proxy", "P3-" + "proxy", strings.ToUpper(long), strings.ToUpper(under) + "_URL", "ai" + "-gw", "AI" + "_GW_URL",
		"aİ" + "Gw", "AI" + "_GATEWAY_API_KEY2",
	} {
		if code, log := inspect(t, map[string]string{"internal/x.go": s}); code != 1 || !strings.Contains(log, "internal/x.go:1: earlier machine name") {
			t.Fatal(s, log)
		}
	}
	for _, s := range []string{
		"OPENAI" + "_GW_URL", "https://" + long + ".vercel.sh/v1", "https://" + long + ".helicone.ai",
		strings.ToUpper(under) + "_API_KEY", "preset vercel" + under, "Kai" + "-gw",
	} {
		if code, log := inspect(t, map[string]string{"internal/x.go": s}); code != 0 {
			t.Fatal(s, log)
		}
	}
}

func TestMachinePathsBinaryAndLargeInputs(t *testing.T) {
	for _, tc := range []struct{ path, text, diagnosis string }{
		{"deploy/" + long + "-x/file", "ok", "the path holds"},
		{"deploy/" + short + "/m.wasm", "\x00asm", "the path holds"},
		{"internal/x/testdata/m.wasm", "\x00asm\xff" + short + "\xfe", "binary file holds"},
		{"notes.txt", "caf\xe9 P3" + "PROXY", "binary file holds"},
		{"large.txt", strings.Repeat(strings.Repeat("x", 99)+"\n", 95<<10) + short, "earlier machine name"},
	} {
		if code, log := inspect(t, map[string]string{tc.path: tc.text}); code != 1 || !strings.Contains(log, tc.diagnosis) {
			t.Fatal(tc.path, log)
		}
	}
}

func TestLegacyAllowance(t *testing.T) {
	line := "\tlegacyChainDomain = \"" + short + ".\""
	for _, tc := range []struct {
		path, text string
		code       int
	}{
		{"internal/store/chain_domain.go", line, 0},
		{"internal/store/chain_domain_test.go", "if legacyChainDomain != \"" + short + ".\" || chainDomain != \"m7gtw.\" {", 0},
		{"internal/store/chain_domain.go", line + "\n// the " + short + " chain", 1},
		{"internal/store/audit_chain.go", line, 1},
	} {
		if code, log := inspect(t, map[string]string{tc.path: tc.text}); code != tc.code {
			t.Fatal(log)
		}
	}
}

func TestRepository(t *testing.T) {
	root, err := os.OpenRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var log bytes.Buffer
	if code, err := check(root, false, &log, &log); code != 0 || err != nil {
		t.Fatal(err, log.String())
	}
}

func TestOtherProductCannotDisappearInBinary(t *testing.T) {
	code, log := inspect(t, map[string]string{counts[0].path: "\xff"})
	if code != 1 || !strings.Contains(log, "0 occurrence(s) name another product") {
		t.Fatal(code, log)
	}
}
