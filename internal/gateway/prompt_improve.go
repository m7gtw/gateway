package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Improve a prompt revision (prompt_improve). A suggestion for
// a revision's messages is generated through the chat alias the prompt's
// team chose for it (gateway_prompt_improve_settings; no default: a team
// without a choice has no Improve), as a helper call of that team
// (helper_kind prompt_improve) under its policy, recorded and priced like
// every other call. Nothing is stored: the console shows the suggestion
// as a diff, and accepting it saves a new draft through the ordinary
// save, which never publishes.

const (
	promptImproveFlag        = "prompt_improve"
	helperPromptImprove      = "prompt_improve"
	promptImproveMaxNote     = 2000
	promptImproveMaxTokens   = 4096
	promptImproveCallTimeout = 90 * time.Second
)

func (s *Server) promptImproveReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.promptsEnabled(w, r, write, false) {
		return false
	}
	if !s.current(r).Features[promptImproveFlag] {
		problem(w, 404, "feature_disabled", "Improve is disabled")
		return false
	}
	return true
}

// promptImproveTeams are the teams whose choice the session sees (every
// team for a global administrator) and changes (the teams it administers).
func promptImproveTeams(c *config.Config, session adminSession) (all bool, read, manage []string) {
	if session.Role == "admin" {
		return true, nil, nil
	}
	return false, append([]string{}, session.TeamIDs...), corekit.KeyAdminTeams(c, session)
}

// promptImproveSettings: GET /api/admin/prompt-improve.
func (s *Server) promptImproveSettings(w http.ResponseWriter, r *http.Request) {
	if !s.promptImproveReady(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	all, read, manage := promptImproveTeams(s.current(r), session)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.PromptImproveSettings(ctx, all, read)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Improve settings unavailable", err)
		return
	}
	if manage == nil {
		manage = []string{}
	}
	adminJSONResponse(w, map[string]any{"items": items, "all_teams": all, "manage_teams": manage})
}

// setPromptImproveModel: PUT and DELETE /api/admin/prompt-improve/{team}.
func (s *Server) setPromptImproveModel(w http.ResponseWriter, r *http.Request) {
	if !s.promptImproveReady(w, r, true) {
		return
	}
	c := s.current(r)
	session, _ := s.readSession(r)
	team := r.PathValue("team")
	if !corekit.SafeIdentityID.MatchString(team) {
		problem(w, 400, "invalid_request", "Invalid team ID")
		return
	}
	all, _, manage := promptImproveTeams(c, session)
	if !all && !slices.Contains(manage, team) {
		problem(w, 403, "team_forbidden", "Only a global administrator or an administrator of the team chooses its Improve alias")
		return
	}
	model := ""
	if r.Method == http.MethodPut {
		var in struct {
			Model string `json:"model"`
		}
		raw, ok := readAdminJSONObjectDepth(w, r, 4<<10, 4)
		if !ok || !decodeAdminJSONBytes(w, raw, &in) {
			return
		}
		m, _ := c.ResolveModel(strings.TrimSpace(in.Model))
		if m == nil || m.Disabled || !m.Supports("chat") || m.AutoRoute != nil {
			problem(w, 400, "invalid_model", "Choose an enabled chat alias")
			return
		}
		model = m.ID
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	err := s.store.SetPromptImproveModel(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), team, model, requestIDOf(r))
	if errors.Is(err, store.ErrIdentityNotFound) {
		if model == "" {
			problem(w, 404, "not_found", "The team has no Improve alias to remove")
			return
		}
		problem(w, 404, "team_not_found", "Team not found")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Improve settings unavailable", err)
		return
	}
	if model == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	adminJSONResponse(w, map[string]any{"team": team, "model": model})
}

// promptImproveInstructions is the helper's system message. The template
// language is the registry's: {{name}} placeholders, \{{ for a literal.
const promptImproveInstructions = `You improve prompt templates for a large language model application.
You receive a prompt template as JSON: its messages (role and content) and its declared variables.
Rewrite the contents so the prompt is clearer, more specific and more robust, following the user's note when there is one.
Rules:
- Keep exactly the same number of messages, with the same roles in the same order.
- Keep every {{variable}} placeholder that appears, written exactly as {{name}}, and add no placeholder that is not declared. Every declared variable must still appear at least once.
- Do not invent facts, products, policies or data.
- Write in the language of the original prompt.
Answer only with a JSON object: {"messages":[{"role":"...","content":"..."}],"rationale":"one short paragraph on what changed and why"}.`

// improvePrompt: POST /api/admin/prompts/{id}/versions/{revision}/improve.
func (s *Server) improvePrompt(w http.ResponseWriter, r *http.Request) {
	if !s.promptImproveReady(w, r, true) {
		return
	}
	c := s.current(r)
	id, revision, ok := promptRevisionFromRequest(w, r)
	if !ok {
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	raw, valid := readAdminJSONObjectDepth(w, r, 16<<10, 4)
	if !valid || !decodeAdminJSONBytes(w, raw, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > promptImproveMaxNote || !utf8.ValidString(in.Note) {
		problem(w, 400, "invalid_request", "note is at most 2000 characters")
		return
	}
	session, _ := s.readSession(r)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	team, err := s.promptReadableTeam(ctx, r, id)
	if err != nil {
		cancel()
		s.promptFailure(w, r, err)
		return
	}
	// A scoped writer improves only a prompt its current delegation lets it
	// save: the suggestion is billed to the team, so it needs the same
	// authority as the draft it becomes.
	if session.Role != "admin" {
		if !slices.Contains(session.TeamIDs, team) {
			cancel()
			problem(w, 404, "prompt_not_found", "Prompt or revision not found")
			return
		}
		access, err := s.promptAccess(ctx, r)
		if err != nil {
			cancel()
			s.promptFailure(w, r, err)
			return
		}
		if !access.Prompts[store.PromptRef{Team: team, ID: id}].Write {
			cancel()
			problem(w, 403, "prompt_action_forbidden", "Improving needs the current delegated right to write this prompt")
			return
		}
	}
	v, err := s.store.PromptRevisionForTeam(ctx, id, team, revision)
	if err != nil {
		cancel()
		s.promptFailure(w, r, err)
		return
	}
	if v.Prompt.SchemaProfile == config.PromptJSONSchemaProfile && !c.Features["prompt_json_schema"] {
		cancel()
		problem(w, 404, "feature_disabled", "Typed prompt schemas are disabled")
		return
	}
	entitled, err := s.teamFeatureEntitled(ctx, c, team, promptImproveFlag)
	if err != nil {
		cancel()
		s.fail(w, r, 503, "entitlement_unavailable", "Plan entitlements unavailable", err)
		return
	}
	if !entitled {
		cancel()
		problem(w, 403, "entitlement_forbidden", "The team's plan does not include prompt_improve")
		return
	}
	model, err := s.store.PromptImproveModel(ctx, team)
	cancel()
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 409, "improve_not_configured", "The prompt's team has not chosen a chat alias for Improve")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Improve settings unavailable", err)
		return
	}
	if m, _ := c.ResolveModel(model); m == nil || m.Disabled || !m.Supports("chat") || m.AutoRoute != nil {
		problem(w, 409, "improve_model_unavailable", "The team's Improve alias is not an enabled chat alias any more")
		return
	}
	declared := map[string]any{}
	for name, spec := range v.Prompt.Variables {
		declared[name] = spec
	}
	if props, ok := v.Prompt.InputSchema["properties"].(map[string]any); ok {
		for name := range props {
			declared[name] = "typed"
		}
	}
	original, _ := json.Marshal(map[string]any{"messages": v.Prompt.Messages, "variables": declared})
	user := "Prompt template:\n" + string(original)
	if in.Note != "" {
		user += "\n\nNote from the author:\n" + in.Note
	}
	caller := &config.Key{ID: "console-prompt-improve", Principal: "console-prompt-improve:" + corekit.ConsoleActor(session), Kind: "service_account", Team: team, AllowedModels: []string{model}, Scopes: []string{"route:chat"}}
	// timeout-policy:outbound the improvement model's chat call (promptImproveCallTimeout), not a database step
	cctx, ccancel := context.WithTimeout(r.Context(), promptImproveCallTimeout)
	defer ccancel()
	callID := "improve" + corekit.RandomHex(14)
	rec := s.improveChat(cctx, caller, requestIDOf(r), callID, model, user)
	if rec.Code != http.StatusOK {
		var failure struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &failure)
		// gateway:problem-policy the team's own call was refused or failed; its code is relayed, never its body
		problem(w, 502, "improve_failed", "The Improve call through "+model+" failed ("+http.StatusText(rec.Code)+codeSuffix(failure.Error.Code)+")")
		return
	}
	content, _, _ := evaltypes.ChatContent(rec.Body.Bytes())
	messages, rationale, err := parseImproveSuggestion(content, v.Prompt)
	if err != nil {
		problem(w, 422, "improve_unusable", "The suggestion could not be used: "+err.Error())
		return
	}
	adminJSONResponse(w, map[string]any{"id": id, "team": team, "revision": v.Revision, "model": model, "request_id": callID, "messages": messages, "rationale": rationale})
}

// improveChat is the Improve helper's one model call, made as the team's
// caller for the console request parent.
func (s *Server) improveChat(ctx context.Context, caller *config.Key, parent, requestID, model, user string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": promptImproveMaxTokens,
		"messages":   []map[string]string{{"role": "system", "content": promptImproveInstructions}, {"role": "user", "content": user}},
	})
	return s.internalCall(asHelper(ctx, helperPromptImprove, parent), "POST", "/v1/chat/completions", body, caller, requestID, "X-Gateway-Cache", "bypass")
}

func codeSuffix(code string) string {
	if code == "" || len(code) > 64 {
		return ""
	}
	return ", " + code
}

// parseImproveSuggestion reads the model's JSON answer and keeps it only
// when it is a valid revision of the same prompt: the same roles in the
// same order, every declared variable used and nothing undeclared.
func parseImproveSuggestion(content string, p config.PromptDefinition) ([]config.PromptMessage, string, error) {
	text := strings.TrimSpace(content)
	if start, end := strings.Index(text, "{"), strings.LastIndex(text, "}"); start >= 0 && end > start {
		text = text[start : end+1]
	}
	var out struct {
		Messages  []config.PromptMessage `json:"messages"`
		Rationale string                 `json:"rationale"`
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return nil, "", errors.New("the answer is not the JSON object asked for")
	}
	if len(out.Messages) != len(p.Messages) {
		return nil, "", errors.New("it changes the number of messages")
	}
	for i, m := range out.Messages {
		if m.Role != p.Messages[i].Role {
			return nil, "", errors.New("it changes the roles of the messages")
		}
	}
	next := p
	next.Messages = out.Messages
	if err := config.ValidatePrompt(next); err != nil {
		return nil, "", errors.New("it is not a valid revision of this prompt (" + err.Error() + ")")
	}
	rationale := strings.TrimSpace(out.Rationale)
	if utf8.RuneCountInString(rationale) > 2000 {
		rationale = string([]rune(rationale)[:2000])
	}
	return out.Messages, rationale, nil
}
