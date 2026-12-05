package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type promptRenderVariables map[string]string

func (v *promptRenderVariables) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("variables must be an object of strings")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	result := make(promptRenderVariables, len(values))
	for name, value := range values {
		value = bytes.TrimSpace(value)
		if len(value) == 0 || value[0] != '"' {
			return errors.New("variable values must be strings")
		}
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return err
		}
		result[name] = text
	}
	*v = result
	return nil
}

type promptMutationInput struct {
	Version                 *int64  `json:"version"`
	ExpectedBaseFingerprint *string `json:"expected_base_fingerprint"`
}

// promptMutationTeam is the team whose prompt a publication, revert or
// render names: the request's team parameter, else the only prompt of the
// ID the session may act for among the stored prompts and the YAML
// definition (store.PromptOwnerTeam); several answer 409 prompt_ambiguous.
func (s *Server) promptMutationTeam(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) (string, bool) {
	if team := r.URL.Query().Get("team"); team != "" {
		return team, true
	}
	declared := ""
	for _, p := range s.current(r).Prompts {
		if p.ID == id {
			declared = p.Team
		}
	}
	team, err := s.store.PromptOwnerTeam(ctx, id, "", declared)
	if err != nil {
		s.promptFailure(w, r, err)
		return "", false
	}
	return team, true
}

func (s *Server) promptMutationBase(w http.ResponseWriter, r *http.Request, id, team string, input promptMutationInput) (store.PromptBase, bool) {
	if input.Version == nil || *input.Version < 0 || input.ExpectedBaseFingerprint == nil {
		problem(w, 400, "invalid_version", "Version and expected_base_fingerprint are required")
		return store.PromptBase{}, false
	}
	base, err := s.promptBase(r, id, team)
	if err != nil {
		s.promptFailure(w, r, err)
		return base, false
	}
	if session, _ := s.readSession(r); session.Role != "admin" {
		base.ExpectedFingerprint = input.ExpectedBaseFingerprint
		return base, true
	}
	if *input.ExpectedBaseFingerprint != base.Fingerprint {
		s.promptFailure(w, r, store.ErrPromptBaseChanged)
		return base, false
	}
	return base, true
}

func (s *Server) promptsSave(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, true, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	var input struct {
		promptMutationInput
		Prompt config.PromptDefinition `json:"prompt"`
	}
	if !decodePromptInput(w, r, &input) {
		return
	}
	ctx, cancel, admitted := s.promptWriteContext(w, r)
	if !admitted {
		return
	}
	defer cancel()
	// Prompt events are written in the change's transaction.
	ctx, recorded := s.promptEventContext(ctx, r)
	if team := r.URL.Query().Get("team"); team != "" && team != input.Prompt.Team {
		problem(w, 400, "invalid_request", "The team parameter must name the prompt's team")
		return
	}
	base, ok := s.promptMutationBase(w, r, id, input.Prompt.Team, input.promptMutationInput)
	if !ok {
		return
	}
	if input.Prompt.ID != id {
		problem(w, 400, "invalid_id", "Prompt ID must match its route")
		return
	}
	if input.Prompt.SchemaProfile == config.PromptJSONSchemaProfile && !s.current(r).Features["prompt_json_schema"] {
		problem(w, 404, "feature_disabled", "Typed prompt schemas are disabled")
		return
	}
	if err := config.ValidatePrompt(input.Prompt); err != nil {
		problem(w, 422, "invalid_prompt", err.Error())
		return
	}
	if evaltypes.PromptTrackingOn(s.current(r)) {
		ctx = store.WithUnchangedSaves(ctx)
	}
	state, err := s.store.SavePrompt(ctx, input.Prompt, *input.Version, base, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	s.promptEventsRecorded(r.Context(), recorded())
	adminJSONResponse(w, map[string]any{"version": state.Version, "current_revision": state.CurrentRevision})
}

func (s *Server) promptsPublish(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, true, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	var input struct {
		promptMutationInput
		Revision *int `json:"revision"`
	}
	if !decodePromptInput(w, r, &input) {
		return
	}
	ctx, cancel, admitted := s.promptWriteContext(w, r)
	if !admitted {
		return
	}
	defer cancel()
	// Prompt events are written in the change's transaction.
	ctx, recorded := s.promptEventContext(ctx, r)
	team, ok := s.promptMutationTeam(ctx, w, r, id)
	if !ok {
		return
	}
	base, ok := s.promptMutationBase(w, r, id, team, input.promptMutationInput)
	if !ok {
		return
	}
	minimum := 0
	if session, _ := s.readSession(r); session.Role != "admin" {
		minimum = 1
	}
	if input.Revision == nil || *input.Revision < minimum || *input.Revision > config.MaxPromptRevisions {
		detail := "Revision must be 0–100; zero materializes a new YAML base"
		if minimum == 1 {
			detail = "Choose an existing immutable revision from 1–100"
		}
		problem(w, 400, "invalid_revision", detail)
		return
	}
	state, err := s.store.PublishPrompt(ctx, id, team, *input.Version, *input.Revision, base, telemetry.FromContext(r.Context()).RequestID, store.PromptProfileAccess{JSONSchema: s.current(r).Features["prompt_json_schema"]})
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	s.promptEventsRecorded(r.Context(), recorded())
	if session, _ := s.readSession(r); session.Role != "admin" {
		if syncErr := s.refreshPromptControl(ctx); syncErr != nil {
			s.fail(w, r, 503, "configuration_sync_pending", "Prompt change committed; reload current state before retrying", syncErr)
			return
		}
	}
	adminJSONResponse(w, map[string]any{"version": state.Version, "published_revision": state.PublishedRevision, "current_revision": state.CurrentRevision})
}

func (s *Server) promptsRevert(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, true, false) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	var input promptMutationInput
	if !decodePromptInput(w, r, &input) {
		return
	}
	ctx, cancel, admitted := s.promptWriteContext(w, r)
	if !admitted {
		return
	}
	defer cancel()
	// Prompt events are written in the change's transaction.
	ctx, recorded := s.promptEventContext(ctx, r)
	team, ok := s.promptMutationTeam(ctx, w, r, id)
	if !ok {
		return
	}
	base, ok := s.promptMutationBase(w, r, id, team, input)
	if !ok {
		return
	}
	state, err := s.store.RevertPrompt(ctx, id, team, *input.Version, base, telemetry.FromContext(r.Context()).RequestID)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	s.promptEventsRecorded(r.Context(), recorded())
	if session, _ := s.readSession(r); session.Role != "admin" {
		if syncErr := s.refreshPromptControl(ctx); syncErr != nil {
			s.fail(w, r, 503, "configuration_sync_pending", "Prompt change committed; reload current state before retrying", syncErr)
			return
		}
	}
	adminJSONResponse(w, map[string]any{"version": state.Version, "deleted": state.Deleted, "current_revision": state.CurrentRevision})
}

func (s *Server) promptsRender(w http.ResponseWriter, r *http.Request) {
	if !s.promptsEnabled(w, r, false, true) {
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded local operation admission intentionally refuses work
		problem(w, 503, "overloaded", "Too many concurrent render operations")
		return
	}
	var input struct {
		promptMutationInput
		Variables json.RawMessage `json:"variables"`
	}
	if !decodePromptInputProfile(w, r, &input, true) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	team, ok := s.promptMutationTeam(ctx, w, r, id)
	if !ok {
		return
	}
	base, ok := s.promptMutationBase(w, r, id, team, input.promptMutationInput)
	if !ok {
		return
	}
	revision, messages, err := s.store.RenderPublishedPromptJSON(ctx, id, team, *input.Version, base, input.Variables, store.PromptProfileAccess{JSONSchema: s.current(r).Features["prompt_json_schema"]})
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	adminJSONResponse(w, map[string]any{"id": id, "revision": revision.Revision, "content_hash": revision.ContentHash, "messages": messages})
}
