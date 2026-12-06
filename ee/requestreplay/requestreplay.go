// Package requestreplay is the Enterprise request replay (request_replay),
// under the m7gtw Enterprise License.
//
// An operator resends the sent view of a captured request as a new request,
// under the operator's own identity and limits, with origin=replay and a
// link to the request it replays. Behind its own flag (request_replay) and
// permission (requests:replay); it never reuses the original caller's key,
// IDs or budget. When the content was not captured, the replay says so.
package requestreplay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

const flag = "request_replay"

var errNoStorage = errors.New("no database configured")

type module struct{ h eehooks.ReplayHost }

func init() {
	eehooks.ReplayRoutes = append(eehooks.ReplayRoutes, eehooks.ReplayRoute{
		Pattern: "POST /api/admin/requests/{id}/replay",
		Handler: func(h eehooks.ReplayHost) http.HandlerFunc { return (&module{h: h}).replayRequest },
	})
	eehooks.TraceReplays = func(h eehooks.ReplayHost, r *http.Request, spans []store.SpanRow) []store.RequestReplay {
		return (&module{h: h}).traceReplays(r, spans)
	}
}

// routes maps the API shape of a captured sent view to the route a replay
// sends it to; the shape is also the operation its answer is read as.
var routes = map[string]string{"chat": "/v1/chat/completions", "messages": "/v1/messages", "responses": "/v1/responses"}

// replayRequest resends the captured sent view of a request as a new
// request of the operator: POST /api/admin/requests/{id}/replay.
func (m *module) replayRequest(w http.ResponseWriter, r *http.Request) {
	base := r.Context()
	if !m.h.RequireSession(w, r, true) {
		return
	}
	c := m.h.Config(r)
	if !c.Features[flag] || !c.Features["content_capture"] || !m.h.TracingOn(c) {
		m.h.Problem(w, 404, "feature_disabled", "Request replay needs request_replay, content_capture and evaluation_tracing")
		return
	}
	db := m.h.Store()
	if db == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Replay storage unavailable", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !m.h.ValidRequestID(id) {
		m.h.Problem(w, 400, "invalid_request_id", "Invalid request ID")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// A replay spends as a person: never the shared token, a read-only
	// role or a scoped customer credential.
	if !m.h.ReplayPermitted(r) {
		m.h.Problem(w, 403, "role_forbidden", "Replaying a request requires requests:replay in a console session")
		return
	}
	// The record is found among the teams whose sent view the session
	// reads: a replay resends that view and answers what the model said.
	all, readable, ok := m.h.SentContentTeams(w, r)
	if !ok {
		return
	}
	if !all && len(readable) == 0 {
		m.h.Problem(w, 403, "content_read_forbidden", "Replaying a request requires content_sent:read of its team")
		return
	}
	var input struct {
		Team string `json:"team_id"`
		// CaptureID names the record when a team has more than one
		// request with this ID (the trace's request span carries it).
		CaptureID string `json:"capture_id"`
	}
	if r.ContentLength != 0 {
		raw, ok := m.h.ReadAdminJSON(w, r, 1<<10)
		if !ok {
			return
		}
		_ = json.Unmarshal(raw, &input)
	}
	if len(input.Team) > 128 || len(input.CaptureID) > 128 {
		m.h.Problem(w, 400, "invalid_request", "team_id and capture_id are at most 128 characters")
		return
	}
	// The teams, among those the session reads, that hold a record of this
	// request ID: one, or the caller names it. Counted in the query, so a
	// team with many records never hides another.
	f := store.ContentCaptureFilter{All: all, Teams: readable, RequestID: id, Team: input.Team}
	owners, err := db.ContentCaptureTeams(r.Context(), f)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Captured content unavailable", err)
		return
	}
	notCaptured := func() {
		m.h.Problem(w, 409, "content_not_captured", "This request cannot be replayed: its content was not captured, or is not yours to read")
	}
	if len(owners) == 0 {
		notCaptured()
		return
	}
	if len(owners) > 1 {
		m.h.Problem(w, 409, "replay_team_required", "More than one team has a request with this ID: name the team (team_id)")
		return
	}
	f.Team, f.Limit = owners[0], 50
	records, err := db.ListContentCaptures(r.Context(), f)
	if err != nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Captured content unavailable", err)
		return
	}
	// Newest first: the newest record of the team, or the one named.
	var meta store.ContentCapture
	for _, rec := range records {
		if input.CaptureID == "" || rec.ID == input.CaptureID {
			meta = rec
			break
		}
	}
	if meta.ID == "" {
		notCaptured()
		return
	}
	// The team's plan decides too (feature_plan_entitlements).
	if !m.h.KeyTeamFeature(r, meta.TeamID, flag) {
		m.h.Problem(w, 404, "feature_disabled", "Request replay is not available to this team")
		return
	}
	if !m.h.SessionTeamAllowed(w, r, meta.TeamID) {
		return
	}
	sent, found, ok := m.h.ReplaySent(w, r, all, readable, meta.ID)
	if !ok {
		return
	}
	if !found {
		notCaptured()
		return
	}
	refuse := func(reason string) {
		m.h.Problem(w, 409, "content_not_replayable", "This request cannot be replayed: "+reason)
	}
	if !sent.Kept {
		refuse("its record keeps no sent view of the request (the capture policy keeps the received view only)")
		return
	}
	if sent.Truncated {
		refuse("its captured request was cut at the policy's max_bytes")
		return
	}
	route, ok := routes[sent.Dialect]
	if !ok {
		refuse("replay covers Chat Completions, Messages and Responses requests, and this one is " + corekit.BoundText(sent.Dialect, 40))
		return
	}
	if sent.MediaApart {
		refuse("its captured request holds images or audio kept apart from the body")
		return
	}
	// A replay answers in one piece: the stream flag is cleared, nothing
	// else of the request changes.
	var fields map[string]json.RawMessage
	if json.Unmarshal(sent.Body, &fields) != nil {
		refuse("its captured request is not a JSON object")
		return
	}
	delete(fields, "stream")
	delete(fields, "stream_options")
	body, err := json.Marshal(fields)
	if err != nil {
		refuse("its captured request cannot be rebuilt")
		return
	}
	out, err := m.h.ReplayDispatch(base, r, meta.TeamID, id, route, body)
	if err != nil {
		m.h.Fail(w, r, 503, "replay_unavailable", "Inference handler unavailable", err)
		return
	}
	replayID := out.Header.Get("X-Request-Id")
	replayTrace := ""
	if parts := strings.Split(out.Header.Get("traceparent"), "-"); len(parts) == 4 {
		replayTrace = parts[1]
	}
	// The trace of the request the record was captured from: by the
	// record's time, since a team may have used the request ID again.
	originalTrace, _ := db.RequestTraceNear(r.Context(), id, meta.TeamID, meta.OccurredAt)
	// A failed read records no organization, as before the move.
	organization, _ := m.h.RecordedOrganization(r.Context(), meta.TeamID)
	link := store.RequestReplay{ReplayRequestID: replayID, TeamID: meta.TeamID, OrganizationID: organization, OriginalRequestID: id, OriginalTraceID: originalTrace, ReplayTraceID: replayTrace, Actor: m.h.ConsoleActor(r), Status: out.Status}
	if replayID != "" {
		actx, cancel := m.h.AdminStoreContext(context.WithoutCancel(r.Context()), 3*time.Second)
		if err := db.InsertReplay(actx, link, m.h.RequestID(r)); err != nil {
			m.h.Log().ErrorContext(r.Context(), "request_replay_not_recorded", "request_id", m.h.RequestID(r), "replay_request_id", replayID, "error", err)
		}
		cancel()
	}
	answer := out.Body
	if len(answer) > 1<<20 {
		answer = answer[:1<<20]
	}
	result := map[string]any{"replay_of": map[string]string{"request_id": id, "trace_id": originalTrace, "team_id": meta.TeamID}, "request_id": replayID, "trace_id": replayTrace, "status": out.Status, "origin": "replay"}
	if out.Status < 400 {
		result["output"] = corekit.BoundText(m.h.AnswerText(sent.Dialect, answer), 16<<10)
	} else {
		var p struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(answer, &p)
		result["error"] = map[string]string{"code": corekit.BoundText(p.Error.Code, 64), "message": corekit.BoundText(p.Error.Message, 300)}
	}
	m.h.JSON(w, 200, result)
}

// traceReplays lists the replay links of a trace's requests for a reader
// of the trace: what each replays and what replayed it.
func (m *module) traceReplays(r *http.Request, spans []store.SpanRow) []store.RequestReplay {
	requests, teams := []string{}, []string{}
	seenRequest, seenTeam := map[string]bool{}, map[string]bool{}
	own := map[[2]string]bool{}
	for _, sp := range spans {
		if sp.Kind != store.SpanKindRequest {
			continue
		}
		if !seenTeam[sp.TeamID] {
			seenTeam[sp.TeamID] = true
			teams = append(teams, sp.TeamID)
		}
		if sp.RequestID != "" {
			if !seenRequest[sp.RequestID] {
				seenRequest[sp.RequestID] = true
				requests = append(requests, sp.RequestID)
			}
			own[[2]string{sp.TeamID, sp.RequestID}] = true
		}
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	// The spans were read under the reader's team filter: their teams
	// bound the read, so same-ID requests of other teams take no place.
	links, err := m.h.Store().ReplayLinks(ctx, teams, requests)
	if err != nil {
		m.h.Log().WarnContext(r.Context(), "trace_replays_unavailable", "request_id", m.h.RequestID(r), "error", err)
		return nil
	}
	// A link is this trace's when it replays one of its requests (and, a
	// team having used the ID again, this very trace) or is its replay.
	traceID := ""
	if len(spans) > 0 {
		traceID = spans[0].TraceID
	}
	kept := links[:0]
	for _, l := range links {
		original := own[[2]string{l.TeamID, l.OriginalRequestID}] && (l.OriginalTraceID == "" || l.OriginalTraceID == traceID)
		if original || own[[2]string{l.TeamID, l.ReplayRequestID}] {
			kept = append(kept, l)
		}
	}
	return kept
}
