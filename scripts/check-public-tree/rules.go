// These expressions are grouped by the finding the public tree gate reports.
package main

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	records = boundary(`docs/` + `internal` + "|" +
		`\btasks\.md\b` + "|" +
		`task-(?:details|history)\.md` + "|" +
		`OPERATIONS\.md` + "|" +
		`docs/` + `delivery\.md` + "|" +
		`docs/` + `evidence\b`)
	marker         = regexp.MustCompile(`private-only:(?:begin|end)`)
	quoted         = regexp.MustCompile(`\"([^\"\n]{6,})\"|“([^”\n]{6,})”`)
	commentLine    = regexp.MustCompile(`^[[:space:]\pZ\x{85}\x1c-\x1f]*(?://|#|\*|/\*|<!--)|[[:space:]\pZ\x{85}\x1c-\x1f]//[[:space:]\pZ\x{85}\x1c-\x1f]`)
	objectLabel    = regexp.MustCompile(`\(S3\)`)
	storage        = boundary(`(?i)\b(?:aws|amazon|buckets?|objects?|storage|blobs?|gcs|azure|minio|r2|uploads?|bedrock|archives?|exports?)\b`)
	testFile       = regexp.MustCompile(`(?:_test\.go|(?:^|/)test_[^/]*\.py|\.test\.mjs|\.spec\.mjs)$|(?:^|/)(?:testdata|tests)/`)
	privateHistory = boundary(`(?i)US\$|\bmac ?mini\b|\bM[\p{Nd}] Pro\b|\bMacBook\b|\bhome-?lab\b`)
	machine        = boundary(`(?i)\bApple M[\p{Nd}]\b|\bM[\p{Nd}] (?:Pro|Max|Ultra)\b|\bmac ?mini\b|\bMacBook\b|\breference host\b`)
	localStamp     = boundary(`[\p{Nd}]{2}:[\p{Nd}]{2}[+-][\p{Nd}]{2}:[\p{Nd}]{2} \(UTC[+-][\p{Nd}]+\)` + "|" +
		`\*\*Last updated:\*\*` + "|" +
		`[+-]0[1-9]:00 \(UTC` + "|" +
		`[T ][\p{Nd}]{2}:[\p{Nd}]{2}(?::[\p{Nd}]{2})?(?:\.[\p{Nd}]+)?-03:?00\b` + "|" +
		`FixedZone\([^)]*-[[:space:]\pZ\x{85}\x1c-\x1f]*(?:3[[:space:]\pZ\x{85}\x1c-\x1f]*\*[[:space:]\pZ\x{85}\x1c-\x1f]*60[[:space:]\pZ\x{85}\x1c-\x1f]*\*[[:space:]\pZ\x{85}\x1c-\x1f]*60|3[[:space:]\pZ\x{85}\x1c-\x1f]*\*[[:space:]\pZ\x{85}\x1c-\x1f]*3600|10800)[[:space:]\pZ\x{85}\x1c-\x1f]*\)`)
	privatePath      = regexp.MustCompile(`(?:^|/)docs/(?:internal|adr|evidence|delivery\.md|task-(?:details|history)\.md)(?:/|$)|(?:^|/)(?:tasks|OPERATIONS)\.md$`)
	heading          = regexp.MustCompile(`^(#{1,6})[[:space:]\pZ\x{85}\x1c-\x1f]`)
	wordsInQuote     = regexp.MustCompile(`[\pL\p{Nl}\p{No}]+`)
	portugueseWord   = regexp.MustCompile(`(?i)(?:não|nao|sim|faça|faca|vamos|quero|aceito|também|tambem|então|entao|isso|essa|esse|você|voce|está|são|já|só|pra|para|uma|um|que|de|da|em|na|por|mais|tudo|tem|ter|houver|deixe|coisa|gente|agora|ainda|aqui|seguir|linha|padrão)`)
	guideWord        = regexp.MustCompile(`(?i)(?:não|faça|vamos|quero|aceito|você|então)`)
	portugueseLetter = regexp.MustCompile(`(?i)[\pL\pN_]*(?:ção|ções|ã|õ|ç)[\pL\pN_]*`)
	link             = regexp.MustCompile(`\[[^\]\n]*\]\(([^)[:space:]\pZ\x{85}\x1c-\x1f#]+)(?:#[^)[:space:]\pZ\x{85}\x1c-\x1f]*)?\)`)
	repoPath         = boundary(`((?:docs|scripts|internal|deploy|web|cmd|ee|api|clients|skills|site|media|extensions|config|release|docs-site)/[\pL\pN_./-]*\.(?:md|py|sh|go|json|ya?ml|mjs|ts|tsx|txt|toml|tf|css|html|tmpl))\b`)
	guideProcess     = boundary(`\(owner\b` + "|" +
		`\bthe owner\b` + "|" +
		`\bowner(?:'s)? (?:decision|rule|asked|said|approved|run|policy)` + "|" +
		`\bowner:` + "|" +
		`\blanes?\b` + "|" +
		`\bqueue board\b` + "|" +
		`\bkanban\b` + "|" +
		`\bcheckpoint\b` + "|" +
		`\bintegrator\b` + "|" +
		`\bhandoff\b` + "|" +
		`(?i:\breview rounds?\b)` + "|" +
		`(?i:\bindependent review\b)` + "|" +
		`(?i:\bconfront)` + "|" +
		`(?i:\b(?:implementation|internal|control|execution|inventory) slices?\b)` + "|" +
		`(?i:\bone (?:implemented )?slice\b)` + "|" +
		`(?i:\bbranch integration\b)` + "|" +
		`(?i:\baccepted (?:child )?evidence\b)` + "|" +
		`(?i:\btask regressions?\b)` + "|" +
		`(?i:\bdesign records?\b)` + "|" +
		`(?i:\bleaf\b)` + "|" +
		`(?i:\b[Rr][\p{Nd}]{2,3}\b)` + "|" +
		`(?i:\bfrozen (?:integration|delivery) candidate\b)` + "|" +
		`(?i:\btask details\b)` + "|" +
		`\b(?:Claude|Codex|Fable|Opus|Sonnet|Cursor)\b` + "|" +
		`\busage limit\b` + "|" +
		`(?i:\breference[- ](?:images?|containers?)\b)` + "|" +
		`(?i:\binspect(?:ions?)? (?:of )?the (?:pinned )?reference\b)`)
	design = boundary(`\b(?:internal )?ADRs? [\p{Nd}]{3,4}\b` + "|" +
		`\bdocs/adr/` + "|" +
		`\b(?:LF|OP|ML|DD)-[\p{Nd}]{4}\b` + "|" +
		`§[[:space:]\pZ\x{85}\x1c-\x1f]?[\p{Nd}]` + "|" +
		`\bS[\p{Nd}]{1,2}[a-z]?\b,? (?:of the design|items|slice|follow-up)\b` + "|" +
		`\bthe design's\b` + "|" +
		`\bS[\p{Nd}][ab]\b` + "|" +
		`(?:^|//|#|\*)[[:space:]\pZ\x{85}\x1c-\x1f]*(?:[A-Z][\p{Nd}]{1,2}/)?S[\p{Nd}]{1,2}[a-z]?[:,][[:space:]\pZ\x{85}\x1c-\x1f]` + "|" +
		`(?:^|//|#|\*|test\([\"` + "`" + `])[[:space:]\pZ\x{85}\x1c-\x1f]*[A-GI-UW-Z]\p{Nd}{1,2}(?:/[A-Z]\p{Nd}{1,2})*(?: [A-Z]\p{Nd}{1,2})*:[[:space:]\pZ\x{85}\x1c-\x1f]` + "|" +
		`\((?:[A-GI-OQRT-UW-Z]\p{Nd}{1,2}(?:-[A-Z]?\p{Nd}{1,2})?(?:, )?)+\)` + "|" +
		`(?i:\breviews?)[[:space:]\pZ\x{85}\x1c-\x1f]+(?:(?i:v)\p{Nd}+[a-z]?[[:space:]\pZ\x{85}\x1c-\x1f]+)?(?:(?i:items?)[[:space:]\pZ\x{85}\x1c-\x1f]+\p{Nd}|[A-Z]\p{Nd}{1,2}\b)` + "|" +
		`(?i:\breview v\p{Nd}+[a-z])\b` + "|" +
		`,[[:space:]\pZ\x{85}\x1c-\x1f]*(?i:review) v\p{Nd}+\b` + "|" +
		`(?:[.;][[:space:]\pZ\x{85}\x1c-\x1f]+|\()[A-GI-RT-UW-Z]\p{Nd}{1,2}(?:/[A-Z]\p{Nd}{1,2})*:[[:space:]\pZ\x{85}\x1c-\x1f]` + "|" +
		`\bdesign [A-Z]\p{Nd}{1,2}\b` + "|" +
		`\b[\pL\pN_-]+\.md [A-Z]\.\p{Nd}+\b`)
	designParen   = regexp.MustCompile(`\(S\p{Nd}{1,2}[a-z]?[),;:]`)
	designSection = boundary(`S\p{Nd}{1,2}\.\p{Nd}\b`)
	designSlashes = regexp.MustCompile(`[A-GI-OQ-UW-Z]\p{Nd}{1,2}(?:/[A-GI-OQ-UW-Z]\p{Nd}{1,2})+`)
	process       = boundary(`(?i)\(owner(?:,? \p{Nd}{4}-\p{Nd}{2}| decisions?\b|,[[:space:]\pZ\x{85}\x1c-\x1f]*$|\):|;)` + "|" +
		`\bowner decisions?\b` + "|" +
		`\bowner,? (?:of )?\p{Nd}{4}-\p{Nd}{2}` + "|" +
		`\bthe owner'?s (?:decisions?|rules?|runs?|key file|choice|call|request)\b` + "|" +
		`\bowner rules?\b` + "|" +
		`\bthe owner (?:allowed|moved|decided|asked|approved|said|chose|wants|requested)\b` + "|" +
		`\bintegrator\b` + "|" +
		`\bcoordinator\b` + "|" +
		`\blanes?\b` + "|" +
		`\breview (?:rounds?|fix(?:es)?|findings?)\b` + "|" +
		`\b(?:independent|adversarial) review\b` + "|" +
		`\bindependent(?:ly)?[ _-]?review(?:ed|er|ers)?` + "|" +
		`\bindependent (?:[\pL\pN_]+ ){1,3}review\b` + "|" +
		`\bconfront(?:ed|ing|ation|ations|s)?\b` + "|" +
		`\binventory slices?\b` + "|" +
		`\binternal slices?\b` + "|" +
		`\bbranch integration\b` + "|" +
		`\baccepted child\b` + "|" +
		`\btask regressions?\b` + "|" +
		`\b[Rr]\p{Nd}{2,3}[ _-]?[Rr]eview` + "|" +
		`\(owner policy\b` + "|" +
		`\bowner policy of\b` + "|" +
		`\bthe owner'?s (?:[\pL\pN_]+ )?decisions\b` + "|" +
		`\b(?:the|our) owner'?s (?:organi[sz]ation|account|machine|disk|computer|subscription|workspace)\b` + "|" +
		`\b(?:other|reference|competing) gateways'? (?:code|source)\b`)
	advisoryPrefix = regexp.MustCompile(`(?i)GHSA-[2-9cfghjmpqrvwx]{4}-[2-9cfghjmpqrvwx]{4}-$`)
	round          = boundary(`(?i)\br\p{Nd}{2,3}\b`)
	processName    = regexp.MustCompile(`(?i)independent[_-]?review` + "|" +
		`[_-]review[_.-]` + "|" +
		`[a-z]Review\.(?:test|fixture)` + "|" +
		`\.review\.` + "|" +
		`confront` + "|" +
		`(?:^|[/_.-])[sr]\p{Nd}{1,3}[_.-]`)
)

func init() { portugueseWord.Longest(); guideWord.Longest() }

// Literal and numeric prefixes avoid running the large policy expressions on
// ordinary source lines. Each match still goes through the complete rule.
func numericLabels(s string) (capital, round, machine bool) {
	var prev rune
	for _, r := range s {
		if unicode.IsDigit(r) {
			if prev >= 'A' && prev <= 'Z' {
				capital = true
			}
			if prev == 'r' || prev == 'R' {
				round = true
			}
			if prev == 'm' || prev == 'M' {
				machine = true
			}
		}
		prev = r
	}
	return
}

func mentionsProcess(s string) bool {
	for _, fragment := range []string{"owner", "integrator", "coordinator", "lane", "review", "confront", "slice", "branch integration", "accepted child", "task regression", "gateways"} {
		if strings.Contains(s, fragment) {
			return true
		}
	}
	return false
}

func mayDesign(line, lower string, capital bool) bool {
	return capital || strings.Contains(line, "ADR") || strings.Contains(line, "docs/") || strings.Contains(line, "§") || strings.Contains(lower, "review") || strings.Contains(line, "the design's") || strings.Contains(line, ".md ") || strings.Contains(line, "LF-") || strings.Contains(line, "OP-") || strings.Contains(line, "ML-") || strings.Contains(line, "DD-")
}
