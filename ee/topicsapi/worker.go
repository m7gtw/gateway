package topicsapi

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The Topics worker. One loop per replica; each map is worked by one
// replica at a time under a lease on its row. A tick of a map: check the
// budget, select the units that became ready, summarise a batch of them
// (assigning each to the published topics as it goes), and fit when a fit
// is due. Every step is resumable: the selection has a watermark, a unit
// has a state, a fit publishes in one transaction.

const (
	// topicMapsPerTick bounds the maps a replica works in one tick.
	topicMapsPerTick = 4
	// topicSelectPage and topicSelectMax bound one selection read.
	topicSelectPage = 200
	topicSelectMax  = 10000
	// topicUnitAttempts bounds the summary attempts of a unit.
	topicUnitAttempts = 3
	// topicUnitTimeout bounds one attempt of a unit; a started attempt
	// holds its unit a minute longer, so no other pass starts it again
	// while it may still run.
	topicUnitTimeout = 3 * time.Minute
	// topicTurnsPerUnit bounds the captured requests a transcript reads,
	// the latest ones.
	topicTurnsPerUnit = 8
	// topicLongUnit: a unit still receiving spans after this long is
	// taken as it is, so one endless trace never holds the watermark.
	topicLongUnit = time.Hour
)

// topicsWorkerLoop runs until ctx ends. With both flags off it does
// nothing: no read, no model call.
func (s *module) topicsWorkerLoop(ctx context.Context) {
	for {
		interval := config.TopicsDefaultWorkerInterval
		if c := s.Running(); !s.Idle() && s.Store() != nil && (s.topicsOn(c) || c.Features[topicsFindingsFlag]) {
			set := s.workerTopicSettings(ctx)
			interval = set.Applied.WorkerInterval
			st := s.st()
			st.passMu.Lock()
			if s.topicsOn(c) {
				s.topicsTick(ctx, c, set.Applied)
			}
			s.findingsTick(ctx, c, set.Applied)
			st.passMu.Unlock()
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// topicsTick works the maps this replica can claim, mirrors assignments
// to the analytics store engine and, once an hour, purges what expired. It
// returns how many maps it worked.
func (s *module) topicsTick(ctx context.Context, c *config.Config, set config.AppliedTopics) int {
	maps, err := s.Store().ClaimTopicMaps(ctx, s.WorkOwner(), topicMapsPerTick)
	if err != nil {
		if ctx.Err() == nil {
			s.Log().ErrorContext(ctx, "topics_claim_failed", "error", err)
		}
		return 0
	}
	var wg sync.WaitGroup
	for _, m := range maps {
		wg.Add(1)
		go func(m store.TopicMap) {
			defer wg.Done()
			defer s.recoverWorker("topicsWorkerLoop")
			more := s.workTopicMap(ctx, c, set, m)
			rest := set.WorkerInterval
			if more {
				rest = 0
			}
			rctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := s.Store().ReleaseTopicMap(rctx, m.ID, s.WorkOwner(), rest); err != nil {
				s.Log().WarnContext(ctx, "topics_release_failed", "map", m.ID, "error", err)
			}
		}(m)
	}
	wg.Wait()
	s.mirrorTopicAssignments(ctx)
	st := s.st()
	st.mu.Lock()
	due := time.Since(st.purgeAt) > time.Hour
	if due {
		st.purgeAt = time.Now()
	}
	st.mu.Unlock()
	if due {
		retention := time.Duration(set.RetentionDays) * 24 * time.Hour
		if n, err := s.Store().PurgeTopics(ctx, retention, 5000); err != nil && ctx.Err() == nil {
			s.Log().ErrorContext(ctx, "topics_purge_failed", "error", err)
		} else if n > 0 {
			s.Log().InfoContext(ctx, "topics_purged", "summaries", n)
		}
		s.purgeTopicMirror(ctx, retention)
	}
	return len(maps)
}

// mirrorTopicAssignments copies new and changed assignments to the
// analytics store when it holds the spans: the explorer's topic term and
// the per-topic figures read them there.
func (s *module) mirrorTopicAssignments(ctx context.Context) {
	if !s.Base().Spans.AnalyticsStoreEngine() {
		// No copy to clean: the erased units' IDs are not kept for it.
		if err := s.Store().DropTopicMirrorErasures(ctx); err != nil && ctx.Err() == nil {
			s.Log().WarnContext(ctx, "topics_mirror_erasures_drop_failed", "error", err)
		}
		return
	}
	ch, err := s.EngineSpans()
	if err != nil {
		return
	}
	st := s.st()
	st.mu.Lock()
	ready := st.mirrorSchema
	st.mu.Unlock()
	if !ready {
		if err := ch.EnsureTopicSchema(ctx); err != nil {
			s.Log().WarnContext(ctx, "topics_mirror_schema_failed", "error", err)
			return
		}
		st.mu.Lock()
		st.mirrorSchema = true
		st.mu.Unlock()
	}
	// What the database erased goes first: a unit an end user's erasure
	// removed, or a reset, must not stay readable here.
	if erasures, err := s.Store().PendingTopicMirrorErasures(ctx, 100); err == nil {
		for _, e := range erasures {
			if err := ch.EraseTopicAssignments(ctx, e); err != nil {
				s.Log().WarnContext(ctx, "topics_mirror_erase_failed", "error", err)
				return
			}
			if err := s.Store().DoneTopicMirrorErasure(ctx, e.ID); err != nil {
				return
			}
		}
	}
	for pass := 0; pass < 20 && ctx.Err() == nil; pass++ {
		rows, err := s.Store().UnmirroredTopicAssignments(ctx, 2000)
		if err != nil || len(rows) == 0 {
			return
		}
		if err := ch.InsertTopicAssignments(ctx, rows); err != nil {
			s.Log().WarnContext(ctx, "topics_mirror_failed", "rows", len(rows), "error", err)
			return
		}
		if err := s.Store().MarkTopicAssignmentsMirrored(ctx, rows); err != nil {
			return
		}
		if len(rows) < 2000 {
			return
		}
	}
}

// purgeTopicMirror follows the database's purge in the analytics store's
// copy: maps that are gone, and live maps' units past the retention.
func (s *module) purgeTopicMirror(ctx context.Context, retention time.Duration) {
	if !s.Base().Spans.AnalyticsStoreEngine() {
		return
	}
	ch, err := s.EngineSpans()
	if err != nil {
		return
	}
	listedAt := time.Now()
	maps, err := s.Store().ListTopicMaps(ctx, store.TopicVisibility{All: true})
	if err != nil {
		return
	}
	all, live := []string{}, []string{}
	for _, m := range maps {
		all = append(all, m.ID)
		if m.Kind == store.TopicMapLive {
			live = append(live, m.ID)
		}
	}
	if err := ch.PurgeTopicAssignments(ctx, all, live, listedAt.Add(-time.Minute), time.Now().Add(-retention)); err != nil && ctx.Err() == nil {
		s.Log().WarnContext(ctx, "topics_mirror_purge_failed", "error", err)
	}
}

// pauseTopicMap pauses one map for a reason a person must clear.
func (s *module) pauseTopicMap(ctx context.Context, m store.TopicMap, status, reason string) {
	wctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	changed, err := s.Store().SetTopicMapStatus(wctx, m.ID, status, reason)
	if err != nil {
		s.Log().ErrorContext(ctx, "topics_pause_failed", "map", m.ID, "status", status, "error", err)
		return
	}
	if changed {
		s.Log().WarnContext(ctx, "topics_map_paused", "map", m.ID, "status", status, "reason", reason)
		s.topicMapAlert(ctx, m, status, reason)
	}
}

// topicBudgetOK checks the daily budget a map draws on. When the budget of
// its organization is reached every active map of the organization pauses
// and one alert is raised; a helper call the ledger cannot value pauses the
// map too, because spend that cannot be measured cannot be bounded.
func (s *module) topicBudgetOK(ctx context.Context, set config.AppliedTopics, m store.TopicMap) bool {
	teams, err := s.topicBudgetTeams(ctx, m)
	if err != nil {
		return false
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	spend, err := s.Store().TopicLedgerSpend(ctx, teams, "", day)
	if err != nil {
		s.Log().WarnContext(ctx, "topics_spend_unavailable", "map", m.ID, "error", err)
		return false
	}
	if spend.StaleUnvalued > 0 {
		s.pauseTopicMap(ctx, m, store.TopicMapPausedProvider, "cost_unknown: "+strconv.Itoa(spend.StaleUnvalued)+" helper calls have no known cost; turn on usage_valuation and price the models")
		return false
	}
	spent, _ := strconv.ParseFloat(spend.KnownUSD, 64)
	if spent >= set.BudgetUSDPerDay {
		reason := "the daily budget of " + strconv.FormatFloat(set.BudgetUSDPerDay, 'f', -1, 64) + " US dollars was reached"
		wctx, cancel := s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		paused, err := s.Store().PauseTopicMaps(wctx, m.OrganizationID, m.TeamID, store.TopicMapPausedBudget, reason)
		if err != nil {
			s.Log().ErrorContext(ctx, "topics_pause_failed", "map", m.ID, "error", err)
			return false
		}
		if len(paused) > 0 {
			s.Log().WarnContext(ctx, "topics_budget_reached", "organization", m.OrganizationID, "team", m.TeamID, "maps", len(paused), "spent_usd", spend.KnownUSD)
			s.topicMapAlert(ctx, m, store.TopicMapPausedBudget, reason)
		}
		return false
	}
	if m.BudgetUSD != nil {
		own, err := s.Store().TopicLedgerSpend(ctx, nil, m.ID, day)
		if err != nil {
			return false
		}
		limit, _ := strconv.ParseFloat(*m.BudgetUSD, 64)
		if used, _ := strconv.ParseFloat(own.KnownUSD, 64); used >= limit {
			s.pauseTopicMap(ctx, m, store.TopicMapPausedBudget, "the map's daily budget of "+*m.BudgetUSD+" US dollars was reached")
			return false
		}
	}
	return true
}

// workTopicMap is one tick of one map. It reports whether more work is
// waiting (the map is released without a rest).
func (s *module) workTopicMap(ctx context.Context, c *config.Config, set config.AppliedTopics, m store.TopicMap) (more bool) {
	facets, err := s.mapFacets(ctx, c, m)
	if err != nil || len(facets) == 0 {
		return false
	}
	teams, err := s.topicMapTeams(ctx, m)
	if err != nil || len(teams) == 0 {
		return false
	}
	modelFree := topicsModelFree(facets)
	if !modelFree {
		if set.SummaryModel == "" || set.EmbeddingModel == "" {
			s.pauseTopicMap(ctx, m, store.TopicMapPausedProvider, "models_not_configured: name topics.summary_model and topics.embedding_model")
			return false
		}
		if !s.topicBudgetOK(ctx, set, m) {
			return false
		}
	}
	if err := s.Store().CloseStaleTopicRuns(ctx, m.ID); err != nil {
		return false
	}
	if err := s.selectTopicUnits(ctx, set, m, teams); err != nil {
		if ctx.Err() == nil {
			s.Log().WarnContext(ctx, "topics_select_failed", "map", m.ID, "error", err)
		}
		return false
	}
	pending, err := s.Store().PendingTopicUnits(ctx, m.ID, set.WorkerBatch)
	if err != nil {
		return false
	}
	published, err := s.Store().ListTopics(ctx, m.ID, "", false, true)
	if err != nil {
		return false
	}
	run := &topicUnitRun{s: s, c: c, set: set, m: m, facets: facets, published: published}
	sem := make(chan struct{}, set.WorkerConcurrency)
	var wg sync.WaitGroup
	for _, u := range pending {
		if run.stopped() || ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(u store.TopicUnit) {
			defer wg.Done()
			defer func() { <-sem }()
			defer s.recoverWorker("topicsWorkerLoop")
			run.summarise(ctx, u)
		}(u)
	}
	wg.Wait()
	if run.pause != nil {
		s.pauseTopicMap(ctx, m, store.TopicMapPausedProvider, run.pause.code+": the model call was refused ("+strconv.Itoa(run.pause.status)+")")
		return false
	}
	if n := int(run.written.Load()); n > 0 && m.Kind == store.TopicMapLive {
		_ = s.Store().NoteTopicSummaries(ctx, m.ID, n)
		m.NewSummaries += n
	}
	if ok, _ := s.Store().RenewTopicMapLease(ctx, m.ID, s.WorkOwner()); !ok {
		return false
	}
	return s.maybeFitTopicMap(ctx, c, set, m, facets) || len(pending) == set.WorkerBatch
}

// maybeFitTopicMap runs the fit a map is due: the one that was asked
// (setup, a manual refresh, a snapshot), or the scheduled refit of a live
// map that has new summaries.
func (s *module) maybeFitTopicMap(ctx context.Context, c *config.Config, set config.AppliedTopics, m store.TopicMap, facets []topics.Facet) bool {
	counts, err := s.Store().CountTopicUnits(ctx, m.ID)
	if err != nil {
		return false
	}
	kind := ""
	switch {
	case m.Kind == store.TopicMapSnapshot:
		if counts.Pending > 0 || m.CursorAt == nil {
			return counts.Pending > 0
		}
		kind = "snapshot"
	case m.FitRequestedAt != nil && m.FitKind == "setup":
		// The setup fit waits for nine in ten of the backfill to settle,
		// so the first map is drawn from most of what was selected.
		if counts.BackfillTotal == 0 || counts.BackfillPending*10 > counts.BackfillTotal {
			return counts.Pending > 0
		}
		kind = "setup"
	case m.FitRequestedAt != nil:
		kind = m.FitKind
	default:
		now := time.Now()
		if m.NextRefitAt == nil {
			if next, ok := set.RefitCron.Next(now); ok {
				_ = s.Store().ScheduleTopicRefit(ctx, m.ID, next)
			}
			return false
		}
		if now.Before(*m.NextRefitAt) {
			return false
		}
		if next, ok := set.RefitCron.Next(now); ok {
			_ = s.Store().ScheduleTopicRefit(ctx, m.ID, next)
		}
		// A refit with nothing new would publish the same map.
		if m.NewSummaries == 0 {
			return false
		}
		kind = "refit"
	}
	s.fitTopicMap(ctx, c, set, m, facets, kind)
	return false
}

// --- selection ---

// topicUnitOrigins are the origins a map never reads: the gateway's own
// helper and judge calls, Topics' own among them.
var topicExcludedOrigins = []string{"helper", "evaluation"}

// topicFilter parses a map's filter in the traces scope. A map's filter
// names fields of the trace alone: it runs with no reader, so it may not
// search captured text, read evaluation results or name another topic.
func topicFilter(filter string, full bool) (*querylang.Expr, error) {
	if strings.TrimSpace(filter) == "" {
		return nil, nil
	}
	e, err := querylang.Parse(filter, querylang.Options{Scope: querylang.ScopeTraces, Vis: querylang.Visibility{Tags: true, Session: true, EndUser: true, Cost: true}, Basic: !full})
	if err != nil {
		return nil, err
	}
	if e.Has(querylang.KindRelated) {
		return nil, querylang.Errorf("a map's filter reads fields of the trace itself; child. terms and span fields are not read")
	}
	return e, nil
}

// selectTopicUnits records the units of a map that became ready since its
// watermark: finished (idle for readiness_idle), inside the filter, kept by
// the deterministic sample, and not the gateway's own calls.
func (s *module) selectTopicUnits(ctx context.Context, set config.AppliedTopics, m store.TopicMap, teams []string) error {
	expr, err := topicFilter(m.Filter, s.Running().Features[corekit.TraceQueryFlag])
	if err != nil {
		// A filter that no longer parses selects nothing: a map never
		// reads more than its filter says.
		return nil
	}
	now := time.Now()
	ready := now.Add(-set.ReadinessIdle)
	terms := []store.TraceTerm{}
	for _, origin := range topicExcludedOrigins {
		terms = append(terms, store.TraceTerm{Field: "origin", Op: store.TermEq, Value: origin, Negate: true})
	}
	q := store.TraceQuery{Scope: store.TraceScopeTraces, Teams: teams, Terms: terms, Expr: expr, Limit: topicSelectPage}
	backfill, limit := false, topicSelectMax
	switch {
	case m.Kind == store.TopicMapSnapshot:
		if m.CursorAt != nil {
			return nil
		}
		q.From, q.To = *m.WindowFrom, *m.WindowTo
		if q.To.After(ready) {
			q.To = ready
		}
		limit = set.FitMaxSummaries
	case m.CursorAt == nil:
		// A new live map: the newest units of the window, at once.
		q.From, q.To, backfill, limit = now.AddDate(0, 0, -set.WindowDays), ready, true, set.SetupBackfill
	default:
		q.From, q.To = *m.CursorAt, ready
		st := s.st()
		st.mu.Lock()
		step := st.steps[m.ID]
		st.mu.Unlock()
		if step <= 0 {
			step = time.Hour
		}
		if q.To.Sub(q.From) > step {
			q.To = q.From.Add(step)
		}
	}
	if !q.To.After(q.From) {
		if m.CursorAt == nil {
			return s.Store().AdvanceTopicMap(ctx, m.ID, q.To, q.To)
		}
		return nil
	}
	orgs, err := s.Store().CurrentOrganizations(ctx, teams)
	if err != nil {
		return err
	}
	units := map[[2]string]*store.TopicUnit{}
	read, complete := 0, false
	earliestOpen := time.Time{}
	for read < limit || limit == 0 {
		if limit == 0 {
			complete = true
			break
		}
		rows, err := s.ExplorerTraces(ctx, q)
		if err != nil {
			return err
		}
		for _, row := range rows {
			read++
			q.After = &store.TraceCursor{At: row.FirstAt, ID: row.TraceID, Team: row.TeamID}
			if strings.HasPrefix(row.RootRequestID, "topics.") {
				continue
			}
			open := row.LastAt.After(ready) && now.Sub(row.FirstAt) < topicLongUnit+set.ReadinessIdle
			if open && m.Kind == store.TopicMapLive && !backfill {
				if earliestOpen.IsZero() || row.FirstAt.Before(earliestOpen) {
					earliestOpen = row.FirstAt
				}
				continue
			}
			id := row.TraceID
			if m.Unit != store.TopicUnitTrace {
				if id = row.SessionID; id == "" {
					continue
				}
			}
			if !s.Sampled(id, "topics:"+m.ID, m.SampleRate) {
				continue
			}
			key := [2]string{row.TeamID, id}
			if u := units[key]; u != nil {
				if row.FirstAt.Before(u.Start) {
					u.Start = row.FirstAt
				}
				if row.LastAt.After(u.End) {
					u.End = row.LastAt
				}
				continue
			}
			units[key] = &store.TopicUnit{MapID: m.ID, TeamID: row.TeamID, UnitID: id, OrganizationID: orgs[row.TeamID], Start: row.FirstAt, End: row.LastAt, Backfill: backfill}
		}
		if len(rows) < topicSelectPage {
			complete = true
			break
		}
	}
	list := make([]store.TopicUnit, 0, len(units))
	for _, u := range units {
		list = append(list, *u)
	}
	if m.Unit == store.TopicUnitRun {
		if list, err = s.keepAgentRuns(ctx, list); err != nil {
			return err
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Start.After(list[j].Start) })
	if _, err := s.Store().AddTopicUnits(ctx, list); err != nil {
		return err
	}
	cursor := q.To
	if !complete && m.Kind == store.TopicMapLive && !backfill {
		// The window held more than one read takes: read a narrower one
		// next, from the same watermark. Rows are added once however often
		// they are read.
		st := s.st()
		st.mu.Lock()
		if st.steps == nil {
			st.steps = map[string]time.Duration{}
		}
		if step := q.To.Sub(q.From) / 2; step >= time.Minute {
			st.steps[m.ID] = step
			cursor = q.From
		}
		st.mu.Unlock()
	}
	if !earliestOpen.IsZero() && earliestOpen.Before(cursor) {
		cursor = earliestOpen
	}
	return s.Store().AdvanceTopicMap(ctx, m.ID, cursor, q.To)
}

// keepAgentRuns keeps the sessions that are recognized agent runs.
func (s *module) keepAgentRuns(ctx context.Context, units []store.TopicUnit) ([]store.TopicUnit, error) {
	byTeam := map[string][]string{}
	for _, u := range units {
		byTeam[u.TeamID] = append(byTeam[u.TeamID], u.UnitID)
	}
	runs := map[[2]string]bool{}
	for team, ids := range byTeam {
		found, err := s.Store().AgentRunUnits(ctx, team, ids)
		if err != nil {
			return nil, err
		}
		for id := range found {
			runs[[2]string{team, id}] = true
		}
	}
	kept := units[:0]
	for _, u := range units {
		if runs[[2]string{u.TeamID, u.UnitID}] {
			kept = append(kept, u)
		}
	}
	return kept, nil
}

// --- one unit ---

// unitRecord is what the gateway holds about a unit: its request spans in
// order and the facts the Signals facet reads.
type unitRecord struct {
	requests []string
	signals  topics.SignalFacts
}

// readTopicUnit reads the spans of a unit from the engine that holds them.
func (s *module) readTopicUnit(ctx context.Context, m store.TopicMap, u store.TopicUnit) (unitRecord, error) {
	var rec unitRecord
	q := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: []string{u.TeamID}, From: u.Start.Add(-time.Minute), To: u.End.Add(time.Hour), Limit: 200, Attributes: true}
	if m.Unit == store.TopicUnitTrace {
		q.TraceIDs = []string{u.UnitID}
	} else {
		q.Expr = querylang.TermExpr(querylang.Term{Field: "session", Op: querylang.TermEq, Value: u.UnitID})
	}
	spans, err := s.ExplorerSpans(ctx, q)
	if err != nil {
		return rec, err
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].StartedAt.Before(spans[j].StartedAt) })
	for _, sp := range spans {
		if corekit.ContainsString(topicExcludedOrigins, sp.Origin) {
			continue
		}
		var attrs map[string]any
		if len(sp.Attributes) > 0 {
			_ = json.Unmarshal(sp.Attributes, &attrs)
		}
		flag := func(name string) bool { v, _ := attrs[name].(bool); return v }
		text := func(name string) string { v, _ := attrs[name].(string); return v }
		failed := sp.Status == "error"
		switch sp.Kind {
		case store.SpanKindRequest:
			if sp.RequestID != "" {
				rec.requests = append(rec.requests, sp.RequestID)
			}
			cut := flag("stream_cut") || corekit.ContainsString(store.CutAnswerCodes, sp.ErrorCode)
			rec.signals.GuardrailBlocked = rec.signals.GuardrailBlocked || flag("guardrail_blocked") || sp.ErrorCode == "guardrail_blocked"
			rec.signals.AnswerCut = rec.signals.AnswerCut || cut
			rec.signals.Timeout = rec.signals.Timeout || text("timeout_kind") != ""
			rec.signals.ContentFilter = rec.signals.ContentFilter || strings.Contains(sp.ErrorCode, "content_filter")
			rec.signals.FellBack = rec.signals.FellBack || flag("fell_back") && !failed
			if failed && !cut && !flag("guardrail_blocked") && sp.HTTPStatus != nil && *sp.HTTPStatus >= 500 {
				rec.signals.ProviderErrors++
			}
		case "tool":
			if failed {
				rec.signals.ToolErrors++
			}
		}
	}
	return rec, nil
}

// topicUnitRun is the shared state of the units one tick summarises.
type topicUnitRun struct {
	s         *module
	c         *config.Config
	set       config.AppliedTopics
	m         store.TopicMap
	facets    []topics.Facet
	published []store.Topic
	written   atomicInt
	mu        sync.Mutex
	pause     *topicCallError
}

type atomicInt struct {
	mu sync.Mutex
	n  int
}

func (a *atomicInt) Add(n int) { a.mu.Lock(); a.n += n; a.mu.Unlock() }
func (a *atomicInt) Load() int { a.mu.Lock(); defer a.mu.Unlock(); return a.n }

func (r *topicUnitRun) stopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pause != nil
}

func (r *topicUnitRun) finish(ctx context.Context, u store.TopicUnit, state, reason string, retry time.Duration) {
	wctx, cancel := r.s.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.s.Store().FinishTopicUnit(wctx, u.MapID, u.TeamID, u.UnitID, state, reason, retry); err != nil {
		r.s.Log().ErrorContext(ctx, "topics_unit_finish_failed", "map", u.MapID, "unit", u.UnitID, "error", err)
	}
}

// retry returns a unit to the queue with a backoff, or fails it for good
// after its attempts.
func (r *topicUnitRun) retry(ctx context.Context, u store.TopicUnit, reason string) {
	if u.Attempts+1 >= topicUnitAttempts {
		r.finish(ctx, u, "failed", reason, 0)
		return
	}
	r.finish(ctx, u, "pending", reason, r.s.JobBackoff(u.Attempts+1))
}

// summarise brings one unit to the point where every facet of the map has
// a stored summary, paying only for the facets that have none yet, then
// assigns it to the published topics.
func (r *topicUnitRun) summarise(ctx context.Context, u store.TopicUnit) {
	s, m := r.s, r.m
	// timeout-policy:outbound one unit attempt waits for its summary calls to the provider; its lease (topicUnitTimeout plus a minute) is sized to it
	uctx, cancel := context.WithTimeout(ctx, topicUnitTimeout)
	defer cancel()
	// The attempt is counted before anything is paid for: one whose end
	// cannot be written is never run again under its number, which names
	// its calls' requests. A unit that cannot be started is left as it is.
	if started, err := s.Store().StartTopicUnitAttempt(uctx, u.MapID, u.TeamID, u.UnitID, u.Attempts, topicUnitTimeout+time.Minute); !started {
		if err != nil && ctx.Err() == nil {
			s.Log().WarnContext(ctx, "topics_unit_start_failed", "map", m.ID, "team", u.TeamID, "unit", u.UnitID, "error", err)
		}
		return
	}
	versions := make([]store.FacetVersion, len(r.facets))
	for i, f := range r.facets {
		versions[i] = store.FacetVersion{Key: f.Key, Version: f.Version}
	}
	have, err := s.Store().UnitTopicSummaries(uctx, u.TeamID, u.OrganizationID, m.Unit, u.UnitID, versions)
	if err != nil {
		r.retry(ctx, u, "storage_unavailable")
		return
	}
	var missing []topics.Facet
	for _, f := range r.facets {
		// A summary embedded with another model is written again: a fit
		// reads one embedding space.
		if row, ok := have[f.Key]; !ok || !f.ModelFree && row.State == topics.StateApplicable && (row.EmbeddingModel != r.set.EmbeddingModel || len(row.Embedding) == 0) {
			missing = append(missing, f)
		}
	}
	reason := ""
	if len(missing) > 0 {
		rows, why, err := r.describe(uctx, u, missing)
		var failure *topicCallError
		switch {
		case errors.As(err, &failure) && failure.pause:
			r.mu.Lock()
			if r.pause == nil {
				r.pause = failure
			}
			r.mu.Unlock()
			r.finish(ctx, u, "pending", "provider_refused", time.Minute)
			return
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			s.Log().WarnContext(ctx, "topics_unit_failed", "map", m.ID, "team", u.TeamID, "unit", u.UnitID, "error", err)
			r.retry(ctx, u, "model_call_failed")
			return
		}
		if err := s.Store().UpsertTopicSummaries(uctx, rows); err != nil {
			r.retry(ctx, u, "storage_unavailable")
			return
		}
		reason = why
		for _, row := range rows {
			have[row.Facet] = row
		}
		r.written.Add(len(rows))
	}
	r.assign(uctx, u, have)
	r.finish(ctx, u, "done", reason, 0)
}

// describe writes the missing facet summaries of a unit: Signals from the
// spans alone; the model facets from one summary call over the unit's
// captured sent view, then one embedding call. why names what kept the
// model facets from being described, if anything did.
func (r *topicUnitRun) describe(ctx context.Context, u store.TopicUnit, missing []topics.Facet) (rows []store.TopicSummary, why string, err error) {
	s, m, set := r.s, r.m, r.set
	rec, err := s.readTopicUnit(ctx, m, u)
	if err != nil {
		return nil, "", err
	}
	retention := time.Now().AddDate(0, 0, set.RetentionDays)
	row := func(f topics.Facet, state string) store.TopicSummary {
		return store.TopicSummary{TeamID: u.TeamID, UnitType: m.Unit, UnitID: u.UnitID, Facet: f.Key, FacetVersion: f.Version, OrganizationID: u.OrganizationID, State: state, UnitStart: u.Start, ExpiresAt: retention}
	}
	var model []topics.Facet
	for _, f := range missing {
		if f.ModelFree {
			sr := row(f, topics.StateApplicable)
			sr.Label = topics.SignalLabel(rec.signals)
			rows = append(rows, sr)
			continue
		}
		model = append(model, f)
	}
	if len(model) == 0 {
		return rows, "", nil
	}
	all := func(state string) ([]store.TopicSummary, string, error) {
		for _, f := range model {
			rows = append(rows, row(f, state))
		}
		return rows, state, nil
	}
	// The sent view of the unit's captured requests, the latest ones.
	requests := rec.requests
	if len(requests) > topicTurnsPerUnit {
		requests = requests[len(requests)-topicTurnsPerUnit:]
	}
	var turns []topics.Turn
	expires := retention
	for _, id := range requests {
		capture, err := s.Store().GetCapture(ctx, u.TeamID, id, false, []string{u.TeamID})
		if errors.Is(err, store.ErrIdentityNotFound) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		input, output, err := s.CaptureSentView(capture)
		if err != nil {
			// Truncated, audit-only or unreadable: not a judge's to read.
			continue
		}
		turns = append(turns, topics.Turn{Input: input, Output: output})
		if capture.ExpiresAt.Before(expires) {
			expires = capture.ExpiresAt
		}
	}
	transcript := topics.RenderTranscript(turns)
	switch {
	case transcript == "":
		return all(topics.StateNotCaptured)
	case len(transcript) > set.MaxInputChars:
		return all(topics.StateTooLarge)
	}
	keys, kerr := config.ContentEncryptionKeys(r.c.Storage)
	if kerr != nil || len(keys) == 0 {
		return all(topics.StateNotCaptured)
	}
	parent := unitRequestParent(rec.requests)
	requestID := "topics.summary." + m.ID + "." + u.UnitID + "." + strconv.Itoa(u.Attempts)
	caller := topicCaller(m.ID, u.TeamID, set.SummaryModel, "route:chat")
	var parsed map[string]topics.FacetSummary
	for try := 0; try < 2; try++ {
		content, err := s.topicChat(ctx, caller, helperTopicSummary, parent, requestID+"."+strconv.Itoa(try), set.SummaryModel, topics.SummaryInstructions(model), transcript, topics.SummarySchema(model), 160*len(model)+80)
		if err != nil {
			var failure *topicCallError
			if errors.As(err, &failure) && failure.unit {
				// The provider refused this input (too long for the
				// model, a content filter): the unit, not the map.
				return all(topics.StateFailed)
			}
			return nil, "", err
		}
		if parsed, err = topics.ParseSummary(content, model); err == nil {
			break
		}
	}
	if parsed == nil {
		return all(topics.StateFailed)
	}
	var embedFor []int
	var inputs []string
	texts := map[int]string{}
	for _, f := range model {
		p := parsed[f.Key]
		sr := row(f, p.State)
		sr.Label, sr.SummaryModel, sr.RequestID, sr.ExpiresAt = p.Label, set.SummaryModel, requestID, expires
		rows = append(rows, sr)
		if p.State == topics.StateApplicable {
			embedFor = append(embedFor, len(rows)-1)
			inputs = append(inputs, p.Summary)
			texts[len(rows)-1] = p.Summary
		}
	}
	if len(inputs) > 0 {
		vectors, err := s.topicEmbed(ctx, topicCaller(m.ID, u.TeamID, set.EmbeddingModel, "route:embeddings"), parent, "topics.embedding."+m.ID+"."+u.UnitID+"."+strconv.Itoa(u.Attempts), set.EmbeddingModel, set.EmbeddingDimensions, inputs)
		if err != nil {
			return nil, "", err
		}
		for i, at := range embedFor {
			rows[at].Embedding, rows[at].EmbeddingModel = vectors[i], set.EmbeddingModel
			if err := s.SealTopicSummary(keys[0], &rows[at], texts[at]); err != nil {
				return nil, "", err
			}
		}
	}
	return rows, "", nil
}

// assign places a unit in the published topics of each facet by the
// serving rule: for a fixed-label facet the topic of its label, else the
// nearest centroid within that topic's radius, else an outlier. A facet
// with no published topic yet waits for its first fit.
func (r *topicUnitRun) assign(ctx context.Context, u store.TopicUnit, have map[string]store.TopicSummary) {
	if r.m.Kind != store.TopicMapLive || r.m.LastFitAt == nil {
		return
	}
	var rows []store.TopicAssignment
	for _, f := range r.facets {
		sum, ok := have[f.Key]
		if !ok || sum.State != topics.StateApplicable {
			continue
		}
		topic, distance, runner, placed := placeTopicUnit(f, r.published, sum)
		if !placed {
			continue
		}
		a := store.TopicAssignment{MapID: r.m.ID, Facet: f.Key, TeamID: u.TeamID, UnitID: u.UnitID, UnitType: r.m.Unit, OrganizationID: u.OrganizationID, TopicID: topic, UnitStart: u.Start}
		if distance >= 0 {
			a.Distance = &distance
		}
		if runner >= 0 {
			a.RunnerUp = &runner
		}
		rows = append(rows, a)
	}
	added, err := r.s.Store().AssignTopicUnits(ctx, rows)
	if err != nil {
		r.s.Log().WarnContext(ctx, "topics_assign_failed", "map", r.m.ID, "unit", u.UnitID, "error", err)
		return
	}
	r.s.noteTopicAssignments(ctx, r.c, r.m, r.published, added, "online")
}

// placeTopicUnit applies the serving rule for one facet. placed is false
// when the facet has no published topic to be placed against.
func placeTopicUnit(f topics.Facet, published []store.Topic, sum store.TopicSummary) (topicID string, distance, runnerUp float32, placed bool) {
	distance, runnerUp = -1, -1
	var clusters []topics.Cluster
	var ids []string
	labelTopic := ""
	any := false
	for _, t := range published {
		if t.Facet != f.Key || t.Kind == store.TopicKindGroup {
			continue
		}
		any = true
		if f.Labeled() {
			if t.Kind == store.TopicKindLabel && t.Label == sum.Label {
				labelTopic = t.ID
			}
			if t.Kind != store.TopicKindCluster || t.Label != sum.Label {
				continue
			}
		}
		if len(t.Centroid) > 0 && len(t.Centroid) == len(sum.Embedding) {
			clusters = append(clusters, topics.Cluster{Centroid: t.Centroid, Radius: t.Radius})
			ids = append(ids, t.ID)
		}
	}
	if !any {
		return "", -1, -1, false
	}
	if len(clusters) > 0 {
		index, d, runner := topics.Nearest(sum.Embedding, clusters)
		distance, runnerUp = d, runner
		if index >= 0 {
			return ids[index], distance, runnerUp, true
		}
	}
	if f.Labeled() {
		// A label with no topic yet (first seen since the fit) waits.
		return labelTopic, distance, runnerUp, labelTopic != ""
	}
	return "", distance, runnerUp, true
}
