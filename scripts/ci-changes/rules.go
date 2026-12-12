package main

// Patterns are matched in order. A single star stays in one directory.
var rules = []rule{
	// Shared inputs: a change here can break anything.
	{"release/next-version", all},
	{"go.mod", all},
	{"go.sum", all},
	{"**/package-lock.json", all},
	{"scripts/*.lock", all},
	{"scripts/*.lock.json", all},
	{".github/readme/**", 0},
	{".github/**", all},
	// Guides: only the always-run checks read them.
	{"**/AGENTS.md", 0},
	{"AGENTS.md", 0},
	{"skills/**", 0},
	{"README.md", areaGo},
	{"CODE_OF_CONDUCT.md", 0},
	{"CLA.md", 0},
	{"SECURITY.md", 0},
	{"RELEASED.md", areaGo},
	{"CHANGELOG.md", areaGo | areaSite},
	{"LICENSE", areaBuild},
	// The console. Its Go package files are Go; the site's specs run against
	// the built site; the m7 engine and the layout audit serve both suites.
	{"web/*.go", areaGo | areaBuild},
	{"web/tests/docs-site/**", areaSite},
	{"web/playwright.docs.config.mjs", areaSite},
	{"web/tests/browser/audited.mjs", areaConsole | areaSite},
	{"web/tests/browser/layout-probe.mjs", areaConsole | areaSite},
	{"web/scripts/check-browser.mjs", areaConsole | areaSite},
	{"web/src/m7/**", areaConsole | areaSite | areaBuild},
	{"web/tests/**", areaConsole},
	{"web/**", areaConsole | areaBuild},
	{"design-tokens/**", areaConsole | areaSite | areaBuild},
	// The Go product and what its tests and its build read.
	{"internal/**", areaGo | areaBuild},
	{"cmd/**", areaGo | areaBuild},
	{"ee/**", areaGo | areaBuild},
	{"extensions/**", areaGo | areaBuild},
	{"config/**", areaGo | areaBuild},
	{"api/**", areaGo | areaBuild | areaSite},
	// The clients' own tests always run (unit); the official SDKs run against
	// a gateway in the guards.
	{"clients/**", areaGo},
	// Documentation and the site.
	{"docs/performance/guardrail-latency.md", areaSite},
	{"docs/performance/judge-guardrails.md", areaSite},
	{"docs/performance/trajectory-routing.md", areaSite},
	{"docs/**", areaGo | areaSite},
	{"docs-site/**", areaSite},
	{"site/**", areaSite},
	{"scripts/build-site.sh", areaSite},
	{"scripts/build-hosted-docs.sh", areaSite},
	// Deployment files: the dynamic scan and the packages read them.
	{"deploy/terraform/local/**", areaGo | areaSite},
	{"deploy/**", areaGo | areaBuild},
	{".do/**", areaGo | areaBuild},
	{"kustomization.yaml", areaGo | areaBuild},
	{"Dockerfile", areaBuild},
	{".dockerignore", areaBuild},
	{"release/notes/**", 0},
	{"release/**", areaBuild},
	// The scanners' exceptions: the scanners always run.
	{".compose-exceptions.yaml", 0},
	{".gitleaks.toml", 0},
	{".semgrepignore", 0},
	{".semgrep-exceptions.yaml", 0},
	{".npm-audit-exceptions.yaml", 0},
	{".trivyignore.yaml", 0},
	{".zizmor-exceptions.yaml", 0},
	// A script's own test always runs (unit); the scripts themselves drive
	// the jobs, so any other change under scripts/ selects everything.
	{"scripts/test_*.py", 0},
	{"scripts/**", all},
}
