package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Content capture administration and reads.
// content_capture:manage covers policies, grants and deletion (the global
// administrator holds it like every control route). What a session reads
// of captured content follows the content permissions of its role, as a
// ladder (content_access.go): content_structure:read, content_sent:read,
// content_reasoning:read, content_media:read and content_received:read.
// The content:read grant stays: given to a named user by another
// named administrator for some teams, it carries all five for those teams.
// The received view always names a person: a shared admin or viewer token
// never reads it.

const (
	contentReadPermission   = "content:read"
	contentManagePermission = "content_capture:manage"
)

func (s *Server) contentCaptureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/content-capture", s.getContentCapture)
	mux.HandleFunc("PUT /api/admin/content-capture/policies/{team}", s.putContentPolicy)
	mux.HandleFunc("DELETE /api/admin/content-capture/policies/{team}", s.deleteContentPolicy)
	mux.HandleFunc("PUT /api/admin/content-capture/readers/{user}", s.putContentReader)
	mux.HandleFunc("DELETE /api/admin/content-capture/readers/{user}", s.deleteContentReader)
	mux.HandleFunc("GET /api/admin/content-captures", s.listContentCaptures)
	mux.HandleFunc("GET /api/admin/content-access", s.getContentAccess)
	mux.HandleFunc("POST /api/admin/content-captures/{id}/reveal", s.revealContentCapture)
	mux.HandleFunc("POST /api/admin/content-captures/{id}/media/{media}", s.revealContentMedia)
	mux.HandleFunc("DELETE /api/admin/content-captures/{id}", s.deleteContentCapture)
	mux.HandleFunc("POST /api/admin/content-captures/delete", s.deleteContentCaptures)
}

// contentReady admits a content capture admin call. Deletion stays open with
// the flag off: turning capture off must never leave an operator unable to
// erase what was already stored.
func (s *Server) contentReady(w http.ResponseWriter, r *http.Request, write, anyFlag bool) (adminSession, bool) {
	if !anyFlag && !s.current(r).Features["content_capture"] {
		problem(w, 404, "feature_disabled", "Content capture is disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	w.Header().Set("Cache-Control", "no-store")
	session, _ := s.readSession(r)
	return session, true
}

// contentReader reads the session's grant for a content read; a storage
// failure refuses the read instead of deciding without the grant.
func (s *Server) contentReader(w http.ResponseWriter, r *http.Request, session adminSession) (*store.ContentReader, bool) {
	grant, err := s.contentGrant(r.Context(), session)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return nil, false
	}
	return grant, true
}

// sessionPermissions is a session's effective permissions. The content
// permissions of its role are part of them; a content:read grant adds the
// grant's own name and, since it carries them for its teams, the five
// content permissions, so the console offers the reader its reads. The
// server still decides every read by team (contentAccessFor).
func (s *Server) sessionPermissions(ctx context.Context, c *config.Config, session adminSession) []string {
	names := effectivePermissionNames(session)
	if !c.Features["content_capture"] {
		return names
	}
	grant, err := s.contentGrant(ctx, session)
	if err != nil || grant == nil {
		return names
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
	}
	for _, name := range append([]string{contentReadPermission}, contentPermissions...) {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// getContentAccess answers what the session reads of captured content: the
// ladder of the built-in roles and, for this session, its permissions by
// team. It is the console's source for labels and for which reads to
// offer; it grants nothing.
func (s *Server) getContentAccess(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	w.Header().Set("Cache-Control", "no-store")
	c := s.current(r)
	var grant *store.ContentReader
	if c.Features["content_capture"] {
		var ok bool
		if grant, ok = s.contentReader(w, r, session); !ok {
			return
		}
	}
	held := func(a contentAccess) []string {
		out := []string{}
		for i, on := range []bool{a.Structure, a.Sent, a.Reasoning, a.Media, a.Received} {
			if on {
				out = append(out, contentPermissions[i])
			}
		}
		return out
	}
	out := map[string]any{"ladder": contentLadder(), "permissions": contentPermissions, "teams": map[string]any{}}
	if corekit.ConsoleRoleGlobal(session.Role) {
		a := contentAccessFor(c, session, nil, "*")
		out["all_teams"] = map[string]any{"level": a.Level(), "permissions": held(a)}
	}
	teams := map[string]any{}
	candidates := append([]string{}, session.TeamIDs...)
	if grant != nil {
		candidates = append(candidates, grant.Teams...)
		if grant.AllTeams && corekit.ConsoleRoleGlobal(session.Role) {
			a := contentAccessFor(c, session, grant, "*")
			out["all_teams"] = map[string]any{"level": a.Level(), "permissions": held(a)}
		}
	}
	for _, team := range candidates {
		// A team outside a scoped session is not listed: the session
		// reads none of it as a team (contentTeams).
		if !corekit.ConsoleRoleGlobal(session.Role) && !corekit.ContainsString(session.TeamIDs, team) {
			continue
		}
		if a := contentAccessFor(c, session, grant, team); a.Any() {
			teams[team] = map[string]any{"level": a.Level(), "permissions": held(a)}
		}
	}
	out["teams"] = teams
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *Server) getContentCapture(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, false, false); !ok {
		return
	}
	ctx := r.Context()
	// With content_capture_evaluation the evaluation capture policies are
	// folded in before the first read, so the page shows the result.
	viewsOn := s.current(r).Features["content_capture_evaluation"]
	s.ensureContentFold(ctx, s.current(r), true)
	overrides, err := s.store.ContentPolicyOverrides(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture policies unavailable", err)
		return
	}
	folds := []store.ContentFold{}
	if viewsOn {
		if folds, err = s.store.ContentFolds(ctx); err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Content capture policies unavailable", err)
			return
		}
	}
	byTeam := map[string]store.ContentPolicyOverride{}
	for _, o := range overrides {
		byTeam[o.Policy.Team] = o
	}
	views := effectiveContentPolicies(s.current(r), byTeam)
	policies := make([]contentPolicyView, 0, len(views))
	for _, v := range views {
		policies = append(policies, v)
	}
	sort.Slice(policies, func(i, j int) bool { return policies[i].Policy.Team < policies[j].Policy.Team })
	readers, err := s.store.ContentReaders(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return
	}
	key := map[string]any{"configured": false}
	keys, keyErr := config.ContentEncryptionKeys(s.current(r).Storage)
	if keyErr == nil && len(keys) > 0 {
		key = map[string]any{"configured": true, "current_ref": keys[0].Ref}
		if len(keys) > 1 {
			key["previous_ref"] = keys[1].Ref
		}
	}
	// content_key_rotation: live record counts per key, so the
	// operator sees when the previous key can be retired.
	if s.current(r).Features["content_key_rotation"] {
		usage, err := s.store.ContentKeyUsage(ctx)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Content key usage unavailable", err)
			return
		}
		if keyErr != nil {
			keys = nil
		}
		key["rotation"] = contentKeyStatus(keys, usage)
	}
	mediaUsage, err := s.store.ContentMediaUsageByTeam(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content media usage unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"enabled": s.current(r).Features["content_capture"],
		// views: request_view, purposes and operations apply
		// (content_capture_evaluation); live_evaluation: rules judge the
		// records kept for evaluation (eval_capture). migrated lists what
		// became of each team's evaluation capture policy.
		"views":           viewsOn,
		"live_evaluation": viewsOn && s.current(r).Features["eval_capture"],
		"migrated":        folds,
		"operations":      config.ContentCaptureOperations,
		"policies":        policies,
		"readers":         readers,
		"key":             key,
		"limits": map[string]int{
			"default_retention_days": config.ContentCaptureDefaultRetentionDays, "max_retention_days": config.ContentCaptureMaxRetentionDays,
			"default_max_bytes": config.ContentCaptureDefaultMaxBytes, "min_max_bytes": config.ContentCaptureMinMaxBytes, "max_max_bytes": config.ContentCaptureMaxMaxBytes,
		},
		// The parts kept beside the request and the answer, each
		// behind its own flag, and what the teams' media uses of its bound.
		"media":       s.current(r).Features["content_capture_media"],
		"reasoning":   s.current(r).Features["content_capture_reasoning"],
		"redaction":   s.current(r).Features["stored_content_redaction"],
		"media_usage": mediaUsage,
		"media_limits": map[string]int64{
			"default_max_items": config.ContentMediaDefaultMaxItems, "max_max_items": config.ContentMediaMaxMaxItems,
			"default_max_item_bytes": config.ContentMediaDefaultMaxItemBytes, "min_max_item_bytes": config.ContentMediaMinMaxItemBytes, "max_max_item_bytes": config.ContentMediaMaxMaxItemBytes,
			"default_max_team_bytes": config.ContentMediaDefaultMaxTeamBytes, "min_max_team_bytes": config.ContentMediaMinMaxTeamBytes, "max_max_team_bytes": config.ContentMediaMaxMaxTeamBytes,
		},
		"ladder": contentLadder(),
	})
}

func (s *Server) putContentPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, true, false); !ok {
		return
	}
	team := r.PathValue("team")
	var in config.ContentCapturePolicy
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.Team != "" && in.Team != team {
		problem(w, 400, "invalid_content_capture_policy", "team in the body must match the path")
		return
	}
	in.Team = team
	in = in.Normalized()
	if err := in.Validate(); err != nil {
		problem(w, 400, "invalid_content_capture_policy", err.Error())
		return
	}
	// identifiers restricts what leaves the gateway: a write that
	// leaves it out keeps what the team's policy says now, so a client
	// written before the field existed never un-hashes a team. Going back
	// to plain is said in words.
	if in.Identifiers == "" {
		current, err := s.currentIdentifiers(r.Context(), s.current(r), team)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Content capture policy update unavailable", err)
			return
		}
		in.Identifiers = current
	}
	if ok, err := s.store.TeamActive(r.Context(), team); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Teams unavailable", err)
		return
	} else if !ok && !yamlContentTeam(s.current(r), team) {
		problem(w, 400, "team_not_found", "Choose an active team")
		return
	}
	if err := s.store.PutContentPolicyOverride(r.Context(), in, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture policy update unavailable", err)
		return
	}
	s.contentCache.invalidate()
	corekit.WriteManagedJSON(w, 200, map[string]any{"policy": in, "source": "console"})
}

func yamlContentTeam(c *config.Config, team string) bool {
	for _, p := range c.ContentCapture.Policies {
		if p.Team == team {
			return true
		}
	}
	for _, k := range c.Keys {
		if k.Team == team {
			return true
		}
	}
	return false
}

func (s *Server) deleteContentPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, true, false); !ok {
		return
	}
	err := s.store.DeleteContentPolicyOverride(r.Context(), r.PathValue("team"), requestIDOf(r))
	if errors.Is(err, store.ErrContentPolicyNotFound) {
		problem(w, 404, "not_found", "No console policy exists for this team")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture policy update unavailable", err)
		return
	}
	s.contentCache.invalidate()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putContentReader(w http.ResponseWriter, r *http.Request) {
	session, ok := s.contentReady(w, r, true, false)
	if !ok {
		return
	}
	// A grant names who gave it: the shared tokens cannot grant, and nobody
	// grants themselves, so a read always involves two named people.
	if session.UserID == "" || session.Bearer {
		problem(w, 403, "content_grant_forbidden", "Only a named console administrator can grant content:read")
		return
	}
	var in struct {
		AllTeams bool     `json:"all_teams"`
		Teams    []string `json:"teams"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	user := r.PathValue("user")
	if user == session.UserID {
		problem(w, 403, "content_grant_forbidden", "An administrator cannot grant content:read to themselves")
		return
	}
	if !safeConsoleUserID.MatchString(user) || in.AllTeams && len(in.Teams) > 0 || !in.AllTeams && len(in.Teams) == 0 || len(in.Teams) > 200 {
		problem(w, 400, "invalid_content_reader", "Name a console user and either all_teams or 1-200 teams")
		return
	}
	seen := map[string]bool{}
	for _, t := range in.Teams {
		if !corekit.SafeIdentityID.MatchString(t) || seen[t] {
			problem(w, 400, "invalid_content_reader", "teams must be distinct team IDs")
			return
		}
		seen[t] = true
	}
	err := s.store.PutContentReader(r.Context(), store.ContentReader{UserID: user, AllTeams: in.AllTeams, Teams: in.Teams}, requestIDOf(r))
	if errors.Is(err, store.ErrConsoleUserNotFound) {
		problem(w, 404, "not_found", "No active console user has this ID")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grant unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"user_id": user, "all_teams": in.AllTeams, "teams": corekit.NonNil(in.Teams)})
}

func (s *Server) deleteContentReader(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, true, true); !ok {
		return
	}
	err := s.store.DeleteContentReader(r.Context(), r.PathValue("user"), requestIDOf(r))
	if errors.Is(err, store.ErrContentReaderNotFound) {
		problem(w, 404, "not_found", "This user has no content reader grant")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content reader grant unavailable", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// contentFilter is the store's scope for the teams of which the session
// reads what need asks for.
func contentFilter(c *config.Config, session adminSession, grant *store.ContentReader, need func(contentAccess) bool) store.ContentCaptureFilter {
	all, teams := contentTeams(c, session, grant, need)
	return store.ContentCaptureFilter{All: all, Teams: teams}
}

// listContentCaptures lists records (metadata, never content) of the teams
// whose structure the session reads, for a request ID or a team.
func (s *Server) listContentCaptures(w http.ResponseWriter, r *http.Request) {
	session, ok := s.contentReady(w, r, false, false)
	if !ok {
		return
	}
	grant, ok := s.contentReader(w, r, session)
	if !ok {
		return
	}
	c := s.current(r)
	q := r.URL.Query()
	f := contentFilter(c, session, grant, func(a contentAccess) bool { return a.Structure })
	f.RequestID, f.Team = q.Get("request_id"), q.Get("team")
	if f.RequestID != "" && !safeRequestID.MatchString(f.RequestID) || f.Team != "" && !corekit.SafeIdentityID.MatchString(f.Team) {
		problem(w, 400, "invalid_request", "request_id and team must be identifiers")
		return
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			problem(w, 400, "invalid_request", "limit must be 1 to 200")
			return
		}
		f.Limit = n
	}
	items, err := s.store.ListContentCaptures(r.Context(), f)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content captures unavailable", err)
		return
	}
	// levels says, by record, what a reveal would show this session.
	levels := map[string]string{}
	for i := range items {
		items[i] = shownCapture(items[i])
		levels[items[i].ID] = contentAccessFor(c, session, grant, items[i].TeamID).Level()
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items, "levels": levels})
}

// shownCapture fills the view and purposes of a record written before they
// existed, for the API: the request as received (when the record holds a
// request at all), for audit. The stored row, which the envelope binds,
// is not changed.
func shownCapture(c store.ContentCapture) store.ContentCapture {
	if c.RequestView == "" {
		c.RequestView = config.ContentViewReceived
		if c.Captured == "response" {
			c.RequestView = contentViewNone
		}
	}
	if len(c.Purposes) == 0 {
		c.Purposes = []string{config.ContentPurposeAudit}
	}
	return c
}

// revealContentCapture is the way captured content leaves the gateway
// outside the evaluation screens: a POST with the console CSRF token (so a
// cross-site page cannot forge an audited read), answered with no-store,
// audited in the same transaction that reads the record. What it answers
// is what the ladder gives the session of the record's team:
//
//   - content_received:read: the request as received;
//   - content_sent:read with content_reasoning:read and content_media:read:
//     the sent view and the answer as they were exchanged, the reasoning
//     part and the list of attachments;
//   - content_sent:read alone: the conversation and the answer as text,
//     with media and reasoning withheld (each permission adds its part);
//   - structure alone: 403; the record's metadata is in the list.
func (s *Server) revealContentCapture(w http.ResponseWriter, r *http.Request) {
	session, ok := s.contentReady(w, r, true, false)
	if !ok {
		return
	}
	grant, ok := s.contentReader(w, r, session)
	if !ok {
		return
	}
	c := s.current(r)
	if all, teams := contentTeams(c, session, grant, contentAccess.Content); !all && len(teams) == 0 {
		problem(w, 403, "content_read_forbidden", "Reading captured content requires a content permission beyond content_structure:read, or a content:read grant")
		return
	}
	// The record is looked up among the teams whose structure the session
	// reads, so a record it may list and not open answers 403, not 404.
	f := contentFilter(c, session, grant, func(a contentAccess) bool { return a.Structure })
	f.ID = r.PathValue("id")
	var access contentAccess
	rec, err := s.store.RevealContentCapture(store.WithAuditActor(r.Context(), corekit.ConsoleActor(session)), f, requestIDOf(r), func(team string) string {
		if access = contentAccessFor(c, session, grant, team); !access.Content() {
			return ""
		}
		return access.Names()
	})
	if errors.Is(err, store.ErrContentCaptureNotFound) {
		if access.Structure {
			problem(w, 403, "content_read_forbidden", "Your permissions cover this record's metadata, not its content")
			return
		}
		problem(w, 404, "not_found", "No captured content with this ID is visible to this reader")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content captures unavailable", err)
		return
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", errContentKeyMissing)
		return
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", err)
		return
	}
	defer clear(plain)
	var doc contentPlain
	if err := json.Unmarshal(plain, &doc); err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decoded", errContentUndecryptable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	corekit.WriteManagedJSON(w, 200, revealView(shownCapture(rec), doc, access))
}

// revealView is a record's content as the access reads it. request is the
// received view and request_sent the sent view (a sent view the guardrails
// left unchanged refers to the received one); a reader without the
// reasoning and media permissions gets input and output as text instead of
// the exchanged bytes. withheld names what the record holds and this
// reader was not shown.
func revealView(rec store.ContentCapture, doc contentPlain, a contentAccess) map[string]any {
	out := map[string]any{"capture": rec, "level": a.Level()}
	withheldParts := []string{}
	// The received body is the exchanged bytes: it may hold inline media,
	// so it takes the received view's permission and the raw ones.
	received := a.Received && a.Raw()
	if doc.Request != nil {
		if received {
			out["request"] = doc.Request
		} else {
			withheldParts = append(withheldParts, "received")
		}
	}
	sent := doc.Sent
	if sent != nil && sent.SameAsReceived && doc.Request != nil {
		// The guardrails left the request as it came: the sent view is the
		// received body. A reader of the sent view alone gets it as such.
		same := *doc.Request
		same.Dialect, same.SameAsReceived = sent.Dialect, received
		if received {
			same.Body = ""
		}
		sent = &same
	}
	switch {
	case a.Raw():
		if sent != nil {
			out["request_sent"] = sent
		}
		if doc.Response != nil {
			out["response"] = doc.Response
		}
		// The same exchange as a list of messages and the answer's text,
		// for a screen that draws a conversation (the trace
		// detail). Nothing this reader was not already handed above.
		if sent != nil && !sent.Truncated {
			if body, err := sideBytes(sent); err == nil {
				if input, ok := evaluationInput(sent.Dialect, body); ok {
					out["conversation"] = projectMessages(input, a)
				}
			}
		}
		if doc.Response != nil {
			if answer, err := sideBytes(doc.Response); err == nil {
				text := string(answer)
				if doc.Response.Format != "stream_text" {
					text = answerText(rec.Operation, answer)
				}
				out["answer"], out["answer_truncated"] = text, doc.Response.Truncated
			}
		}
	case a.Sent:
		// Text only: the conversation with media and reasoning marked as
		// withheld, and the answer's text.
		if sent != nil {
			if body, err := sideBytes(sent); err == nil {
				if input, ok := evaluationInput(sent.Dialect, body); ok && !sent.Truncated {
					out["input"] = projectMessages(input, a)
				} else {
					out["input_unreadable"] = true
				}
			}
		}
		if doc.Response != nil {
			if answer, err := sideBytes(doc.Response); err == nil {
				text := string(answer)
				if doc.Response.Format != "stream_text" {
					text = answerText(rec.Operation, answer)
					if strings.TrimSpace(text) == "" {
						// The same tool calls the transcript and list
						// previews show for an answer without text.
						text = answerToolCalls(rec.Operation, answer)
					}
				}
				out["output"], out["output_truncated"] = text, doc.Response.Truncated
			}
		}
	default:
		if sent != nil || doc.Response != nil {
			withheldParts = append(withheldParts, "sent")
		}
	}
	if doc.Reasoning != nil {
		if a.Reasoning {
			out["reasoning"] = doc.Reasoning
		} else {
			withheldParts = append(withheldParts, "reasoning")
		}
	}
	if len(doc.Media) > 0 {
		if a.Media {
			out["media"] = doc.Media
		} else {
			withheldParts = append(withheldParts, "media")
		}
	}
	out["withheld"] = withheldParts
	return out
}

// revealContentMedia answers one attachment of a record, decrypted, to a
// reader with content_media:read of the record's team: the read API the
// trace detail renders media from. Like a reveal it is a POST with the
// CSRF token, answered with no-store and audited in the transaction that
// reads it. The bytes are served as a download of their stored type with
// nosniff, never as a page.
func (s *Server) revealContentMedia(w http.ResponseWriter, r *http.Request) {
	session, ok := s.contentReady(w, r, true, false)
	if !ok {
		return
	}
	c := s.current(r)
	if !c.Features["content_capture_media"] {
		problem(w, 404, "feature_disabled", "The captured media store is disabled")
		return
	}
	grant, ok := s.contentReader(w, r, session)
	if !ok {
		return
	}
	mediaID := r.PathValue("media")
	if !contentMediaID.MatchString(mediaID) {
		problem(w, 400, "invalid_request", "media must be an attachment ID")
		return
	}
	f := contentFilter(c, session, grant, func(a contentAccess) bool { return a.Media })
	if !f.All && len(f.Teams) == 0 {
		problem(w, 403, "content_read_forbidden", "Reading captured media requires content_media:read")
		return
	}
	f.ID = r.PathValue("id")
	rec, m, err := s.store.RevealContentMedia(store.WithAuditActor(r.Context(), corekit.ConsoleActor(session)), f, mediaID, "media", requestIDOf(r))
	if errors.Is(err, store.ErrContentCaptureNotFound) || errors.Is(err, store.ErrContentMediaNotFound) {
		problem(w, 404, "not_found", "No captured media with this ID is visible to this reader")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Captured media unavailable", err)
		return
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured media cannot be decrypted", errContentKeyMissing)
		return
	}
	plain, err := openContentMedia(keys, rec, m)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured media cannot be decrypted", err)
		return
	}
	defer clear(plain)
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Disposition", "attachment; filename=\""+m.ID+"\"")
	h.Set("Content-Type", servedMediaType(m.ContentType))
	h.Set("Content-Length", strconv.Itoa(len(plain)))
	h.Set("X-Gateway-Media-Kind", m.Kind)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(plain)
}

var contentMediaID = lazyregexp.New(`^cm_[0-9a-f]{32}$`)

// servedMediaType answers a stored type only when it is a plain image or
// audio type; anything else (image/svg+xml can carry script) is served as
// bytes.
func servedMediaType(stored string) string {
	switch stored {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "audio/wav", "audio/mpeg", "audio/mp3", "audio/ogg", "audio/webm", "audio/flac", "audio/aac", "audio/mp4":
		return stored
	}
	return "application/octet-stream"
}

// inlineCaptureMedia puts the stored images of a record back in place of
// their references, as data URLs, for a judge whose evaluator reads images
// (multimodal). The caller is the gateway itself; a failure leaves the
// references, and the judge then reads the text alone.
func (s *Server) inlineCaptureMedia(ctx context.Context, c store.Capture, input json.RawMessage) json.RawMessage {
	if c.Record == nil {
		return input
	}
	keys, err := config.ContentEncryptionKeys(s.config.Load().Storage)
	if err != nil {
		return input
	}
	lctx, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	media, err := s.store.ContentMediaOf(lctx, c.CaptureID, c.TeamID)
	if err != nil {
		return input
	}
	out := string(input)
	for _, m := range media {
		if m.Kind != "image" {
			continue
		}
		plain, err := openContentMedia(keys, *c.Record, m)
		if err != nil {
			continue
		}
		// The stored type is one extractMedia accepted (a plain image
		// type); it is encoded as a JSON string all the same.
		url, err := json.Marshal("data:" + m.ContentType + ";base64," + base64.StdEncoding.EncodeToString(plain))
		clear(plain)
		if err != nil || !contentMediaType.MatchString(m.ContentType) {
			continue
		}
		out = strings.ReplaceAll(out, `"`+contentMediaScheme+m.ID+`"`, string(url))
	}
	return json.RawMessage(out)
}

func (s *Server) deleteContentCapture(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, true, true); !ok {
		return
	}
	id := r.PathValue("id")
	n, err := s.store.DeleteContentCaptures(r.Context(), store.ContentCaptureFilter{ID: id}, requestIDOf(r))
	if errors.Is(err, store.ErrContentCaptureNotFound) {
		problem(w, 404, "not_found", "No captured content has this ID")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture deletion unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"deleted": n})
}

// deleteContentCaptures erases a team's records, optionally of one request
// and older than a time, and answers the count it removed.
func (s *Server) deleteContentCaptures(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.contentReady(w, r, true, true); !ok {
		return
	}
	var in struct {
		Team      string `json:"team"`
		RequestID string `json:"request_id"`
		Before    string `json:"before"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	f := store.ContentCaptureFilter{Team: in.Team, RequestID: in.RequestID}
	if !corekit.SafeIdentityID.MatchString(in.Team) || in.RequestID != "" && !safeRequestID.MatchString(in.RequestID) {
		problem(w, 400, "invalid_request", "team is required; request_id must be an identifier")
		return
	}
	if in.Before != "" {
		t, err := time.Parse(time.RFC3339, in.Before)
		if err != nil {
			problem(w, 400, "invalid_request", "before must be an RFC 3339 time")
			return
		}
		f.Before = t
	}
	n, err := s.store.DeleteContentCaptures(r.Context(), f, requestIDOf(r))
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture deletion unavailable", err)
		return
	}
	// Erasing a team's captured content erases the task text its agent
	// runs kept: the same requests' content, under the same key.
	// A deletion narrowed to one request leaves it: a run is not a request.
	if in.RequestID == "" {
		tasks, err := s.store.DeleteAgentRunTasks(r.Context(), in.Team, f.Before)
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Content capture deletion unavailable", err)
			return
		}
		if tasks > 0 {
			s.log.InfoContext(r.Context(), "agent_run_tasks_deleted", "request_id", requestIDOf(r), "team_id", in.Team, "runs", tasks)
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"deleted": n})
}

// currentIdentifiers is the identifiers value of the team's effective
// policy, read from the store and not from the 30-second cache: the console
// override when there is one, else the YAML entry, else empty.
func (s *Server) currentIdentifiers(ctx context.Context, c *config.Config, team string) (string, error) {
	overrides, err := s.store.ContentPolicyOverrides(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range overrides {
		if o.Policy.Team == team {
			return o.Policy.Identifiers, nil
		}
	}
	for _, p := range c.ContentCapture.Policies {
		if p.Team == team {
			return p.Identifiers, nil
		}
	}
	return "", nil
}
