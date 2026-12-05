package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) publicPromptRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/prompts/{id}", s.getPublishedPrompt)
	mux.HandleFunc("POST /v1/prompts/{id}/render", s.renderPublishedPrompt)
}

type publishedPromptResponse struct {
	ID            string                            `json:"id"`
	Revision      int                               `json:"revision"`
	ContentHash   string                            `json:"content_hash"`
	SchemaProfile string                            `json:"schema_profile,omitempty"`
	Messages      []config.PromptMessage            `json:"messages"`
	Variables     *map[string]config.PromptVariable `json:"variables,omitempty"`
	InputSchema   config.PromptInputSchema          `json:"input_schema,omitempty"`
	// Label is the label a read or render by label resolved;
	// omitted otherwise, so the answer is the answer of before.
	Label string `json:"label,omitempty"`
}

// promptLabelAccepted checks a label asked of the prompt API: the flag on
// and a valid name.
func (s *Server) promptLabelAccepted(w http.ResponseWriter, r *http.Request, label string) bool {
	if !s.current(r).Features[config.PromptLabelsFlag] {
		problem(w, 404, "feature_disabled", "Prompt labels are disabled")
		return false
	}
	if !config.ValidPromptLabel(label) {
		problem(w, 400, "invalid_label", "A label is 1–32 lowercase letters, digits, - or _, starting with a letter")
		return false
	}
	return true
}

func (s *Server) promptAPIKey(w http.ResponseWriter, r *http.Request, render bool) *config.Key {
	w.Header().Set("Cache-Control", "private, no-store")
	c := s.current(r)
	if !c.Features["prompt_registry"] || !c.Features["prompt_api"] || (render && !c.Features["prompt_api_render"]) {
		problem(w, 404, "feature_disabled", "The prompt API operation is disabled")
		return nil
	}
	scope := "prompts:read"
	if render {
		scope = "prompts:render"
	}
	k := s.callerFor(w, r, scope)
	if k == nil {
		return nil
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Prompt access requires a key of an active team")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Prompt storage is unavailable", errNoStorage)
		return nil
	}
	return k
}

func (s *Server) publicPromptFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrPromptProfileDisabled):
		problem(w, 404, "feature_disabled", "Typed prompt schemas are disabled")
	case errors.Is(err, config.ErrPromptVariableShape):
		problem(w, 400, "invalid_request", "Variables must be an object of strings for flat_strings_v1")
	case errors.Is(err, context.DeadlineExceeded):
		s.fail(w, r, 504, "request_timeout", "Published prompt lookup timed out", err)
	case errors.Is(err, store.ErrPromptNotFound), errors.Is(err, store.ErrPromptDisabled), errors.Is(err, store.ErrPromptBaseChanged):
		problem(w, 404, "prompt_not_found", "Published prompt not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "prompt_revision_conflict", "The current published revision does not match")
	case errors.Is(err, store.ErrPromptVariables):
		problem(w, 422, "invalid_variables", "Variables violate the published prompt profile")
	case errors.Is(err, store.ErrPromptEntitlement):
		problem(w, 403, "entitlement_forbidden", "The plan does not include this prompt operation")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Published prompt temporarily unavailable", err)
	}
}

// publishedPromptForKey reads (and with variables renders) the key team's
// published revision, or with a label (prompt_labels) the
// revision that label points at.
func (s *Server) publishedPromptForKey(w http.ResponseWriter, r *http.Request, k *config.Key, id string, revision int, label string, variables *json.RawMessage) (store.PromptVersion, []config.PromptMessage, bool) {
	base, err := s.promptBase(r, id, k.Team)
	if err != nil {
		s.publicPromptFailure(w, r, err)
		return store.PromptVersion{}, nil, false
	}
	c := s.current(r)
	var policy *config.PlanEntitlementsConfig
	if c.Features["feature_plan_entitlements"] {
		p := c.EntitlementPolicy()
		policy = &p
	}
	rights := []string{"prompt_registry", "prompt_api"}
	if variables != nil {
		rights = append(rights, "prompt_api_render")
	}
	if label != "" {
		rights = append(rights, config.PromptLabelsFlag)
	}
	ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
	defer cancel()
	var v store.PromptVersion
	var messages []config.PromptMessage
	if label != "" {
		v, messages, err = s.store.LabeledPromptJSONForTeam(ctx, id, k.Team, label, revision, base, policy, rights, variables, c.Features["prompt_json_schema"])
	} else {
		v, messages, err = s.store.PublishedPromptJSONForTeam(ctx, id, k.Team, revision, base, policy, rights, variables, c.Features["prompt_json_schema"])
	}
	if err != nil {
		s.publicPromptFailure(w, r, err)
		return v, nil, false
	}
	return v, messages, true
}

func (s *Server) getPublishedPrompt(w http.ResponseWriter, r *http.Request) {
	k := s.promptAPIKey(w, r, false)
	if k == nil {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	values, queryErr := url.ParseQuery(r.URL.RawQuery)
	if queryErr != nil {
		problem(w, 400, "invalid_revision", "Malformed query parameters")
		return
	}
	revision, label := 0, ""
	for name, items := range values {
		if (name != "revision" && name != "label") || len(items) != 1 {
			problem(w, 400, "invalid_revision", "Only one optional revision and one optional label are accepted")
			return
		}
		if name == "label" {
			label = items[0]
			if !s.promptLabelAccepted(w, r, label) {
				return
			}
			continue
		}
		var err error
		revision, err = strconv.Atoi(items[0])
		if err != nil || revision < 1 || revision > 100 {
			problem(w, 400, "invalid_revision", "Revision must be 1–100")
			return
		}
	}
	v, _, ok := s.publishedPromptForKey(w, r, k, id, revision, label, nil)
	if !ok {
		return
	}
	s.log.InfoContext(r.Context(), "prompt_api_read", "prompt_id", id, "revision", v.Revision, "label", label)
	variables := v.Prompt.Variables
	if variables == nil {
		variables = map[string]config.PromptVariable{}
	}
	response := publishedPromptResponse{ID: id, Revision: v.Revision, ContentHash: v.ContentHash, SchemaProfile: v.Prompt.SchemaProfile, Messages: v.Prompt.Messages, Variables: &variables, Label: label}
	if v.Prompt.SchemaProfile == config.PromptJSONSchemaProfile {
		response.Variables = nil
		response.InputSchema = v.Prompt.InputSchema
	}
	adminJSONResponse(w, response)
}

func (s *Server) renderPublishedPrompt(w http.ResponseWriter, r *http.Request) {
	k := s.promptAPIKey(w, r, true)
	if k == nil {
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded local render admission intentionally refuses excess work
		problem(w, 503, "overloaded", "Too many concurrent local operations")
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Render does not accept query parameters")
		return
	}
	var input struct {
		Variables json.RawMessage `json:"variables"`
		Revision  json.RawMessage `json:"revision"`
		Label     *string         `json:"label"`
	}
	raw, valid := readAdminJSONObjectDepth(w, r, config.MaxPromptJSONBytes, 24)
	if !valid {
		return
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		problem(w, 400, "invalid_request", "Invalid render object")
		return
	}
	for name := range fields {
		if name != "variables" && name != "revision" && name != "label" {
			problem(w, 400, "invalid_request", "Unknown render field")
			return
		}
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if config.ValidatePromptVariablesJSON(input.Variables) != nil {
		problem(w, 400, "invalid_request", "Variables must be a bounded JSON object")
		return
	}
	revision := 0
	if input.Revision != nil && (json.Unmarshal(input.Revision, &revision) != nil || revision < 1 || revision > 100) {
		problem(w, 400, "invalid_revision", "Revision must be 1–100")
		return
	}
	label := ""
	if input.Label != nil {
		label = *input.Label
		if !s.promptLabelAccepted(w, r, label) {
			return
		}
	}
	v, messages, ok := s.publishedPromptForKey(w, r, k, id, revision, label, &input.Variables)
	if !ok {
		return
	}
	s.log.InfoContext(r.Context(), "prompt_api_rendered", "prompt_id", id, "revision", v.Revision, "label", label)
	// The render token (prompt_tracking) travels in a header:
	// the body's fields are fixed, and the clients check them exactly.
	s.issuePromptRender(w, r, k, id, v.Revision, label)
	adminJSONResponse(w, publishedPromptResponse{ID: id, Revision: v.Revision, ContentHash: v.ContentHash, Messages: messages, Label: label})
}
