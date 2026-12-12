package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dlclark/regexp2"
	"github.com/m7gtw/gateway/scripts/internal/privacy"
	"github.com/m7gtw/gateway/scripts/internal/publicfiles"
)

type rule struct {
	name                 string
	re                   *regexp2.Regexp
	hint                 string
	aws                  bool
	caseInsensitiveShape bool
}

func genericRules() []rule {
	definitions := []struct {
		name, source, hint string
		insensitive        bool
	}{
		{"home-path-macos", `/Users/(?!Shared/|runner/|you/|<)[A-Za-z0-9._-]+/`, "/users/", false},
		{"home-path-linux", `/home/(?!node/|runner/|gw/|nonroot/|user/|ubuntu/|you/|<)[a-z][a-z0-9_-]{1,31}/`, "/home/", false},
		{"machine-temp-dir", `/private/(?:tmp|var/folders)/|/var/folders/[a-z0-9_]{2}/`, "/", false},
		{"private-claude-link", `claude\.ai/(?:artifact|chat|project|code|design|share|public)\b`, "claude", true},
		{"lab-ticket", `\bHOME-\d{2,}\b`, "home-", false},
		{"private-lab", `\bhome-?lab\b`, "lab", true},
		{"personal-mail", `[A-Za-z0-9._%+-]+@(?:hotmail|gmail|outlook|icloud|yahoo|live|proton(?:mail)?)\.(?:com|me|com\.br)\b`, "@", true},
		{"aws-account", `arn:aws[a-z-]*:[a-z0-9-]+:[a-z0-9-]*:(\d{12}):|\b(?:account[_ -]?id|aws[_ -]?account)\b["'\s:=]+(\d{12})\b`, "", true},
	}
	var rules []rule
	for _, d := range definitions {
		opts := regexp2.None
		if d.insensitive {
			opts = regexp2.IgnoreCase
		}
		re, err := privacy.Compile(d.source, regexp2.RegexOptions(opts), privacy.MatchLimit)
		if err != nil {
			panic("invalid built-in private-data rule")
		}
		rules = append(rules, rule{name: d.name, re: re, hint: d.hint, aws: d.name == "aws-account", caseInsensitiveShape: d.insensitive})
	}
	return rules
}
func privateRules(text string) ([]rule, error) {
	var rules []rule
	for n, raw := range publicfiles.Lines(text) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		re, err := privacy.Compile(line, regexp2.IgnoreCase, privacy.MatchLimit)
		if err != nil {
			return nil, fmt.Errorf("private list entry %d: invalid regular expression", n+1)
		}
		rules = append(rules, rule{name: fmt.Sprintf("private value #%d", len(rules)+1), re: re})
	}
	return rules, nil
}

var exampleAccounts = map[string]bool{"111122223333": true, "123456789012": true, "000000000000": true, "210987654321": true, "444455556666": true, "999999999999": true}

func (r rule) hit(line, lower string) (bool, error) {
	if r.hint != "" && !strings.Contains(lower, r.hint) {
		return false, nil
	}
	if !r.aws {
		return privacy.Match(r.re, line)
	}
	if !strings.Contains(lower, "account") && !strings.Contains(lower, "arn:") {
		return false, nil
	}
	m, err := r.re.FindStringMatch(line)
	for m != nil && err == nil {
		for _, group := range m.Groups()[1:] {
			if v := group.String(); v != "" && !exampleAccounts[v] {
				return true, nil
			}
		}
		m, err = r.re.FindNextMatch(m)
	}
	if err != nil {
		return false, errors.New("account pattern exceeded its evaluation budget")
	}
	return false, nil
}

// Python's four non-ASCII partners of ASCII I, S and K are equivalent
// throughout the case-insensitive built-in shapes. Case-sensitive path and
// ticket rules continue to see the original filename or line.
var asciiPartners = strings.NewReplacer("ı", "i", "İ", "i", "ſ", "s", "K", "k")

func findings(line string, rules []rule) ([]string, error) {
	folded := line
	if strings.ContainsAny(line, "ıİſK") {
		folded = asciiPartners.Replace(line)
	}
	lower := strings.ToLower(folded)
	var found []string
	for _, r := range rules {
		text := line
		if r.caseInsensitiveShape {
			text = folded
		}
		yes, err := r.hit(text, lower)
		if err != nil {
			return nil, err
		}
		if yes {
			found = append(found, r.name)
		}
	}
	return found, nil
}
