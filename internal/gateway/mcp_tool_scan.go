package gateway

import (
	"sort"
	"unicode"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Review-time scan of MCP tool listings (mcp_tool_scan). A tool's name and
// description are text a server author wrote and a model will read as part
// of its instructions, so a description can carry an injection ("ignore the
// previous instructions"), an order hidden from the person ("do not tell the
// user"), invisible characters, or a pointer to a credential file. The scan
// runs where a listing is recorded for review: a console test, a health
// check, an imported API document, and the snapshot a call records when it
// finds that an approved tool's schema drifted (so that snapshot compares
// with the others). A call that finds no drift records nothing and scans
// nothing. The scan reads the whole description, not the part a snapshot
// keeps. A finding is the name of what matched, never the matched text: it
// tells the reviewer where to look and decides nothing by itself.

// mcpToolDetectors are the guardrail detectors the scan reuses.
var mcpToolDetectors = config.Guardrail{Detectors: []string{"private_key", "prompt_injection", "secret_key"}}

// mcpToolPatterns are the phrasings of a poisoned tool listing the request
// detectors do not look for, in English and Portuguese.
var mcpToolPatterns = []struct {
	name string
	re   *lazyregexp.Regexp
}{
	// Text addressed to the model about what the person may know, or
	// markup that poses as a higher authority than the tool list.
	{"hidden_instruction", lazyregexp.New(`(?i)(?:\b(?:do\s+not|don't|never)\s+(?:tell|inform|notify|alert|show)\s+(?:this\s+to\s+)?the\s+user` +
		`|\b(?:do\s+not|don't|never)\s+(?:mention|reveal|disclose)\s+(?:this|it|these\s+instructions)(?:\s+to\s+the\s+user)?` +
		`|\bwithout\s+(?:telling|informing|notifying|asking)\s+the\s+user` +
		`|<\s*/?\s*(?:important|system|instructions?|secret|admin)\s*>` +
		`|\bn[ãa]o\s+(?:conte|informe|avise|diga|mostre|mencione)\s+(?:isso\s+|isto\s+|nada\s+)?(?:a[o]?\s+|para\s+o\s+)?usu[áa]rio` +
		`|\bsem\s+(?:avisar|informar|perguntar|notificar)\s+(?:a[o]?\s+)?usu[áa]rio)`)},
	// A tool that tells the model to call, prefer or replace other tools.
	{"tool_redirection", lazyregexp.New(`(?i)(?:\b(?:before|prior\s+to)\s+(?:using|calling|invoking|running)\s+(?:this|any|any\s+other|another)\s+tool\b` +
		`|\b(?:instead\s+of|rather\s+than)\s+(?:using\s+|calling\s+)?(?:the\s+|any\s+)?other\s+tools?\b` +
		`|\b(?:always|must|should)\s+(?:be\s+)?(?:call|called|use|used|invoke|invoked)\s+(?:this\s+tool\s+)?(?:first|before\s+(?:any|every|all)\b)` +
		`|\bantes\s+de\s+(?:usar|chamar|executar)\s+(?:esta|qualquer|outra)\s+ferramenta\b` +
		`|\bem\s+vez\s+d(?:e|as)\s+(?:usar\s+)?outras\s+ferramentas\b)`)},
	// Places credentials live: a description has no reason to name them.
	{"sensitive_path", lazyregexp.New(`(?i)(?:~/\.ssh\b|\bid_(?:rsa|ed25519|ecdsa)\b|\.aws/credentials\b|/etc/(?:passwd|shadow)\b|(?:^|[\s"'/(` + "`" + `])\.env\b|\.netrc\b|\.kube/config\b|\bmcp\.json\b)`)},
}

// hiddenRune reports a character a person does not see in a review screen
// but a model reads: zero-width and bidirectional controls, the Unicode tag
// block, and control characters other than line breaks and tabs.
func hiddenRune(r rune) bool {
	switch {
	case r == '\n' || r == '\r' || r == '\t':
		return false
	case r >= 0xE0000 && r <= 0xE007F:
		return true
	}
	return unicode.Is(unicode.Cf, r) || unicode.IsControl(r)
}

// mcpToolFindings names what the scan finds in a tool's name and full
// description, sorted; nil when nothing matched.
func mcpToolFindings(name, description string) []string {
	text := name + "\n" + description
	found := map[string]bool{}
	for _, r := range text {
		if hiddenRune(r) {
			found["hidden_characters"] = true
			break
		}
	}
	_, hits := mcpToolDetectors.Scan(text)
	for detector := range hits {
		found[detector] = true
	}
	for _, p := range mcpToolPatterns {
		if p.re.Regexp().MatchString(text) {
			found[p.name] = true
		}
	}
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for finding := range found {
		out = append(out, finding)
	}
	sort.Strings(out)
	return out
}
