package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureGuide = "# Guide\n\n1. **Rule.** Mutable shared state has an owner and a bound.\n"

type treeCase struct {
	files             map[string]string
	git, missingGuide bool
	guide             string
	want              []string
}

func TestPublicTreeContracts(t *testing.T) {
	for name, cases := range map[string][]treeCase{
		"compound_template_extension": {
			{files: map[string]string{"docs/file.md": "See scripts/release-assets/README.txt.tmpl.", "scripts/release-assets/README.txt.tmpl": "release template"}},
			{files: map[string]string{"docs/file.md": "See scripts/release-assets/README.txt.tmpl.", "scripts/release-assets/README.txt": "different file"}, want: []string{"docs/file.md:1: missing-path scripts/release-assets/README.txt.tmpl"}},
		},
		"unicode_words_and_spaces": {
			{files: map[string]string{"a.go": "\u00a0// \"Não deixe isso para depois, faça agora\"\n"}, want: []string{"a.go:1: portuguese-quote"}},
			{files: map[string]string{"a.go": "// An internal slice remains.\n// See the inventory slice.\n"}, want: []string{"a.go:1: process-word", "a.go:2: process-word"}},
			{files: map[string]string{"a.go": "// See ADR １２３\n// fixed in r９４２\n"}, want: []string{"a.go:1: adr-ref", "a.go:2: process-word"}},
			{files: map[string]string{"a.go": "// fixed in ér942\n// used a écoordinator; the coordinatoré ran\n"}},
		},
		"required_guides_are_text": {
			{files: map[string]string{"skills/example/SKILL.md/child": "directory"}, want: []string{"skills/example/SKILL.md: skill guide must be UTF-8 text"}},
			{files: map[string]string{"sub/AGENTS.md": "x\x00y"}, want: []string{"sub/AGENTS.md: contributor guide must be UTF-8 text"}},
			{files: map[string]string{"sub/AGENTS.md": "x\xffy"}, want: []string{"sub/AGENTS.md: contributor guide must be UTF-8 text"}},
			{files: map[string]string{"skills/example/SKILL.md": "x\xffy"}, want: []string{"skills/example/SKILL.md: skill guide must be UTF-8 text"}},
		},
		"public_tree_lints_area_guides": {
			{files: map[string]string{"AGENTS.md": "# Guide\n\n1. **Rule.** Mutable shared state has an owner and a bound.\n\nSee [x](./internal/x/AGENTS.md).\n", "internal/x/AGENTS.md": "# Area\n\nRules for this area.\nOpen one lane at a time.\n"}, want: []string{"internal/x/AGENTS.md:4: process-word", "internal/x/AGENTS.md:4: agents-process 'lane'"}},
		},
		"public_tree_requires_a_link": {
			{files: map[string]string{"internal/x/AGENTS.md": "# Area\n\nRules for this area.\n"}, want: []string{"internal/x/AGENTS.md: unlinked-guide (not linked from AGENTS.md)"}},
			{files: map[string]string{"AGENTS.md": "# Guide\n\n1. **Rule.** Mutable shared state has an owner and a bound.\n\nSee [x](internal/x/AGENTS.md).\n", "internal/x/AGENTS.md": "# Area\n\nRules for this area.\n"}},
		},
		"absent_path_that_is_not_ignored_fails": {
			{files: map[string]string{".gitignore": "web/report.json\n", "README.md": "See web/other.json.\n"}, git: true, want: []string{"README.md:1: missing-path web/other.json"}},
		},
		"ignored_build_output_passes": {
			{files: map[string]string{".gitignore": "web/report.json\n", "README.md": "The build writes web/report.json.\n"}, git: true},
		},
		"engineering_rules_pass": {
			{guide: "# Guide\n\n1. **Rule.** Mutable shared state has an owner and a bound.\nFailure helpers need a contextual failure owner.\n"},
			{guide: "Test pointer/map/slice mutation.\n"},
		},
		"process_and_portuguese_fail": {
			{guide: "Rule (owner, 2001-01-01).\n", want: []string{"AGENTS.md:1: agents-process '(owner'"}},
			{guide: "Open one lane at a time.\n", want: []string{"AGENTS.md:1: agents-process 'lane'"}},
			{guide: "See T900.\n", want: []string{"AGENTS.md:1: agents-process 'T900'"}},
			{guide: "Update the checkpoint.\n", want: []string{"AGENTS.md:1: agents-process 'checkpoint'"}},
			{guide: "Delegate to Cur" + "sor.\n", want: []string{"AGENTS.md:1: agents-process 'Cur" + "sor'"}},
			{guide: "the owner decided\n", want: []string{"AGENTS.md:1: agents-process 'the owner'"}},
			{guide: "Não deixe dead code.\n", want: []string{"AGENTS.md:1: agents-portuguese"}},
			{guide: "See t204_fix.\n", want: []string{"AGENTS.md:1: agents-process 't204'"}},
			{guide: "Run an independent review.\n", want: []string{"AGENTS.md:1: agents-process 'independent review'"}},
			{guide: "Internal implementation slices are exempt.\n", want: []string{"AGENTS.md:1: agents-process 'implementation slices'"}},
			{guide: "Reuse accepted child evidence.\n", want: []string{"AGENTS.md:1: agents-process 'accepted child evidence'"}},
			{guide: "Branch integration comes last.\n", want: []string{"AGENTS.md:1: agents-process 'Branch integration'"}},
			{guide: "Add a design record.\n", want: []string{"AGENTS.md:1: agents-process 'design record'"}},
			{guide: "Record it in the task details.\n", want: []string{"AGENTS.md:1: agents-process 'task details'"}},
			{guide: "Evidence r90.\n", want: []string{"AGENTS.md:1: agents-process 'r90'"}},
			{guide: "For reference-image inspections, use the script.\n", want: []string{"AGENTS.md:1: agents-process 'reference-image'"}},
			{guide: "Inspect the pinned reference container first.\n", want: []string{"AGENTS.md:1: agents-process 'Inspect the pinned reference'"}},
		},
		"allow_list": {
			{files: map[string]string{"a.go": "// skip docs/" + "internal/notes.md\n", "scripts/public-tree-allowed.txt": "a.go internal-records\na.go missing-path\n"}},
			{files: map[string]string{"a.go": "// skip docs/" + "internal/notes.md\n", "scripts/public-tree-allowed.txt": "a.go dangling-link\n"}, want: []string{"a.go:1: internal-records", "a.go:1: missing-path docs/" + "internal/notes.md"}},
		},
		"clean_tree_passes": {
			{files: map[string]string{"README.md": "See [the guide](AGENTS.md#guide) and [docs](https://m7gtw.com/docs/).\n", "a.go": "var q = \"O que é uma API? Implemente uma função\"\n"}},
		},
		"each_rule_fires": {
			{files: map[string]string{"a.go": "// see docs/" + "internal/notes.md\n"}, want: []string{"a.go:1: internal-records", "a.go:1: missing-path docs/" + "internal/notes.md"}},
			{files: map[string]string{"a.yml": "# private-only" + ":" + "begin\n"}, want: []string{"a.yml:1: private-marker"}},
			{files: map[string]string{"a.go": "// owner: \"Não deixe isso para depois, faça agora\"\n"}, want: []string{"a.go:1: portuguese-quote"}},
			{files: map[string]string{"README.md": "[gone](docs/missing.md)\n"}, want: []string{"README.md:1: dangling-link docs/missing.md", "README.md:1: missing-path docs/missing.md"}},
			{files: map[string]string{"a.go": "package a\n\nvar d = \"bounded (T900.001)\"\n", "b.yaml": "x: 1 # T900.001\n", "c.json": "{\"description\": \"T900.001: x\"}\n"}, want: []string{"a.go:3: task-id", "b.yaml:1: task-id", "c.json:1: task-id"}},
			{files: map[string]string{"a.go": "// see ADR 0900\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// decided (owner, 2026-11-28)\n", "b.go": "// the integrator merges\n", "c.go": "// each lane runs\n"}, want: []string{"a.go:1: process-word", "b.go:1: process-word", "c.go:1: process-word"}},
			{files: map[string]string{"a.go": "// see docs/gone.md\n"}, want: []string{"a.go:1: missing-path docs/gone.md"}},
			{files: map[string]string{"CHANGELOG.md": "# Changelog\n\n- measured on a Mac mini, US$0.40\n"}, want: []string{"CHANGELOG.md:3: public-history", "CHANGELOG.md:3: machine-name"}},
		},
		"missing_guide_fails": {
			{missingGuide: true, want: []string{"AGENTS.md: missing (the public contributor guide)"}},
		},
		"portuguese_in_product_data_is_not_a_quote": {
			{files: map[string]string{"d.json": "{\"prompt\": \"Quais são as bases legais para tratar dados?\"}\n"}},
		},
		"clean_and_allowed_pass": {
			{files: map[string]string{"a.go": "// see AGENTS.md; a key's owner team\nvar t = \"Tenant\"\n", "a_test.go": "// fixture internal/a.go\n", "d.json": "{\"task\": \"T009.001\"}\n", "scripts/public-tree-allowed.txt": "d.json task-id\n*package-lock.json task-id\n", "web/package-lock.json": "{\"integrity\": \"sha512-abcT754+x\"}\n"}},
		},
		"design_and_item_references_fire": {
			{files: map[string]string{"a.go": "// (LF-0293, DD-0029)\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// OP-0211: x\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// see docs/" + "adr/0001-x.md\n"}, want: []string{"a.go:1: adr-ref", "a.go:1: missing-path docs/" + "adr/0001-x.md"}},
			{files: map[string]string{"a.go": "// the approved design's §3.1\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Experiments as traces (S9 of the design)\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Route experiments (S12): x\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// helper calls (S3b)\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// the first S6.1 delivery\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// L11: a failed check\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// C2/D4: a refusal\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// session card (L14-L18)\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "test(\"L6 L5: headers\")\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Review v6b item 6: a key whose first block\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Review v6b items 1-3: what\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Review D2: the mask\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// Review v6 D1 and D2: a provider\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// guess it (reviews D1-D3).\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// (docs/security.md, review v6\n"}, want: []string{"a.go:1: adr-ref", "a.go:1: missing-path docs/security.md"}},
			{files: map[string]string{"a.go": "// rather than both cut (review L5).\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// span and the request, review H2): once\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// never picked: review M6, M7).\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// W1/W2/D6 for evaluation runs\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// W4/W1 (live evaluation): x\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// restarted. C3: the token source\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// span attributes and events (G8): a trace\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// reasoning are content, design C4) into x\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// The judge run of this result: filled (S3).\n"}, want: []string{"a.go:1: adr-ref"}},
			{files: map[string]string{"a.go": "// What it sends (implementations.md C.1)\n"}, want: []string{"a.go:1: adr-ref"}},
		},
		"empty_sections_fire": {
			{files: map[string]string{"a.md": "# A\n\n## B\n\n## C\n\nText.\n"}, want: []string{"a.md:3: empty-section"}},
			{files: map[string]string{"a.md": "# A\n\nText.\n\n## B\n"}, want: []string{"a.md:5: empty-section"}},
			{files: map[string]string{"a.md": "# A\n\n## B\n\n### B1\n\nText.\n\n```\n# not a heading\n```\n"}},
		},
		"every_task_id_form_fires": {
			{files: map[string]string{"a.go": "x := T900\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "// t901_fix\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "t.Setenv(\"T902_STARTUP_DB\", \"x\")\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "func TestT903Budget(\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "id := t904Upstream\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "key: &t905id001\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "x = 'pre_t906_block'\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "\"T907.001\"\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "T908001_LOAD=1\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "name := \"t909-acme\"\n"}, want: []string{"a.go:1: task-id"}},
			{files: map[string]string{"a.go": "see F-T900-01\n"}, want: []string{"a.go:1: task-id"}},
		},
		"every_text_file_is_read": {
			{files: map[string]string{"a.jsonl": "x T900.001\n"}, want: []string{"a.jsonl:1: task-id"}},
			{files: map[string]string{"b.xml": "x T900.001\n"}, want: []string{"b.xml:1: task-id"}},
			{files: map[string]string{"c.sse": "x T900.001\n"}, want: []string{"c.sse:1: task-id"}},
			{files: map[string]string{"d.lock": "x T900.001\n"}, want: []string{"d.lock:1: task-id"}},
			{files: map[string]string{"e.hcl": "x T900.001\n"}, want: []string{"e.hcl:1: task-id"}},
			{files: map[string]string{"Makefile.inc": "x T900.001\n"}, want: []string{"Makefile.inc:1: task-id"}},
			{files: map[string]string{"f": "x T900.001\n"}, want: []string{"f:1: task-id"}},
			{files: map[string]string{"g.txt": "\x63\x61\x66\xe9\x20\x54\x39\x30\x30\x2e\x30\x30\x31\x0a"}, want: []string{"g.txt:1: task-id"}},
			{files: map[string]string{"h.bin": "\u0000\u0001T900.001"}},
			{files: map[string]string{"big.txt": strings.Repeat(strings.Repeat("x", 99)+"\n", 95<<10) + "T" + "902\n"}, want: []string{"big.txt:97281: task-id"}},
		},
		"file_names_fire": {
			{files: map[string]string{"internal/a/t900_fix_test.go": "package a\n"}, want: []string{"internal/a/t900_fix_test.go: task-id (file name)"}},
			{files: map[string]string{"web/tests/playground-t901.test.mjs": "package a\n"}, want: []string{"web/tests/playground-t901.test.mjs: task-id (file name)"}},
			{files: map[string]string{"internal/a/quota_review_test.go": "package a\n"}, want: []string{"internal/a/quota_review_test.go: process-name (file name)"}},
			{files: map[string]string{"internal/a/catalog_independent_review_test.go": "package a\n"}, want: []string{"internal/a/catalog_independent_review_test.go: process-name (file name)"}},
			{files: map[string]string{"web/tests/hubIndependentReview.test.mjs": "package a\n"}, want: []string{"web/tests/hubIndependentReview.test.mjs: process-name (file name)"}},
			{files: map[string]string{"web/tests/a.review.test.mjs": "package a\n"}, want: []string{"web/tests/a.review.test.mjs: process-name (file name)"}},
			{files: map[string]string{"internal/a/span_confront_test.go": "package a\n"}, want: []string{"internal/a/span_confront_test.go: process-name (file name)"}},
			{files: map[string]string{"internal/a/s90_open_test.go": "package a\n"}, want: []string{"internal/a/s90_open_test.go: process-name (file name)"}},
			{files: map[string]string{"web/src/s91.ts": "package a\n"}, want: []string{"web/src/s91.ts: process-name (file name)"}},
			{files: map[string]string{"web/tests/browser/r90-ui.spec.mjs": "package a\n"}, want: []string{"web/tests/browser/r90-ui.spec.mjs: process-name (file name)"}},
			{files: map[string]string{"internal/a/quota_r91_test.go": "package a\n"}, want: []string{"internal/a/quota_r91_test.go: process-name (file name)"}},
			{files: map[string]string{"ee/evals/review_test.go": "package evals\n", "internal/a/catalog_review.go": "package a\n", "scripts/public-tree-allowed.txt": "internal/a/catalog_review.go process-name\n", "web/src/Review.tsx": "export {}\n"}},
		},
		"machine_names_and_local_stamps_fire": {
			{files: map[string]string{"a.md": "On an Apple M4 Pro CPU it took 3 s.\n"}, want: []string{"a.md:1: machine-name"}},
			{files: map[string]string{"a.md": "**Last updated:** 2026-12-04T20:54:02-03:00 (UTC-3)\n"}, want: []string{"a.md:1: local-time"}},
			{files: map[string]string{"a.go": "Read = \"2026-11-29T00:00:00-03:00\"\n"}, want: []string{"a.go:1: local-time"}},
			{files: map[string]string{"a.go": "at := \"2026-11-25T08:00-03:00\"\n"}, want: []string{"a.go:1: local-time"}},
			{files: map[string]string{"a.go": "var z = time.FixedZone(\"BRT\", -3*60*60)\n"}, want: []string{"a.go:1: local-time"}},
			{files: map[string]string{"a.go": "loc := time.FixedZone(\"x\", -3 * 3600)\n"}, want: []string{"a.go:1: local-time"}},
			{files: map[string]string{"a.go": "time.FixedZone(\"offset\", -10800)\n"}, want: []string{"a.go:1: local-time"}},
			{files: map[string]string{"a.go": "// brt is a wall-clock time in Brasilia (UTC-3).\n"}},
			{files: map[string]string{"a.go": "at := \"2026-11-25T08:00:00+05:30\"\n"}},
			{files: map[string]string{"a.go": "z := time.FixedZone(\"west\", -5*3600)\n"}},
			{files: map[string]string{"a.go": "d := \"2026-11-29T03:00:00Z\"\n"}},
		},
		"owner_and_process_forms_fire": {
			{files: map[string]string{"a.go": "// off by default (owner; 2026-11-28): x\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// The owner's decision: x\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// (owner rule, 2026-11-22: IDs)\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// in the owner's run\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// from the owner's key file\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// the owner moved it\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// (owner policy of 2026-11-01)\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// S3b, the owner's three decisions\n"}, want: []string{"a.go:1: adr-ref", "a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// Review round: x\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// Second review round: x\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// Review fixes: x\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// (independent review D1-D3)\n"}, want: []string{"a.go:1: adr-ref", "a.go:1: process-word"}},
			{files: map[string]string{"a.go": "test(\"independent quota review x\")\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// the references were confronted\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// a confrontation found\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// internal slices\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// branch integration\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// accepted child evidence\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// all general task regressions\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "test(\"independent r91 curl\")\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// fixed in r942, see GHSA-2xp8-p559-x942\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// the owner's organization returned no records yet\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// on the owner's machine\n"}, want: []string{"a.go:1: process-word"}},
			{files: map[string]string{"a.go": "// the older spellings other gateways' code shows\n"}, want: []string{"a.go:1: process-word"}},
		},
		"private_paths_are_refused": {
			{files: map[string]string{"docs/" + "internal/notes.txt": "x\n"}, want: []string{"docs/" + "internal/notes.txt: private-path (file name)"}},
			{files: map[string]string{"docs/" + "adr/0900-x.md": "x\n"}, want: []string{"docs/" + "adr/0900-x.md: private-path (file name)"}},
			{files: map[string]string{"docs/" + "evidence/run.json": "x\n"}, want: []string{"docs/" + "evidence/run.json: private-path (file name)"}},
			{files: map[string]string{"tas" + "ks.md": "x\n"}, want: []string{"tas" + "ks.md: private-path (file name)"}},
			{files: map[string]string{"docs/task-" + "details.md": "x\n"}, want: []string{"docs/task-" + "details.md: private-path (file name)"}},
			{files: map[string]string{"OPERA" + "TIONS.md": "x\n"}, want: []string{"OPERA" + "TIONS.md: private-path (file name)"}},
			{files: map[string]string{"docs/offline-bundle.md": "# Offline\n\nSteps.\n", "web/src/tasks.ts": "x\n"}},
		},
		"product_words_pass": {
			{files: map[string]string{"a.go": "CREATE INDEX x ON t(owner,updated_at DESC);\n"}},
			{files: map[string]string{"a.go": "func f() (owner, stored string, ok bool)\n"}},
			{files: map[string]string{"a.go": "// One owner's rules are capped\n"}},
			{files: map[string]string{"a.go": "// object storage (S3, GCS, Azure)\n"}},
			{files: map[string]string{"a.go": "// Bedrock (S3, with the role)\n"}},
			{files: map[string]string{"a.go": "// Amazon S3: path-style object\n"}},
			{files: map[string]string{"a.go": "// S5 Nano has no variant\n"}},
			{files: map[string]string{"a.go": "// V1: the first metadata version\n"}},
			{files: map[string]string{"a.go": "\"the second review of an item\"\n"}},
			{files: map[string]string{"a.go": "// First review: no approved snapshot\n"}},
			{files: map[string]string{"a.go": "// a reviewer's own list\n"}},
			{files: map[string]string{"a.go": "return \"an optional owner policy\"\n"}},
			{files: map[string]string{"a.go": "// Human review v2: a queue takes traces\n"}},
			{files: map[string]string{"a.go": "// with review v2 off for the team\n"}},
			{files: map[string]string{"a.go": "// Released V1/V2/V3 projections\n"}},
			{files: map[string]string{"a.go": "// catalogs (V10/V11 are frozen bytes)\n"}},
			{files: map[string]string{"a.go": "// HTTP/2 and H2/H3 (H2) listeners\n"}},
			{files: map[string]string{"a.go": "// latency (P99) of the call\n"}},
			{files: map[string]string{"a.go": "// archive to object storage (S3)\n"}},
			{files: map[string]string{"a.go": "// the owner's own view of the library\n"}},
			{files: map[string]string{"a.go": "// a disabled owner's credential is never used\n"}},
			{files: map[string]string{"a.go": "// the key owner's organization id\n"}},
		},
		"task_id_lookalikes_pass": {
			{files: map[string]string{"a.go": "c.DefaultDraft(jsonschema.Draft2020)\n"}},
			{files: map[string]string{"a.go": "x := \"20261125T120000Z\"\n"}},
			{files: map[string]string{"a.go": "m := \"t3.medium\"\n"}},
			{files: map[string]string{"a.go": "tls.VersionTLS12\n"}},
			{files: map[string]string{"a.go": "gpu := \"T4\"\n"}},
			{files: map[string]string{"a.go": "// GHSA-2xp8-p559-r942 is accepted\n"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				var got []string
				if tc.guide != "" {
					var state check
					state.guide("AGENTS.md", tc.guide)
					got = state.issues
				} else {
					dir := t.TempDir()
					if !tc.missingGuide {
						if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(fixtureGuide), 0600); err != nil {
							t.Fatal(err)
						}
					}
					for name, body := range tc.files {
						file := filepath.Join(dir, name)
						if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(file, []byte(body), 0600); err != nil {
							t.Fatal(err)
						}
					}
					if tc.git {
						for _, args := range [][]string{{"init", "-q"}, {"add", "--all"}} {
							cmd := exec.Command("git", args...) // #nosec G204 -- fixed Git calls with an isolated environment in a temporary tree.
							cmd.Dir = dir
							cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
							if data, err := cmd.CombinedOutput(); err != nil {
								t.Fatal(err, string(data))
							}
						}
					}
					var out, diag bytes.Buffer
					status := run([]string{"--root", dir}, &out, &diag)
					if (status != 0) != (len(tc.want) > 0) {
						t.Fatal(tc.files, status, diag.String())
					}
					for line := range strings.SplitSeq(strings.TrimSuffix(diag.String(), "\n"), "\n") {
						if line != "" && !strings.HasPrefix(line, "public tree:") {
							got = append(got, line)
						}
					}
				}
				slices.Sort(got)
				slices.Sort(tc.want)
				if !slices.Equal(got, tc.want) {
					t.Errorf("got %q; want %q", got, tc.want)
				}
			}
		})
	}
}
