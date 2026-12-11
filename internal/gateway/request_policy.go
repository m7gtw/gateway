package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Request parameter policy. Each attempt builds its own body from the
// client's: one target's defaults never leak into the next target of a
// fallback, and the client's body is never modified.

// droppedParametersHeader names, on the response, every parameter an
// attempt removed (drop_parameters and unsupported_parameters: drop).
const droppedParametersHeader = "X-Gateway-Dropped-Parameters"

// parameterReport lists what one attempt's policy changed, by parameter
// name; values never appear in it.
type parameterReport struct {
	defaulted, overridden, capped, dropped, unsupported, skipped []string
	// effortObject marks a reasoning_effort object the policy set; only
	// then does the Responses encoder accept that form (a client's object
	// keeps the existing refusal).
	effortObject bool
	// thinkingSummary is a reasoning_summary the policy asks of a Chat
	// Completions request translated to Anthropic Messages: the
	// encoder has no field for it, so the attempt sets thinking.display on
	// the translated body.
	thinkingSummary bool
	// err refuses the attempt before dispatch: the client's output limit
	// cannot be read under a ceiling.
	err error
}

func (p parameterReport) empty() bool {
	return len(p.defaulted)+len(p.overridden)+len(p.capped)+len(p.dropped)+len(p.unsupported)+len(p.skipped) == 0
}

// removed is every parameter the attempt did not send although the client
// did: configured drops first, then unsupported ones.
func (p parameterReport) removed() []string {
	return append(append([]string{}, p.dropped...), p.unsupported...)
}

// attrs are the upstream_attempt log attributes of a non-empty report.
func (p parameterReport) attrs() []slog.Attr {
	out := []slog.Attr{}
	for _, f := range []struct {
		key   string
		names []string
	}{{"parameters_defaulted", p.defaulted}, {"parameters_overridden", p.overridden}, {"parameters_capped", p.capped},
		{"parameters_dropped", p.dropped}, {"parameters_unsupported_dropped", p.unsupported}, {"parameters_not_applicable", p.skipped}} {
		if len(f.names) > 0 {
			out = append(out, slog.String(f.key, strings.Join(f.names, ",")))
		}
	}
	return out
}

// setDroppedHeader reports this attempt's removals, translated to the names
// the client used; a later attempt without removals clears it.
func setDroppedHeader(w http.ResponseWriter, report parameterReport, fieldNames map[string]string) {
	removed := report.removed()
	if len(removed) == 0 {
		w.Header().Del(droppedParametersHeader)
		return
	}
	names := make([]string, 0, len(removed))
	for _, name := range removed {
		if client, ok := fieldNames[name]; ok {
			name = client
		}
		names = append(names, name)
	}
	w.Header().Set(droppedParametersHeader, strings.Join(names, ","))
}

// policyBody is a copy-on-write view of a request body.
type policyBody struct {
	source, out map[string]json.RawMessage
	copied      bool
}

func newPolicyBody(body map[string]json.RawMessage) *policyBody {
	return &policyBody{source: body, out: body}
}

func (b *policyBody) write() map[string]json.RawMessage {
	if !b.copied {
		b.out, b.copied = maps.Clone(b.source), true
	}
	return b.out
}

// present is a field the client sent with a value; JSON null asks for the
// provider default, so a default may fill it.
func (b *policyBody) present(name string) bool {
	raw, ok := b.out[name]
	return ok && strings.TrimSpace(string(raw)) != "null"
}

func (b *policyBody) drop(names []string, report *[]string) {
	for _, name := range names {
		// A path removes members below a top-level field. A plain
		// name never contains a dot or a bracket, so the entry's own text
		// decides which it is: a client field literally named like the
		// path must not stand in for the member the operator meant.
		if strings.ContainsAny(name, ".[") {
			steps, valid := config.ParseDropParameter(name)
			if !valid || len(steps) < 2 {
				continue
			}
			raw, ok := b.out[steps[0].Key]
			if !ok {
				continue
			}
			if trimmed, changed := dropJSONMembers(raw, steps[1:]); changed {
				b.write()[steps[0].Key] = trimmed
				*report = append(*report, name)
			}
			continue
		}
		if _, ok := b.out[name]; ok {
			delete(b.write(), name)
			*report = append(*report, name)
		}
	}
}

// capInt lowers an output limit above limit to limit. Any JSON number with
// an integral value counts (500, 500.0 and 5e2 alike): a lenient server
// reads all three, so the ceiling must too. Anything else is refused,
// because a ceiling cannot be enforced on a value it cannot read.
func (b *policyBody) capInt(name string, limit int) (bool, error) {
	raw := bytes.TrimSpace(b.out[name])
	invalid := fmt.Errorf("%s must be a positive whole number", name)
	if len(raw) == 0 || raw[0] == '"' {
		return false, invalid
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return false, invalid
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || f < 1 {
		return false, invalid
	}
	if f <= float64(limit) {
		return false, nil
	}
	b.write()[name] = json.RawMessage(strconv.Itoa(limit))
	return true, nil
}

// setLimit replaces every output-limit key, including explicit nulls, with
// field: limit, so the body never carries two limits.
func (b *policyBody) setLimit(field string, limit int, keys ...string) {
	out := b.write()
	for _, key := range keys {
		delete(out, key)
	}
	out[field] = json.RawMessage(strconv.Itoa(limit))
}

func sortedPolicyNames(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// chatProtocolFields is the field allowlist of the encoder an attempt uses;
// nil means the body is forwarded as is (Chat Completions, SageMaker).
func chatProtocolFields(protocol string, responsesAPI bool) map[string]bool {
	if responsesAPI {
		return responsesChatFields
	}
	switch protocol {
	case "anthropic":
		return anthropicChatFields
	case "bedrock":
		return bedrockChatFields
	case "gemini":
		return geminiChatFields
	case "cohere":
		return cohereChatFields
	case "oci":
		return ociChatFields
	}
	return nil
}

// chatEffort encodes a reasoning_effort value for a Chat Completions body.
// The object form ({effort, summary}) reaches only a Responses API target;
// any other target receives its effort, or nothing without one.
func chatEffort(value any, responsesAPI bool) (json.RawMessage, bool) {
	if object, ok := value.(map[string]any); ok && !responsesAPI {
		effort, ok := object["effort"].(string)
		if !ok {
			return nil, false
		}
		value = effort
	}
	raw, err := config.RequestParameterJSON("reasoning_effort", value)
	return raw, err == nil
}

// chatAttemptParameters applies target t's policy to a canonical Chat
// Completions body for one attempt: drop_parameters, request_defaults,
// request_overrides, max_output_tokens, then, under unsupported_parameters:
// drop, the fields the attempt's encoder declares unsupported.
func chatAttemptParameters(c *config.Config, m *config.Model, t config.Target, protocol string, responsesAPI bool, body map[string]json.RawMessage) (map[string]json.RawMessage, parameterReport) {
	var report parameterReport
	if !c.Features["request_parameter_policy"] {
		return body, report
	}
	b := newPolicyBody(body)
	b.drop(t.EffectiveDropParameters(), &report.dropped)
	// A policy never injects what this target's encoder cannot carry: in
	// refuse mode that would fail every request on a field the client never
	// sent, and in drop mode it would be reported as the client's.
	fields := chatProtocolFields(protocol, responsesAPI)
	set := func(values map[string]any, override bool, names *[]string) {
		for _, name := range sortedPolicyNames(values) {
			if name == "reasoning_summary" {
				// Applied after both passes (see below): an effort the
				// overrides set must not erase a summary the defaults asked
				// for, and thinking an override turns on gets its summary.
				continue
			}
			limit := config.OutputLimitParameter(name)
			if !override && (b.present(name) || limit && (b.present("max_tokens") || b.present("max_completion_tokens"))) {
				continue
			}
			var raw json.RawMessage
			ok := true
			if name == "reasoning_effort" {
				raw, ok = chatEffort(values[name], responsesAPI)
			} else {
				var err error
				raw, err = config.RequestParameterJSON(name, values[name])
				ok = err == nil
			}
			if ok && fields != nil && !fields[name] && (responsesAPI || !satisfiedWithoutForwarding(name, raw)) {
				ok = false
			}
			if !ok {
				report.skipped = append(report.skipped, name)
				continue
			}
			if name == "reasoning_effort" && len(raw) > 0 && raw[0] == '{' {
				report.effortObject = true
			}
			out := b.write()
			if limit {
				// One output limit: an override replaces whichever the
				// client used, so the body never carries both.
				delete(out, "max_tokens")
				delete(out, "max_completion_tokens")
			}
			out[name] = raw
			*names = append(*names, name)
		}
	}
	set(t.RequestDefaults, false, &report.defaulted)
	set(t.RequestOverrides, true, &report.overridden)
	for _, pass := range []struct {
		values   map[string]any
		override bool
		names    *[]string
	}{{t.RequestDefaults, false, &report.defaulted}, {t.RequestOverrides, true, &report.overridden}} {
		value, configured := pass.values["reasoning_summary"]
		if !configured {
			continue
		}
		switch chatReasoningSummary(b, value, protocol, responsesAPI, pass.override, &report) {
		case summaryApplied:
			*pass.names = append(*pass.names, "reasoning_summary")
		case summaryNotApplicable:
			report.skipped = append(report.skipped, "reasoning_summary")
		}
	}
	if t.MaxOutputTokens > 0 {
		sent := false
		for _, name := range []string{"max_tokens", "max_completion_tokens"} {
			if b.present(name) {
				sent = true
				capped, err := b.capInt(name, t.MaxOutputTokens)
				if err != nil {
					report.err = err
					return b.out, report
				}
				if capped {
					report.capped = append(report.capped, name)
				}
			}
		}
		if !sent {
			// max_completion_tokens is the current Chat Completions name;
			// every translated encoder reads it too.
			b.setLimit("max_completion_tokens", t.MaxOutputTokens, "max_tokens", "max_completion_tokens")
			report.capped = append(report.capped, "max_completion_tokens")
		}
	}
	if m.DropsUnsupportedParameters() {
		if fields := chatProtocolFields(protocol, responsesAPI); fields != nil {
			names := make([]string, 0, len(b.out))
			for name, raw := range b.out {
				if !fields[name] && (responsesAPI || !satisfiedWithoutForwarding(name, raw)) {
					names = append(names, name)
				}
			}
			sort.Strings(names)
			b.drop(names, &report.unsupported)
		}
	}
	return b.out, report
}

// nativeParameterField maps an allowlisted name to the field of a native
// dialect: Anthropic Messages or the OpenAI Responses API. Empty means the
// dialect has no such parameter, and the policy entry does not apply there.
func nativeParameterField(capability, name string) string {
	switch capability {
	case "messages":
		switch name {
		case "temperature", "top_p", "service_tier":
			return name
		case "max_tokens", "max_completion_tokens":
			return "max_tokens"
		case "reasoning_summary":
			return "thinking"
		}
	case compactDialect:
		// A compaction takes a service tier and no sampling, output
		// limit, reasoning or storage setting.
		if name == "service_tier" {
			return name
		}
	case "responses":
		switch name {
		case "temperature", "top_p", "service_tier", "store", "parallel_tool_calls":
			return name
		case "max_tokens", "max_completion_tokens":
			return "max_output_tokens"
		case "reasoning_effort", "reasoning_summary":
			return "reasoning"
		case "verbosity":
			return "text"
		}
	}
	return ""
}

// mergeObjectMembers sets members of the object field (reasoning, text):
// a default fills only the members the client left out, an override
// replaces them. A field that is present but not an object is left alone.
func mergeObjectMembers(b *policyBody, field string, members map[string]json.RawMessage, override bool) bool {
	current := map[string]json.RawMessage{}
	if b.present(field) && json.Unmarshal(b.out[field], &current) != nil {
		return false
	}
	if current == nil {
		current = map[string]json.RawMessage{}
	}
	changed := false
	for key, value := range members {
		if _, ok := current[key]; ok && !override {
			continue
		}
		current[key] = value
		changed = true
	}
	if changed {
		raw, err := json.Marshal(current)
		if err != nil {
			return false
		}
		b.write()[field] = raw
	}
	return changed
}

// nativeAttemptParameters applies target t's policy to a native Messages or
// Responses body, with the names of that dialect.
func nativeAttemptParameters(c *config.Config, t config.Target, capability string, body map[string]json.RawMessage) (map[string]json.RawMessage, parameterReport) {
	var report parameterReport
	if !c.Features["request_parameter_policy"] || (capability != "messages" && capability != "responses" && capability != compactDialect) || body == nil {
		return body, report
	}
	b := newPolicyBody(body)
	b.drop(t.EffectiveDropParameters(), &report.dropped)
	set := func(values map[string]any, override bool, names *[]string) {
		for _, name := range sortedPolicyNames(values) {
			field := nativeParameterField(capability, name)
			if field == "" {
				report.skipped = append(report.skipped, name)
				continue
			}
			raw, err := config.RequestParameterJSON(name, values[name])
			if err != nil {
				report.skipped = append(report.skipped, name)
				continue
			}
			var changed bool
			switch {
			case name == "reasoning_summary" && capability == "messages":
				changed = messagesThinkingDisplay(b, override)
			case name == "reasoning_summary":
				changed = mergeObjectMembers(b, "reasoning", map[string]json.RawMessage{"summary": raw}, override)
			case field == "reasoning":
				members := map[string]json.RawMessage{}
				if json.Unmarshal(raw, &members) != nil {
					members = map[string]json.RawMessage{"effort": raw}
				}
				changed = mergeObjectMembers(b, field, members, override)
			case field == "text":
				changed = mergeObjectMembers(b, field, map[string]json.RawMessage{"verbosity": raw}, override)
			default:
				if override || !b.present(field) {
					b.write()[field] = raw
					changed = true
				}
			}
			if changed {
				*names = append(*names, name)
			}
		}
	}
	set(t.RequestDefaults, false, &report.defaulted)
	set(t.RequestOverrides, true, &report.overridden)
	if t.MaxOutputTokens > 0 && capability != compactDialect {
		field := "max_tokens"
		if capability == "responses" {
			field = "max_output_tokens"
		}
		if !b.present(field) {
			b.setLimit(field, t.MaxOutputTokens, field)
			report.capped = append(report.capped, field)
		} else if capped, err := b.capInt(field, t.MaxOutputTokens); err != nil {
			report.err = err
		} else if capped {
			report.capped = append(report.capped, field)
		}
	}
	return b.out, report
}

// quotaPolicyPayload re-encodes the quota payload of a single-target alias
// (the only shape quotas protect) with that target's policy applied, so a
// reservation counts the output limit the provider will actually receive.
// native selects the Messages/Responses dialect instead of Chat Completions.
//
// It also counts a body without the prompt cache marks the target cannot
// use, which the attempt removes whether or not the policy flag is
// on: the quota profile then sees what the provider receives.
func quotaPolicyPayload(c *config.Config, m *config.Model, ingress string, native bool, body map[string]json.RawMessage, payload []byte) []byte {
	if len(m.Targets) != 1 || body == nil || native && !c.Features["request_parameter_policy"] {
		return payload
	}
	t := m.Targets[0]
	var report parameterReport
	var out map[string]json.RawMessage
	dropped := false
	if native {
		out, report = nativeAttemptParameters(c, t, ingress, body)
	} else {
		for i := range c.Providers {
			if p := c.Providers[i]; p.ID == t.Provider {
				var plan wirePlan
				out, report, plan = planChatAttempt(c, m, t, p.Protocol, ingress, body)
				dropped = plan.cacheDropped
			}
		}
	}
	if report.empty() && !dropped {
		return payload
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return payload
	}
	return encoded
}

// quotaChatWire is the wire API the single target of a quota-protected
// alias will be called with for this canonical body, so the quota
// profile measures the API the attempt actually uses; nil for a target of
// another protocol or an alias quotas do not protect.
func quotaChatWire(c *config.Config, m *config.Model, ingress string, body map[string]json.RawMessage) *quotaWire {
	if len(m.Targets) != 1 || body == nil {
		return nil
	}
	t := m.Targets[0]
	for i := range c.Providers {
		if p := c.Providers[i]; p.ID == t.Provider {
			if _, report, plan := planChatAttempt(c, m, t, p.Protocol, ingress, body); plan.openai {
				return &quotaWire{responses: plan.responses, policyEffortObject: plan.responses && report.effortObject}
			}
		}
	}
	return nil
}

// policyNotApplied reports every entry of target t's policy as not
// applicable, for a route that does not apply it (native generateContent).
func policyNotApplied(c *config.Config, t config.Target) parameterReport {
	var report parameterReport
	if !c.Features["request_parameter_policy"] || !t.HasRequestPolicy() {
		return report
	}
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			report.skipped = append(report.skipped, name)
		}
	}
	for _, name := range sortedPolicyNames(t.RequestDefaults) {
		add(name)
	}
	for _, name := range sortedPolicyNames(t.RequestOverrides) {
		add(name)
	}
	if t.MaxOutputTokens > 0 {
		add("max_output_tokens")
	}
	for _, name := range t.EffectiveDropParameters() {
		add(name)
	}
	return report
}

// strictObject decodes one JSON object into out, refusing unknown members.
func strictObject(raw json.RawMessage, out any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out) == nil && !d.More()
}

// logAttemptAttrs appends the report to an upstream_attempt record.
func logAttemptAttrs(attrs []slog.Attr, report parameterReport) []slog.Attr {
	if report.empty() {
		return attrs
	}
	return append(attrs, report.attrs()...)
}

// inputEstimateFor is the input estimate of body for target t: what the
// target's drop_parameters and presets remove never reaches it, so it is
// not counted, whether a whole field or a member a path names.
// members is the per-field estimate of the unchanged body; it is reused
// when the target removes whole fields only, so a body is measured again
// only for a target whose paths change it.
func inputEstimateFor(members map[string]int64, body map[string]json.RawMessage, t config.Target) int64 {
	drops := t.EffectiveDropParameters()
	paths := false
	for _, name := range drops {
		if strings.ContainsAny(name, ".[") {
			paths = true
			break
		}
	}
	if paths {
		b := newPolicyBody(body)
		var removed []string
		b.drop(drops, &removed)
		if len(removed) > 0 {
			members = estimateInputMembers(b.out)
		}
	}
	var estimate int64
	for member, n := range members {
		if !slices.Contains(drops, member) {
			estimate += n
		}
	}
	return estimate
}

// messagesThinkingBudget says whether a Messages request asks for thinking
// with a token budget (thinking.type "enabled"), the shape the Claude
// models from Opus 4.7 on refuse.
func messagesThinkingBudget(body map[string]json.RawMessage) bool {
	var thinking struct {
		Type string `json:"type"`
	}
	raw, ok := body["thinking"]
	return ok && json.Unmarshal(raw, &thinking) == nil && thinking.Type == "enabled"
}
