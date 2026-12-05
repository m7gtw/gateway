package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Provider tools that name their own model.
//
// Some provider-side tools make the provider call a second model inside the
// same request: the Anthropic advisor tool (advisor_20260301) names the
// advisor model, and the OpenAI Responses image_generation tool names the
// image model. The top-level model is checked against the key, the team and
// the organization; the model inside such a tool is a second model the
// request reaches, so it is checked the same way:
//
//   - the name is a gateway model name, resolved through the key's allowlist
//     (which already carries the team and organization ceilings) and the
//     aliases, exactly like the top-level model; a name the caller may not
//     use is refused with model_forbidden, an unknown one with
//     model_not_found, both naming the tool;
//   - the resolved model must serve the tool's capability and have a target
//     at the provider of every target of the request (the provider calls the
//     tool's model itself, in the same account); each attempt then sends the
//     tool with that target's provider model name;
//   - the request ceilings bound the advisor's output (its own
//     max_tokens), and a ceiling the tool cannot honour refuses the request;
//   - a budget or token reservation holds the worst case of every model the
//     request reaches, each at its own rate, and settles each part the
//     answer reports (quota_tool_models.go);
//   - any other tool that names a model, on any route, is refused: the
//     gateway cannot resolve, price or rewrite it.
//
// There is no flag: this is an authorization check.

// toolModelRef is one tool of a request that names a model.
type toolModelRef struct {
	index  int
	kind   string
	fields map[string]json.RawMessage
	model  *config.Model
}

// toolModelPlan rewrites the tools of every attempt of one request.
type toolModelPlan struct {
	refs    []toolModelRef
	ceiling *requestCeiling
	cfg     *config.Config
}

// advisorMinimumOutput is the smallest max_tokens the advisor tool accepts.
const advisorMinimumOutput = 1024

// requestToolModels lists the tools of body that carry a model member. ok is
// false when tools is not an array of objects or a model is not a non-empty
// string; a body without tools has none.
func requestToolModels(body map[string]json.RawMessage) (tools []json.RawMessage, refs []toolModelRef, reason string) {
	raw, present := body["tools"]
	if !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil, ""
	}
	if json.Unmarshal(raw, &tools) != nil {
		// Not an array: nothing here is a tool the provider would run;
		// the provider refuses the shape itself.
		return nil, nil, ""
	}
	for i, item := range tools {
		var fields map[string]json.RawMessage
		if json.Unmarshal(item, &fields) != nil || fields == nil {
			continue
		}
		modelRaw, names := fields["model"]
		if !names {
			continue
		}
		var name string
		if json.Unmarshal(modelRaw, &name) != nil || name == "" {
			return nil, nil, fmt.Sprintf("tools[%d].model must be a model name", i)
		}
		var kind string
		_ = json.Unmarshal(fields["type"], &kind)
		refs = append(refs, toolModelRef{index: i, kind: kind, fields: fields})
	}
	return tools, refs, ""
}

func (ref toolModelRef) label() string {
	kind := ref.kind
	if kind == "" {
		kind = "untyped"
	}
	return fmt.Sprintf("tool %s (tools[%d].model)", kind, ref.index)
}

func (ref toolModelRef) name() string {
	var name string
	_ = json.Unmarshal(ref.fields["model"], &name)
	return name
}

// toolModelCapability is the capability the model a tool names must serve,
// "" for a tool whose model the gateway cannot resolve on this route.
func toolModelCapability(capability, kind string) string {
	switch {
	case capability == "messages" && strings.HasPrefix(kind, "advisor_"):
		return "messages"
	case capability == "responses" && kind == "image_generation":
		return "images"
	}
	return ""
}

// refuseToolModels refuses, on a route with no tool whose model the gateway
// resolves (Chat Completions, Gemini), a body whose tools name a model.
func refuseToolModels(w http.ResponseWriter, route string, body map[string]json.RawMessage) bool {
	_, refs, reason := requestToolModels(body)
	if reason != "" {
		problem(w, 400, "invalid_request", reason)
		return true
	}
	if len(refs) > 0 {
		problem(w, 422, "tool_model_unsupported", "The "+refs[0].label()+" names a model; "+route+" has no provider tool whose model the gateway can authorize and price")
		return true
	}
	return false
}

func toolModelForbidden(w http.ResponseWriter, k *config.Key, ref toolModelRef) {
	if corekit.ContainsString(k.TeamExcluded, ref.name()) {
		problem(w, 403, "model_forbidden", "The model named by the "+ref.label()+" is outside the team policy of this key")
		return
	}
	problem(w, 403, "model_forbidden", "The model named by the "+ref.label()+" is not allowed for this key")
}

// admitToolModels checks every model a native Messages or Responses body
// names inside a tool, before the model rate counter, quota, guardrails or
// any provider call. It answers the refusal itself and returns a nil plan
// for a body without such tools.
func (s *Server) admitToolModels(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, capability string, body map[string]json.RawMessage) (*toolModelPlan, bool) {
	_, refs, reason := requestToolModels(body)
	if reason != "" {
		problem(w, 400, "invalid_request", reason)
		return nil, false
	}
	if len(refs) == 0 {
		return nil, true
	}
	c := s.current(r)
	plan := &toolModelPlan{cfg: c}
	if c.Features[config.RequestCeilingsFlag] {
		ceiling, ok := s.requestCeilingFor(w, r, k, body)
		if !ok {
			return nil, false
		}
		plan.ceiling = ceiling
	}
	translated := translatedAlias(c, model, capability)
	for _, ref := range refs {
		wanted := toolModelCapability(capability, ref.kind)
		if wanted == "" {
			problem(w, 422, "tool_model_unsupported", "The "+ref.label()+" names a model the gateway cannot authorize and price on this route")
			return nil, false
		}
		name := ref.name()
		if !allowed(k, name) {
			toolModelForbidden(w, k, ref)
			return nil, false
		}
		named, _ := c.ResolveModel(name)
		if named == nil || named.Disabled {
			problem(w, 404, "model_not_found", "Unknown model named by the "+ref.label())
			return nil, false
		}
		if named.AutoRoute != nil {
			problem(w, 422, "tool_model_unsupported", "The "+ref.label()+" names an auto-routed alias; name the model that serves it")
			return nil, false
		}
		if !named.Supports(wanted) {
			problem(w, 422, "capability_unsupported", "The model named by the "+ref.label()+" does not support "+wanted)
			return nil, false
		}
		if !s.requireModelFeatures(w, r, k, named, wanted) {
			return nil, false
		}
		if plan.ceiling.caps() {
			switch {
			case wanted != "messages":
				problem(w, 422, "request_ceiling_unsupported", "A request ceiling applies to this caller and the "+ref.label()+" cannot be capped; remove the tool or the ceiling")
				return nil, false
			case plan.ceiling.effort != "":
				problem(w, 422, "request_ceiling_unsupported", "An effort ceiling applies to this caller and the "+ref.label()+" has no effort control; remove the tool or the ceiling")
				return nil, false
			case plan.ceiling.maxOutput > 0 && plan.ceiling.maxOutput < advisorMinimumOutput:
				problem(w, 422, "request_ceiling_unsupported", "The output ceiling of this caller ("+strconv.Itoa(plan.ceiling.maxOutput)+" tokens) is below the "+strconv.Itoa(advisorMinimumOutput)+" the "+ref.label()+" requires")
				return nil, false
			}
		}
		// A translated alias refuses provider tools in its decoder; the
		// target mapping below is for the native wire.
		if !translated {
			for _, t := range model.Targets {
				if _, ok := toolTarget(named, t.Provider); !ok {
					problem(w, 422, "tool_model_unavailable", "The model named by the "+ref.label()+" has no target at provider "+t.Provider+", which serves this request")
					return nil, false
				}
			}
		}
		ref.model = named
		plan.refs = append(plan.refs, ref)
	}
	if u := usageFor(r); u != nil {
		u.toolModels = plan.refs
	}
	return plan, true
}

// toolTarget is the first target of m at provider.
func toolTarget(m *config.Model, provider string) (config.Target, bool) {
	for _, t := range m.Targets {
		if t.Provider == provider {
			return t, true
		}
	}
	return config.Target{}, false
}

// forTarget is body with every model-naming tool rewritten for one attempt:
// the provider model name of the named model's target at provider, and the
// advisor's max_tokens under the output ceiling. It reads the attempt's own
// tools (a target's request policy may have changed them since admission);
// a name admission did not check is refused. Each such tool is sent as the
// gateway re-encoded it, so a repeated member inside it cannot carry a
// second name past the check.
func (p *toolModelPlan) forTarget(provider string, body map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if p == nil || len(p.refs) == 0 {
		return body, nil
	}
	tools, refs, reason := requestToolModels(body)
	if reason != "" {
		return body, errors.New(reason)
	}
	if len(refs) == 0 {
		return body, nil
	}
	for _, ref := range refs {
		var named *config.Model
		for _, admitted := range p.refs {
			if admitted.kind == ref.kind && admitted.name() == ref.name() {
				named = admitted.model
				break
			}
		}
		if named == nil {
			return body, fmt.Errorf("the %s was not admitted for this request", ref.label())
		}
		target, ok := toolTarget(named, provider)
		if !ok {
			return body, fmt.Errorf("the model named by the %s has no target at provider %s", ref.label(), provider)
		}
		fields := maps.Clone(ref.fields)
		fields["model"], _ = json.Marshal(target.Model)
		if p.ceiling != nil && p.ceiling.maxOutput > 0 && toolModelCapability("messages", ref.kind) == "messages" {
			limit := p.ceiling.maxOutput
			if max := targetOutputMaximum(p.cfg, target); max > 0 && max < limit {
				limit = max
			}
			if current, ok := wholeNumber(fields["max_tokens"]); !ok || current > limit {
				fields["max_tokens"], _ = json.Marshal(limit)
			}
		}
		encoded, err := json.Marshal(fields)
		if err != nil {
			return body, err
		}
		tools[ref.index] = encoded
	}
	encoded, err := json.Marshal(tools)
	if err != nil {
		return body, err
	}
	out := maps.Clone(body)
	out["tools"] = encoded
	return out, nil
}

// passthroughToolModel reports whether an opaque passthrough body carries a
// top-level tools array (any occurrence, a repeated member included) with an
// entry that names a model. The body is otherwise never decoded.
func passthroughToolModel(payload []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return false
		}
		if tok != "tools" {
			continue
		}
		var tools []json.RawMessage
		if json.Unmarshal(value, &tools) != nil {
			continue
		}
		for _, item := range tools {
			if objectHasMember(item, "model") {
				return true
			}
		}
	}
	return false
}

// objectHasMember reports whether raw is a JSON object with a member name,
// counting every occurrence of a repeated one.
func objectHasMember(raw json.RawMessage, name string) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if tok == name {
			return true
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return false
		}
	}
	return false
}
