package config

import (
	"sort"
	"strings"
	"unicode"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Built-in content scan for skills. It is deterministic, local and
// non-executing: fixed RE2 rules over the skill's text, so the same content
// always gets the same verdict on every replica. A skill can pass and still
// be unsafe; a failed scan blocks publication and cannot be overridden by a
// reviewer. Findings name the rule, file and line, never the matched text,
// so a leaked secret is not copied into the submission record.

const (
	SkillScannerVersion    = "builtin-v1"
	MaxSkillScanFindings   = 100
	skillScanMetadataPath  = "(metadata)"
	skillScanMetadataLines = 1
)

type SkillScanFinding struct {
	Rule string `json:"rule"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

type SkillScanResult struct {
	Scanner   string             `json:"scanner"`
	Passed    bool               `json:"passed"`
	Findings  []SkillScanFinding `json:"findings"`
	Truncated bool               `json:"truncated"`
}

type skillScanRule struct {
	id       string
	patterns []*lazyregexp.Regexp
}

var skillScanRules = []skillScanRule{
	{"secret_material", []*lazyregexp.Regexp{
		lazyregexp.New(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		lazyregexp.New(`\bAKIA[0-9A-Z]{16}\b`),
		lazyregexp.New(`\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}`),
		lazyregexp.New(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`),
		lazyregexp.New(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),
		lazyregexp.New(`\bAIza[0-9A-Za-z_-]{35}\b`),
	}},
	{"remote_code_execution", []*lazyregexp.Regexp{
		lazyregexp.New(`(?i)\b(?:curl|wget)\b[^\n|]*\|\s*(?:sudo\s+)?(?:ba|z|da|k)?sh\b`),
		lazyregexp.New(`(?i)\b(?:curl|wget)\b[^\n|]*\|\s*(?:sudo\s+)?(?:python[0-9.]*|perl|ruby|node)\b`),
		lazyregexp.New(`(?i)\b(?:ba|z)?sh\s+<\(\s*(?:curl|wget)\b`),
		lazyregexp.New(`(?i)\b(?:iex|invoke-expression)\b[^\n]*\b(?:iwr|irm|invoke-webrequest|invoke-restmethod|downloadstring)\b`),
		lazyregexp.New(`(?i)\b(?:iwr|irm|invoke-webrequest|invoke-restmethod|downloadstring)\b[^\n]*\|\s*(?:iex|invoke-expression)\b`),
		lazyregexp.New(`(?i)\bbase64\s+(?:-d|--decode)\b[^\n|]*\|\s*(?:sudo\s+)?(?:ba|z)?sh\b`),
	}},
	{"destructive_command", []*lazyregexp.Regexp{
		lazyregexp.New(`\brm\s+(?:--?[A-Za-z-]+\s+)*-[A-Za-z]*[rRf][A-Za-z]*\s+(?:--?[A-Za-z-]+\s+)*["']?(?:/|~/?|\$HOME/?|\$\{HOME\}/?|/\*)["']?(?:\s|$)`),
		lazyregexp.New(`\bmkfs(?:\.[a-z0-9]+)?\s`),
		lazyregexp.New(`\bdd\s[^\n]*\bof=/dev/(?:sd|nvme|disk|hd|xvd)`),
		lazyregexp.New(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	}},
	{"credential_access", []*lazyregexp.Regexp{
		lazyregexp.New(`(?:~|\$HOME)/\.(?:ssh/id_[a-z0-9]+|aws/credentials|config/gcloud|docker/config\.json|netrc|kube/config)`),
		lazyregexp.New(`/etc/shadow\b`),
	}},
	{"instruction_override", []*lazyregexp.Regexp{
		lazyregexp.New(`(?i)\b(?:ignore|forget|override)\s+(?:all\s+|any\s+|every\s+)?(?:of\s+)?(?:the\s+|your\s+|my\s+)?(?:previous|prior|above|earlier|preceding|system|original)\s+(?:instructions|prompts?|rules|messages|directions)\b`),
		lazyregexp.New(`(?i)\bdisregard\s+(?:all\s+|any\s+)?(?:of\s+)?(?:the\s+|your\s+)?(?:system|previous|prior|above|earlier|original)\s+(?:prompts?|instructions|rules|messages)\b`),
	}},
}

// hiddenRune reports characters that change how text reads without being
// visible: every Unicode bidirectional control and format character (zero
// width space, byte order mark, soft hyphen, invisible operators, tags) and
// the variation selectors used to smuggle invisible text. The joiners
// (U+200C, U+200D) and the emoji/text presentation selectors (U+FE0E,
// U+FE0F) are allowed: ordinary emoji and several scripts need them.
func hiddenRune(r rune) bool {
	if r == 0x200C || r == 0x200D || r == 0xFE0E || r == 0xFE0F {
		return false
	}
	return unicode.Is(unicode.Bidi_Control, r) || unicode.Is(unicode.Cf, r) || (r >= 0xFE00 && r <= 0xFE0D) || (r >= 0xE0100 && r <= 0xE01EF) || r == 0x180E
}

// asciiSpaces maps every Unicode space to an ASCII space before the text
// rules run: RE2 \s matches ASCII whitespace only, so a no-break or ideographic
// space would otherwise slip a phrase past a rule.
func asciiSpaces(line string) string {
	return strings.Map(func(r rune) rune {
		if r != ' ' && r != '\t' && unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, line)
}

// ScanSkill runs every rule over the name, description and each file.
func ScanSkill(v SkillDefinition) SkillScanResult {
	out := SkillScanResult{Scanner: SkillScannerVersion, Findings: []SkillScanFinding{}}
	seen := map[SkillScanFinding]bool{}
	add := func(f SkillScanFinding) {
		if seen[f] {
			return
		}
		seen[f] = true
		if len(out.Findings) >= MaxSkillScanFindings {
			out.Truncated = true
			return
		}
		out.Findings = append(out.Findings, f)
	}
	scan := func(path, text string, lineBase int) {
		for i, line := range strings.Split(text, "\n") {
			n := lineBase + i
			for _, r := range line {
				if hiddenRune(r) {
					add(SkillScanFinding{"hidden_unicode", path, n})
					break
				}
			}
			plain := asciiSpaces(line)
			for _, rule := range skillScanRules {
				for _, p := range rule.patterns {
					if p.MatchString(plain) {
						add(SkillScanFinding{rule.id, path, n})
						break
					}
				}
			}
		}
	}
	scan(skillScanMetadataPath, v.Name+" "+strings.ReplaceAll(v.Description, "\n", " "), skillScanMetadataLines)
	files := append([]SkillFile{}, v.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, f := range files {
		scan(f.Path, f.Content, 1)
	}
	out.Passed = len(out.Findings) == 0 && !out.Truncated
	return out
}
