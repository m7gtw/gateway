package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

var errSystemPromptUnavailable = errors.New("required published system prompt unavailable")

type pristineSystemMessagesKey struct{}
type pristineSystemMessages struct {
	usage    *usageState
	messages json.RawMessage
}

// This check is shared by ingresses, including native paths which never enter
// serveChat. An invalid direct/runtime snapshot cannot silently omit policy.
func (s *Server) systemPromptProfile(w http.ResponseWriter, r *http.Request, m *config.Model, capability string) bool {
	if !config.ModelHasSystemPrompt(m) {
		return true
	}
	if config.ValidateModelSystemPrompt(*m) != nil || capability != "chat" {
		problem(w, 422, "system_prompt_unsupported", "The required system prompt is supported only by an exclusive Chat alias")
		return false
	}
	c := s.current(r)
	if !c.Features["system_prompt"] || !c.Features["prompt_registry"] {
		// gateway:problem-policy a configured mandatory policy is staged when its operational flag or prerequisite is disabled
		problem(w, 503, "system_prompt_unavailable", "Required system prompt is not enabled")
		return false
	}
	return true
}

// Static publications use the existing renderer, never client variables/tags.
func staticSystemPrompt(p config.PromptDefinition) ([]config.PromptMessage, error) {
	if p.SchemaProfile != config.PromptSchemaProfile || len(p.Variables) != 0 || len(p.InputSchema) != 0 {
		return nil, errSystemPromptUnavailable
	}
	for _, m := range p.Messages {
		if m.Role != "system" {
			return nil, errSystemPromptUnavailable
		}
	}
	messages, err := config.RenderPromptJSON(p, json.RawMessage(`{}`))
	if err != nil || len(messages) == 0 {
		return nil, errSystemPromptUnavailable
	}
	return messages, nil
}

// injectSystemMessages preserves every retained raw message byte, including
// tool fields and unknown members. It refuses ambiguous role/member names
// before deciding whether a message is a client system/developer instruction.
func injectSystemMessages(messages []json.RawMessage, system []config.PromptMessage, position string) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(system)+len(messages))
	for _, m := range system {
		if m.Role != "system" {
			return nil, errSystemPromptUnavailable
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	for _, raw := range messages {
		if repeatsMember(raw) {
			return nil, errors.New("ambiguous message members")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return nil, errors.New("invalid message")
		}
		for name := range fields {
			if strings.EqualFold(name, "role") && name != "role" {
				return nil, errors.New("ambiguous message role")
			}
		}
		var role string
		if json.Unmarshal(fields["role"], &role) != nil || role == "" {
			return nil, errors.New("invalid message role")
		}
		if position == "replace" && (role == "system" || role == "developer") {
			continue
		}
		out = append(out, append(json.RawMessage(nil), raw...))
	}
	return out, nil
}
func (s *Server) applySystemPrompt(w http.ResponseWriter, r *http.Request, k *config.Key, call *chatCall) bool {
	p := call.model.SystemPrompt
	if p == nil {
		return true
	}
	if !s.systemPromptProfile(w, r, call.model, "chat") {
		return false
	}
	if k == nil || k.Team == "" || k.Team != p.OwnerTeam {
		problem(w, 403, "system_prompt_forbidden", "The required system prompt is not available to this identity")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "system_prompt_unavailable", "Required system prompt is unavailable", errNoStorage)
		return false
	}
	base, err := s.promptBase(r, p.PromptID, p.OwnerTeam)
	if err != nil {
		s.fail(w, r, 503, "system_prompt_unavailable", "Required system prompt is unavailable", errSystemPromptUnavailable)
		return false
	}
	c := s.current(r)
	var policy *config.PlanEntitlementsConfig
	if c.Features["feature_plan_entitlements"] {
		v := c.EntitlementPolicy()
		policy = &v
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
	defer cancel()
	v, _, err := s.store.PublishedPromptJSONForTeam(ctx, p.PromptID, k.Team, p.Revision, base, policy, []string{"prompt_registry"}, nil, false)
	if errors.Is(err, store.ErrPromptEntitlement) {
		problem(w, 403, "entitlement_forbidden", "The plan does not include the required prompt")
		return false
	}
	if err != nil {
		s.fail(w, r, 503, "system_prompt_unavailable", "Required system prompt is unavailable", errSystemPromptUnavailable)
		return false
	}
	system, err := staticSystemPrompt(v.Prompt)
	if err != nil {
		s.fail(w, r, 503, "system_prompt_unavailable", "Required system prompt publication has an unsupported profile", errSystemPromptUnavailable)
		return false
	}
	messages, err := injectSystemMessages(call.messages, system, p.EffectivePosition())
	if err != nil {
		problem(w, 400, "invalid_request", "Messages must have unambiguous object members and roles")
		return false
	}
	original, err := json.Marshal(call.messages)
	if err != nil {
		problem(w, 400, "invalid_request", "Cannot encode client messages")
		return false
	}
	injected, _ := json.Marshal(messages)
	call.body["messages"] = injected
	payload, err := json.Marshal(call.body)
	if err != nil {
		problem(w, 400, "invalid_request", "Cannot encode request")
		return false
	}
	call.messages, call.quotaPayload, call.original = messages, payload, nil
	if u := usageFor(r); u != nil {
		// Which publication was applied, for the request's span.
		u.promptID, u.promptRevision = p.PromptID, v.Revision
	}
	// Owner identity prevents a derived internal request from accidentally using
	// its parent's pristine snapshot or treating an applied policy as a marker.
	*r = *r.WithContext(context.WithValue(r.Context(), pristineSystemMessagesKey{}, pristineSystemMessages{usage: usageFor(r), messages: original}))
	s.log.InfoContext(r.Context(), "system_prompt_applied")
	return true
}
func pristineFallbackMessages(r *http.Request) (json.RawMessage, bool) {
	v, ok := r.Context().Value(pristineSystemMessagesKey{}).(pristineSystemMessages)
	return append(json.RawMessage(nil), v.messages...), ok && v.usage != nil && v.usage == usageFor(r)
}
