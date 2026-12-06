package evals

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/consolesession"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Review automations (flag review_automations). An automation
// is a query of the query language over a team's traces or spans, with a
// destination: a review queue or a dataset of that team. A worker sweeps
// each active automation every review.automations.interval_seconds: it
// lists what the query matches since the last sweep (looking back
// lookback_seconds, so a trace judged minutes after it ended is found),
// samples the matches and adds them, up to max_items in all and daily_cap
// per UTC day. It only looks forward: nothing recorded before it was
// created, changed or resumed is added. At max_items it pauses and says
// why.
//
// An automation has no reader. Its query therefore never searches
// captured content, and a dataset automation, which copies captured
// content into a dataset, does it as its owner (the person who created or
// last changed it): the read is audited in their name and stops when they
// lose content_sent:read of the team.

// automationInput is what a write may set.
type automationInput struct {
	TeamID        string   `json:"team_id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Scope         string   `json:"scope"`
	Query         string   `json:"query"`
	Destination   string   `json:"destination"`
	DestinationID string   `json:"destination_id"`
	SampleRate    *float64 `json:"sample_rate"`
	MaxItems      *int     `json:"max_items"`
	DailyCap      *int     `json:"daily_cap"`
	Status        string   `json:"status"`
}

// automationVisibility is what an automation's query may name: every fact
// of the traffic and its evaluation results. Text parses, so that
// parseAutomationQuery can refuse it with the reason: an automation has no
// reader.
func automationVisibility() querylang.Visibility {
	return querylang.Visibility{Tags: true, Session: true, EndUser: true, Cost: true, Results: true, Spans: true, Text: true}
}

func parseAutomationQuery(scope, q string) (*querylang.Expr, error) {
	e, err := corekit.ParseTraceQuery(scope, q, automationVisibility(), true)
	if err != nil {
		return nil, err
	}
	if e != nil && e.Has(querylang.KindText) {
		return nil, querylang.Errorf("an automation has no reader and never searches captured content: use field:value terms (model, status, fell_back, tag.<name>, evaluation.<name>.assessment, child. and parent. terms)")
	}
	return e, nil
}

// automationTarget is what a match becomes in a queue of the given scope:
// the trace, the span or the session.
func automationTarget(scope, queueScope string) string {
	switch {
	case queueScope == "session":
		return "session"
	case scope == store.TraceScopeSpans:
		return "span"
	}
	return "trace"
}

func (s *module) automationsOn(w http.ResponseWriter, r *http.Request, team string) bool {
	if !s.teamFeatureOn(r.Context(), s.Config(r), evaltypes.ReviewAutomationsFlag, team) {
		s.Problem(w, 404, "feature_disabled", "Automations need the review_automations feature")
		return false
	}
	return true
}

// checkAutomation validates a candidate and its destination for its team.
func (s *module) checkAutomation(ctx context.Context, c *config.Config, a *store.Automation) error {
	if !corekit.ValidName(a.Name, 80) {
		return errors.New("name must be 1-80 characters")
	}
	if utf8.RuneCountInString(a.Description) > 1000 || strings.ContainsRune(a.Description, 0) {
		return errors.New("description is limited to 1000 characters")
	}
	if a.Scope != store.TraceScopeTraces && a.Scope != store.TraceScopeSpans {
		return errors.New("scope is traces or spans")
	}
	if utf8.RuneCountInString(a.Query) > 2000 {
		return errors.New("query is limited to 2000 characters")
	}
	if _, err := parseAutomationQuery(a.Scope, a.Query); err != nil {
		return errors.New("the query cannot be read: " + err.Error())
	}
	if math.IsNaN(a.SampleRate) || a.SampleRate <= 0 || a.SampleRate > 1 {
		return errors.New("sample_rate is above 0 and at most 1")
	}
	if a.MaxItems < 1 || a.MaxItems > config.ReviewMaxAutomationMaxItems {
		return errors.New("max_items is 1 to 100000")
	}
	if a.DailyCap < 0 || a.DailyCap > config.ReviewMaxAutomationMaxItems {
		return errors.New("daily_cap is 0 (none) to 100000")
	}
	if a.Status != "active" && a.Status != "paused" {
		return errors.New("status is active or paused")
	}
	switch a.Destination {
	case "queue":
		q, err := s.Store().GetQueue(ctx, a.DestinationID, false, []string{a.TeamID})
		if err != nil {
			return errors.New("destination queue not found for this team")
		}
		if target := automationTarget(a.Scope, q.Scope); !queueScopeAllows(q.Scope, target) {
			return errors.New("the queue holds " + q.Scope + " items and a " + a.Scope + " automation adds a " + target + ": choose scope " + map[bool]string{true: "spans", false: "traces"}[q.Scope == "span"])
		}
		if !s.reviewOn(ctx, c, a.TeamID) {
			return errors.New("an automation adds traces, spans and sessions to a queue, which needs the review_multi_annotator feature")
		}
		// A trace or a span in a queue is reviewed as an evaluation result
		// on it, as when it is added by hand (queueTargetExists).
		if target := automationTarget(a.Scope, q.Scope); target != "session" {
			if on, err := s.teamResultsOn(ctx, a.TeamID); err != nil {
				return errors.New("the team's features could not be read; try again")
			} else if !on {
				return errors.New("an automation that adds traces or spans to a queue needs the evaluation_results feature for the team")
			}
		}
	case "dataset":
		if _, err := s.Store().GetDataset(ctx, a.DestinationID, false, []string{a.TeamID}); err != nil {
			return errors.New("destination dataset not found for this team")
		}
	default:
		return errors.New("destination is queue or dataset")
	}
	return nil
}

func (s *module) listAutomations(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	if !s.Config(r).Features[evaltypes.ReviewAutomationsFlag] {
		s.Problem(w, 404, "feature_disabled", "Automations need the review_automations feature")
		return
	}
	items, err := s.Store().ListAutomations(r.Context(), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

func (s *module) getAutomation(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.EvalSession(w, r, false)
	if !ok {
		return
	}
	a, err := s.Store().GetAutomation(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.automationsOn(w, r, a.TeamID) {
		return
	}
	corekit.WriteManagedJSON(w, 200, a)
}

func (s *module) createAutomation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	var in automationInput
	if !s.DecodeIdentity(w, r, &in) || !s.ScopeWritableTeam(scope, w, in.TeamID) || !s.automationsOn(w, r, in.TeamID) {
		return
	}
	c := s.Config(r)
	defaults := c.Review.Automations
	a := store.Automation{ID: evaltypes.EvalID("auto"), TeamID: in.TeamID, Name: in.Name, Description: in.Description, Scope: in.Scope, Query: strings.TrimSpace(in.Query), Destination: in.Destination, DestinationID: in.DestinationID,
		SampleRate: defaults.DefaultSampleRate(), MaxItems: defaults.DefaultMaxItems(), DailyCap: defaults.DefaultDailyCap(), Status: in.Status, Owner: corekit.ConsoleActor(session)}
	if a.Scope == "" {
		a.Scope = store.TraceScopeTraces
	}
	if a.Status == "" {
		a.Status = "active"
	}
	if in.SampleRate != nil {
		a.SampleRate = *in.SampleRate
	}
	if in.MaxItems != nil {
		a.MaxItems = *in.MaxItems
	}
	if in.DailyCap != nil {
		a.DailyCap = *in.DailyCap
	}
	if err := s.checkAutomation(r.Context(), c, &a); err != nil {
		s.Problem(w, 400, "invalid_automation", err.Error())
		return
	}
	if !s.automationOwnerReads(w, r, session, a) {
		return
	}
	out, err := s.Store().CreateAutomation(r.Context(), a, defaults.TeamLimit(), s.RequestID(r))
	if errors.Is(err, store.ErrEvalFull) {
		s.Problem(w, 409, "automation_capacity", "This team already keeps the automations it may (review.automations.per_team)")
		return
	}
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, out)
}

// automationOwnerReads refuses a dataset automation whose would-be owner
// does not read the team's captured content: it copies content in their
// name.
func (s *module) automationOwnerReads(w http.ResponseWriter, r *http.Request, session consolesession.Session, a store.Automation) bool {
	if a.Destination != "dataset" {
		return true
	}
	grant, err := s.ContentGrant(r.Context(), session)
	if err != nil {
		s.Fail(w, r, 503, "storage_unavailable", "Content reader grants unavailable", err)
		return false
	}
	if session.UserID == "" || !s.ContentAccessFor(s.Config(r), session, grant, a.TeamID).Sent {
		s.Problem(w, 403, "content_read_forbidden", "A dataset automation copies this team's captured content in your name, which requires a named user with content_sent:read")
		return false
	}
	return true
}

func (s *module) updateAutomation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	a, err := s.Store().GetAutomation(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.automationsOn(w, r, a.TeamID) {
		return
	}
	var in automationInput
	if !s.DecodeIdentity(w, r, &in) {
		return
	}
	if in.TeamID != "" && in.TeamID != a.TeamID {
		s.Problem(w, 400, "invalid_request", "An automation cannot change team")
		return
	}
	next := a
	next.Name, next.Description, next.Query, next.Owner = in.Name, in.Description, strings.TrimSpace(in.Query), corekit.ConsoleActor(session)
	if in.Scope != "" {
		next.Scope = in.Scope
	}
	if in.Destination != "" {
		next.Destination, next.DestinationID = in.Destination, in.DestinationID
	}
	if in.SampleRate != nil {
		next.SampleRate = *in.SampleRate
	}
	if in.MaxItems != nil {
		next.MaxItems = *in.MaxItems
	}
	if in.DailyCap != nil {
		next.DailyCap = *in.DailyCap
	}
	if in.Status != "" {
		next.Status = in.Status
	}
	if err := s.checkAutomation(r.Context(), s.Config(r), &next); err != nil {
		s.Problem(w, 400, "invalid_automation", err.Error())
		return
	}
	if !s.automationOwnerReads(w, r, session, next) {
		return
	}
	if next.Status == "active" && a.Status != "active" && a.Added >= int64(next.MaxItems) {
		s.Problem(w, 409, "cap_reached", "The automation added the "+corekit.Itoa(next.MaxItems)+" items it may (max_items); raise the cap to make it active")
		return
	}
	if next.Status == "active" {
		next.PausedReason = ""
	} else if a.Status == "active" {
		next.PausedReason = "paused_by_user"
	}
	// What it matches or where it sends changed, or it is active again:
	// it starts looking forward from now.
	restart := next.Query != a.Query || next.Scope != a.Scope || next.Destination != a.Destination || next.DestinationID != a.DestinationID || (next.Status == "active" && a.Status != "active")
	out, err := s.Store().UpdateAutomation(r.Context(), next, restart, s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) setAutomationStatus(w http.ResponseWriter, r *http.Request, status string) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	a, err := s.Store().GetAutomation(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if !s.automationsOn(w, r, a.TeamID) {
		return
	}
	next := a
	next.Status = status
	next.PausedReason = ""
	if status == "paused" {
		// Pausing changes nothing else: the owner stays.
		next.PausedReason = "paused_by_user"
	}
	if status == "active" {
		next.Owner = corekit.ConsoleActor(session)
		if a.Added >= int64(a.MaxItems) {
			s.Problem(w, 409, "cap_reached", "The automation added the "+corekit.Itoa(a.MaxItems)+" items it may (max_items); raise the cap to resume it")
			return
		}
		if err := s.checkAutomation(r.Context(), s.Config(r), &next); err != nil {
			s.Problem(w, 400, "invalid_automation", err.Error())
			return
		}
		if !s.automationOwnerReads(w, r, session, next) {
			return
		}
	}
	out, err := s.Store().UpdateAutomation(r.Context(), next, status == "active" && a.Status != "active", s.RequestID(r))
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *module) pauseAutomation(w http.ResponseWriter, r *http.Request) {
	s.setAutomationStatus(w, r, "paused")
}
func (s *module) resumeAutomation(w http.ResponseWriter, r *http.Request) {
	s.setAutomationStatus(w, r, "active")
}

func (s *module) deleteAutomation(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.EvalSession(w, r, true)
	if !ok {
		return
	}
	a, err := s.Store().GetAutomation(r.Context(), r.PathValue("id"), scope.All, scope.Teams)
	if err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	if err := s.Store().DeleteAutomation(r.Context(), a.ID, corekit.ConsoleActor(session), s.RequestID(r)); err != nil {
		s.EvalProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// --- worker ---

const (
	automationTick  = 5 * time.Second
	automationLease = 2 * time.Minute
	// automationLeaseMargin is how long before its lease ends a sweep stops.
	automationLeaseMargin = 10 * time.Second
	automationBatch       = 20
	automationPageSize    = 200
	automationPurgeAge    = 30 * 24 * time.Hour
	// automationMaxWindow bounds how far back one sweep reads when the
	// sweeps before it failed or the worker was down: older matches are
	// passed over rather than read in an ever wider window.
	automationMaxWindow = 24 * time.Hour
)

// reviewAutomationLoop sweeps the due automations, and writes the final
// results a completed review could not write, until ctx ends.
func (s *module) reviewAutomationLoop(ctx context.Context) {
	tick := time.NewTicker(automationTick)
	defer tick.Stop()
	lastPurge := time.Now()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c := s.Running()
		if !c.Features["evals"] {
			continue
		}
		// Once a minute: the final results a completion could not write.
		if ticks++; c.Features[evaltypes.ReviewMultiFlag] && ticks%12 == 0 {
			s.repairReviewFinals(ctx)
		}
		if !c.Features[evaltypes.ReviewAutomationsFlag] {
			continue
		}
		s.sweepAutomations(ctx, c, time.Duration(c.Review.Automations.Interval())*time.Second)
		if time.Since(lastPurge) > time.Hour {
			lastPurge = time.Now()
			if _, err := s.Store().PurgeAutomationMatches(ctx, automationPurgeAge); err != nil && ctx.Err() == nil {
				s.Log().WarnContext(ctx, "review_automation_purge_failed", "error", err)
			}
		}
	}
}

// sweepAutomations runs one sweep of every automation this replica can
// lease whose last sweep is older than every, at most automationBatch, and
// returns how many it ran. Each automation is leased right before its own
// sweep, so a slow one never lets the lease of the next run out.
func (s *module) sweepAutomations(ctx context.Context, c *config.Config, every time.Duration) int {
	done := []string{}
	for len(done) < automationBatch && ctx.Err() == nil {
		a, err := s.Store().LeaseAutomation(ctx, every, automationLease, done)
		if errors.Is(err, store.ErrIdentityNotFound) {
			break
		}
		if err != nil {
			if ctx.Err() == nil {
				s.Log().WarnContext(ctx, "review_automation_lease_failed", "error", err)
			}
			break
		}
		done = append(done, a.ID)
		// timeout-policy:fixed the sweep ends before its lease (automationLease) runs out, so no other replica sweeps the automation at the same time
		sctx, cancel := context.WithTimeout(ctx, automationLease-automationLeaseMargin)
		result := s.sweepAutomation(sctx, c, a)
		cancel()
		if err := s.Store().RecordAutomationSweep(ctx, a.ID, result); err != nil && ctx.Err() == nil {
			s.Log().WarnContext(ctx, "review_automation_record_failed", "automation", a.ID, "error", err)
		}
		if result.PausedReason != "" {
			s.Log().InfoContext(ctx, "review_automation_paused", "automation", a.ID, "team", a.TeamID, "reason", result.PausedReason)
		}
	}
	return len(done)
}

// sweepAutomation adds what one automation matches since its last sweep.
func (s *module) sweepAutomation(ctx context.Context, c *config.Config, a store.Automation) store.AutomationSweep {
	now := time.Now().UTC()
	out := store.AutomationSweep{CursorAt: now}
	failed := func(err error) store.AutomationSweep {
		out.Error, out.Failed = clipError(err), true
		return out
	}
	on, err := s.teamFeature(ctx, c, evaltypes.ReviewAutomationsFlag, a.TeamID)
	if err == nil && on && a.Destination == "queue" {
		on, err = s.teamFeature(ctx, c, evaltypes.ReviewMultiFlag, a.TeamID)
	}
	if err != nil {
		// The team's plan could not be read: a failed sweep, tried again.
		return failed(err)
	}
	if !on {
		// Off for this team: it adds nothing, and nothing recorded
		// meanwhile is added later.
		out.Error, out.Restart = "the review features this automation needs are off for this team", true
		return out
	}
	// total is what the automation may still add in all; today, what it
	// may still add this UTC day. The store decides both again on every
	// add, so two replicas never pass a cap.
	total, today := int64(a.MaxItems)-a.Added, int64(math.MaxInt64)
	if total <= 0 {
		out.PausedReason = "cap_reached"
		return out
	}
	if a.DailyCap > 0 {
		if today = int64(a.DailyCap) - a.AddedToday; today <= 0 {
			// The day's share is in: today's later matches are not kept
			// for tomorrow.
			out.Restart = true
			return out
		}
	}
	expr, err := parseAutomationQuery(a.Scope, a.Query)
	if err != nil {
		out.PausedReason, out.Error = "query_invalid", clipError(err)
		return out
	}
	add, kind, pause, err := s.automationAdder(ctx, c, a)
	if err != nil {
		return failed(err)
	}
	if pause != "" {
		out.PausedReason = pause
		return out
	}
	from := a.CursorAt.Add(-time.Duration(c.Review.Automations.Lookback()) * time.Second)
	if oldest := now.Add(-automationMaxWindow); from.Before(oldest) {
		from = oldest
	}
	if from.Before(a.ActiveFrom) {
		from = a.ActiveFrom
	}
	if !from.Before(now) {
		return out
	}
	teams := []string{a.TeamID}
	resolved, evaluationTruncated, spanTruncated, err := s.ResolveQueryFor(ctx, a.Scope, expr, nil, consolesession.Session{}, teams, teams, from, now)
	if err != nil {
		return failed(err)
	}
	if evaluationTruncated || spanTruncated {
		out.Error = "a term of the query matched more traces than one read holds in this sweep; the sweep added from the ones it read"
	}
	query := store.TraceQuery{Scope: a.Scope, Teams: teams, From: from, To: now, Expr: resolved, Limit: automationPageSize}
	budget := c.Review.Automations.SweepMatches()
	for budget > 0 && total > 0 && today > 0 {
		targets, after, err := s.automationPage(ctx, a, query, kind)
		if err != nil {
			return failed(err)
		}
		for _, t := range targets {
			if budget--; budget < 0 || total <= 0 || today <= 0 {
				break
			}
			// A dataset copies requests: the sample is of the request,
			// whatever span of it matched.
			key := t.id
			if a.Destination == "dataset" {
				key = t.request
			}
			if key == "" || !evaltypes.Sampled(key, a.ID, a.SampleRate) {
				continue
			}
			added, fresh, pause, err := add(t)
			if fresh {
				out.Matched++
			}
			if errors.Is(err, store.ErrAutomationCapped) {
				// Another replica, or an earlier add of this sweep, took
				// the last place: which cap it was is on the row.
				if cur, gerr := s.Store().GetAutomation(ctx, a.ID, true, nil); gerr == nil && cur.Added >= int64(cur.MaxItems) {
					out.PausedReason = "cap_reached"
				} else {
					out.Restart = true
				}
				return out
			}
			if pause != "" {
				out.PausedReason = pause
				return out
			}
			if err != nil {
				return failed(err)
			}
			if added {
				total--
				today--
			}
		}
		if after == nil {
			break
		}
		query.After = after
	}
	switch {
	case total <= 0:
		out.PausedReason = "cap_reached"
	case today <= 0:
		out.Restart = true
	}
	return out
}

func clipError(err error) string {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// automationMatch is one row of a sweep: the target it becomes in a queue
// and the request whose capture a dataset copies.
type automationMatch struct {
	kind, id, request string
}

// automationPage reads one page of what the automation matches, each as a
// target of kind, and the cursor of the next page, nil at the end.
func (s *module) automationPage(ctx context.Context, a store.Automation, q store.TraceQuery, kind string) ([]automationMatch, *store.TraceCursor, error) {
	out := []automationMatch{}
	if a.Scope == store.TraceScopeSpans {
		rows, err := s.ExplorerSpans(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		for _, sp := range rows {
			m := automationMatch{kind: kind, id: sp.TraceID + "/" + sp.SpanID, request: sp.RequestID}
			if kind == "session" {
				m.id = sp.SessionID
			}
			out = append(out, m)
		}
		if len(rows) < q.Limit {
			return out, nil, nil
		}
		last := rows[len(rows)-1]
		after := store.SpanCursor(last)
		return out, &after, nil
	}
	rows, err := s.ExplorerTraces(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	for _, tr := range rows {
		m := automationMatch{kind: kind, id: tr.TraceID, request: tr.RootRequestID}
		if kind == "session" {
			m.id = tr.SessionID
		}
		out = append(out, m)
	}
	if len(rows) < q.Limit {
		return out, nil, nil
	}
	last := rows[len(rows)-1]
	return out, &store.TraceCursor{At: last.FirstAt, ID: last.TraceID, Team: last.TeamID}, nil
}

// automationAdder returns what adds one match to the automation's
// destination and the kind of target a match becomes. It answers a pause
// reason when the destination is gone or no longer takes that kind or, for
// a dataset, when the owner no longer reads the team's content.
func (s *module) automationAdder(ctx context.Context, c *config.Config, a store.Automation) (add func(automationMatch) (added, fresh bool, pause string, err error), kind, pause string, err error) {
	teams := []string{a.TeamID}
	if a.Destination == "queue" {
		q, err := s.Store().GetQueue(ctx, a.DestinationID, false, teams)
		if errors.Is(err, store.ErrIdentityNotFound) {
			return nil, "", "destination_missing", nil
		}
		if err != nil {
			return nil, "", "", err
		}
		// The queue may have changed what it holds since the automation
		// was saved.
		kind := automationTarget(a.Scope, q.Scope)
		if !queueScopeAllows(q.Scope, kind) {
			return nil, "", "destination_scope_changed", nil
		}
		if kind != "session" {
			on, err := s.teamResultsOn(ctx, a.TeamID)
			if err != nil {
				return nil, "", "", err
			}
			if !on {
				return nil, "", "evaluation_results_off", nil
			}
		}
		// The items record the organization the team is in as they are
		// added.
		organization, err := s.RecordedOrganization(ctx, q.TeamID)
		if err != nil {
			return nil, "", "", err
		}
		return func(m automationMatch) (bool, bool, string, error) {
			added, fresh, err := s.Store().AutomationQueueItem(ctx, a, m.kind, m.id, q.AnnotatorsPerItem, organization)
			return added, fresh, "", err
		}, kind, "", nil
	}
	d, err := s.Store().GetDataset(ctx, a.DestinationID, false, teams)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return nil, "", "destination_missing", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	owner, err := s.Store().GetActiveConsoleUser(s.CustomRoleContext(ctx), a.Owner)
	if errors.Is(err, store.ErrIdentityNotFound) {
		return nil, "", "owner_inactive", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	session, ok := s.sessionOfConsoleUser(c, owner)
	if !ok {
		return nil, "", "owner_inactive", nil
	}
	rctx, err := s.WithEvalReader(ctx, c, session, "automation:"+a.ID)
	if err != nil {
		return nil, "", "", err
	}
	return func(m automationMatch) (bool, bool, string, error) {
		if m.request == "" {
			return false, false, "", nil
		}
		if seen, err := s.Store().AutomationMatched(ctx, a.ID, "request", m.request); err != nil || seen {
			return false, false, "", err
		}
		item, err := s.captureDatasetItem(rctx, d, m.request, true, false, teams)
		var schema datasetSchemaError
		switch {
		case errors.Is(err, evaltypes.ErrContentForbidden):
			return false, false, "owner_cannot_read_content", nil
		case errors.Is(err, evaltypes.ErrReadNotAudited):
			return false, false, "", err
		case errors.As(err, &schema), errors.Is(err, store.ErrIdentityNotFound), errors.Is(err, errCaptureTeam), errors.Is(err, evaltypes.ErrCaptureTruncated), errors.Is(err, evaltypes.ErrCaptureNotForEvaluation), errors.Is(err, errCaptureUnreadable):
			// No capture to copy (not captured, expired, truncated or
			// outside the dataset's schema): remembered, never retried.
			return false, true, "", s.Store().RememberAutomationMatch(ctx, a.ID, "request", m.request)
		case err != nil:
			return false, false, "", err
		}
		// The place under the caps first, then the item; a failed write
		// gives the place back and forgets the match, for the next sweep.
		fresh, err := s.Store().ReserveAutomationMatch(ctx, a.ID, "request", m.request)
		if err != nil || !fresh {
			return false, false, "", err
		}
		// With experiment_traces the automation's write is a version of
		// the dataset like any other, in its owner's name.
		write := store.DatasetWrite{}
		if s.teamExperimentTraces(ctx, d.TeamID) {
			write = store.DatasetWrite{Record: true, Actor: corekit.BoundText("automation:"+a.ID, 256), Source: "capture"}
			item.Source, item.CreatedBy = "capture", write.Actor
		}
		if _, err := s.Store().WriteDatasetItems(ctx, d.ID, []store.EvalDatasetItem{item}, nil, write); err != nil {
			if rerr := s.Store().ReleaseAutomationMatch(ctx, a.ID, "request", m.request, true); rerr != nil {
				s.Log().WarnContext(ctx, "review_automation_release_failed", "automation", a.ID, "error", rerr)
			}
			return false, false, "", err
		}
		return true, true, "", nil
	}, "request", "", nil
}
