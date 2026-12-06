package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// The query a reader writes. internal/querylang holds
// the grammar and the field catalogue; this file reads a query for a
// reader (what they may filter on, and whether the whole language is on)
// and resolves the terms no storage engine answers by itself: evaluation
// and feedback terms (results live where their team's telemetry does),
// full text over captured content (encrypted, read only for content
// readers), and a span field asked of the request log. Each becomes a
// bounded set of traces or requests before a statement is written.

// queryVisibility is what the reader may filter on.
type queryVisibility = querylang.Visibility

// traceQueryError is a refusal the reader can fix; its text is safe to
// show.
type traceQueryError = querylang.Error

// queryResolution says what resolving a query's terms left out.
type queryResolution struct {
	// EvaluationTruncated: an evaluation term matched more traces than
	// store.MaxTraceIDFilter.
	EvaluationTruncated bool
	// SpanTruncated: a span field of a request log query matched more
	// requests than the bound.
	SpanTruncated bool
	// Text describes the text search, nil when the query has none.
	Text *textSearchResult
}

// textSearchResult is what a text term read.
type textSearchResult struct {
	// Scanned is the number of captured records read, newest first, and
	// Limit the bound; Truncated says older records of the range were not
	// read.
	Scanned   int  `json:"scanned"`
	Limit     int  `json:"limit"`
	Truncated bool `json:"truncated"`
	Matched   int  `json:"matched"`
}

// queryReader is who resolves a query: a console reader, or a scheduled
// rule (no session: no content, teams fixed by the rule).
type queryReader struct {
	request *http.Request
	session adminSession
	// teams bounds the rows (nil: every team); resultTeams bounds the
	// evaluation results the reader sees.
	teams, resultTeams []string
}

// resolveQuery replaces the evaluation, text and request-span terms of an
// expression by sets. from and to are the read's time range.
func (s *Server) resolveQuery(ctx context.Context, scope string, e *querylang.Expr, who queryReader, from, to time.Time) (*querylang.Expr, queryResolution, error) {
	var res queryResolution
	if e == nil {
		return nil, res, nil
	}
	// Every phrase of the query in one read of captured content.
	var phrases []string
	e.Walk(func(n *querylang.Expr) {
		if key := strings.ToLower(n.Text); n.Kind == querylang.KindText && !corekit.ContainsString(phrases, key) {
			phrases = append(phrases, key)
		}
	})
	var texts map[string]*querylang.Expr
	if len(phrases) > 0 {
		if len(phrases) > querylang.MaxTextTerms {
			return nil, res, querylang.Errorf("a query searches at most %d words or phrases", querylang.MaxTextTerms)
		}
		var found textSearchResult
		var err error
		if texts, found, err = s.resolveTexts(ctx, phrases, who, from, to); err != nil {
			return nil, res, err
		}
		res.Text = &found
	}
	out, err := e.Map(func(n *querylang.Expr) (*querylang.Expr, error) {
		switch n.Kind {
		case querylang.KindEval:
			set, truncated, err := s.resolveEvaluationTerm(ctx, n.Eval, who.resultTeams, from, to, evaluationGroupOf(scope))
			res.EvaluationTruncated = res.EvaluationTruncated || truncated
			return set, err
		case querylang.KindText:
			set := texts[strings.ToLower(n.Text)]
			if scope == querylang.ScopeTraces {
				// A trace matches through the span of the request.
				return &querylang.Expr{Kind: querylang.KindRelated, Rel: querylang.RelChild, Sub: set}, nil
			}
			return set, nil
		case querylang.KindTopic:
			return s.resolveTopicTerm(ctx, n.Topic, who)
		case querylang.KindTerm:
			if n.Term.Field == querylang.FieldOrganization {
				return s.resolveOrganizationTerm(ctx, n.Term)
			}
			if n.Term.Field != querylang.FieldReviewQueue {
				return n, nil
			}
			set, truncated, err := s.resolveReviewQueueTerm(ctx, n.Term, who, from, to)
			res.EvaluationTruncated = res.EvaluationTruncated || truncated
			return set, err
		case querylang.KindRelated:
			if n.Rel != querylang.RelRequest {
				return n, nil
			}
			set, truncated, err := s.resolveRequestSpans(ctx, n.Sub, who.teams, from, to)
			res.SpanTruncated = res.SpanTruncated || truncated
			return set, err
		}
		return n, nil
	})
	return out, res, err
}

// organizationTermTeams bounds the teams of one organization a term reads
// for the rows that record no organization.
const organizationTermTeams = 10000

// resolveOrganizationTerm turns organization:<id> into the set an engine
// reads: the rows recorded in that organization, and the rows recording
// none whose team is in it now. It is the rule of the usage
// query's organization dimension, so a figure over requests and one over
// traces count the same organization. The term names an exact ID; what the
// reader may read of it is bounded by the reader's own team scope, as for
// any other term.
func (s *Server) resolveOrganizationTerm(ctx context.Context, t querylang.Term) (*querylang.Expr, error) {
	if t.Op != querylang.TermEq || t.Prefix || t.Value == "" {
		return nil, querylang.Errorf("organization takes an exact organization ID: organization:<id>")
	}
	if s.store == nil {
		return nil, errNoStorage
	}
	// The term is resolved inside its caller's step and bound (a console or
	// API read on admin_timeout, a monitor or an alert rule on
	// background_timeout); a caller without a deadline gets the background
	// bound.
	rctx, cancel := ctx, context.CancelFunc(func() {})
	if _, bounded := ctx.Deadline(); !bounded {
		rctx, cancel = s.backgroundStoreContext(ctx, 3*time.Second)
	}
	defer cancel()
	teams, err := s.store.OrganizationTeamIDs(rctx, t.Value, organizationTermTeams)
	if err != nil {
		return nil, err
	}
	set := &querylang.Expr{Kind: querylang.KindOrganization, Organization: t.Value, Teams: teams}
	if t.Negate {
		return &querylang.Expr{Kind: querylang.KindNot, Args: []*querylang.Expr{set}}, nil
	}
	return set, nil
}

// queryReviewQueueFlag turns the review.queue field on.
const queryReviewQueueFlag = "query_review_queue"

// resolveReviewQueueTerm turns review.queue:<id> (or review.queue:* for any
// queue) into the traces that are the queue's items, among the queues of
// the reader's teams; a console reader also needs evals in each team's
// plan. The outer statement still reads only the reader's own rows.
func (s *Server) resolveReviewQueueTerm(ctx context.Context, t querylang.Term, who queryReader, from, to time.Time) (*querylang.Expr, bool, error) {
	c := s.config.Load()
	if who.request != nil {
		c = s.current(who.request)
	}
	if !c.Features[queryReviewQueueFlag] || !c.Features["evals"] || s.store == nil {
		return nil, false, querylang.Errorf("review.queue needs the query_review_queue and evals features")
	}
	queue := ""
	switch {
	case t.Op == querylang.TermExists:
	case t.Op == querylang.TermEq && !t.Prefix && t.Value != "":
		queue = t.Value
	default:
		return nil, false, querylang.Errorf("review.queue takes a queue ID, or * for any queue")
	}
	teams := who.teams
	switch {
	case who.request != nil && teams != nil:
		teams = s.scopeWithFeature(who.request, teams, "evals")
	case teams != nil:
		// A monitor or an automation reads its team's queues only when
		// the team's plan includes evals.
		var err error
		if teams, err = s.teamsWithPlanFeature(ctx, c, "evals", teams); err != nil {
			return nil, false, err
		}
	}
	ids, truncated, err := s.store.QueueTraceIDs(ctx, queue, teams, from, to, store.MaxTraceIDFilter)
	if err != nil {
		return nil, false, err
	}
	set := &querylang.Expr{Kind: querylang.KindTraces, IDs: ids}
	if t.Negate {
		return querylang.Not(set), truncated, nil
	}
	return set, truncated, nil
}

// evaluationGroupOf is what an evaluation term selects in a scope: traces,
// or the sessions or end users whose results match. The set
// then compiles against the scope's own column.
func evaluationGroupOf(scope string) string {
	switch scope {
	case querylang.ScopeSessions:
		return store.GroupSessions
	case querylang.ScopeUsers:
		return store.GroupEndUsers
	}
	return ""
}

// resolveEvaluationTerm turns one evaluation or feedback term into the
// traces it names (or the sessions or end users, by group), from both
// engines.
func (s *Server) resolveEvaluationTerm(ctx context.Context, t querylang.EvalTerm, teams []string, from, to time.Time, group string) (*querylang.Expr, bool, error) {
	// Every trace has zero failed results or more: the term says nothing.
	if t.Kind == "failed_count" && t.Op == store.TermGTE && t.Number == 0 {
		return &querylang.Expr{Kind: querylang.KindTrue}, false, nil
	}
	// The results of the range's traces: written from its start to a day
	// after its end (a judge finishes after the request it judged), so an
	// older range is matched by its own results, not by the newest ones.
	f := store.EvaluationTraceFilter{Teams: teams, From: from, To: to.Add(24 * time.Hour), Name: t.Name, GroupBy: group}
	if t.Feedback {
		f.Sources = []string{"feedback", "human"}
	}
	switch t.Kind {
	case "assessment":
		f.Assessment = t.Assessment
	case "value":
		f.ValueOp, f.Value = t.Op, t.Number
	case "label":
		f.Label = t.Label
	case "source":
		// A feedback term stays within the feedback sources.
		if t.Feedback && t.Label != "feedback" && t.Label != "human" {
			return &querylang.Expr{Kind: querylang.KindFalse}, false, nil
		}
		f.Sources = []string{t.Label}
	case "version":
		f.Version = int64(t.Number)
	case "submitter":
		f.Submitter = t.Label
	case "failed_count":
		f.Assessment, f.CountOp, f.Count = "fail", t.Op, int64(t.Number)
	}
	// A count that zero satisfies also keeps the traces with no failed
	// result at all: it is the complement of "more than the bound".
	complement := false
	if t.Kind == "failed_count" && (t.Op == store.TermEq && t.Number == 0 || t.Op == store.TermLT && t.Number > 0 || t.Op == store.TermLTE) {
		complement = true
		switch t.Op {
		case store.TermEq:
			f.CountOp, f.Count = store.TermGTE, 1
		case store.TermLT:
			f.CountOp, f.Count = store.TermGTE, int64(t.Number)
		case store.TermLTE:
			f.CountOp, f.Count = store.TermGT, int64(t.Number)
		}
	}
	if group != "" {
		return s.resolveEvaluationGroups(ctx, f, complement)
	}
	ids, err := s.store.EvaluationTraceIDs(ctx, f)
	if err != nil {
		return nil, false, err
	}
	if s.resultsInAnalyticsStore() {
		ch, err := s.resultSinkFor(ctx, f.Teams)
		if err != nil {
			return nil, false, err
		}
		more, err := ch.TraceIDs(ctx, f)
		if err != nil {
			return nil, false, &copyReadError{Err: err}
		}
		ids = corekit.UnionStrings(ids, more)
	}
	truncated := false
	if len(ids) > store.MaxTraceIDFilter {
		ids, truncated = ids[:store.MaxTraceIDFilter], true
	}
	set := &querylang.Expr{Kind: querylang.KindTraces, IDs: ids}
	if complement {
		return querylang.Not(set), truncated, nil
	}
	return set, truncated, nil
}

// resolveEvaluationGroups is resolveEvaluationTerm for the sessions and
// users scopes: the (team, session) or (team, end user) pairs whose results
// match, from both engines, as a per-team set (a session ID or an end user
// is only unique within its team). The scope's dialect compiles the set
// against its own column.
func (s *Server) resolveEvaluationGroups(ctx context.Context, f store.EvaluationTraceFilter, complement bool) (*querylang.Expr, bool, error) {
	keys, err := s.store.EvaluationGroupKeys(ctx, f)
	if err != nil {
		return nil, false, err
	}
	if s.resultsInAnalyticsStore() {
		ch, err := s.resultSinkFor(ctx, f.Teams)
		if err != nil {
			return nil, false, err
		}
		more, err := ch.GroupKeys(ctx, f)
		if err != nil {
			return nil, false, &copyReadError{Err: err}
		}
		keys = append(keys, more...)
	}
	byTeam := map[string][]string{}
	seen := map[[2]string]bool{}
	n, truncated := 0, false
	for _, k := range keys {
		if seen[k] {
			continue
		}
		if n >= store.MaxTraceIDFilter {
			truncated = true
			break
		}
		seen[k] = true
		byTeam[k[0]] = append(byTeam[k[0]], k[1])
		n++
	}
	set := &querylang.Expr{Kind: querylang.KindRequests, ByTeam: byTeam}
	if complement {
		return querylang.Not(set), truncated, nil
	}
	return set, truncated, nil
}

// maxRequestSpanSet bounds the requests a span field of a request log
// query resolves to.
const maxRequestSpanSet = 2000

// resolveRequestSpans turns a span expression asked of the request log
// into the requests that have such a span, on the engine that holds the
// spans.
func (s *Server) resolveRequestSpans(ctx context.Context, sub *querylang.Expr, teams []string, from, to time.Time) (*querylang.Expr, bool, error) {
	// A request's spans start with it and may start after the range ends.
	q := store.TraceQuery{Scope: store.TraceScopeSpans, Teams: teams, From: from.Add(-time.Minute), To: to.Add(store.RelatedWindow), Expr: sub}
	var byTeam map[string][]string
	var err error
	if s.base.Spans.AnalyticsStoreEngine() {
		ch, cerr := s.engineSpansFor(ctx, teams)
		if cerr != nil {
			return nil, false, cerr
		}
		if byTeam, err = ch.SpanRequests(ctx, q, maxRequestSpanSet); err != nil && !corekit.IsTraceQueryError(err) {
			err = &copyReadError{Err: err}
		}
	} else {
		byTeam, err = s.store.SpanRequests(ctx, q, maxRequestSpanSet)
	}
	if err != nil {
		return nil, false, err
	}
	n := 0
	for _, ids := range byTeam {
		n += len(ids)
	}
	return &querylang.Expr{Kind: querylang.KindRequests, ByTeam: byTeam}, n > maxRequestSpanSet, nil
}

// textSearchTeams lists the teams whose content a text term may read: it
// reads the sent view and the answer, so it takes what showing them takes
// (content_sent:read, through the one rule of content_access.go).
func textSearchTeams(c *config.Config, session adminSession, grant *store.ContentReader) (bool, []string) {
	return contentTeams(c, session, grant, func(a contentAccess) bool { return a.Sent })
}

// textSearchReady reports whether the reader may write a text term at
// all: the language, content capture and a text bound are on, and the
// reader holds content_sent:read of at least one team.
func (s *Server) textSearchReady(r *http.Request, session adminSession) bool {
	c := s.current(r)
	if !c.Features[corekit.TraceQueryFlag] || !c.Features["content_capture"] || c.TraceQuery.TextSearchRecords() == 0 || s.store == nil {
		return false
	}
	grant, err := s.contentGrant(r.Context(), session)
	if err != nil {
		return false
	}
	all, teams := textSearchTeams(c, session, grant)
	return all || len(teams) > 0
}

// textSearchCache keeps the answer of a text search for a short while, so
// that the reads one question makes (the list, its facets, its chart)
// search and audit once. It holds request IDs by team, never content, and
// its key names the reader, so one reader's answer is never another's.
type textSearchCache struct {
	mu      sync.Mutex
	entries map[string]textSearchEntry
}

type textSearchEntry struct {
	at    time.Time
	sets  map[string]map[string][]string
	found textSearchResult
}

const (
	textSearchCacheTTL  = 30 * time.Second
	textSearchCacheSize = 64
)

func (c *textSearchCache) get(key string) (textSearchEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Since(e.at) > textSearchCacheTTL {
		delete(c.entries, key)
		return e, false
	}
	return e, true
}

func (c *textSearchCache) put(key string, e textSearchEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]textSearchEntry{}
	}
	for k, old := range c.entries {
		if time.Since(old.at) > textSearchCacheTTL {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= textSearchCacheSize {
		// Full of live entries: this answer is simply not kept.
		return
	}
	c.entries[key] = e
}

// resolveTexts finds, for each phrase (lower case), the requests whose
// captured sent view or answer holds it, in the teams whose content the
// reader reads: the newest records of the range, up to the configured
// bound, read once for all the phrases. The read is audited once per
// search, before anything is decrypted; a phrase is never logged or kept.
func (s *Server) resolveTexts(ctx context.Context, phrases []string, who queryReader, from, to time.Time) (map[string]*querylang.Expr, textSearchResult, error) {
	sets := map[string]map[string][]string{}
	for _, p := range phrases {
		sets[p] = map[string][]string{}
	}
	wrap := func(found textSearchResult) (map[string]*querylang.Expr, textSearchResult, error) {
		out := map[string]*querylang.Expr{}
		for p, byTeam := range sets {
			out[p] = &querylang.Expr{Kind: querylang.KindRequests, ByTeam: byTeam}
		}
		return out, found, nil
	}
	if who.request == nil {
		return wrap(textSearchResult{})
	}
	c := s.current(who.request)
	found := textSearchResult{Limit: c.TraceQuery.TextSearchRecords()}
	grant, err := s.contentGrant(ctx, who.session)
	if err != nil {
		return nil, found, err
	}
	all, teams := textSearchTeams(c, who.session, grant)
	if who.teams != nil {
		// Never beyond the rows the list itself may show.
		if all {
			all, teams = false, append([]string{}, who.teams...)
		} else {
			kept := []string{}
			for _, team := range teams {
				if corekit.ContainsString(who.teams, team) {
					kept = append(kept, team)
				}
			}
			teams = kept
		}
	}
	if found.Limit == 0 || !all && len(teams) == 0 {
		return wrap(found)
	}
	sort.Strings(teams)
	// The key names who asks and what: the hash keeps the phrases out of
	// memory dumps of the key itself.
	sorted := append([]string{}, phrases...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join([]string{corekit.ConsoleActor(who.session), who.session.Role, who.session.CustomRoleID, strconv.FormatBool(all), strings.Join(teams, ","),
		from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), strconv.Itoa(found.Limit), strings.Join(sorted, "\x00")}, "\x01")))
	key := hex.EncodeToString(sum[:])
	if e, ok := s.textSearches.get(key); ok {
		sets = e.sets
		return wrap(e.found)
	}
	records, err := s.store.SearchContentCaptures(store.WithAuditActor(ctx, corekit.ConsoleActor(who.session)), store.ContentCaptureFilter{All: all, Teams: teams, Limit: found.Limit + 1}, from, to, requestIDOf(who.request))
	if err != nil {
		return nil, found, err
	}
	if len(records) > found.Limit {
		records, found.Truncated = records[:found.Limit], true
	}
	found.Scanned = len(records)
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		return nil, found, err
	}
	maxBytes := c.TraceQuery.TextSearchRecordBytes()
	seen := map[[3]string]bool{}
	for _, rec := range records {
		if ctx.Err() != nil {
			return nil, found, ctx.Err()
		}
		// The record's own team decides, as in a reveal.
		if !contentAccessFor(c, who.session, grant, rec.TeamID).Sent {
			continue
		}
		text, ok := recordText(keys, rec, maxBytes)
		if !ok {
			continue
		}
		for _, p := range phrases {
			if key := [3]string{p, rec.TeamID, rec.RequestID}; strings.Contains(text, p) && !seen[key] {
				seen[key] = true
				sets[p][rec.TeamID] = append(sets[p][rec.TeamID], rec.RequestID)
				found.Matched++
			}
		}
	}
	s.textSearches.put(key, textSearchEntry{at: time.Now(), sets: sets, found: found})
	return wrap(found)
}

// recordText decrypts one record and returns, in lower case, what a
// preview shows of it: the text of the sent view's messages and the
// answer, never media or reasoning, each cut at maxBytes. A record that
// cannot be read has no text.
func recordText(keys []config.ContentKey, rec store.ContentCapture, maxBytes int) (string, bool) {
	plain, err := openContent(keys, rec)
	if err != nil {
		return "", false
	}
	defer clear(plain)
	var doc contentPlain
	if json.Unmarshal(plain, &doc) != nil {
		return "", false
	}
	var b strings.Builder
	sent := doc.Sent
	if sent != nil && sent.SameAsReceived && doc.Request != nil {
		same := *doc.Request
		same.Dialect = sent.Dialect
		sent = &same
	}
	if sent != nil {
		if raw, err := sideBytes(sent); err == nil {
			if input, ok := evaluationInput(sent.Dialect, raw); ok {
				var messages any
				if json.Unmarshal(projectMessages(input, contentAccess{Structure: true, Sent: true}), &messages) == nil {
					collectText(messages, &b, maxBytes)
				}
			}
		}
	}
	// A phrase never spans the request and the answer.
	b.WriteByte('\n')
	if doc.Response != nil {
		if answer, err := sideBytes(doc.Response); err == nil {
			text := string(answer)
			if doc.Response.Format != "stream_text" {
				text = answerText(rec.Operation, answer)
			}
			if len(text) > maxBytes {
				text = text[:maxBytes]
			}
			b.WriteString(text)
		}
	}
	return strings.ToLower(b.String()), true
}

// collectText gathers the text of a list of messages: every string under
// a content or text member, in order, up to limit bytes.
func collectText(v any, b *strings.Builder, limit int) {
	if b.Len() >= limit {
		return
	}
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			collectText(item, b, limit)
		}
	case map[string]any:
		for _, name := range []string{"content", "text", "parts", "output"} {
			switch inner := x[name].(type) {
			case string:
				if name == "content" || name == "text" || name == "output" {
					if room := limit - b.Len(); len(inner) > room {
						inner = inner[:max(room, 0)]
					}
					b.WriteString(inner)
					b.WriteByte('\n')
				}
			case []any, map[string]any:
				collectText(inner, b, limit)
			}
		}
	}
}
