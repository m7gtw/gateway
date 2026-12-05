package gateway

import (
	"bytes"
	"encoding/json"

	"github.com/m7gtw/gateway/internal/config"
)

// Paths in drop_parameters and the reasoning_summary parameter of the
// request parameter policy.

// dropJSONMembers removes the member steps name below raw and reports
// whether anything was removed. Members keep their order and every value
// that is not on the path keeps its bytes, so a body that goes to a
// provider with a prompt cache changes only where the operator asked. Every
// occurrence of a repeated member name is removed: a duplicate cannot carry
// the field past the policy.
func dropJSONMembers(raw json.RawMessage, steps []config.DropParameterStep) (json.RawMessage, bool) {
	if len(steps) == 0 {
		return raw, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	open, err := dec.Token()
	if err != nil {
		return raw, false
	}
	var out bytes.Buffer
	changed, first := false, true
	separate := func() {
		if !first {
			out.WriteByte(',')
		}
		first = false
	}
	switch step := steps[0]; {
	case open == json.Delim('[') && step.Each:
		out.WriteByte('[')
		for dec.More() {
			var element json.RawMessage
			if dec.Decode(&element) != nil {
				return raw, false
			}
			trimmed, did := dropJSONMembers(element, steps[1:])
			changed = changed || did
			separate()
			out.Write(trimmed)
		}
		out.WriteByte(']')
	case open == json.Delim('{') && !step.Each:
		out.WriteByte('{')
		for dec.More() {
			key, err := dec.Token()
			name, isName := key.(string)
			var value json.RawMessage
			if err != nil || !isName || dec.Decode(&value) != nil {
				return raw, false
			}
			if name == step.Key {
				if len(steps) == 1 {
					changed = true
					continue
				}
				var did bool
				value, did = dropJSONMembers(value, steps[1:])
				changed = changed || did
			}
			encoded, err := jsonMemberName(name)
			if err != nil {
				return raw, false
			}
			separate()
			out.Write(encoded)
			out.WriteByte(':')
			out.Write(value)
		}
		out.WriteByte('}')
	default:
		// The body has another shape here (a string where the path expects
		// an object, an object where it expects an array): nothing to remove.
		return raw, false
	}
	if _, err := dec.Token(); err != nil || !changed {
		return raw, false
	}
	return out.Bytes(), true
}

// jsonMemberName encodes a member name without HTML escaping, so a name is
// not rewritten on its way through.
func jsonMemberName(name string) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(name); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

const (
	summaryUnchanged = iota
	summaryApplied
	summaryNotApplicable
)

// chatReasoningSummary applies reasoning_summary to a canonical Chat
// Completions body. A Responses API target carries it in the object form of
// reasoning_effort; Anthropic Messages carries it as thinking.display, set
// on the translated body (see anthropicThinkingSummary). No other encoder
// has a field for a summary.
func chatReasoningSummary(b *policyBody, value any, protocol string, responsesAPI, override bool, report *parameterReport) int {
	raw, err := config.RequestParameterJSON("reasoning_summary", value)
	if err != nil {
		return summaryNotApplicable
	}
	switch {
	case responsesAPI:
		members := map[string]json.RawMessage{}
		if b.present("reasoning_effort") {
			current := bytes.TrimSpace(b.out["reasoning_effort"])
			switch {
			case len(current) > 0 && current[0] == '"':
				members["effort"] = current
			case report.effortObject && json.Unmarshal(current, &members) == nil:
			default:
				// A client's own object keeps its established refusal.
				return summaryUnchanged
			}
		}
		if _, set := members["summary"]; set && !override {
			return summaryUnchanged
		}
		members["summary"] = raw
		encoded, err := json.Marshal(members)
		if err != nil {
			return summaryUnchanged
		}
		b.write()["reasoning_effort"] = encoded
		report.effortObject = true
		return summaryApplied
	case protocol == "anthropic":
		// Thinking is on only when the request carries an effort.
		if !b.present("reasoning_effort") {
			return summaryUnchanged
		}
		report.thinkingSummary = true
		return summaryApplied
	}
	return summaryNotApplicable
}

// messagesThinkingDisplay sets thinking.display to summarized on a native
// Messages body whose thinking is on. A default leaves the client's own
// display alone; an override replaces it. A request without thinking is
// not changed: display has no meaning there and Anthropic refuses it.
func messagesThinkingDisplay(b *policyBody, override bool) bool {
	if !b.present("thinking") {
		return false
	}
	thinking := map[string]json.RawMessage{}
	if json.Unmarshal(b.out["thinking"], &thinking) != nil {
		return false
	}
	var kind string
	if json.Unmarshal(thinking["type"], &kind) != nil || (kind != "enabled" && kind != "adaptive") {
		return false
	}
	const summarized = `"summarized"`
	if current, set := thinking["display"]; set && (!override || string(bytes.TrimSpace(current)) == summarized) {
		return false
	}
	trimmed, _ := dropJSONMembers(b.out["thinking"], []config.DropParameterStep{{Key: "display"}})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) < 2 || trimmed[len(trimmed)-1] != '}' {
		return false
	}
	// Appended, so the client's members keep their order and bytes.
	body := bytes.TrimSpace(trimmed[:len(trimmed)-1])
	out := append(append([]byte{}, body...), []byte(`,"display":`+summarized+`}`)...)
	if len(body) == 1 {
		out = []byte(`{"display":` + summarized + `}`)
	}
	b.write()["thinking"] = out
	return true
}

// anthropicThinkingSummary sets thinking.display on a Messages payload the
// Chat Completions encoder produced, when the policy asked for a summary.
// The encoder never sets display itself, so there is nothing to override.
func anthropicThinkingSummary(payload []byte) []byte {
	body := map[string]json.RawMessage{}
	if json.Unmarshal(payload, &body) != nil {
		return payload
	}
	b := newPolicyBody(body)
	if !messagesThinkingDisplay(b, false) {
		return payload
	}
	encoded, err := json.Marshal(b.out)
	if err != nil {
		return payload
	}
	return encoded
}
