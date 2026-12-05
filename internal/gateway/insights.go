package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Wasted spend and failure insights (failure_insights): what a
// selection paid for nothing, and the failures it had, as queries over the
// ledger and the spans the gateway already keeps. The wasted spend is
// exact (charge lines and valuations, PostgreSQL); the failures are read
// from whichever span engine holds the spans. Each failure group carries
// a fingerprint and the triage status its team gave it.

const failureInsightsFlag = "failure_insights"

// permInsightsManage changes a failure group's triage status.
const permInsightsManage = "insights:manage"

// insightStatuses are the triage states; open is the default of a group
// no one triaged.
var insightStatuses = map[string]bool{"open": true, "acknowledged": true, "resolved": true, "ignored": true}

const insightMaxRange = 31 * 24 * time.Hour

func (s *Server) insightsReady(w http.ResponseWriter, r *http.Request) (adminSession, []string, bool) {
	session, teams, ok := s.spanReadReady(w, r)
	if !ok {
		return session, nil, false
	}
	c := s.current(r)
	if !c.Features[failureInsightsFlag] || !c.Features["usage_valuation"] {
		problem(w, 404, "feature_disabled", "Wasted spend and failure insights (failure_insights) are disabled")
		return session, nil, false
	}
	return session, teams, true
}

// insightRange reads from and to (RFC 3339); the default is the last 7
// days, the longest 31.
func insightRange(w http.ResponseWriter, r *http.Request) (time.Time, time.Time, bool) {
	to := time.Now().UTC()
	from := to.Add(-7 * 24 * time.Hour)
	q := r.URL.Query()
	if v := q.Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			problem(w, 400, "invalid_request", "to must be an RFC 3339 time")
			return from, to, false
		}
		to = t.UTC()
		from = to.Add(-7 * 24 * time.Hour)
	}
	if v := q.Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			problem(w, 400, "invalid_request", "from must be an RFC 3339 time")
			return from, to, false
		}
		from = t.UTC()
	}
	if !from.Before(to) || to.Sub(from) > insightMaxRange {
		problem(w, 400, "invalid_request", "from must be before to, at most 31 days apart")
		return from, to, false
	}
	return from, to, true
}

// sumDecimals adds exact decimal amounts.
func sumDecimals(values ...string) string {
	total := new(big.Rat)
	for _, v := range values {
		if x, ok := new(big.Rat).SetString(v); ok {
			total.Add(total, x)
		}
	}
	out := total.FloatString(12)
	if strings.Contains(out, ".") {
		out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	}
	return out
}

// wastedSpend answers GET /api/admin/insights/wasted-spend.
func (s *Server) wastedSpend(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.insightsReady(w, r)
	if !ok {
		return
	}
	from, to, ok := insightRange(w, r)
	if !ok {
		return
	}
	// team narrows the read to one team the reader reads (the failures
	// take team: in q).
	if team := r.URL.Query().Get("team"); team != "" {
		named, ok := evalScopeNamed(evaltypes.Scope{All: teams == nil, Teams: teams}, session, team)
		if !ok {
			problem(w, 404, "not_found", "Team not found")
			return
		}
		teams = named
	}
	// Results kept in the analytics store name their failing requests
	// here; the ledger stays in the database.
	var elsewhere []store.FailedResult
	cut := false
	if s.resultsInAnalyticsStore() {
		ch, err := s.resultSinkFor(r.Context(), teams)
		if err == nil {
			elsewhere, err = ch.FailedResults(r.Context(), teams, from, to, store.MaxFailedResults+1)
		}
		if err != nil {
			s.failAs(w, r, "wasted_spend_failed", 503, "analytics_store_unavailable", "Wasted spend unavailable: the analytics store could not be read", err)
			return
		}
		if len(elsewhere) > store.MaxFailedResults {
			elsewhere, cut = elsewhere[:store.MaxFailedResults], true
		}
	}
	groups, err := s.store.WastedSpend(r.Context(), from, to, teams, 10*time.Second, elsewhere...)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || corekit.IsStatementTimeout(err) {
			s.failAs(w, r, "wasted_spend_timeout", 503, "query_timeout", "The wasted spend took too long to read; choose a shorter range", err)
			return
		}
		s.failAs(w, r, "wasted_spend_failed", 503, "storage_unavailable", "Wasted spend unavailable", err)
		return
	}
	type kindTotal struct {
		Kind     string `json:"kind"`
		Items    int64  `json:"items"`
		KnownUSD string `json:"known_usd"`
		Unknown  int64  `json:"unknown"`
	}
	totals := map[string]*kindTotal{}
	order := []string{store.WastedRetries, store.WastedFailed, store.WastedLowQuality}
	for _, k := range order {
		totals[k] = &kindTotal{Kind: k, KnownUSD: "0"}
	}
	var all []string
	var unknown, items int64
	perKind := map[string]int{}
	truncated := cut
	readStore := "database"
	if s.base.Spans.AnalyticsStoreEngine() {
		readStore = "database+analytics_store"
	}
	for _, g := range groups {
		perKind[g.Kind]++
		truncated = truncated || perKind[g.Kind] >= store.MaxWastedSpendGroups
		t := totals[g.Kind]
		t.Items += g.Items
		t.Unknown += g.Unknown
		t.KnownUSD = sumDecimals(t.KnownUSD, g.KnownUSD)
		all = append(all, g.KnownUSD)
		unknown += g.Unknown
		items += g.Items
	}
	byKind := []kindTotal{}
	for _, k := range order {
		byKind = append(byKind, *totals[k])
	}
	state := "known"
	if unknown > 0 {
		// Part of what was paid has no known amount: the total is a floor.
		state = "partial"
	}
	corekit.WriteJSON(w, 200, map[string]any{"from": from, "to": to, "total_known_usd": sumDecimals(all...), "state": state, "items": items, "unknown": unknown,
		"kinds": byKind, "groups": groups, "truncated": truncated, "read_store": readStore})
}

// failureView is one failure group as the API returns it.
type failureView struct {
	store.FailureCell
	Fingerprint string     `json:"fingerprint"`
	Status      string     `json:"status"`
	Note        string     `json:"note,omitempty"`
	Version     int64      `json:"status_version"`
	UpdatedBy   string     `json:"status_updated_by,omitempty"`
	UpdatedAt   *time.Time `json:"status_updated_at,omitempty"`
}

// failureFingerprint names a group across reads: its kind, team and keys.
func failureFingerprint(c store.FailureCell) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{c.Kind, c.Team, c.Provider, c.Model, c.Target, c.Outcome, strconv.Itoa(c.Status), c.ErrorCode, c.Server, c.Tool}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

func (s *Server) explorerFailureCells(ctx context.Context, q store.TraceQuery) ([]store.FailureCell, error) {
	if !s.base.Spans.AnalyticsStoreEngine() {
		return s.store.FailureCells(ctx, q)
	}
	ch, err := s.engineSpansFor(ctx, q.Teams)
	if err != nil {
		return nil, err
	}
	out, err := ch.FailureCells(ctx, q)
	if err != nil && !errors.Is(err, store.ErrTraceQuery) {
		return nil, &copyReadError{Err: err}
	}
	return out, err
}

// insightFailures answers GET /api/admin/insights/failures: the failure
// groups of the range (and of the query q, the trace explorer's language,
// when given), most frequent first, each with its triage status.
func (s *Server) insightFailures(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.insightsReady(w, r)
	if !ok {
		return
	}
	if v := r.URL.Query().Get("scope"); v != "" && v != store.TraceScopeSpans {
		problem(w, 400, "invalid_request", "failure insights read spans: scope is spans or absent")
		return
	}
	q := r.URL.Query()
	q.Set("scope", store.TraceScopeSpans)
	r.URL.RawQuery = q.Encode()
	eq, ok := s.explorerRequest(w, r, session, teams)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	if status != "" && !insightStatuses[status] {
		problem(w, 400, "invalid_request", "status is open, acknowledged, resolved or ignored")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cells, err := s.explorerFailureCells(ctx, eq.query)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	truncated := len(cells) > store.MaxFailureCells
	cells = cells[:min(len(cells), store.MaxFailureCells)]
	fingerprints := make([]string, 0, len(cells))
	for _, c := range cells {
		fingerprints = append(fingerprints, failureFingerprint(c))
	}
	statuses, err := s.store.InsightStatuses(ctx, teams, fingerprints)
	if err != nil {
		s.failAs(w, r, "failure_insights_failed", 503, "storage_unavailable", "Failure insights unavailable", err)
		return
	}
	out := []failureView{}
	counts := map[string]int{"open": 0, "acknowledged": 0, "resolved": 0, "ignored": 0}
	for i, c := range cells {
		v := failureView{FailureCell: c, Fingerprint: fingerprints[i], Status: "open"}
		if c.Examples == nil {
			v.Examples = []string{}
		}
		if st, ok := statuses[c.Team+"/"+v.Fingerprint]; ok {
			v.Status, v.Note, v.Version, v.UpdatedBy = st.Status, st.Note, st.Version, st.UpdatedBy
			at := st.UpdatedAt
			v.UpdatedAt = &at
			// A resolved group that failed again after it was resolved is
			// open again: the failure came back.
			if st.Status == "resolved" && c.LastSeen.After(st.UpdatedAt) {
				v.Status = "open"
			}
		}
		counts[v.Status]++
		if status != "" && v.Status != status {
			continue
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	readStore := "database"
	if s.base.Spans.AnalyticsStoreEngine() {
		readStore = "analytics_store"
	}
	corekit.WriteJSON(w, 200, map[string]any{"from": eq.query.From, "to": eq.query.To, "query": eq.raw, "groups": out, "status_counts": counts,
		"gateway_version": s.config.Load().Telemetry.Resource().ServiceVersion, "truncated": truncated || eq.truncated, "read_store": readStore})
}

// setInsightStatus answers PUT /api/admin/insights/failures/{fingerprint}:
// the triage status of one team's group, audited, at expected_version.
func (s *Server) setInsightStatus(w http.ResponseWriter, r *http.Request) {
	session, _, ok := s.insightsReady(w, r)
	if !ok {
		return
	}
	if !s.requireSession(w, r, true) {
		return
	}
	fingerprint := r.PathValue("fingerprint")
	if len(fingerprint) != 32 || !corekit.HexID(fingerprint, 32) {
		problem(w, 400, "invalid_request", "fingerprint is the group's 32 hex characters")
		return
	}
	var in struct {
		TeamID          string `json:"team_id"`
		Status          string `json:"status"`
		Note            string `json:"note"`
		ExpectedVersion int64  `json:"expected_version"`
	}
	if !decodeCanonical(w, r, &in, map[string]map[string]bool{"team_id": nil, "status": nil, "note": nil, "expected_version": nil}) {
		return
	}
	if !insightStatuses[in.Status] || len([]rune(in.Note)) > 500 || in.ExpectedVersion < 0 {
		problem(w, 400, "invalid_request", "status is open, acknowledged, resolved or ignored; note at most 500 characters")
		return
	}
	if !corekit.SafeIdentityID.MatchString(in.TeamID) {
		problem(w, 400, "invalid_request", "team_id is required")
		return
	}
	// The team is one the session administers (a global administrator:
	// any team), and one whose plan has the feature.
	if session.Role != "admin" && !corekit.ContainsString(corekit.KeyAdminTeams(s.current(r), session), in.TeamID) {
		problem(w, 404, "not_found", "Failure group not found")
		return
	}
	if len(s.scopeWithFeature(r, []string{in.TeamID}, failureInsightsFlag)) != 1 {
		problem(w, 403, "entitlement_forbidden", "Team and organization plans do not include this feature")
		return
	}
	out, err := s.store.SetInsightStatus(store.WithAuditActor(r.Context(), corekit.ConsoleActor(session)), store.InsightStatus{TeamID: in.TeamID, Fingerprint: fingerprint, Status: in.Status, Note: strings.TrimSpace(in.Note)}, in.ExpectedVersion, s.current(r).Features["organizations"], requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "The group's status changed since it was read; read it again")
		return
	case err != nil:
		s.failAs(w, r, "insight_status_failed", 503, "storage_unavailable", "The status could not be saved", err)
		return
	}
	s.log.InfoContext(r.Context(), "insight_status_changed", "request_id", requestIDOf(r), "team", in.TeamID, "fingerprint", fingerprint, "status", in.Status)
	corekit.WriteJSON(w, 200, out)
}
