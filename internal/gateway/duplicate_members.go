package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode"
)

// refuseRepeatedMembers answers 400 when a request body repeats a member
// name in any object, at any depth, and something in the gateway reads the
// body to decide on it: an input guardrail of one of the aliases, or a
// budget or TPM policy counting its tokens. The gateway's decoder keeps the
// last of repeated members; a provider's parser may keep the first, so a
// guardrail could pass a value the provider never reads and read one it
// never gets. Names compare the way encoding/json matches them, case
// folded. It returns false when it answered.
func (s *Server) refuseRepeatedMembers(w http.ResponseWriter, r *http.Request, aliases []string, raw []byte) bool {
	c := s.current(r)
	if !c.Features["budget_limits"] && !c.Features["tpm_limits"] && !s.inputGuardrailsApply(r, aliases) {
		return true
	}
	if !repeatsMember(raw) {
		return true
	}
	problem(w, 400, "invalid_request", "The request body repeats a member name; send each member once")
	return false
}

// inputGuardrailsApply reports whether any enforcing input guardrail runs
// for one of the aliases, by the same rules applyGuardrailsTo selects them.
// A monitor does not count: it must not change what a request gets,
// so it evaluates the decoded body as is.
func (s *Server) inputGuardrailsApply(r *http.Request, aliases []string) bool {
	return s.enforcingInputGuardrail(r, aliases) != ""
}

// enforcingInputGuardrail is the ID of the first enforcing input guardrail
// of the aliases, or "" when none runs.
func (s *Server) enforcingInputGuardrail(r *http.Request, aliases []string) string {
	c := s.current(r)
	if !c.Features["guardrails"] {
		return ""
	}
	runs := s.policyFilter(r, c, aliases)
	for _, g := range c.Guardrails {
		if slices.ContainsFunc(aliases, g.AppliesTo) && g.RunsAt("input") && runs(g) && !g.Monitor() {
			return g.ID
		}
	}
	return ""
}

// repeatsMember reports whether any object in raw, a JSON document the
// decoder already accepted, has two members whose names fold to the same
// key. A document it cannot read counts as repeating, so it is refused
// rather than trusted.
func repeatsMember(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	// This scan checks member names, not numeric magnitude. Preserve valid
	// JSON numbers outside float64 instead of treating conversion as syntax.
	dec.UseNumber()
	// One set of names per open object; arrays push nil.
	var objects []map[string]struct{}
	expectKey := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return len(objects) != 0 || err != io.EOF
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				objects = append(objects, map[string]struct{}{})
				expectKey = true
			case '[':
				objects = append(objects, nil)
				expectKey = false
			default:
				objects = objects[:len(objects)-1]
				expectKey = len(objects) > 0 && objects[len(objects)-1] != nil
			}
			continue
		case string:
			if expectKey {
				key := foldName(v)
				names := objects[len(objects)-1]
				if _, seen := names[key]; seen {
					return true
				}
				names[key] = struct{}{}
				expectKey = false
				continue
			}
		}
		// A value ends a member: the next string in an object is a key.
		expectKey = len(objects) > 0 && objects[len(objects)-1] != nil
	}
}

// foldName maps every rune to the smallest rune of its case-folding orbit,
// so two names equal under Unicode simple folding (as encoding/json
// matches member names, including K and the Kelvin sign) map to the same
// key.
func foldName(name string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			smallest = min(smallest, f)
		}
		return smallest
	}, name)
}
