package config

import (
	"regexp"
	"strings"
)

// Reading a prompt's variables back from the messages a request sent:
// an evaluator that names {{prompt.variables.<name>}} reads
// the value the request carried where the template has the placeholder.
// Nothing new is stored: the request's captured content (under the
// team's capture policy) and the revision's template are enough. The
// template is aligned with the end of the conversation: its last message
// is matched with the latest message of the same role whose whole text the
// template matches, and each earlier one with an earlier message, so a
// prompt rendered for this turn is read even after a long history. The
// template's literal text must appear verbatim. A value is kept only when
// it is the only reading of the text: the shortest and the longest reading
// of every placeholder must agree (a context that itself contains the
// text after its placeholder is ambiguous), two placeholders with nothing
// between them cannot be told apart, and a variable used twice must read
// the same value twice; any other value is left unresolved.

// PromptTextMessage is one message of a request, as text.
type PromptTextMessage struct {
	Role, Text string
}

type promptSegment struct {
	literal string
	name    string
}

// promptSegments splits a template into literal text and placeholders,
// with walkPrompt's escape (\{{ is a literal {{).
func promptSegments(text string) []promptSegment {
	var out []promptSegment
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			out = append(out, promptSegment{literal: lit.String()})
			lit.Reset()
		}
	}
	for len(text) > 0 {
		if strings.HasPrefix(text, `\{{`) {
			lit.WriteString("{{")
			text = text[3:]
			continue
		}
		if strings.HasPrefix(text, "{{") {
			if end := strings.Index(text[2:], "}}"); end >= 0 && promptVariableName.MatchString(text[2:2+end]) {
				flush()
				out = append(out, promptSegment{name: text[2 : 2+end]})
				text = text[4+end:]
				continue
			}
		}
		lit.WriteString(text[:1])
		text = text[1:]
	}
	flush()
	return out
}

// templateMatcher compiles a template message into an anchored pattern
// with one group per placeholder: lazy groups for the shortest reading,
// greedy ones for the longest.
func templateMatcher(segments []promptSegment, greedy bool) (*regexp.Regexp, []string) {
	var b strings.Builder
	b.WriteString(`(?s)^`)
	names := []string{}
	group := `(.*?)`
	if greedy {
		group = `(.*)`
	}
	for _, s := range segments {
		if s.name == "" {
			b.WriteString(regexp.QuoteMeta(s.literal))
			continue
		}
		b.WriteString(group)
		names = append(names, s.name)
	}
	b.WriteString(`$`)
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, nil
	}
	return re, names
}

// ExtractPromptVariables reads the values of a revision's variables from
// the messages a request sent. found is false when the request does not
// follow the template at all (another prompt, or edited text); values
// then holds nothing.
func ExtractPromptVariables(p PromptDefinition, sent []PromptTextMessage) (values map[string]string, found bool) {
	values = map[string]string{}
	conflict := map[string]bool{}
	next := len(sent) - 1
	for m := len(p.Messages) - 1; m >= 0; m-- {
		segments := promptSegments(p.Messages[m].Content)
		// A placeholder right after another one is ambiguous.
		ambiguous := map[string]bool{}
		for i := 1; i < len(segments); i++ {
			if segments[i].name != "" && segments[i-1].name != "" {
				ambiguous[segments[i].name], ambiguous[segments[i-1].name] = true, true
			}
		}
		short, names := templateMatcher(segments, false)
		long, _ := templateMatcher(segments, true)
		if short == nil || long == nil {
			return map[string]string{}, false
		}
		matched := false
		for next >= 0 {
			candidate := sent[next]
			next--
			if candidate.Role != p.Messages[m].Role {
				continue
			}
			lo := short.FindStringSubmatch(candidate.Text)
			if lo == nil {
				continue
			}
			hi := long.FindStringSubmatch(candidate.Text)
			// The shortest and the longest reading bound every reading
			// only up to the first placeholder where they differ: from
			// there on, none is known to be the only reading.
			split := false
			for i, name := range names {
				split = split || ambiguous[name] || hi == nil || lo[i+1] != hi[i+1]
				if split {
					conflict[name] = true
					continue
				}
				if old, seen := values[name]; seen && old != lo[i+1] {
					conflict[name] = true
				}
				values[name] = lo[i+1]
			}
			matched = true
			break
		}
		if !matched {
			return map[string]string{}, false
		}
	}
	for name := range conflict {
		delete(values, name)
	}
	return values, true
}

// promptRoleNames are the variable names read as a role when the prompt
// marks none: the names templates use for the user's question and for
// the retrieved text.
var promptRoleNames = map[string][]string{
	PromptRoleQuery:   {"query", "question", "user_query", "user_question", "input", "user_input"},
	PromptRoleContext: {"context", "contexts", "documents", "document", "passages", "sources", "retrieved_context", "knowledge"},
}

// PromptRoleVariable names the variable of a role: the one the prompt
// marks with it, else the first conventional name the prompt declares.
// Empty when neither.
func PromptRoleVariable(p PromptDefinition, role string) string {
	marked := ""
	for name, r := range p.VariableRoles {
		if r == role && (marked == "" || name < marked) {
			marked = name
		}
	}
	if marked != "" {
		return marked
	}
	declared := map[string]bool{}
	for name := range p.Variables {
		declared[name] = true
	}
	if props, ok := p.InputSchema["properties"].(map[string]any); ok {
		for name := range props {
			declared[name] = true
		}
	}
	for _, name := range promptRoleNames[role] {
		if declared[name] {
			return name
		}
	}
	return ""
}
