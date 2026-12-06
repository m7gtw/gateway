package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Prompt variants in the Playground (playground_prompt_variants).
//
// The published-prompt API renders only the current publication, with an
// inference key. The Playground's Compare runs several revisions of one
// prompt side by side, so it renders any stored revision the console
// session may read, locally (no provider call, nothing stored), and sends
// each column with the prompt declared. A request span reopened in the
// Playground brings its prompt revision and the variables read back from
// its captured content: a read of content, audited like a reveal.

const playgroundVariantsFlag = "playground_prompt_variants"

func (s *Server) playgroundVariantsReady(w http.ResponseWriter, r *http.Request) bool {
	if !s.promptsEnabled(w, r, false, false) {
		return false
	}
	c := s.current(r)
	if !c.Features["playground"] || !c.Features["playground_prompts"] || !c.Features[playgroundVariantsFlag] {
		problem(w, 404, "feature_disabled", "Prompt variants in the Playground are disabled")
		return false
	}
	return true
}

func promptRevisionFromRequest(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return "", 0, false
	}
	revision, err := strconv.Atoi(r.PathValue("revision"))
	if err != nil || revision < 1 || revision > config.MaxPromptRevisions || strconv.Itoa(revision) != r.PathValue("revision") {
		problem(w, 400, "invalid_revision", "Revision must be 1–100")
		return "", 0, false
	}
	return id, revision, true
}

// renderPromptRevision renders one stored revision of a prompt the session
// may read, with the values it sends: POST
// /api/admin/prompts/{id}/versions/{revision}/render. Neither the values nor
// the result are stored or logged.
func (s *Server) renderPromptRevision(w http.ResponseWriter, r *http.Request) {
	if !s.playgroundVariantsReady(w, r) {
		return
	}
	// A POST of the console: same origin and the session's CSRF token,
	// though it changes nothing.
	if session, _ := s.readSession(r); !s.sameOrigin(r) || (!session.Bearer && !csrfValid(session, r)) {
		problem(w, 403, "forbidden", "CSRF check failed")
		return
	}
	id, revision, ok := promptRevisionFromRequest(w, r)
	if !ok {
		return
	}
	var input struct {
		Variables json.RawMessage `json:"variables"`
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
		if name != "variables" {
			problem(w, 400, "invalid_request", "Unknown render field")
			return
		}
	}
	if !decodeAdminJSONBytes(w, raw, &input) {
		return
	}
	if len(input.Variables) == 0 {
		input.Variables = json.RawMessage(`{}`)
	}
	if config.ValidatePromptVariablesJSON(input.Variables) != nil {
		problem(w, 400, "invalid_request", "Variables must be a bounded JSON object")
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded local render admission intentionally refuses excess work
		problem(w, 503, "overloaded", "Too many concurrent render operations")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	team, err := s.promptReadableTeam(ctx, r, id)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	v, err := s.store.PromptRevisionForTeam(ctx, id, team, revision)
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	if v.Prompt.SchemaProfile == config.PromptJSONSchemaProfile && !s.current(r).Features["prompt_json_schema"] {
		problem(w, 404, "feature_disabled", "Typed prompt schemas are disabled")
		return
	}
	messages, err := config.RenderPromptJSON(v.Prompt, input.Variables)
	switch {
	case errors.Is(err, config.ErrPromptVariableShape):
		problem(w, 400, "invalid_request", "Variables must be an object of strings for flat_strings_v1")
		return
	case err != nil:
		problem(w, 422, "invalid_variables", "Variables violate the revision's profile or output bounds")
		return
	}
	adminJSONResponse(w, map[string]any{"id": id, "team": team, "revision": v.Revision, "content_hash": v.ContentHash, "messages": messages})
}

// requestPromptVariables answers a request's prompt revision and the
// variables read back from its captured content: GET
// /api/admin/prompts/{id}/requests/{request_id}/variables. The request must
// be one of the session's teams, have recorded this prompt with a
// revision, and the session must read the sent view of that team; the read
// of the capture is audited before anything is returned.
func (s *Server) requestPromptVariables(w http.ResponseWriter, r *http.Request) {
	if !s.playgroundVariantsReady(w, r) {
		return
	}
	c := s.current(r)
	if !evaltypes.PromptTrackingOn(c) {
		problem(w, 404, "feature_disabled", "Prompt tracking is disabled")
		return
	}
	id, ok := promptIDFromRequest(w, r)
	if !ok {
		return
	}
	requestID := r.PathValue("request_id")
	if !safeRequestID.MatchString(requestID) {
		problem(w, 400, "invalid_request", "Invalid request ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	session, _ := s.readSession(r)
	var e store.UsageEvent
	var err error
	if corekit.ScopedConsoleRole(session.Role) {
		e, err = s.store.RequestInTeams(ctx, requestID, readerScope(session))
	} else {
		e, err = s.store.Request(ctx, requestID)
	}
	if err != nil || e.PromptID != id || e.PromptRevision < 1 {
		problem(w, 404, "request_not_found", "No request of your teams recorded this prompt revision")
		return
	}
	// The prompt must be the request's own team's.
	v, err := s.store.PromptRevisionForTeam(ctx, id, e.Team, e.PromptRevision)
	if errors.Is(err, store.ErrPromptNotFound) {
		problem(w, 404, "request_not_found", "No request of your teams recorded this prompt revision")
		return
	}
	if err != nil {
		s.promptFailure(w, r, err)
		return
	}
	grant, err := s.contentGrant(ctx, session)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	if !contentAccessFor(c, session, grant, e.Team).Sent {
		problem(w, 403, "content_forbidden", "Reading the request's variables needs content_sent:read for its team")
		return
	}
	out := map[string]any{"prompt_id": id, "revision": e.PromptRevision, "source": e.PromptSource, "team": e.Team, "request_id": requestID}
	// The request's capture in its own team, read as an evaluation
	// surface reads one: the sent view, audited before it is decrypted.
	// A scoped reader reads it within its own reader scope, so a request ID
	// recorded by the team in another organization is never reached.
	scope := []string{e.Team}
	if corekit.ScopedConsoleRole(session.Role) {
		scope = readerScope(session)
	}
	capture, err := s.store.GetCapture(ctx, e.Team, requestID, false, scope)
	if errors.Is(err, store.ErrIdentityNotFound) {
		out["variables"], out["missing"] = map[string]string{}, "the request's content was not captured or has expired"
		adminJSONResponse(w, out)
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Captured content is unavailable", err)
		return
	}
	rctx, err := s.withEvalReader(ctx, c, session, requestIDOf(r))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	if capture.Record == nil {
		// A capture of before has no audit of its own on the evaluation
		// surfaces; this read is audited all the same.
		wctx, wcancel := s.adminStoreContext(context.WithoutCancel(ctx), 3*time.Second)
		err := s.store.AuditCaptureOfBeforeRead(store.WithAuditActor(wctx, corekit.ConsoleActor(session)), capture, requestIDOf(r), "sent")
		wcancel()
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "The read could not be recorded in the audit log", err)
			return
		}
	}
	content, err := s.shownCapture(rctx, capture)
	switch {
	case errors.Is(err, evaltypes.ErrContentForbidden):
		problem(w, 403, "content_forbidden", "Reading the request's variables needs content_sent:read for its team")
		return
	case errors.Is(err, evaltypes.ErrReadNotAudited):
		s.fail(w, r, 503, "storage_unavailable", "The read could not be recorded in the audit log", err)
		return
	case errors.Is(err, evaltypes.ErrCaptureTruncated), errors.Is(err, evaltypes.ErrCaptureNotForEvaluation):
		out["variables"], out["missing"] = map[string]string{}, "the request's sent view was not captured whole"
		adminJSONResponse(w, out)
		return
	case err != nil:
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", err)
		return
	}
	input := content.Input
	values, found := config.ExtractPromptVariables(v.Prompt, evaltypes.SentTextMessages(input))
	switch {
	case len(input) == 0:
		out["variables"], out["missing"] = map[string]string{}, "the request's sent view was not captured whole"
	case !found:
		out["variables"], out["missing"] = map[string]string{}, "the request's messages do not follow the revision's template"
	default:
		out["variables"] = values
	}
	adminJSONResponse(w, out)
}
