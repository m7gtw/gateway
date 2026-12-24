package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Per-request audit events. With logging.request_events: stdout,
// every finished request that reaches the usage registry (an authenticated
// inference call with an operation) produces exactly one JSON line,
// {"event":"gateway.request","schema_version":1,...}, on the same stdout as
// the structured log. The line holds metadata only: identifiers, timings,
// routing, counters, cost and policy outcomes, never a prompt, an answer, a
// provider error message, a header or a credential.
//
// The request never waits for it. The root handler copies the metadata into
// a value and offers it to a bounded queue without blocking; one goroutine
// values, encodes and writes it. A full queue drops the event, counts it in
// gateway_request_events_dropped_total and logs one aggregated warning per
// interval. Shutdown drains what the queue still holds, bounded by a
// deadline.

const (
	requestEventName          = "gateway.request"
	RequestEventSchemaVersion = 1
	// requestEventQueueSize bounds the events waiting for stdout. At a few
	// hundred bytes of metadata each, a full queue holds a few MiB.
	requestEventQueueSize = 4096
	// requestEventListLimit bounds every list in an event (guardrails,
	// parameter names, tags), so one request cannot produce a huge line.
	requestEventListLimit = 32
)

// requestEventWarnEvery spaces the aggregated drop warnings; a variable so
// tests can shorten it.
var requestEventWarnEvery = 30 * time.Second

// safeEventName admits configured identifiers and API field names; anything
// else a client could have chosen is left out of the event, never echoed.
var safeEventName = lazyregexp.New(`^[A-Za-z0-9_.:-]{1,64}$`)

// safeErrorCode is the shape of every gateway problem code.
var safeErrorCode = lazyregexp.New(`^[a-z][a-z0-9_]{0,63}$`)

// RequestEventWriter owns the queue and the goroutine that writes events.
type RequestEventWriter struct {
	out   io.Writer
	log   *slog.Logger
	queue chan requestEventJob
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	// abandon counts, once, the events a Close that timed out leaves queued.
	abandon sync.Once
	// abandoned makes a later Close return at once: shutdown calls Close
	// twice, and a worker stuck in a write must not cost a second window.
	abandoned atomic.Bool
	// gate is held for writing while the writer closes, so no event enters
	// the queue after the worker drained it for the last time.
	gate   sync.RWMutex
	closed bool

	written, dropped, failed atomic.Int64
	// reported is what the last aggregated warning covered (worker only).
	reported int64
}

// NewRequestEventWriter starts the writer. out must serialize its Write
// calls with every other writer of the same stream (telemetry.SyncWriter),
// so an event line and a log record never interleave.
func NewRequestEventWriter(out io.Writer, log *slog.Logger) *RequestEventWriter {
	return newRequestEventWriter(out, log, requestEventQueueSize)
}

func newRequestEventWriter(out io.Writer, log *slog.Logger, size int) *RequestEventWriter {
	if log == nil {
		log = slog.Default()
	}
	w := &RequestEventWriter{out: out, log: log, queue: make(chan requestEventJob, size), stop: make(chan struct{}), done: make(chan struct{})}
	go w.run()
	return w
}

// offer never blocks: a full or closed queue drops the event and counts it.
func (w *RequestEventWriter) offer(job requestEventJob) {
	w.gate.RLock()
	defer w.gate.RUnlock()
	if w.closed {
		w.dropped.Add(1)
		return
	}
	select {
	case w.queue <- job:
	default:
		w.dropped.Add(1)
	}
}

// Close stops intake and writes what is queued, until ctx ends. Events still
// queued then are counted as dropped.
func (w *RequestEventWriter) Close(ctx context.Context) {
	w.gate.Lock()
	w.closed = true
	w.gate.Unlock()
	w.once.Do(func() { close(w.stop) })
	if w.abandoned.Load() {
		return
	}
	select {
	case <-w.done:
	case <-ctx.Done():
		// The worker is stuck in a write; what it has not taken is lost.
		// Count it once, even if Close is called again.
		w.abandon.Do(func() { w.dropped.Add(int64(len(w.queue))) })
		w.abandoned.Store(true)
	}
}

func (w *RequestEventWriter) run() {
	defer close(w.done)
	defer corekit.RecoverWorker(w.log, "requestEvents.run")
	ticker := time.NewTicker(requestEventWarnEvery)
	defer ticker.Stop()
	for {
		select {
		case job := <-w.queue:
			w.write(job)
		case <-ticker.C:
			w.warnLosses()
		case <-w.stop:
			for {
				select {
				case job := <-w.queue:
					w.write(job)
				default:
					w.warnLosses()
					return
				}
			}
		}
	}
}

// write encodes and writes one event as one Write call. A defect in one
// event is counted and never stops the worker.
func (w *RequestEventWriter) write(job requestEventJob) {
	defer func() {
		if p := recover(); p != nil {
			w.failed.Add(1)
			w.log.Error("background_panic", "worker", "requestEvents.write", "error", fmt.Sprint(p), "stack", corekit.PanicStack())
		}
	}()
	line, err := job.encode()
	if err != nil {
		w.failed.Add(1)
		return
	}
	if _, err = w.out.Write(line); err != nil {
		w.failed.Add(1)
		return
	}
	w.written.Add(1)
}

// warnLosses logs once for every loss since the previous warning, never per
// event, so a saturated stdout is not flooded with warnings too.
func (w *RequestEventWriter) warnLosses() {
	lost := w.dropped.Load() + w.failed.Load()
	if lost == w.reported {
		return
	}
	w.log.Warn("request_events_dropped", "dropped_total", w.dropped.Load(), "failed_total", w.failed.Load(), "since_last_warning", lost-w.reported)
	w.reported = lost
}

func (w *RequestEventWriter) writeMetrics(out io.Writer) {
	fmt.Fprintln(out, "# HELP gateway_request_events_written_total Per-request audit events written to stdout (logging.request_events).")
	fmt.Fprintln(out, "# TYPE gateway_request_events_written_total counter")
	fmt.Fprintf(out, "gateway_request_events_written_total %d\n", w.written.Load())
	fmt.Fprintln(out, "# HELP gateway_request_events_dropped_total Per-request audit events lost: queue_full (the bounded queue was full or closed) or write_error (encoding or stdout failed).")
	fmt.Fprintln(out, "# TYPE gateway_request_events_dropped_total counter")
	fmt.Fprintf(out, "gateway_request_events_dropped_total{reason=\"queue_full\"} %d\n", w.dropped.Load())
	fmt.Fprintf(out, "gateway_request_events_dropped_total{reason=\"write_error\"} %d\n", w.failed.Load())
}

// SetRequestEvents attaches the writer main built for
// logging.request_events: stdout; nil (the default) emits nothing.
func (s *Server) SetRequestEvents(w *RequestEventWriter) { s.requestEvents = w }

// requestEvent is schema version 1. Every member is always present; null
// means unknown or not applicable, never zero.
type requestEvent struct {
	ProjectID     string `json:"project_id,omitempty"`
	CreatedBy     string `json:"created_by,omitempty"`
	Event         string `json:"event"`
	SchemaVersion int    `json:"schema_version"`
	RequestID     string `json:"request_id"`
	TraceID       string `json:"trace_id"`
	SpanID        string `json:"span_id"`
	StartedAt     string `json:"started_at"`
	EndedAt       string `json:"ended_at"`
	DurationMS    int64  `json:"duration_ms"`
	TTFBMS        *int64 `json:"ttfb_ms"`
	Method        string `json:"method"`
	Route         string `json:"route"`
	Operation     string `json:"operation"`
	Internal      bool   `json:"internal"`

	RequestedModel *string `json:"requested_model"`
	Model          *string `json:"model"`
	AutoRoute      *string `json:"auto_route"`
	// What the router chose, why, and what the turn did to the provider's
	// prompt cache, added within schema version 1.
	AutoRouteChoice     *string `json:"auto_route_choice"`
	AutoRouteReason     *string `json:"auto_route_reason"`
	AutoRouteTransition *string `json:"auto_route_transition"`
	// BudgetFallback is the budget tier that chose the serving alias,
	// added within schema version 1; omitted when none did.
	BudgetFallback *requestEventBudgetFallback `json:"budget_fallback,omitempty"`
	// ExternalAuthorization is the decision of the external authorization
	// service (external_authorization), added within schema version 1;
	// omitted when the service was not asked.
	ExternalAuthorization *requestEventExternalAuthorization `json:"external_authorization,omitempty"`
	Provider              *string                            `json:"provider"`
	ProviderModel         *string                            `json:"provider_model"`
	// WireAPI is the OpenAI API that provider_model was called with,
	// added within schema version 1.
	WireAPI   *string `json:"wire_api"`
	Attempts  *int    `json:"attempts"`
	Retries   *int    `json:"retries"`
	Fallbacks *int    `json:"fallbacks"`

	Status      int     `json:"status"`
	Result      string  `json:"result"`
	ErrorCode   *string `json:"error_code"`
	TimeoutKind *string `json:"timeout_kind"`
	Stream      bool    `json:"stream"`
	// Truncated says an answer that started (status already sent) ended
	// without its end: a cut stream or an aborted connection.
	Truncated bool `json:"truncated"`

	Cache  requestEventCache  `json:"cache"`
	Tokens requestEventTokens `json:"tokens"`
	Cost   requestEventCost   `json:"cost"`

	KeyID        string            `json:"key_id"`
	Principal    *string           `json:"principal"`
	Team         *string           `json:"team"`
	Organization *string           `json:"organization"`
	Owner        *requestEventPair `json:"owner"`
	EndUser      *string           `json:"end_user"`
	SessionID    *string           `json:"session_id"`
	Tags         map[string]string `json:"tags"`

	Guardrails []requestEventGuardrail `json:"guardrails"`
	Parameters requestEventParameters  `json:"parameters"`
	// GenAI maps the model call to the OpenTelemetry GenAI semantic
	// conventions, added within schema version 1.
	GenAI requestEventGenAI `json:"gen_ai"`
}

type requestEventCache struct {
	Hit  bool    `json:"hit"`
	Kind *string `json:"kind"`
	// Saved is what a chat answer cache hit saved (cache_hit_savings), as
	// its usage event records it; absent when unknown or the flag is off.
	Saved *store.CacheSaving `json:"saved,omitempty"`
}

type requestEventTokens struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cache_read"`
	CacheWrite *int64 `json:"cache_write"`
	Reasoning  *int64 `json:"reasoning"`
}

type requestEventCost struct {
	Amount   *string  `json:"amount"`
	Currency *string  `json:"currency"`
	State    string   `json:"state"`
	Reason   *string  `json:"reason"`
	Basis    []string `json:"basis,omitempty"`
}

type requestEventPair struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type requestEventGuardrail struct {
	ID       string `json:"id"`
	Stage    string `json:"stage"`
	Outcome  string `json:"outcome"`
	Findings int    `json:"findings"`
}

type requestEventParameters struct {
	Defaulted          []string `json:"defaulted"`
	Overridden         []string `json:"overridden"`
	Capped             []string `json:"capped"`
	Dropped            []string `json:"dropped"`
	UnsupportedDropped []string `json:"unsupported_dropped"`
	NotApplicable      []string `json:"not_applicable"`
	// Omitted counts names left out because they were not plain field
	// names or past the list limit.
	Omitted int `json:"omitted"`
}

// requestEventJob is what the request hands over: the event and, under
// usage_valuation, what the worker values it with.
type requestEventJob struct {
	event     requestEvent
	valuation *requestEventValuation
}

type requestEventValuation struct {
	usage    store.UsageEvent
	rate     *store.RateSnapshot
	reason   string
	estimate valuationEstimate
	// lines are the request's earlier sends and final its last one
	// (attempt_charge_lines), taken when the event is offered, so the
	// event is valued as the ledger records the request.
	lines []store.ChargeLine
	final store.ChargeLine
}

func (j requestEventJob) encode() ([]byte, error) {
	e := j.event
	if j.valuation != nil {
		v := j.valuation.estimate.evaluate(j.valuation.usage, j.valuation.rate, j.valuation.reason)
		if len(j.valuation.lines) > 0 {
			v = store.ComposeAttempts(v, j.valuation.lines, j.valuation.final)
		}
		e.Cost.State = v.State
		if v.Reason != "" {
			e.Cost.Reason = stringRef(v.Reason)
		}
		if v.AmountUSD != nil {
			e.Cost.Amount, e.Cost.Currency = stringRef(*v.AmountUSD), stringRef("USD")
		}
		if v.State == usagerepo.ValuationEstimated {
			e.Cost.Basis = v.Basis[:min(len(v.Basis), requestEventListLimit)]
		}
	}
	line, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func stringRef(v string) *string { return &v }

func optionalString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// storedErrorCode is the gateway problem code the usage record keeps:
// the same shape the request event accepts, else nothing.
func storedErrorCode(code string) string {
	if code != "" && safeErrorCode.MatchString(code) {
		return code
	}
	return ""
}

// blockingGuardrail is the first guardrail whose outcome blocked the
// request or its answer; guardrail IDs come from configuration.
func blockingGuardrail(u *usageState) string {
	for _, g := range u.guardrails {
		if g.Outcome == "blocked" && g.ID != "" && len(g.ID) <= 128 {
			return g.ID
		}
	}
	return ""
}

func optionalCount(n int) *int {
	if n <= 0 {
		return nil
	}
	return &n
}

// safeNames keeps the plain field names, in order, up to the list limit,
// and reports how many it left out. With known, only those names are kept.
func safeNames(names []string, omitted *int, known ...map[string]bool) []string {
	out := make([]string, 0, min(len(names), requestEventListLimit))
	for _, name := range names {
		if len(out) == requestEventListLimit || !safeEventName.MatchString(name) || len(known) > 0 && !known[0][name] {
			*omitted++
			continue
		}
		out = append(out, name)
	}
	return out
}

// requestResult is the class of the outcome, from the final status and the
// gateway's own error code.
func requestResult(status int, timeoutKind, errorCode string) string {
	switch {
	case status == 499:
		return "client_closed"
	case errorCode == "guardrail_blocked" || errorCode == "guardrail_blocked_output":
		return "blocked"
	case errorCode == cacheOnlyMissCode:
		// 504 by RFC 9111, but neither a deadline nor a failure: the client
		// asked for a stored answer only and there is none.
		return "client_error"
	case timeoutKind != "" || status == http.StatusGatewayTimeout:
		return "timeout"
	case status == http.StatusTooManyRequests:
		return "rate_limited"
	case status < 400:
		return "success"
	case status < 500:
		return "client_error"
	default:
		return "server_error"
	}
}

// offerRequestEvent copies the request's metadata and hands it to the
// writer. It runs in the root handler after the usage record, does no I/O
// and never blocks.
func (s *Server) offerRequestEvent(r *http.Request, c *config.Config, usage *usageState, rec *statusWriter, e store.UsageEvent, span telemetry.SpanContext, method, route string, ended time.Time) {
	w := s.requestEvents
	if w == nil || usage == nil {
		return
	}
	ev := requestEvent{
		Event: requestEventName, SchemaVersion: RequestEventSchemaVersion,
		RequestID: e.RequestID, TraceID: span.TraceID, SpanID: span.SpanID,
		StartedAt: e.At.UTC().Format(time.RFC3339Nano), EndedAt: ended.UTC().Format(time.RFC3339Nano),
		DurationMS: e.DurationMS,
		Method:     method, Route: route, Operation: e.Operation, Internal: isInternalCall(r) || usage.internalOrigin,
		Model: optionalString(e.Model), AutoRoute: optionalString(e.AutoRoute),
		AutoRouteChoice: optionalString(e.AutoRouteChoice), AutoRouteReason: optionalString(e.AutoRouteReason), AutoRouteTransition: optionalString(e.AutoRouteTransition),
		Provider: optionalString(e.Provider),
		Status:   e.Status, TimeoutKind: optionalString(e.TimeoutKind), Stream: usage.stream,
		KeyID: e.KeyID, Principal: optionalString(e.Principal), Team: optionalString(e.Team),
		Organization: optionalString(usage.organization),
		ProjectID:    usage.projectID,
		CreatedBy:    usage.keyCreatedBy,
		EndUser:      optionalString(e.EndUser), SessionID: optionalString(e.SessionID),
		Tags:       map[string]string{},
		Guardrails: []requestEventGuardrail{},
	}
	ev.RequestedModel = ev.Model
	if e.RequestedModel != "" {
		ev.RequestedModel = optionalString(e.RequestedModel)
	}
	if f := usage.budgetFallback; f != nil {
		ev.BudgetFallback = &requestEventBudgetFallback{PolicyID: f.policy, AtPercent: f.atPercent, From: f.from, To: f.to}
	}
	if usage.externalAuthorization != 0 {
		ev.ExternalAuthorization = &requestEventExternalAuthorization{Decision: externalDecisionNames[usage.externalAuthorization], DurationMS: int64(usage.externalAuthorizationMS)}
	}
	if !rec.firstWrite.IsZero() {
		ms := rec.firstWrite.Sub(e.At).Milliseconds()
		ev.TTFBMS = &ms
	}
	// Attempts are the provider sends; without a send (a cache hit, a
	// refusal before dispatch, an operation that does not count) all three
	// stay null.
	if usage.sends > 0 {
		ev.Attempts, ev.Fallbacks = optionalCount(usage.sends), new(int)
		*ev.Fallbacks = usage.targetSwitches
		retries := max(usage.sends-1-usage.targetSwitches, 0)
		ev.Retries = &retries
		if e.Provider != "" && e.Provider == usage.sentProvider {
			ev.ProviderModel = optionalString(usage.sentModel)
			ev.WireAPI = optionalString(usage.wireAPI)
		}
	} else if usage.attempts > 0 {
		ev.Attempts = optionalCount(usage.attempts)
	}
	if code := outcomeErrorCode(rec, usage); code != "" {
		ev.ErrorCode = &code
	}
	ev.Result = requestResult(e.Status, e.TimeoutKind, rec.errorCode)
	ev.GenAI = s.genAIEvent(c, usage, e.Status)
	// A 2xx whose answer was cut after it started is not a success.
	if ev.Result == "success" {
		switch usage.streamCut {
		case "client":
			ev.Result = "client_closed"
		case "provider", "gateway":
			ev.Result = "server_error"
		}
	}
	ev.Truncated = usage.streamCut != ""
	ev.Cache = requestEventCache{Hit: e.CacheKind != "", Kind: optionalString(e.CacheKind), Saved: e.CacheSaving}
	ev.Tokens = requestEventTokens{Input: e.InputTokens, Output: e.OutputTokens, CacheRead: e.CachedInputTokens, CacheWrite: usage.cacheWriteTokens, Reasoning: usage.reasoningTokens}
	if e.OwnerKind != "" && e.OwnerID != "" {
		ev.Owner = &requestEventPair{Kind: e.OwnerKind, ID: e.OwnerID}
	}
	keys := make([]string, 0, len(e.Tags))
	for k := range e.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(ev.Tags) == requestEventListLimit {
			break
		}
		ev.Tags[k] = e.Tags[k]
	}
	for _, g := range usage.guardrails {
		if len(ev.Guardrails) == requestEventListLimit {
			break
		}
		ev.Guardrails = append(ev.Guardrails, g)
	}
	p := usage.parameters
	ev.Parameters.Defaulted = safeNames(p.defaulted, &ev.Parameters.Omitted)
	ev.Parameters.Overridden = safeNames(p.overridden, &ev.Parameters.Omitted)
	ev.Parameters.Capped = safeNames(p.capped, &ev.Parameters.Omitted)
	ev.Parameters.Dropped = safeNames(p.dropped, &ev.Parameters.Omitted)
	// Unsupported names are the client's own body members: only the known
	// Chat Completions members are listed, the rest only counted.
	ev.Parameters.UnsupportedDropped = safeNames(p.unsupported, &ev.Parameters.Omitted, knownChatFields)
	ev.Parameters.NotApplicable = safeNames(p.skipped, &ev.Parameters.Omitted)
	job := requestEventJob{event: ev}
	job.event.Cost.State = "unknown"
	if c.Features["usage_valuation"] || usage.durable != nil {
		rate, reason, tokens := usage.valuationInputs()
		if c.Features["usage_valuation"] || usage.durableValuationRequired(reason) {
			valued := e
			valued.Tokens = tokens
			valued, estimate := usage.prepareValuation(usage.valuation, valued, reason)
			job.valuation = &requestEventValuation{usage: valued, rate: rate, reason: reason, estimate: estimate}
			if len(usage.chargeLines) > 0 && usage.valuation != nil {
				job.valuation.lines, job.valuation.final = slices.Clone(usage.chargeLines), usage.finalLine(valued)
			}
		}
	}
	if job.valuation == nil {
		job.event.Cost.Reason = stringRef("valuation_disabled")
	}
	w.offer(job)
}

// noteSend records one provider send, before it goes out: retries and
// fallbacks are told apart by whether the target changed.
func (u *usageState) noteSend(provider, model string) {
	if u == nil {
		return
	}
	u.unsent = sendNote{sends: u.sends, switches: u.targetSwitches, provider: u.sentProvider, model: u.sentModel, valid: true}
	if u.sends > 0 && (provider != u.sentProvider || model != u.sentModel) {
		u.targetSwitches++
	}
	u.sends++
	u.sentProvider, u.sentModel = provider, model
}

// retractSend takes back the latest noteSend when that attempt was refused
// before anything went to the provider (a request its adapter cannot plan).
func (u *usageState) retractSend() {
	if u == nil || !u.unsent.valid {
		return
	}
	n := u.unsent
	u.sends, u.targetSwitches, u.sentProvider, u.sentModel = n.sends, n.switches, n.provider, n.model
	u.unsent = sendNote{}
	if u.valuation != nil {
		// Nothing reached the provider: no charge line.
		u.valuation.notSent = true
	}
}

// sendNote is the send state before the latest noteSend.
type sendNote struct {
	sends, switches int
	provider, model string
	valid           bool
}

type internalOriginKey struct{}

// withInternalOrigin marks a call the gateway makes to itself with the
// client's own credential (vector store embeddings and OCR), so its request
// event says internal. It changes nothing about authentication.
func withInternalOrigin(ctx context.Context) context.Context {
	return context.WithValue(ctx, internalOriginKey{}, true)
}

// noteStreamCut marks an answer that started and then ended without its
// end: the provider cut it, the client stopped reading, or an administrative
// stop aborted it. The status stays the one the client received.
func noteStreamCut(r *http.Request, cut string) {
	if u := usageFor(r); u != nil && u.streamCut == "" {
		u.streamCut = cut
		// Only the provider's own cut says something about the provider.
		fn := u.providerCut
		u.providerCut, u.providerDone = nil, nil
		if cut == "provider" && fn != nil {
			fn()
		}
	}
}

// The error codes a request keeps when its answer started and did not
// reach its end (store.CutAnswerCodes): the provider cut it (the same
// word the client reads in the stream's error event), the gateway aborted
// it (an administrative stop, an output guardrail, a panic), or the client
// stopped reading.
const (
	streamInterruptedCode  = "stream_interrupted"
	streamAbortedCode      = "stream_aborted"
	streamClientClosedCode = "client_closed_stream"
)

// cutAnswerCode reports whether code is one of the cut answer codes.
func cutAnswerCode(code string) bool {
	return code == streamInterruptedCode || code == streamAbortedCode || code == streamClientClosedCode
}

// outcomeErrorCode is the error code the request's records keep: the
// gateway problem code the client received or, for an answer that had
// already started with a success status, how it was cut. The status stays
// the one the client received; without this code such a request read as a
// plain success in the request log and in every count of errors.
func outcomeErrorCode(rec *statusWriter, u *usageState) string {
	if code := storedErrorCode(rec.errorCode); code != "" {
		return code
	}
	status := rec.status
	if u == nil || status >= 400 {
		return ""
	}
	switch u.streamCut {
	case "provider":
		return streamInterruptedCode
	case "gateway":
		return streamAbortedCode
	case "client":
		return streamClientClosedCode
	}
	return ""
}

// armProviderCut arms the late outcome of the attempt whose answer is about
// to be relayed: when the provider cuts that answer after it started, the
// attempt's circuit completion counts one failure and the provider error
// counter one stream_interrupted; when the answer is relayed whole, the
// completion learns that instead. An attempt without a success answer
// disarms both, so an earlier attempt never takes a later one's outcome.
func (s *Server) armProviderCut(r *http.Request, complete func(int, error), status int, answered bool, provider, alias string) {
	u := usageFor(r)
	if u == nil {
		return
	}
	u.providerCut, u.providerDone = nil, nil
	if !answered || status >= 400 {
		return
	}
	u.providerCut = func() {
		complete(status, errProviderStreamCut)
		s.metrics.ProviderError(provider, alias, telemetry.ProviderErrorStream)
	}
	u.providerDone = func() { complete(status, errProviderAnswerDone) }
}

// settleProviderAnswer runs when the handler has returned: an armed answer
// that nothing cut was relayed whole, which clears the failures earlier cut
// streams left on its destination.
func (u *usageState) settleProviderAnswer() {
	fn := u.providerDone
	u.providerCut, u.providerDone = nil, nil
	if fn != nil && u.streamCut == "" {
		fn()
	}
}

// noteGuardrail records what one guardrail did to this request.
func noteGuardrail(r *http.Request, id, stage, outcome string, findings int) {
	noteGuardrailMode(r, id, stage, outcome, findings, false)
}

// noteGuardrailMode is noteGuardrail with the guardrail's mode, for its
// span: a monitor never refuses.
func noteGuardrailMode(r *http.Request, id, stage, outcome string, findings int, monitor bool) {
	u := usageFor(r)
	if u == nil {
		return
	}
	if len(u.guardrails) < requestEventListLimit {
		u.guardrails = append(u.guardrails, requestEventGuardrail{ID: id, Stage: stage, Outcome: outcome, Findings: findings})
	}
	if u.spans != nil {
		spanGuardrail(r, id, stage, outcome, findings, monitor)
	}
}

// noteWireAPI keeps the OpenAI API of the latest send; empty for a
// target of another protocol, so a fallback never inherits it.
func noteWireAPI(r *http.Request, api string) {
	if u := usageFor(r); u != nil {
		u.wireAPI = api
	}
}

// noteParameters keeps the request parameter policy report of the
// latest attempt, which is the one that answered.
func noteParameters(r *http.Request, report parameterReport) {
	if u := usageFor(r); u != nil {
		report.err = nil
		u.parameters = report
	}
}

// noteProblemCode keeps the first gateway problem code the client receives.
// It reaches the root statusWriter through Unwrap; a code written after the
// status is already out is not the one the client got, and is ignored.
func noteProblemCode(w http.ResponseWriter, code string) {
	for range 16 {
		switch v := w.(type) {
		case *statusWriter:
			if !v.wrote && v.errorCode == "" {
				v.errorCode = code
			}
			return
		case *mcpAuditWriter:
			// The MCP execution trail keeps the first problem code.
			if v.code == "" {
				v.code = code
			}
			w = v.ResponseWriter
		case interface{ Unwrap() http.ResponseWriter }:
			w = v.Unwrap()
		default:
			return
		}
	}
}

// requestEventBudgetFallback is the budget tier of a request: the
// policy, the percentage reached and the aliases.
type requestEventBudgetFallback struct {
	PolicyID  string `json:"policy_id"`
	AtPercent int    `json:"at_percent"`
	From      string `json:"from"`
	To        string `json:"to"`
}

// requestEventExternalAuthorization is what the external authorization
// service decided for a request (allowed, denied or unavailable) and how
// long its answer took.
type requestEventExternalAuthorization struct {
	Decision   string `json:"decision"`
	DurationMS int64  `json:"duration_ms"`
}
