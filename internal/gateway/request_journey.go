package gateway

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// requestJourney (request_journey) reconstructs what the gateway
// persisted about one request: its records, the stages those records prove,
// the other requests of its trace and an explicit list of what was never
// recorded. Authorization is the request log's: logs:read, live team
// membership for scoped roles, applied in SQL before every bound. A missing
// and an out-of-scope request ID answer the same 404.
func (s *Server) requestJourney(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	session, _ := s.readSession(r)
	c := s.current(r)
	if !c.Features["request_journey"] || !c.Features["request_logs"] || !c.Features["usage_analytics"] {
		problem(w, 404, "feature_disabled", "Request journey is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Log storage unavailable", errNoStorage)
		return
	}
	id := r.PathValue("id")
	if !safeRequestID.MatchString(id) {
		problem(w, 400, "invalid_request_id", "Invalid request ID")
		return
	}
	teams := readerScope(session)
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// Per-send detail needs both its own flag and the lines' source.
	sends := c.Features["journey_attempt_lines"] && c.Features["attempt_charge_lines"]
	records, err := s.store.RequestJourney(ctx, id, teams, sends)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "request_not_found", "Request not found")
		return
	}
	if err != nil {
		s.failAs(w, r, "request_journey_failed", 503, "storage_unavailable", "Request journey unavailable", err)
		return
	}
	show := journeyVisibility{
		Tags:           c.Features["usage_tags"],
		Session:        c.Features["session_tracking"],
		Valuation:      s.logValuationReadable(r, session),
		Prices:         s.pricesReadable(session),
		EndUser:        c.Features["end_user_tracking"],
		Owner:          c.Features["identity_ownership"],
		RequestedModel: c.FeatureOn("model_aliases"),
		Savings:        c.Features["cost_optimization"],
		CacheSaving:    c.Features[cacheHitSavingsFlag],
		Sends:          sends,
		TagSources:     c.Features["usage_tag_provenance"],
	}
	if s.clientSourceReadable(r, session) {
		latest := records.Events[len(records.Events)-1].UsageEvent
		ips, err := s.clientSourcesOf(ctx, []store.UsageEvent{latest})
		if err != nil {
			s.failAs(w, r, "request_journey_failed", 503, "storage_unavailable", "Request journey unavailable", err)
			return
		}
		show.ClientIP = ips[store.ClientSourceKey{RequestID: latest.RequestID, TraceID: latest.TraceID, KeyID: latest.KeyID}]
	}
	journey := buildRequestJourney(id, records, show)
	ref := store.LogReference(journey.Event.UsageEvent, 0)
	journey.Event.RequestIdentityNames = s.requestIdentity(ctx, r, ref).RequestIdentityNames
	journey.Events[len(journey.Events)-1] = journey.Event
	// With stored spans the stage, attempt and guardrail timing
	// is recorded: the journey links the trace and drops those gaps.
	if c.Features["span_store"] {
		traceID, spanID, source, err := s.traceOfRequest(ctx, id, teams)
		switch {
		case err == nil && (journey.Event.TraceID == "" || traceID == journey.Event.TraceID):
			journey.withStoredTrace(traceID, spanID, source)
			journey.SpanState = spanStateStored
		case err == nil:
			// A reused request ID can link to a different record's spans.
			journey.withSpanAbsence(spanStateNotStored, spanRetentionDays(c))
		case errors.Is(err, pgx.ErrNoRows):
			// No spans in the database: the copy may hold them, else the
			// journey says why there are none and offers no trace.
			state, copiedTrace, copiedSpan, serr := s.requestSpanState(ctx, c, id, teams)
			if serr != nil {
				s.log.WarnContext(r.Context(), "request_journey_trace_unavailable", "request_id", requestIDOf(r), "error", serr)
				break
			}
			journey.SpanState = state
			if state == spanStateAnalyticsStore && (journey.Event.TraceID == "" || copiedTrace == journey.Event.TraceID) {
				journey.withStoredTrace(copiedTrace, copiedSpan, spanSourceAnalyticsStore)
			} else {
				journey.withSpanAbsence(state, spanRetentionDays(c))
			}
		default:
			// Optional enrichment: the journey still answers, with its gaps.
			s.log.WarnContext(r.Context(), "request_journey_trace_unavailable", "request_id", requestIDOf(r), "error", err)
		}
	}
	// The request's evaluation results, in the request log's
	// team scope.
	if results, err := s.resultsFor(r, session, teams, store.EvaluationFilter{RequestIDs: []string{id}}); err != nil {
		s.log.WarnContext(r.Context(), "request_journey_evaluations_unavailable", "request_id", requestIDOf(r), "error", err)
	} else {
		journey.Evaluations = results
	}
	// A judge's own request says what it judged; the origin is
	// shown with evaluation_tracing only.
	latest := records.Events[len(records.Events)-1].UsageEvent
	if s.sessionTracing(r, latest.Team) {
		if latest.Origin == "evaluation" {
			journey.JudgeOf, _ = s.judgeOf(r, session, teams, latest.TraceID, nil)
		}
	} else {
		journey.Event.Origin = ""
		for i := range journey.Events {
			journey.Events[i].Origin = ""
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, journey)
}

// journeyVisibility follows the request log export's flag gating: a field
// appears only while the feature that defines it is on.
type journeyVisibility struct {
	Tags, Session, Valuation, Prices bool
	EndUser, Owner, RequestedModel   bool
	Savings                          bool
	// CacheSaving shows what a chat cache hit saved (cache_hit_savings).
	CacheSaving bool
	// TagSources shows which layer set each tag (usage_tag_provenance).
	TagSources bool
	// Sends shows each provider send of a retried or fallen-back request
	// from its charge lines (journey_attempt_lines); its money and tokens
	// follow Valuation.
	Sends bool
	// ClientIP is the latest record's stored client address, set only when
	// the session may read client source metadata.
	ClientIP string
}

type requestJourneyView struct {
	RequestID       string               `json:"request_id"`
	Permalink       string               `json:"permalink"`
	Event           store.JourneyEvent   `json:"event"`
	Events          []store.JourneyEvent `json:"events"`
	EventsTruncated bool                 `json:"events_truncated"`
	// Evaluations are the request's evaluation results.
	Evaluations []evaltypes.EvaluationView `json:"evaluations,omitempty"`
	// JudgeOf, on a judge's own request (evaluation_tracing), is what it
	// judged: the evaluator and the evaluated span or trace.
	JudgeOf        *evaltypes.JudgeOfView `json:"judge_of,omitempty"`
	Stages         []journeyStage         `json:"stages"`
	Trace          journeyTrace           `json:"trace"`
	Session        *journeySession        `json:"session,omitempty"`
	Gaps           []journeyGap           `json:"gaps"`
	ValuationShown bool                   `json:"valuation_shown"`
	// Reservations and Receipts: the request's budget reservations
	// (money only with valuation) and durable receipts.
	Reservations []store.JourneyReservation `json:"reservations"`
	Receipts     []store.JourneyReceipt     `json:"receipts"`
	// UpstreamSends lists the latest record's provider sends, oldest first,
	// when journey_attempt_lines is on and the record has charge lines.
	UpstreamSends []journeySend `json:"upstream_sends,omitempty"`
	// StoredTrace names the request's stored trace and request span, when
	// the span store has them.
	StoredTrace *journeyStoredTrace `json:"stored_trace,omitempty"`
	// SpanState says, with span_store on, whether the request's spans are
	// stored, in the analytics store copy only, expired, sampled out or not
	// stored.
	SpanState string `json:"span_state,omitempty"`
}

type journeyStoredTrace struct {
	TraceID string `json:"trace_id"`
	SpanID  string `json:"span_id"`
	// Source is database, or analytics_store past the database's retention.
	Source string `json:"source"`
}

// spanCoveredGaps are what stored spans record: stage, attempt and
// guardrail timing, and the spans themselves.
var spanCoveredGaps = map[string]bool{"stage_timing_not_persisted": true, "attempt_timing_not_persisted": true, "attempt_detail_not_persisted": true, "guardrail_passes_not_persisted": true, "spans_in_trace_backend": true}

// withSpanAbsence replaces the "spans are not stored" gap with why this
// request has none, so the console offers no trace to open.
func (j *requestJourneyView) withSpanAbsence(state string, retentionDays int) {
	var gap journeyGap
	switch state {
	case spanStateExpired:
		gap = journeyGap{"spans_expired", "received", "This request's spans were removed after the span store's retention (" + strconv.Itoa(retentionDays) + " days). The request log, ledger and receipts below remain; use the trace ID in your tracing backend."}
	case spanStateSampledOut:
		gap = journeyGap{"spans_sampled_out", "received", "The span store sampled this trace out (spans.sample_rate). The request log, ledger and receipts below remain; use the trace ID in your tracing backend."}
	default:
		gap = journeyGap{"spans_not_stored", "received", "No spans were stored for this request: it was served before the span store was on, or its spans were dropped (gateway_span_store_spans_total counts drops)."}
	}
	for i, g := range j.Gaps {
		if g.Code == "spans_in_trace_backend" {
			j.Gaps[i] = gap
			return
		}
	}
	j.Gaps = append(j.Gaps, gap)
}

func (j *requestJourneyView) withStoredTrace(traceID, spanID, source string) {
	j.StoredTrace = &journeyStoredTrace{TraceID: traceID, SpanID: spanID, Source: source}
	gaps := j.Gaps[:0:0]
	for _, g := range j.Gaps {
		if !spanCoveredGaps[g.Code] {
			gaps = append(gaps, g)
		}
	}
	j.Gaps = gaps
}

// journeySend is one provider send of a request: target, what came back and,
// for a session that may read valuations, its own valuation. Never a rate.
type journeySend struct {
	Attempt      int     `json:"attempt"`
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	Outcome      string  `json:"outcome"`
	Status       *int    `json:"status,omitempty"`
	Final        bool    `json:"final"`
	State        string  `json:"valuation_state,omitempty"`
	Reason       string  `json:"valuation_reason,omitempty"`
	AmountUSD    *string `json:"amount_usd,omitempty"`
	InputTokens  *int64  `json:"input_tokens,omitempty"`
	OutputTokens *int64  `json:"output_tokens,omitempty"`
}

type journeyStage struct {
	ID    string        `json:"id"`
	State string        `json:"state"`
	Facts []journeyFact `json:"facts"`
}

type journeyFact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type journeyTrace struct {
	TraceID   string                 `json:"trace_id"`
	Related   []store.JourneyRelated `json:"related"`
	Truncated bool                   `json:"truncated"`
}

type journeySession struct {
	SessionID string `json:"session_id"`
}

type journeyGap struct {
	Code    string `json:"code"`
	Stage   string `json:"stage"`
	Message string `json:"message"`
}

// Gaps every journey carries: the storage contract never records these, so
// the console states them instead of implying a complete timeline.
var journeyStorageGaps = []journeyGap{
	journeyAttemptDetailGap,
	{"stage_timing_not_persisted", "routing", "Internal stage durations (admission, guardrails, routing) are not stored; only total duration and time to first byte."},
	{"guardrail_passes_not_persisted", "admission", "A guardrail that blocked is recorded; guardrails that ran and passed are not."},
	{"spans_in_trace_backend", "received", "Spans are exported over OTLP and are not stored by the gateway; use the trace ID in your tracing backend."},
	{"bodies_not_stored", "response", "Request and response bodies are not stored in request logs."},
}

var (
	journeyAttemptDetailGap = journeyGap{"attempt_detail_not_persisted", "upstream", "Only the number of upstream attempts is stored; each retry's or fallback's provider, status and timing is not."}
	// With charge lines only the timing of each send stays unknown.
	journeyAttemptTimingGap = journeyGap{"attempt_timing_not_persisted", "upstream", "Each provider send's target, outcome and status is stored; its timing is not."}
)

func buildRequestJourney(id string, records store.RequestJourneyRecords, show journeyVisibility) requestJourneyView {
	events := make([]store.JourneyEvent, len(records.Events))
	copy(events, records.Events)
	for i := range events {
		if !show.Tags {
			events[i].Tags = nil
		}
		if !show.Tags || !show.TagSources {
			events[i].TagSources = nil
		}
		if !show.Session {
			events[i].SessionID = ""
		}
		if !show.EndUser {
			events[i].EndUser = ""
		}
		if !show.Owner {
			events[i].OwnerKind, events[i].OwnerID = "", ""
		}
		// A refused model has only the name asked for; it shows whatever
		// the model_aliases flag says.
		if !show.RequestedModel && events[i].ErrorCode != "model_forbidden" {
			events[i].RequestedModel = ""
		}
		if !show.CacheSaving {
			events[i].CacheSaving = nil
		}
		if !show.Savings {
			events[i].AvoidedInputTokens, events[i].AvoidedOutputTokens, events[i].CachedInputTokens, events[i].AutoRouteBaseline, events[i].AutoRouteTransition = nil, nil, nil, "", ""
		}
		if !show.Valuation {
			events[i].ValuationState, events[i].ValuationReason, events[i].AmountUSD, events[i].Revaluation = "", "", nil, nil
			events[i].Valuation = nil
		} else if events[i].ValuationState == "" {
			events[i].ValuationState, events[i].ValuationReason = "unvalued", "valuation_not_recorded"
			events[i].Valuation = &store.RequestLogValuation{State: "unvalued", Reason: "valuation_not_recorded"}
		} else if events[i].Valuation != nil {
			cost := *events[i].Valuation
			cost.Basis = store.LogValuationBasis(append([]string(nil), cost.Basis...), show.Prices)
			events[i].Valuation = &cost
		}
	}
	e := events[len(events)-1]
	view := requestJourneyView{
		RequestID: id, Permalink: "/ui/#/logs/request/" + id, Event: e, Events: events,
		EventsTruncated: records.EventsTruncated, Trace: journeyTrace{TraceID: e.TraceID, Related: records.Related, Truncated: records.RelatedTrunc},
		Gaps: append([]journeyGap{}, journeyStorageGaps...), ValuationShown: e.ValuationState != "",
	}
	if view.Trace.Related == nil {
		view.Trace.Related = []store.JourneyRelated{}
	}
	view.Receipts = append([]store.JourneyReceipt{}, records.Receipts...)
	view.Reservations = []store.JourneyReservation{}
	for _, q := range records.Reservations {
		if !show.Valuation {
			// The reservation's state and kind stay; its money follows the
			// valuation's visibility, as every amount of the journey does.
			q.ReservedUSD, q.SettledUSD = "", nil
		}
		view.Reservations = append(view.Reservations, q)
	}
	if e.SessionID != "" {
		view.Session = &journeySession{SessionID: e.SessionID}
	}
	gap := func(code, stage, message string) {
		view.Gaps = append(view.Gaps, journeyGap{code, stage, message})
	}
	fact := func(facts []journeyFact, name, value string) []journeyFact {
		if value == "" {
			return facts
		}
		return append(facts, journeyFact{name, value})
	}
	optional := func(v *int64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatInt(*v, 10)
	}

	received := fact(nil, "at", e.At.UTC().Format(time.RFC3339Nano))
	received = fact(received, "principal", e.Principal)
	received = fact(received, "key_id", e.KeyID)
	received = fact(received, "team", e.Team)
	received = fact(received, "project_id", e.ProjectID)
	received = fact(received, "created_by", e.KeyCreatedBy)
	if e.OwnerKind != "" {
		received = fact(received, "owner", e.OwnerKind+":"+e.OwnerID)
	}
	received = fact(received, "end_user", e.EndUser)
	received = fact(received, "session_id", e.SessionID)
	received = fact(received, "operation", e.Operation)
	if len(e.TagSources) > 0 {
		names := make([]string, 0, len(e.TagSources))
		for name := range e.TagSources {
			names = append(names, name)
		}
		sort.Strings(names)
		parts := make([]string, len(names))
		for i, name := range names {
			parts[i] = name + "=" + e.TagSources[name]
		}
		received = fact(received, "tag_sources", strings.Join(parts, ", "))
	}
	received = fact(received, "client_ip", show.ClientIP)
	view.Stages = append(view.Stages, journeyStage{"received", "recorded", received})

	// A gateway problem code with no provider means the request was refused
	// before any upstream send; a guardrail block may happen on either side.
	admission := journeyStage{ID: "admission", State: "passed"}
	switch {
	case e.GuardrailBlocked != "":
		admission.State = "blocked"
		admission.Facts = fact(fact(nil, "guardrail", e.GuardrailBlocked), "error_code", e.ErrorCode)
	case e.ErrorCode != "" && e.Provider == "" && !cutAnswerCode(e.ErrorCode):
		admission.State = "refused"
		admission.Facts = fact(nil, "error_code", e.ErrorCode)
	}
	view.Stages = append(view.Stages, admission)

	routing := journeyStage{ID: "routing", State: "recorded"}
	routing.Facts = fact(routing.Facts, "requested_model", e.RequestedModel)
	routing.Facts = fact(routing.Facts, "model", e.Model)
	routing.Facts = fact(routing.Facts, "auto_route", e.AutoRoute)
	routing.Facts = fact(routing.Facts, "auto_route_baseline", e.AutoRouteBaseline)
	routing.Facts = fact(routing.Facts, "auto_route_choice", e.AutoRouteChoice)
	routing.Facts = fact(routing.Facts, "auto_route_reason", e.AutoRouteReason)
	routing.Facts = fact(routing.Facts, "auto_route_transition", e.AutoRouteTransition)
	if e.CacheKind != "" {
		routing.State = "cache_hit"
		routing.Facts = fact(routing.Facts, "cache_kind", e.CacheKind)
	}
	if admission.State == "refused" || (admission.State == "blocked" && e.Provider == "") {
		routing.State = "not_reached"
	}
	view.Stages = append(view.Stages, routing)

	upstream := journeyStage{ID: "upstream", State: "recorded"}
	switch {
	case e.CacheKind != "":
		upstream.State = "skipped"
	case e.Provider == "":
		upstream.State = "not_reached"
	default:
		// A provider's own error status, or an answer the provider cut
		// after it started.
		if e.Status >= 400 && e.ErrorCode == "" || e.ErrorCode == streamInterruptedCode {
			upstream.State = "failed"
		}
		upstream.Facts = fact(upstream.Facts, "provider", e.Provider)
		if e.Attempts != nil {
			upstream.Facts = fact(upstream.Facts, "attempts", strconv.Itoa(*e.Attempts))
		} else {
			gap("attempts_not_recorded", "upstream", "The number of upstream attempts was not recorded for this request (request_attempts was off or the record predates it).")
		}
		upstream.Facts = fact(upstream.Facts, "service_tier", e.ServiceTier)
		upstream.Facts = fact(upstream.Facts, "timeout_kind", e.TimeoutKind)
		upstream.Facts = fact(upstream.Facts, "stream_settle", e.StreamSettle)
	}
	if show.Sends && upstream.State != "skipped" && upstream.State != "not_reached" {
		// The sends of the latest record replace the coarse gap: lines exist
		// for a retried or fallen-back request, and a single send is the
		// record itself.
		lines := records.Events[len(records.Events)-1].ChargeLines
		single := e.Attempts != nil && *e.Attempts == 1
		if len(lines) > 0 || single {
			for i := range view.Gaps {
				if view.Gaps[i].Code == journeyAttemptDetailGap.Code {
					view.Gaps[i] = journeyAttemptTimingGap
				}
			}
		}
		for _, l := range lines {
			send := journeySend{Attempt: l.Attempt, Provider: l.Provider, Model: l.Model, Outcome: l.Outcome, Status: l.Status, Final: l.Final}
			if show.Valuation {
				send.State, send.Reason, send.AmountUSD, send.InputTokens, send.OutputTokens = l.State, l.Reason, l.AmountUSD, l.InputTokens, l.OutputTokens
			}
			view.UpstreamSends = append(view.UpstreamSends, send)
		}
	}
	view.Stages = append(view.Stages, upstream)

	response := journeyStage{ID: "response", State: "succeeded"}
	// An answer cut after it started keeps its success status and is not
	// a success.
	if e.Status >= 400 || cutAnswerCode(e.ErrorCode) {
		response.State = "failed"
	}
	response.Facts = fact(response.Facts, "status", strconv.Itoa(e.Status))
	response.Facts = fact(response.Facts, "duration_ms", strconv.FormatInt(e.DurationMS, 10))
	if e.TTFBMS != nil {
		response.Facts = fact(response.Facts, "ttfb_ms", optional(e.TTFBMS))
	} else {
		gap("first_byte_not_recorded", "response", "Time to first byte was not recorded (request_timing was off, the request failed before a byte, or the record predates it).")
	}
	response.Facts = fact(response.Facts, "error_code", e.ErrorCode)
	if e.InputTokens != nil || e.OutputTokens != nil {
		response.Facts = fact(response.Facts, "input_tokens", optional(e.InputTokens))
		response.Facts = fact(response.Facts, "output_tokens", optional(e.OutputTokens))
		response.Facts = fact(response.Facts, "cached_input_tokens", optional(e.CachedInputTokens))
	} else {
		gap("usage_not_reported", "response", "The provider reported no token usage; unknown usage is not zero.")
	}
	view.Stages = append(view.Stages, response)

	if view.ValuationShown {
		accounting := journeyStage{ID: "accounting", State: e.ValuationState}
		accounting.Facts = fact(accounting.Facts, "valuation_reason", e.ValuationReason)
		if e.AmountUSD != nil {
			accounting.Facts = fact(accounting.Facts, "amount_usd", *e.AmountUSD)
		}
		if e.Revaluation != nil {
			accounting.Facts = fact(accounting.Facts, "revalued_at", e.Revaluation.At.Format(time.RFC3339Nano))
		}
		if e.ValuationState == "unvalued" {
			gap("valuation_not_recorded", "accounting", "No valuation was recorded for this record; its cost is unknown, not zero.")
		}
		view.Stages = append(view.Stages, accounting)
	}
	if e.TraceID == "" {
		gap("trace_id_missing", "received", "This record has no trace ID, so related requests cannot be joined.")
	}
	if records.EventsTruncated {
		gap("events_truncated", "received", "More records share this request ID than a journey returns; the oldest are not shown.")
	}
	if records.RelatedTrunc {
		gap("related_truncated", "received", "More requests share this trace than a journey returns.")
	}
	// A stage without facts is an empty array, never null.
	for i := range view.Stages {
		if view.Stages[i].Facts == nil {
			view.Stages[i].Facts = []journeyFact{}
		}
	}
	return view
}
