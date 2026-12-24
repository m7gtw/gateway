package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The span store (flag span_store). On the request path
// a request with the flag on carries one spanRecorder in its usage state:
// each gateway step (routing, provider attempt, cache lookup, guardrail,
// MCP tool) appends a small fixed struct of timestamps and references to
// strings the request already has. When the root handler has answered and
// written the usage row, it hands the recorder to a bounded queue with one
// non-blocking send; a full queue drops the request's spans and counts
// them. Everything else (ids, names, attributes, sampling, ledger costs,
// summaries, COPY) happens on the writer goroutine. With the flag off the
// recorder is nil and every hook is one nil check.

// Step kinds, in store order.
const (
	stepRouting uint8 = iota + 1
	stepAttempt
	stepCache
	stepGuardrail
	stepTool
	// stepClientTool is a tool the client ran itself and reported in this
	// request (agent_recognition; a: tool name, b: call ID).
	stepClientTool
	// stepQuota is no span: a quota refusal, stored as an event on the
	// request span (a: policy, b: dimension, c: limit text, d: reset time).
	stepQuota
)

// spanStep is one recorded step. The string slots are references to
// values the request already holds; their meaning depends on the kind.
type spanStep struct {
	kind   uint8
	failed bool
	// transport: the send got no answer (connection, TLS, timeout).
	transport bool
	sent      bool
	hit       bool
	// cause classifies a send with no answer (causeTimeout ...).
	cause   uint8
	attempt int16
	status  int32
	count   int32
	score   float32
	// method is the attempt's HTTP method (methodCode); genaiName: the
	// exported attempt span takes the convention's "{operation} {model}"
	// name; paramsChanged: the request parameter policy changed what this
	// attempt sent.
	method        uint8
	genaiName     bool
	paramsChanged bool
	// startNS is the start in Unix nanoseconds (no monotonic part is kept:
	// the step is stored, not compared with the request clock).
	startNS int64
	dur     time.Duration
	// id is set when the step already has a W3C span (provider attempts
	// and tools are exported over OTLP under the same id); every step is a
	// child of the request span.
	id string
	// routing: strategy, chosen provider, canary side, auto-route alias.
	// attempt: provider, provider model, alias, wire API, timeout kind.
	// cache: kind, reason. guardrail: id, stage, outcome, mode.
	// tool: server, tool name. f: an attempt's capability.
	a, b, c, d, e, f string
}

// Causes of a send with no answer, as error.type names them.
const (
	causeNone uint8 = iota
	causeTimeout
	causeCancelled
	causeTransport
)

var causeNames = [...]string{"", "timeout", "cancelled", "transport_error"}

// attemptCause classifies a failed send like genAIErrorType, without
// allocating.
func attemptCause(ctx context.Context, err error, timeoutKind string) uint8 {
	switch {
	case err == nil:
		return causeNone
	case clientCanceled(ctx):
		return causeCancelled
	case timeoutKind != "" || errors.Is(err, context.DeadlineExceeded) || netTimeout(err):
		return causeTimeout
	}
	return causeTransport
}

// netTimeout is apart so a send without error never allocates the target.
func netTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

var methodNames = [...]string{"POST", "GET", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}

// methodCode is an HTTP method's index in methodNames (POST otherwise).
func methodCode(m string) uint8 {
	for i, name := range methodNames {
		if name == m {
			return uint8(i) // #nosec G115 -- seven names
		}
	}
	return 0
}

// spanInline steps fit in the recorder itself: a chat request records a
// routing decision and one or two attempts without another allocation
// (the recorder is the one allocation the flag adds to a request).
const spanInline = 2

// spanRecorder collects one request's steps. The mutex covers appends
// from helper goroutines (streamed output guardrails); once sealed by the
// root handler nothing more is appended and the writer owns it.
type spanRecorder struct {
	mu    sync.Mutex
	steps []spanStep
	// The small fields share one word.
	max, dropped int32
	attempts     int16
	sealed       bool
	// evaluated: the request was captured for live evaluation.
	evaluated bool
	// judgeRun: the request is a judge's model call inside a traced judge
	// run; its spans are always kept, so the judge trace a
	// result links to is whole.
	judgeRun    bool
	ledgerState uint8
	// traceparentIgnored: the client sent a malformed traceparent, which
	// the gateway ignored and replaced with a trace of its own.
	traceparentIgnored bool
	// guardMarkNS starts the next guardrail span (Unix nanoseconds).
	guardMarkNS int64
	// judged are the facts judge guardrail checks left for their
	// guardrail spans: span ID, evaluator, judge request.
	judged []evaltypes.JudgeGuardFact
	inline [spanInline]spanStep
	// traceSource and the caller's ids (link mode keeps them apart).
	traceSource               string
	callerTrace, callerParent string
	req                       spanRequestFacts
	// params are the generation parameters the client sent (filled by
	// noteRequestParams, which points the usage state at them).
	params telemetry.RequestParams
	// ledger is the usage row this request wrote, observed by the store on
	// the request goroutine (ledgerCtx carries it without an allocation):
	// with it the writer values the spans without reading the ledger back.
	ledger    store.UsageRecordObserver
	ledgerCtx ledgerContext
}

// Ledger states of a recorder: no usage write was made, the write returned
// without error, or it failed (the row may or may not exist: read it back).
const (
	ledgerNone uint8 = iota
	ledgerWritten
	ledgerFailed
)

// ledgerContext hands the store the recorder's observer under the
// observer key; every other value comes from the wrapped context.
type ledgerContext struct {
	context.Context
	observer *store.UsageRecordObserver
}

func (c *ledgerContext) Value(key any) any {
	if _, ok := key.(store.UsageObserverKey); ok {
		return c.observer
	}
	return c.Context.Value(key)
}

// observeLedger wraps the usage write's context so the store reports the
// row it wrote.
func (r *spanRecorder) observeLedger(ctx context.Context) context.Context {
	r.ledgerCtx = ledgerContext{Context: ctx, observer: &r.ledger}
	return &r.ledgerCtx
}

// ledgerDone records how the usage write ended.
func (r *spanRecorder) ledgerDone(err error) {
	r.ledgerCtx.Context = nil
	if err != nil {
		r.ledgerState = ledgerFailed
		return
	}
	r.ledgerState = ledgerWritten
}

// spanRequestFacts is what the root handler knew when it answered.
type spanRequestFacts struct {
	traceID, spanID, parentID, requestID        string
	startNS, endNS                              int64
	method, route, operation, model, requested  string
	provider, team, keyID, principal, session   string
	organization                                string
	projectID, keyCreatedBy, ownerKind, ownerID string
	endUser, errorCode, timeoutKind, cacheKind  string
	serviceTier, autoRoute, guardrailBlocked    string
	streamCut, origin, agentID, parentSession   string
	feedbackKey                                 string
	// rateWouldLimit: the observe-mode rate policies the request went past.
	rateWouldLimit string
	// subscription and planUsage: the profile of the person's own plan
	// that paid and the plan usage its provider reported.
	subscription, planUsage string
	// promptID and promptRevision: the required system prompt applied to
	// the request.
	promptID       string
	promptRevision int
	// promptSource is rendered, declared or system, and the
	// system prompt is kept apart when a named prompt took the fields.
	promptSource string
	// promptLabel is the prompt label the render resolved.
	promptLabel          string
	systemPromptID       string
	systemPromptRevision int
	// routeFacts explains the auto-routing decision.
	routeFacts *autoRouteFacts
	// experiment is the run item an experiment's model call runs
	// (a traced run): the join key from the item's span to its
	// run and dataset item.
	experiment *evaltypes.ExperimentItemMark
	// configFP and configVersion are the configuration the request was
	// served with, and replayOf the request a replay replays.
	configFP, replayOf string
	configVersion      int64
	// policyRevisions are the section hashes of the policies the request
	// read (its team's policy, its model, its provider), and
	// translationLossy what a translation approximated or left out.
	policyRevisions         map[string]string
	translationLossy        string
	captureID, captureState string
	structure               *spanStructure
	agentManifest           *agentManifest
	agentVersion            string
	// tools are the tool counts of query_tool_fields.
	tools toolFacts
	// run is what agent recognition read of the request.
	run                                          *agentRun
	customer                                     store.CustomerIdentity
	status, attempts                             int
	input, output, cached, reasoning, cacheWrite *int64
	// firstWriteNS is when the first byte reached the client (Unix ns).
	firstWriteNS int64
	hasTTFB      bool
	fellBack     bool
	tags         map[string]string
}

func newSpanRecorder(max int) *spanRecorder {
	r := &spanRecorder{max: int32(max)} // #nosec G115 -- spans.max_spans_per_request is at most 1024
	r.steps = r.inline[:0]
	return r
}

// add appends a step; past spans.max_spans_per_request it only counts.
func (r *spanRecorder) add(step spanStep) {
	r.mu.Lock()
	if r.sealed {
		r.mu.Unlock()
		return
	}
	// The request span itself is one of the max.
	if len(r.steps)+1 >= int(r.max) {
		r.dropped++
	} else {
		r.steps = append(r.steps, step)
	}
	r.mu.Unlock()
}

func spanRecorderOf(ctx context.Context) *spanRecorder {
	if u, _ := ctx.Value(usageContextKey{}).(*usageState); u != nil {
		return u.spans
	}
	return nil
}

// spanNow is the start of a step, or the zero time when nothing records.
func spanNow(r *http.Request) time.Time {
	if spanRecorderOf(r.Context()) == nil {
		return time.Time{}
	}
	return time.Now()
}

// spanAttempt records one provider send. outcome follows the charge line
// classes (answered, provider_error, transport_failure); the attempt number
// is the charge line's, counted in send order.
//
// capability and method rebuild the name the OTLP attempt span got, so
// the stored and exported spans share it: with genaiName the convention's
// "{operation} {provider model}" when it applies, else
// "<method> provider.<capability>". paramsChanged marks an attempt the
// request parameter policy changed.
func spanAttempt(ctx context.Context, attempt telemetry.SpanContext, started time.Time, status int, err error, provider, providerModel, alias, wire, capability, method string, genaiName, paramsChanged bool) {
	failed := err != nil || status >= 400
	if len(attempt.RequestID) == 32 && strings.HasPrefix(attempt.RequestID, "mt") {
		noteModelTestAttempt(ctx, attempt.RequestID, provider, providerModel, status, failed)
	}
	rec := spanRecorderOf(ctx)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.attempts++
	n := rec.attempts
	rec.mu.Unlock()
	timeout := timeoutKindOf(ctx, err)
	rec.add(spanStep{kind: stepAttempt, sent: true, failed: failed, transport: err != nil, cause: attemptCause(ctx, err, timeout), attempt: n, status: int32(status), startNS: started.UnixNano(), dur: time.Since(started), id: attempt.SpanID, // #nosec G115 -- an HTTP status
		method: methodCode(method), genaiName: genaiName, paramsChanged: paramsChanged, a: provider, b: providerModel, c: alias, d: wire, e: timeout, f: capability})
}

// spanSkippedAttempt records a target skipped before any send.
func spanSkippedAttempt(ctx context.Context, attempt telemetry.SpanContext, provider, alias, capability, reason string) {
	if rec := spanRecorderOf(ctx); rec != nil {
		rec.add(spanStep{kind: stepAttempt, startNS: time.Now().UnixNano(), id: attempt.SpanID, a: provider, c: alias, e: reason, f: capability})
	}
}

// spanQuotaRefusal keeps a quota refusal for the request span's events:
// the policy, its dimension, its ceiling and its reset (configuration and
// the database clock, never request content).
func spanQuotaRefusal(r *http.Request, exceeded *store.QuotaExceeded) {
	rec := spanRecorderOf(r.Context())
	if rec == nil || exceeded == nil {
		return
	}
	step := spanStep{kind: stepQuota, startNS: time.Now().UnixNano(), a: exceeded.PolicyID, b: exceeded.Dimension, c: quotaLimitText(exceeded), e: quotaRefusalReason(exceeded), hit: exceeded.Child}
	if !exceeded.ResetsAt.IsZero() {
		step.d = exceeded.ResetsAt.UTC().Format(time.RFC3339)
	}
	rec.add(step)
}

// spanRouting records the target choice of an alias.
func spanRouting(r *http.Request, started time.Time, strategy string, candidates int, chosen, canarySide string) {
	if rec := spanRecorderOf(r.Context()); rec != nil && !started.IsZero() {
		rec.add(spanStep{kind: stepRouting, startNS: started.UnixNano(), dur: time.Since(started), count: int32(candidates), a: strategy, b: chosen, c: canarySide, failed: candidates == 0}) // #nosec G115 -- a target count
	}
}

// spanCache records one response-cache lookup.
func spanCache(r *http.Request, started time.Time, kind string, hit bool, similarity float64) {
	if rec := spanRecorderOf(r.Context()); rec != nil && !started.IsZero() {
		rec.add(spanStep{kind: stepCache, startNS: started.UnixNano(), dur: time.Since(started), hit: hit, a: kind, score: float32(similarity)})
	}
}

// spanGuardrailMark starts the timing of the next guardrail check: a
// guardrail span runs from the latest mark to its outcome.
func spanGuardrailMark(r *http.Request) {
	if rec := spanRecorderOf(r.Context()); rec != nil {
		rec.mu.Lock()
		rec.guardMarkNS = time.Now().UnixNano()
		rec.mu.Unlock()
	}
}

func spanGuardrail(r *http.Request, id, stage, outcome string, findings int, monitor bool) {
	rec := spanRecorderOf(r.Context())
	if rec == nil {
		return
	}
	now := time.Now().UnixNano()
	rec.mu.Lock()
	started := rec.guardMarkNS
	if started == 0 {
		started = now
	}
	judged, ok := rec.takeJudgeGuardFactLocked(id, stage)
	rec.mu.Unlock()
	mode := "block"
	if monitor {
		mode = "monitor"
	}
	step := spanStep{kind: stepGuardrail, startNS: started, dur: time.Duration(now - started), count: int32(findings), failed: outcome == "unavailable", a: id, b: stage, c: outcome, d: mode} // #nosec G115 -- a finding count
	if ok {
		// A judge guardrail's span keeps the ID its judge request is the
		// child of, and names the evaluator and the judge request; the
		// outcome says the verdict.
		step.id, step.e, step.f = judged.SpanID, judged.Evaluator, judged.JudgeRequest
	}
	rec.add(step)
}

// spanTool records one MCP tool execution under its exported span id.
func spanTool(r *http.Request, span telemetry.SpanContext, started time.Time, status int, server, tool string) {
	if rec := spanRecorderOf(r.Context()); rec != nil {
		rec.add(spanStep{kind: stepTool, startNS: started.UnixNano(), dur: time.Since(started), status: int32(status), failed: status >= 400, id: span.SpanID, a: server, b: tool}) // #nosec G115 -- an HTTP status
	}
}

// spanAppResource records an MCP Apps resource operation as a tool step of
// the server: its method, its outcome and the size served (resources
// listed, or document bytes read), never the resource's address.
func spanAppResource(r *http.Request, span telemetry.SpanContext, started time.Time, status int, server, method, outcome string, size int) {
	if rec := spanRecorderOf(r.Context()); rec != nil {
		rec.add(spanStep{kind: stepTool, startNS: started.UnixNano(), dur: time.Since(started), status: int32(status), failed: status >= 400, id: span.SpanID, a: server, c: method, d: outcome, count: int32(min(size, math.MaxInt32))}) // #nosec G115 -- an HTTP status, and a size bounded above
	}
}

// spanMarkEvaluated keeps a request captured for live evaluation
// (keep_always: evaluated).
func spanMarkEvaluated(r *http.Request) {
	if rec := spanRecorderOf(r.Context()); rec != nil {
		rec.mu.Lock()
		rec.evaluated = true
		rec.mu.Unlock()
	}
}

// sealSpans fills the request facts and hands the recorder to the writer.
// Called once, from the root handler's deferred function, after the usage
// row; it never blocks.
func (s *Server) sealSpans(r *http.Request, u *usageState, root telemetry.SpanContext, started time.Time, method, route string, status int, rec *statusWriter) {
	sr := u.spans
	// Only an authenticated request is stored: its key's team owns the
	// spans (an empty team, as on the usage row, for a key without one).
	if sr == nil || s.spans == nil || u.keyID == "" {
		return
	}
	f := &sr.req
	f.traceID, f.spanID, f.parentID, f.requestID = root.TraceID, root.SpanID, root.ParentID, root.RequestID
	f.startNS, f.endNS, f.method, f.route, f.status = started.UnixNano(), time.Now().UnixNano(), method, route, status
	f.operation, f.model, f.requested, f.provider, f.team, f.keyID, f.principal = u.operation, u.model, u.requestedModel, u.provider, u.team, u.keyID, u.principal
	f.organization = u.organization
	f.projectID, f.keyCreatedBy, f.ownerKind, f.ownerID = u.projectID, u.keyCreatedBy, u.ownerKind, u.ownerID
	f.session, f.endUser, f.errorCode, f.timeoutKind, f.cacheKind, f.serviceTier, f.autoRoute = u.sessionID, u.endUser, outcomeErrorCode(rec, u), u.timeoutKind, u.cacheKind, u.serviceTier, u.autoRoute
	f.feedbackKey = u.feedbackKey
	f.rateWouldLimit = strings.Join(u.rateWouldLimit, ",")
	f.subscription, f.planUsage = u.subscription, u.planUsage
	if evaltypes.PromptTrackingOn(s.config.Load()) {
		// The prompt revision of the request: the one it named,
		// else the required system prompt, with how the gateway knows it.
		p := u.promptRecord()
		f.promptID, f.promptRevision, f.promptSource, f.systemPromptID, f.systemPromptRevision = p.id, p.revision, p.source, p.systemID, p.systemRev
		f.promptLabel = p.label
	} else if s.config.Load().Features[corekit.TraceQueryFlag] {
		f.promptID, f.promptRevision = u.promptID, u.promptRevision
	}
	f.routeFacts = u.routeFacts
	f.experiment = experimentItemOf(r.Context())
	if s.config.Load().Features[traceExplorerFlag] {
		// The configuration the request was served with: its own
		// snapshot, not the one in force when it ends.
		if p := s.configPrintOf(s.current(r), nil); p != nil && p.fingerprint != "" {
			f.configFP, f.configVersion = p.fingerprint, p.version
			f.policyRevisions = policyRevisionsOf(p.sections, u.team, u.model, u.provider, u.teamPolicyRev)
		}
		f.translationLossy = corekit.BoundText(rec.Header().Get(translationLossyHeader), 256)
	}
	f.replayOf = replayOf(r.Context())
	f.captureID, f.captureState = u.captureID, u.captureState
	f.structure = u.structure
	f.agentManifest, f.agentVersion = u.agentManifest, u.agentVersion
	f.tools = u.tools
	f.run = u.agentRun
	// With the views on, a request of a captured operation that kept
	// nothing says so, instead of leaving the reader to guess.
	if f.captureState == "" && contentCaptureOperations[u.operation] && s.current(r).Features["content_capture_evaluation"] {
		f.captureState = evaltypes.CaptureStateNone
	}
	f.guardrailBlocked, f.streamCut, f.origin, f.agentID, f.parentSession = blockingGuardrail(u), u.streamCut, requestOrigin(r, u), u.agentID, u.parentSessionID
	f.customer, f.attempts = u.customer, u.attempts
	f.input, f.output, f.cached, f.reasoning, f.cacheWrite, f.tags = u.inputTokens, u.outputTokens, u.cachedInput, u.reasoningTokens, u.cacheWriteTokens, u.tags
	f.fellBack = u.targetSwitches > 0 || u.fallbackServed
	if !rec.firstWrite.IsZero() {
		f.firstWriteNS, f.hasTTFB = rec.firstWrite.UnixNano(), true
	}
	sr.mu.Lock()
	sr.sealed = true
	sr.mu.Unlock()
	s.spans.offer(sr)
}

// Span store results, the result label of gateway_span_store_spans_total.
const (
	spanResultWritten     = "written"
	spanResultSampledOut  = "sampled_out"
	spanResultQueueFull   = "dropped_queue_full"
	spanResultWriteFailed = "dropped_write_failed"
	spanResultOverTrace   = "dropped_trace_limit"
)

var spanResults = []string{spanResultWritten, spanResultSampledOut, spanResultQueueFull, spanResultWriteFailed, spanResultOverTrace}

// spanKindIndex maps a kind to its counter row.
var spanKindIndex = map[string]int{store.SpanKindRequest: 0, store.SpanKindRouting: 1, store.SpanKindProviderAttempt: 2, store.SpanKindCache: 3, store.SpanKindGuardrail: 4, store.SpanKindTool: 5, store.SpanKindJudge: 6}

// judgeKindIndex is the counter row of judge spans: reported
// only once a judge span was offered, so a gateway without
// evaluation_tracing exposes the series of before.
const judgeKindIndex = 6

var spanCountedKinds = []string{store.SpanKindRequest, store.SpanKindRouting, store.SpanKindProviderAttempt, store.SpanKindCache, store.SpanKindGuardrail, store.SpanKindTool}

func stepKindName(k uint8) string {
	switch k {
	case stepRouting:
		return store.SpanKindRouting
	case stepAttempt:
		return store.SpanKindProviderAttempt
	case stepCache:
		return store.SpanKindCache
	case stepGuardrail:
		return store.SpanKindGuardrail
	case stepTool, stepClientTool:
		return store.SpanKindTool
	}
	return store.SpanKindRequest
}

// spanSink is where the writer puts a batch: the store, or a test double.
type spanSink interface {
	EnsureSpanPartitions(ctx context.Context, days []time.Time, connections int) error
	WriteSpans(ctx context.Context, rows []store.SpanRow, maxPerTrace, connections int) (store.SpanWriteResult, error)
}

// spanWriteBuckets bound the batch write histogram (seconds).
var spanWriteBuckets = [...]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

// spanWriter is the off-path half: one goroutine, a bounded queue of
// sealed recorders and its counters.
type spanWriter struct {
	s       *Server
	sink    spanSink
	cfg     config.SpanStoreWriter
	queue   chan *spanRecorder
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	started atomic.Bool
	// counts[kind][result]
	counts [7][5]atomic.Uint64
	// extra are rows offered whole (a judge span), written with
	// the next batch; bounded, a full buffer drops and counts.
	extra   chan store.SpanRow
	queued  atomic.Uint64
	stopped atomic.Bool
	// ledgerReads counts requests whose cost was read back from the ledger
	// (the request did not carry it).
	ledgerReads atomic.Uint64
	batches     [2]atomic.Uint64 // ok, failed
	histMu      sync.Mutex
	histBins    [len(spanWriteBuckets)]uint64
	histN       uint64
	histSum     float64
	// partitions the writer knows exist (UTC day, unix seconds).
	known     map[int64]bool
	lastError atomic.Value // string class
	lastOK    atomic.Int64 // unix nanoseconds of the latest written batch
	// lastLag is the latest written batch's lag: from the end of its oldest
	// request to the commit (nanoseconds).
	lastLag atomic.Int64
	paused  atomic.Int64 // unix nanoseconds until which the writer pauses
}

func newSpanWriter(s *Server, sink spanSink, cfg config.SpanStoreWriter) *spanWriter {
	return &spanWriter{s: s, sink: sink, cfg: cfg, queue: make(chan *spanRecorder, cfg.QueueSize), extra: make(chan store.SpanRow, spanExtraBuffer), stop: make(chan struct{}), done: make(chan struct{}), known: map[int64]bool{}}
}

// spanExtraBuffer bounds the rows offered whole between two flushes.
const spanExtraBuffer = 256

// offerRow hands the writer one finished row (a judge span). It never
// blocks: a full buffer or a stopped writer drops the row and counts it.
func (w *spanWriter) offerRow(row store.SpanRow) bool {
	if w.stopped.Load() {
		w.count(row.Kind, resultIndex(spanResultQueueFull), 1)
		return false
	}
	select {
	case w.extra <- row:
		return true
	default:
		w.count(row.Kind, resultIndex(spanResultQueueFull), 1)
		return false
	}
}

func (w *spanWriter) count(kind string, result int, n uint64) {
	if i, ok := spanKindIndex[kind]; ok && n > 0 {
		w.counts[i][result].Add(n)
	}
}

func resultIndex(result string) int {
	for i, r := range spanResults {
		if r == result {
			return i
		}
	}
	return 0
}

// offer is the request path's only call: one non-blocking send.
func (w *spanWriter) offer(rec *spanRecorder) {
	// After the writer stopped nothing drains the queue: drop and count.
	if w.stopped.Load() {
		w.countRecorder(rec, resultIndex(spanResultQueueFull))
		return
	}
	select {
	case w.queue <- rec:
		w.queued.Add(1)
	default:
		// Full: the request's spans are dropped and counted; it never waits.
		w.countRecorder(rec, resultIndex(spanResultQueueFull))
	}
}

func (w *spanWriter) countRecorder(rec *spanRecorder, result int) {
	w.counts[0][result].Add(1)
	for _, st := range rec.steps {
		if st.kind == stepQuota {
			continue
		}
		if i, ok := spanKindIndex[stepKindName(st.kind)]; ok {
			w.counts[i][result].Add(1)
		}
	}
}

// start runs the writer goroutine once.
func (w *spanWriter) start() {
	if w.started.Swap(true) {
		return
	}
	go w.run()
}

// shutdown drains what the queue holds and writes it, within ctx.
func (w *spanWriter) shutdown(ctx context.Context) error {
	w.once.Do(func() { w.stopped.Store(true); close(w.stop) })
	if !w.started.Load() {
		return nil
	}
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *spanWriter) run() {
	defer close(w.done)
	defer corekit.RecoverWorker(w.s.log, "spanWriter")
	ticker := time.NewTicker(w.cfg.Flush)
	defer ticker.Stop()
	var pending []*spanRecorder
	var whole []store.SpanRow
	rows := 0
	flush := func() {
		if len(pending) > 0 || len(whole) > 0 {
			w.flush(pending, whole)
			pending, whole, rows = pending[:0], whole[:0], 0
		}
	}
	for {
		// While paused after a failed write the queue is not read: it fills
		// and new requests' spans are dropped and counted, instead of an
		// unbounded retry holding memory.
		if until := w.paused.Load(); until > 0 {
			wait := time.Until(time.Unix(0, until))
			if wait > 0 {
				select {
				case <-w.stop:
				case <-time.After(wait):
				}
			}
			w.paused.Store(0)
		}
		select {
		case rec := <-w.queue:
			pending = append(pending, rec)
			rows += 1 + len(rec.steps)
			if rows >= w.cfg.BatchSize {
				flush()
			}
		case row := <-w.extra:
			whole = append(whole, row)
			rows++
			if rows >= w.cfg.BatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.stop:
			for {
				select {
				case rec := <-w.queue:
					pending = append(pending, rec)
					rows += 1 + len(rec.steps)
					if rows >= w.cfg.BatchSize {
						flush()
					}
				case row := <-w.extra:
					whole = append(whole, row)
					rows++
				default:
					flush()
					return
				}
			}
		}
	}
}

// flush samples, builds and writes one batch. A failure drops the batch,
// counts it and pauses the writer with backoff.
func (w *spanWriter) flush(pending []*spanRecorder, whole []store.SpanRow) {
	c := w.s.config.Load()
	policy := c.Spans.Effective()
	var rows []store.SpanRow
	days := map[int64]time.Time{}
	// oldest is the end of the batch's oldest written request (sampled-out
	// requests are never written, so they have no lag).
	var oldest int64
	for _, rec := range pending {
		if !w.keep(rec, policy) {
			w.countRecorder(rec, resultIndex(spanResultSampledOut))
			continue
		}
		if rec.req.endNS > 0 && (oldest == 0 || rec.req.endNS < oldest) {
			oldest = rec.req.endNS
		}
		built := buildSpanRows(rec, policy)
		for _, r := range built {
			d := time.Date(r.StartedAt.UTC().Year(), r.StartedAt.UTC().Month(), r.StartedAt.UTC().Day(), 0, 0, 0, 0, time.UTC)
			days[d.Unix()] = d
		}
		rows = append(rows, built...)
	}
	// Rows offered whole were kept by their producer.
	for _, r := range whole {
		d := time.Date(r.StartedAt.UTC().Year(), r.StartedAt.UTC().Month(), r.StartedAt.UTC().Day(), 0, 0, 0, 0, time.UTC)
		days[d.Unix()] = d
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return
	}
	// Realtime alert rules see each span the writer keeps.
	w.s.observeAlertSpans(rows)
	ctx, cancel := w.s.backgroundStoreContext(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	var missing []time.Time
	for k, d := range days {
		if !w.known[k] {
			missing = append(missing, d)
		}
	}
	var err error
	if len(missing) > 0 {
		if err = w.sink.EnsureSpanPartitions(ctx, missing, w.cfg.MaxConnections); err == nil {
			for _, d := range missing {
				w.known[d.Unix()] = true
			}
		}
	}
	var res store.SpanWriteResult
	if err == nil {
		res, err = w.sink.WriteSpans(ctx, rows, policy.MaxSpansPerTrace, w.cfg.MaxConnections)
	}
	w.observe(time.Since(started).Seconds())
	if err == nil && res.LockTimeouts > 0 {
		// The batch went in without its traces' ingest locks (an upload
		// held one past the timeout): a served call may stay counted
		// twice in that trace until a summary rebuild.
		w.s.log.Warn("span_store_trace_lock_timeout", "spans", len(rows))
	}
	if err != nil {
		w.batches[1].Add(1)
		for _, r := range rows {
			w.count(r.Kind, resultIndex(spanResultWriteFailed), 1)
		}
		class := "database_error"
		if c, ok := w.sink.(interface{ errorClass(error) string }); ok {
			class = c.errorClass(err)
		} else if errors.Is(err, context.DeadlineExceeded) {
			class = "database_timeout"
		}
		if prev, _ := w.lastError.Load().(string); prev != class {
			w.s.log.Warn("span_store_write_failed", "class", class, "spans", len(rows), "error", err)
		}
		w.lastError.Store(class)
		// Forget the partitions: a failed write may be a dropped one.
		w.known = map[int64]bool{}
		w.paused.Store(time.Now().Add(time.Second).UnixNano())
		return
	}
	w.batches[0].Add(1)
	// Only what the store holds: a trace's spans past max_spans_per_trace
	// were left out and count for no version either.
	w.s.recordAgentVersions(heldSpans(rows, res))
	// The active evaluators see each batch the store holds:
	// the spans of a trace that spans.max_spans_per_trace left out are not
	// stored, so no run is queued for them (it could only end target_gone).
	w.s.observeEvaluatorSpans(heldSpans(rows, res))
	w.ledgerReads.Add(uint64(res.LedgerReads)) // #nosec G115 -- a count
	w.lastError.Store("")
	now := time.Now().UnixNano()
	w.lastOK.Store(now)
	// The batch's lag is its oldest request's: the longest any span of
	// it waited to be written.
	if oldest > 0 {
		w.lastLag.Store(max(0, now-oldest))
	}
	perKind := map[string]int{}
	for _, r := range rows {
		perKind[r.Kind]++
	}
	for kind, n := range perKind {
		over := res.OverTrace[kind]
		w.count(kind, resultIndex(spanResultWritten), uint64(n-over)) // #nosec G115 -- counts, over <= n
		w.count(kind, resultIndex(spanResultOverTrace), uint64(over)) // #nosec G115 -- a count
	}
}

// heldSpans are the rows of a written batch that the store holds: all of
// them, less those of the traces the per-trace bound left out.
func heldSpans(rows []store.SpanRow, res store.SpanWriteResult) []store.SpanRow {
	if len(res.DroppedTraces) == 0 {
		return rows
	}
	held := make([]store.SpanRow, 0, len(rows))
	for _, r := range rows {
		if !res.DroppedTraces[[2]string{r.TeamID, r.TraceID}] {
			held = append(held, r)
		}
	}
	return held
}

func (w *spanWriter) observe(seconds float64) {
	w.histMu.Lock()
	for i, b := range spanWriteBuckets {
		if seconds <= b {
			w.histBins[i]++
		}
	}
	w.histN++
	w.histSum += seconds
	w.histMu.Unlock()
}

// keep is the sampling decision: a head decision by a keyed hash of the
// trace id (every span of a trace kept or dropped together, the same on
// every replica), unless a keep-always rule matches the request.
func (w *spanWriter) keep(rec *spanRecorder, p config.SpanStorePolicy) bool {
	if p.SampleRate >= 1 || rec.judgeRun {
		return true
	}
	f := &rec.req
	if p.Keeps(config.SpanKeepError) && (failedStatus(f.status, f.errorCode) || f.streamCut != "" || anyFailedAttempt(rec)) {
		return true
	}
	if p.Keeps(config.SpanKeepFallback) && f.fellBack {
		return true
	}
	if p.Keeps(config.SpanKeepGuardrailFlagged) && anyFlagged(rec) {
		return true
	}
	if p.Keeps(config.SpanKeepEvaluated) && rec.evaluated {
		return true
	}
	return w.s.spanHeadKept(f.traceID, p.SampleRate)
}

func anyFailedAttempt(rec *spanRecorder) bool {
	for _, st := range rec.steps {
		if st.kind == stepAttempt && st.failed {
			return true
		}
	}
	return false
}

func anyFlagged(rec *spanRecorder) bool {
	for _, st := range rec.steps {
		if st.kind == stepGuardrail && store.GuardrailFlagged(st.c) {
			return true
		}
	}
	return false
}

func newSpanID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func intPtr(v int) *int {
	if v < 100 || v > 599 {
		return nil
	}
	return &v
}

// buildSpanRows turns a sealed recorder into rows: the request span and its
// steps, with names, attributes, events and the denormalised request
// columns.
func buildSpanRows(rec *spanRecorder, p config.SpanStorePolicy) []store.SpanRow {
	f := &rec.req
	base := store.SpanRow{TeamID: f.team, OrganizationID: corekit.BoundText(f.organization, 256), TraceID: f.traceID, TraceSource: rec.traceSource, CallerTraceID: rec.callerTrace, CallerParentSpanID: rec.callerParent, RequestID: f.requestID, Origin: f.origin,
		KeyID: f.keyID, Principal: f.principal, SessionID: f.session, EndUser: f.endUser, CustomerOrg: f.customer.Org, CustomerTeam: f.customer.Team, CustomerMember: f.customer.Member, CostState: "none"}
	if base.TraceSource == "" {
		base.TraceSource = "gateway"
	}
	rows := make([]store.SpanRow, 0, 1+len(rec.steps))
	reqRow := base
	reqRow.SpanID, reqRow.Kind, reqRow.Subkind, reqRow.StartedAt = f.spanID, store.SpanKindRequest, corekit.BoundText(f.operation, 64), time.Unix(0, f.startNS).UTC()
	if f.parentID != "" && rec.callerParent == "" {
		reqRow.ParentSpanID = f.parentID
	}
	reqRow.Name = corekit.BoundText(serverSpanName(f.method, f.route), 200)
	reqRow.DurationUS = max(0, (f.endNS-f.startNS)/1000)
	// A refusal the gateway made (its own error code on a 4xx) is an error
	// of the request, like a 5xx or a cut stream. The exported OTLP server
	// span keeps the HTTP convention (4xx unset) and carries error.type.
	refused := f.status >= 400 && f.status < 500 && f.status != 499 && f.errorCode != ""
	reqRow.Status = corekit.SpanStatus(failedStatus(f.status, f.errorCode) || f.streamCut != "" || refused)
	reqRow.HTTPStatus = intPtr(f.status)
	reqRow.ErrorCode = corekit.BoundText(f.errorCode, 64)
	if reqRow.ErrorCode == "" && f.status >= 400 && relayedStatus(rec, f.status) {
		// The provider's own error answer was relayed: its body is never
		// copied, the code says where the status came from.
		reqRow.ErrorCode = "upstream_http_error"
	}
	reqRow.Model, reqRow.Provider = corekit.BoundText(f.model, 256), corekit.BoundText(f.provider, 256)
	reqRow.InputTokens, reqRow.OutputTokens, reqRow.CacheReadTokens, reqRow.CacheWriteTokens, reqRow.ReasoningTokens = f.input, f.output, f.cached, f.cacheWrite, f.reasoning
	reqRow.Tags = f.tags
	reqRow.CostState = "unknown"
	reqRow.FellBack, reqRow.DroppedSpans, reqRow.ParentSessionID, reqRow.AgentID = f.fellBack, int(rec.dropped), f.parentSession, f.agentID
	attrs := map[string]any{"route": f.route, "status": f.status, "attempts": f.attempts, "fell_back": f.fellBack}
	if f.projectID != "" || f.keyCreatedBy != "" || f.ownerID != "" {
		attrs["request_identity"] = store.RequestIdentity{ProjectID: f.projectID, CreatedBy: f.keyCreatedBy, OwnerKind: f.ownerKind, OwnerID: f.ownerID}
	}
	setAttr(attrs, "operation", f.operation)
	setAttr(attrs, "requested_model", f.requested)
	setAttr(attrs, "cache_kind", f.cacheKind)
	setAttr(attrs, "timeout_kind", f.timeoutKind)
	setAttr(attrs, "service_tier", f.serviceTier)
	setAttr(attrs, "auto_route", f.autoRoute)
	setAutoRouteAttrs(attrs, f.routeFacts)
	setAttr(attrs, "guardrail_blocked", f.guardrailBlocked)
	setAttr(attrs, "stream_cut", f.streamCut)
	setAttr(attrs, "parent_session_id", f.parentSession)
	setAttr(attrs, "agent", f.agentID)
	if v := agentVersionOf(f.agentID, f.agentVersion, f.agentManifest, f.requested, f.model); v != nil {
		// agent_insights: the version and the hashes of what it
		// is made of; tool names stay in the version catalogue.
		setAttr(attrs, "agent_version", v.Version)
		setAttr(attrs, "agent_instructions_hash", v.InstructionsHash)
		setAttr(attrs, "agent_tools_hash", v.ToolsHash)
		reqRow.AgentVersion = v
	}
	setAttr(attrs, "feedback_key", f.feedbackKey)
	setAttr(attrs, "replay_of", f.replayOf)
	setAttr(attrs, "rate_limit_would_limit", f.rateWouldLimit)
	setAttr(attrs, "subscription_client", f.subscription)
	setAttr(attrs, "subscription_plan_usage", f.planUsage)
	if f.promptID != "" {
		attrs["prompt_id"] = f.promptID
		if f.promptRevision > 0 {
			attrs["prompt_revision"] = f.promptRevision
		}
		setAttr(attrs, "prompt_source", f.promptSource)
		setAttr(attrs, "prompt_label", f.promptLabel)
	}
	if f.systemPromptID != "" {
		attrs["system_prompt_id"], attrs["system_prompt_revision"] = f.systemPromptID, f.systemPromptRevision
	}
	if f.configFP != "" {
		attrs["config_fingerprint"], attrs["config_version"] = f.configFP, f.configVersion
		if len(f.policyRevisions) > 0 {
			attrs["policy_revisions"] = f.policyRevisions
		}
	}
	if x := f.experiment; x != nil {
		attrs["experiment_run_id"], attrs["experiment_dataset_id"], attrs["experiment_item_id"] = x.Run, x.Dataset, x.Item
		attrs["experiment_dataset_version"] = x.DatasetAsOf
		setAttr(attrs, "experiment_item_version", x.ItemVersion)
		setAttr(attrs, "experiment_suite_id", x.Suite)
		setAttr(attrs, "experiment_ci_traceparent", x.CITraceparent)
	}
	setAttr(attrs, "translation_lossy", f.translationLossy)
	// Whether the request's content was kept, and for what: the
	// record's ID and audit_only or evaluation; never the content. Both
	// engines read it from the attributes.
	reqRow.CaptureID = f.captureID
	setAttr(attrs, "capture_id", f.captureID)
	setAttr(attrs, "capture_state", f.captureState)
	// The shape of the conversation, never its text
	// (span_structural_items): one bounded object in the attributes of both
	// engines, shown to readers with content_structure:read.
	if f.structure != nil {
		st := *f.structure
		st.Tokens = map[string]int64{}
		for name, v := range map[string]*int64{"input": f.input, "output": f.output, "cached_input": f.cached, "reasoning": f.reasoning, "cache_write": f.cacheWrite} {
			if v != nil {
				st.Tokens[name] = *v
			}
		}
		attrs["structure"] = st
	}
	// The recognized run: labels and counts of both engines'
	// request span, never text of the conversation.
	if run := agentRunAttributes(f.run); run != nil {
		attrs["run"] = run
	}
	if f.hasTTFB {
		attrs["ttfb_ms"] = max(0, (f.firstWriteNS-f.startNS)/int64(time.Millisecond))
	}
	// The tools offered and the tool calls the answer made, counts only
	// (query_tool_fields): the query fields tools.available and
	// tools.called read them on both engines. An answer that was read and
	// called nothing is a 0, which "offered tools and called none" asks;
	// an answer that was not read (a failure) has no tools_called.
	if f.tools.offered != nil {
		attrs["tools_available"] = *f.tools.offered
		if f.tools.called != nil {
			attrs["tools_called"] = *f.tools.called
		}
	}
	if rec.dropped > 0 {
		attrs["dropped_spans"] = rec.dropped
	}
	var reqEvents []spanEvent
	end := time.Unix(0, f.endNS).UTC()
	if rec.traceparentIgnored {
		attrs["traceparent"] = "ignored_malformed"
		reqEvents = append(reqEvents, spanEvent{Name: "traceparent_ignored", Time: reqRow.StartedAt, Attributes: map[string]any{"reason": "malformed"}})
	}
	for _, st := range rec.steps {
		if st.kind != stepQuota {
			continue
		}
		e := map[string]any{"dimension": st.b, "child": st.hit}
		setAttr(e, "policy_id", st.a)
		setAttr(e, "limit", st.c)
		setAttr(e, "resets_at", st.d)
		setAttr(e, "reason", st.e)
		reqEvents = append(reqEvents, spanEvent{Name: "quota_refused", Time: time.Unix(0, st.startNS).UTC(), Attributes: e})
	}
	if refused {
		reqEvents = append(reqEvents, spanEvent{Name: "refused", Time: end, Attributes: map[string]any{"error_code": reqRow.ErrorCode, "http_status": f.status}})
	}
	if rec.ledgerState == ledgerWritten && rec.ledger.Valued {
		setAttr(attrs, "valuation_reason", rec.ledger.Reason)
		priceAttrs(attrs, rec.ledger.Rate)
	}
	reqRow.Attributes = corekit.BoundAttributes(attrs, p.MaxAttributeBytes)
	reqRow.Events = encodeSpanEvents(reqEvents)
	if rec.callerTrace != "" {
		// Link mode: the caller's trace is a link, never the stored tree.
		reqRow.Links, _ = json.Marshal([]map[string]string{{"trace_id": rec.callerTrace, "span_id": rec.callerParent, "relation": "caller"}})
	}
	rows = append(rows, reqRow)
	// The previous attempt step explains the next one: why it was made.
	var prevReason, prevProvider, prevModel string
	prevSent := false
	for _, st := range rec.steps {
		if st.kind == stepQuota {
			continue
		}
		r := base
		r.StartedAt, r.DurationUS = time.Unix(0, st.startNS).UTC(), st.dur.Microseconds()
		r.SpanID, r.ParentSpanID = st.id, f.spanID
		if r.SpanID == "" {
			r.SpanID = newSpanID()
		}
		r.Status = corekit.SpanStatus(st.failed)
		a := map[string]any{}
		var events []spanEvent
		switch st.kind {
		case stepRouting:
			r.Kind, r.Model = store.SpanKindRouting, corekit.BoundText(f.model, 256)
			if f.requested != "" {
				r.Model = corekit.BoundText(f.requested, 256)
			}
			r.Name = corekit.BoundText("route "+r.Model, 200)
			a["candidates"] = st.count
			setAttr(a, "strategy", st.a)
			setAttr(a, "chosen_target", st.b)
			setAttr(a, "canary_side", st.c)
			setAttr(a, "auto_route", f.autoRoute)
			if st.count == 0 {
				a["refusal"] = "no_eligible_target"
			}
		case stepAttempt:
			r.Kind, r.Provider, r.ProviderModel, r.Model = store.SpanKindProviderAttempt, corekit.BoundText(st.a, 256), corekit.BoundText(st.b, 256), corekit.BoundText(st.c, 256)
			r.LLMCall = st.sent
			if prevReason != "" {
				a["fallback_reason"] = prevReason
				move := "fallback"
				if st.sent && prevSent && st.a == prevProvider && st.b == prevModel {
					move = "retry"
					a["retry"] = true
				}
				events = append(events, spanEvent{Name: move, Time: r.StartedAt, Attributes: map[string]any{"reason": prevReason}})
			}
			if st.sent {
				n := st.attempt
				r.Attempt = &n
				// Only an answer has an HTTP status; a send with no answer
				// keeps none, as on its charge line.
				if !st.transport {
					r.HTTPStatus = intPtr(int(st.status))
				}
				r.CostState = "unknown"
				r.Name = corekit.BoundText(attemptName(st), 200)
				outcome := "answered"
				switch {
				case st.transport || st.status == 0:
					outcome = "transport_failure"
				case st.status >= 400:
					outcome = "provider_error"
				}
				final := st.attempt == rec.attempts
				a["outcome"] = outcome
				a["attempt"] = st.attempt
				a["final"] = final
				setAttr(a, "wire_api", st.d)
				setAttr(a, "timeout_kind", st.e)
				if final && outcome == "answered" && f.hasTTFB && f.firstWriteNS >= st.startNS {
					// From this send to the first byte the client received.
					a["ttfb_ms"] = (f.firstWriteNS - st.startNS) / int64(time.Millisecond)
				}
				rec.params.Each(func(key string, fv *float64, iv *int64, sv string) {
					switch {
					case fv != nil:
						a[key] = *fv
					case iv != nil:
						a[key] = *iv
					default:
						a[key] = sv
					}
				})
				if st.paramsChanged {
					a["parameters_changed"] = true
				}
				priceAttrs(a, attemptRate(rec, st.attempt))
				prevReason = ""
				if outcome != "answered" {
					prevReason = attemptFailure(st)
					fail := map[string]any{"outcome": outcome}
					if r.HTTPStatus != nil {
						fail["http_status"] = int(st.status)
					} else if cause := causeNames[min(int(st.cause), len(causeNames)-1)]; cause != "" {
						fail["cause"] = cause
					}
					setAttr(fail, "timeout_kind", st.e)
					events = append(events, spanEvent{Name: "attempt_failed", Time: r.StartedAt.Add(st.dur), Attributes: fail})
				}
				prevProvider, prevModel, prevSent = st.a, st.b, true
			} else {
				r.Name = corekit.BoundText(skippedName(st), 200)
				r.Status = "unset"
				a["outcome"] = "skipped"
				setAttr(a, "reason", st.e)
				events = append(events, spanEvent{Name: "target_skipped", Time: r.StartedAt, Attributes: map[string]any{"reason": st.e}})
				prevReason, prevSent = st.e, false
				if prevReason == "" {
					prevReason = "skipped"
				}
			}
			a["sent"] = st.sent
		case stepCache:
			r.Kind, r.Model = store.SpanKindCache, corekit.BoundText(f.model, 256)
			if f.requested != "" {
				r.Model = corekit.BoundText(f.requested, 256)
			}
			r.CacheHit = st.hit
			r.Name = corekit.BoundText("cache."+st.a, 200)
			a["kind"], a["hit"] = st.a, st.hit
			if st.hit && st.a == "semantic" {
				// A bucket, not the score: the value is not a request fact.
				a["similarity_bucket"] = similarityBucket(float64(st.score))
			}
		case stepGuardrail:
			r.Kind = store.SpanKindGuardrail
			r.GuardrailFlagged = store.GuardrailFlagged(st.c)
			r.Name = corekit.BoundText("guardrail "+st.a+" "+st.b, 200)
			a["guardrail"], a["stage"], a["outcome"], a["mode"], a["findings"] = st.a, st.b, st.c, st.d, st.count
			setAttr(a, "evaluator_id", st.e)
			setAttr(a, "judge_request_id", st.f)
		case stepTool:
			r.Kind = store.SpanKindTool
			r.HTTPStatus = intPtr(int(st.status))
			// The exported OTLP span's name: execute_tool <name> for a call
			// of a configured tool, "MCP operation" for a listing.
			r.Name = "MCP operation"
			if st.b != "" {
				r.Name = corekit.BoundText("execute_tool "+st.b, 200)
			}
			a["server"] = st.a
			setAttr(a, "tool", st.b)
			a["status"] = st.status
			if st.c != "" {
				// An MCP Apps resource operation (spanAppResource).
				r.Name = st.c
				a["method"], a["outcome"] = st.c, st.d
				if st.c == "resources/read" {
					a["bytes"] = st.count
				} else {
					a["resources"] = st.count
				}
			}
		case stepClientTool:
			// A tool the client ran and reported: the name and the call
			// ID, never its arguments or its result. The gateway learned
			// of it with this request, so it has no duration.
			r.Kind, r.Subkind, r.Status = store.SpanKindTool, spanSubkindClientTool, "ok"
			if st.failed {
				r.Status = "error"
				a["reported_error"] = true
			}
			// The name of the tool is structure (content_structure:read): it
			// stays in the attributes, which a read redacts, and out of the
			// span's name, which every list shows.
			r.Name = "client tool"
			setAttr(a, "tool", st.a)
			setAttr(a, "call_id", st.b)
			a["reported_by"] = "client"
			setAttr(a, "agent", f.agentID)
		}
		r.Attributes = corekit.BoundAttributes(a, p.MaxAttributeBytes)
		r.Events = encodeSpanEvents(events)
		rows = append(rows, r)
	}
	applyLedger(rec, rows)
	return rows
}

// spanEvent is one stored span event (OpenTelemetry's name, time and
// attributes): failure causes, retry and fallback reasons, refusals. Its
// attributes are gateway facts, never content.
type spanEvent struct {
	Name       string         `json:"name"`
	Time       time.Time      `json:"time"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// encodeSpanEvents encodes at most the table's 16 events; none is NULL.
func encodeSpanEvents(events []spanEvent) json.RawMessage {
	if len(events) == 0 {
		return nil
	}
	if len(events) > 16 {
		events = events[:16]
	}
	b, err := json.Marshal(events)
	if err != nil {
		return nil
	}
	return b
}

// attemptRate is the price entry that valued one send: its charge line's
// rate, or the valuation's when the request made one send.
func attemptRate(rec *spanRecorder, attempt int16) *store.RateSnapshot {
	if rec.ledgerState != ledgerWritten || !rec.ledger.Valued {
		return nil
	}
	if len(rec.ledger.Lines) == 0 {
		if rec.attempts == 1 {
			return rec.ledger.Rate
		}
		return nil
	}
	for i := range rec.ledger.Lines {
		if rec.ledger.Lines[i].Attempt == int(attempt) {
			return rec.ledger.Lines[i].Rate
		}
	}
	return nil
}

// priceAttrs names the price entry a step was valued with: where it came
// from (a catalog, or manual for the price book, which wins over the
// catalogs), whether that manual entry replaced an available automatic
// price, its rates and when it took effect. Prices are configuration or
// public catalog data.
func priceAttrs(a map[string]any, rate *store.RateSnapshot) {
	if rate == nil {
		return
	}
	setAttr(a, "price.source", rate.Source)
	if rate.Override {
		a["price.override"] = true
	}
	setAttr(a, "price.unit", rate.Unit)
	setAttr(a, "price.input_per_million", rate.InputPerMillion)
	setAttr(a, "price.output_per_million", rate.OutputPerMillion)
	setAttr(a, "price.unit_price", rate.UnitPrice)
	setAttr(a, "price.effective_from", rate.EffectiveFrom)
	setAttr(a, "price.model", rate.ModelID)
}

// attemptName is the name the attempt's OTLP span was exported with.
func attemptName(st spanStep) string {
	if st.genaiName {
		op := genAIOperation(st.f)
		if wellKnownOperation(op) && telemetry.SafeGenAIIdentifier(st.b) {
			return op + " " + st.b
		}
	}
	return methodNames[min(int(st.method), len(methodNames)-1)] + " provider." + st.f
}

// skippedName is the exported name of a skipped target's span.
func skippedName(st spanStep) string {
	if st.f == "" {
		return "provider.skipped"
	}
	return "provider." + st.f + ".skipped"
}

// attemptFailure names a failed send for the next attempt's
// fallback_reason: the provider's HTTP status, or the class of a send with
// no answer.
func attemptFailure(st spanStep) string {
	if !st.transport && st.status >= 400 {
		return "http_" + strconv.Itoa(int(st.status))
	}
	if cause := causeNames[min(int(st.cause), len(causeNames)-1)]; cause != "" {
		return cause
	}
	return "transport_error"
}

// relayedStatus reports whether the request's status is the final send's
// own answer, relayed to the client.
func relayedStatus(rec *spanRecorder, status int) bool {
	for i := len(rec.steps) - 1; i >= 0; i-- {
		st := rec.steps[i]
		if st.kind == stepAttempt && st.sent {
			return !st.transport && int(st.status) == status
		}
	}
	return false
}

func setAttr(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func similarityBucket(v float64) string {
	switch {
	case v >= 0.99:
		return "0.99+"
	case v >= 0.95:
		return "0.95-0.99"
	case v >= 0.9:
		return "0.90-0.95"
	}
	return "<0.90"
}

// SpanStoreCounters is the writer's metrics snapshot.
type SpanStoreCounters struct {
	Spans        map[string]map[string]uint64 `json:"spans"`
	QueueDepth   int                          `json:"queue_depth"`
	QueueSize    int                          `json:"queue_size"`
	Queued       uint64                       `json:"queued_requests"`
	LedgerReads  uint64                       `json:"ledger_reads"`
	Batches      map[string]uint64            `json:"batches"`
	WriteBuckets []float64                    `json:"-"`
	WriteBins    []uint64                     `json:"-"`
	WriteCount   uint64                       `json:"-"`
	WriteSum     float64                      `json:"-"`
	LastError    string                       `json:"last_error,omitempty"`
	LastWriteAt  *time.Time                   `json:"last_write_at,omitempty"`
	// WriteLagSeconds is the latest written batch's lag: from the end of
	// its oldest request to the commit, on this replica.
	WriteLagSeconds *float64 `json:"write_lag_seconds,omitempty"`
	Running         bool     `json:"running"`
}

func (w *spanWriter) snapshot() SpanStoreCounters {
	out := SpanStoreCounters{Spans: map[string]map[string]uint64{}, QueueDepth: len(w.queue), QueueSize: cap(w.queue), Queued: w.queued.Load(), LedgerReads: w.ledgerReads.Load(), Batches: map[string]uint64{"ok": w.batches[0].Load(), "failed": w.batches[1].Load()}, Running: w.started.Load()}
	for i, kind := range spanCountedKinds {
		m := map[string]uint64{}
		for j, result := range spanResults {
			m[result] = w.counts[i][j].Load()
		}
		out.Spans[kind] = m
	}
	judge := map[string]uint64{}
	var judged uint64
	for j, result := range spanResults {
		judge[result] = w.counts[judgeKindIndex][j].Load()
		judged += judge[result]
	}
	if judged > 0 {
		out.Spans[store.SpanKindJudge] = judge
	}
	w.histMu.Lock()
	out.WriteBuckets = spanWriteBuckets[:]
	out.WriteBins = append([]uint64{}, w.histBins[:]...)
	out.WriteCount, out.WriteSum = w.histN, w.histSum
	w.histMu.Unlock()
	out.LastError, _ = w.lastError.Load().(string)
	if ns := w.lastOK.Load(); ns > 0 {
		t := time.Unix(0, ns).UTC()
		out.LastWriteAt = &t
		lag := float64(w.lastLag.Load()) / float64(time.Second)
		out.WriteLagSeconds = &lag
	}
	return out
}

// writeSpanStoreMetrics renders the writer's series in the Prometheus text
// format (appended to /metrics and the OTLP metrics export).
func (w *spanWriter) writeMetrics(b *strings.Builder) {
	snap := w.snapshot()
	b.WriteString("# HELP gateway_span_store_spans_total Spans of the span store by kind and result: written, sampled_out, dropped_queue_full, dropped_write_failed, dropped_trace_limit.\n# TYPE gateway_span_store_spans_total counter\n")
	kinds := spanCountedKinds
	if _, ok := snap.Spans[store.SpanKindJudge]; ok {
		kinds = append(kinds[:len(kinds):len(kinds)], store.SpanKindJudge)
	}
	for _, kind := range kinds {
		for _, result := range spanResults {
			b.WriteString("gateway_span_store_spans_total{kind=\"" + kind + "\",result=\"" + result + "\"} " + strconv.FormatUint(snap.Spans[kind][result], 10) + "\n")
		}
	}
	b.WriteString("# HELP gateway_span_store_queued_requests_total Requests whose spans entered the span store queue.\n# TYPE gateway_span_store_queued_requests_total counter\n")
	b.WriteString("gateway_span_store_queued_requests_total " + strconv.FormatUint(snap.Queued, 10) + "\n")
	b.WriteString("# HELP gateway_span_store_ledger_reads_total Requests whose span costs were read back from the ledger because the request did not carry them (a failed or repeated usage write).\n# TYPE gateway_span_store_ledger_reads_total counter\n")
	b.WriteString("gateway_span_store_ledger_reads_total " + strconv.FormatUint(snap.LedgerReads, 10) + "\n")
	b.WriteString("# HELP gateway_span_store_queue_depth Requests waiting in the span store queue.\n# TYPE gateway_span_store_queue_depth gauge\n")
	b.WriteString("gateway_span_store_queue_depth " + strconv.Itoa(snap.QueueDepth) + "\n")
	b.WriteString("# HELP gateway_span_store_batches_total Span store batch writes by result.\n# TYPE gateway_span_store_batches_total counter\n")
	for _, result := range []string{"failed", "ok"} {
		b.WriteString("gateway_span_store_batches_total{result=\"" + result + "\"} " + strconv.FormatUint(snap.Batches[result], 10) + "\n")
	}
	b.WriteString("# HELP gateway_span_store_write_seconds Duration of one span store batch write (partitions, ledger costs, COPY and summaries).\n# TYPE gateway_span_store_write_seconds histogram\n")
	for i, bound := range snap.WriteBuckets {
		b.WriteString("gateway_span_store_write_seconds_bucket{le=\"" + strconv.FormatFloat(bound, 'f', -1, 64) + "\"} " + strconv.FormatUint(snap.WriteBins[i], 10) + "\n")
	}
	b.WriteString("gateway_span_store_write_seconds_bucket{le=\"+Inf\"} " + strconv.FormatUint(snap.WriteCount, 10) + "\n")
	b.WriteString("gateway_span_store_write_seconds_sum " + strconv.FormatFloat(snap.WriteSum, 'g', -1, 64) + "\n")
	b.WriteString("gateway_span_store_write_seconds_count " + strconv.FormatUint(snap.WriteCount, 10) + "\n")
}

// startSpans gives a request its recorder. In link mode a caller's
// traceparent is kept as the caller's ids and the request gets a gateway
// trace id; a call the gateway makes to itself keeps its parent's trace.
func (s *Server) startSpans(r *http.Request, c *config.Config, u *usageState, span telemetry.SpanContext) telemetry.SpanContext {
	maxSpans, link := c.Spans.PerRequest()
	rec := newSpanRecorder(maxSpans)
	u.spans = rec
	rec.traceSource = "gateway"
	if span.ParentID == "" {
		return span
	}
	if isInternalCall(r) || u.internalOrigin {
		rec.judgeRun = inJudgeRun(r.Context())
		return span
	}
	if !link {
		rec.traceSource = "caller"
		return span
	}
	rec.callerTrace, rec.callerParent = span.TraceID, span.ParentID
	next := telemetry.NewRoot("")
	next.RequestID, next.Identity = span.RequestID, span.Identity
	return next
}

// callerLinks is the OTLP link from the gateway's own trace to the caller's
// span, set only in caller_trace link mode, so an OpenTelemetry backend still
// joins the two traces (IDs carried end to end).
func (u *usageState) callerLinks() []telemetry.SpanLink {
	if u == nil || u.spans == nil || u.spans.callerTrace == "" {
		return nil
	}
	return []telemetry.SpanLink{{TraceID: u.spans.callerTrace, SpanID: u.spans.callerParent}}
}

// routingStrategyName names how the request's targets were actually
// ordered, for the routing span: a pinned session or key, the strategy the
// enabled feature applied (cost or least_busy, weights, latency, passive
// health), or the configured order. A strategy whose feature is off, or
// that the request may not use (stateful calls keep their order), is not
// named: the span says what happened, not what was configured.
func routingStrategyName(c *config.Config, model *config.Model, pinned, allowWeighted bool, capability string, body map[string]json.RawMessage) string {
	switch {
	case pinned:
		return "affinity"
	case model == nil:
		return ""
	case len(model.Targets) < 2 || c == nil:
		return "ordered"
	}
	name := "ordered"
	switch {
	case allowWeighted && c.Features["routing_strategies"] && (model.RoutingStrategy == "cost" || model.RoutingStrategy == "least_busy"):
		name = model.RoutingStrategy
	case allowWeighted && c.Features["weighted_routing"] && weightedTargets(model):
		name = "weighted"
	}
	if !c.Features["latency_routing"] && !c.Features["adaptive_routing"] {
		return name
	}
	// The same checks the latency and passive-health orders make.
	alias, _ := latencyAlias(c, model)
	if latencyEnabled(c, alias, capability, body) {
		name = "latency"
	}
	if allowWeighted && adaptiveEnabled(c, alias, capability) {
		name = "adaptive"
	}
	return name
}

func weightedTargets(model *config.Model) bool {
	for _, t := range model.Targets {
		if t.Weight != nil {
			return true
		}
	}
	return false
}

func firstTargetProvider(model *config.Model, order []int) string {
	if model == nil || len(order) == 0 || order[0] < 0 || order[0] >= len(model.Targets) {
		return ""
	}
	return model.Targets[order[0]].Provider
}

// sideName is the canary side of the request, empty without a policy.
func (q *canaryRequest) sideName() string {
	if q == nil {
		return ""
	}
	return q.side
}

// applyLedger values the request's rows from the usage row it wrote. A
// request that wrote none costs unknown; a failed write, or one whose row
// identifier is not known, is left to the writer's read-back.
func applyLedger(rec *spanRecorder, rows []store.SpanRow) {
	switch {
	case rec.ledgerState == ledgerNone:
		store.ApplyNoLedger(rows)
	case rec.ledgerState == ledgerWritten && rec.ledger.UsageID > 0:
		store.ApplyRequestLedger(rows, &rec.ledger)
	}
}

// noteJudgeGuardFact keeps a check's facts for the guardrail span that
// noteGuardrail records next for the same guardrail and stage.
func noteJudgeGuardFact(ctx context.Context, f evaltypes.JudgeGuardFact) {
	rec := spanRecorderOf(ctx)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	if len(rec.judged) < 32 {
		rec.judged = append(rec.judged, f)
	}
	rec.mu.Unlock()
}

// takeJudgeGuardFactLocked removes and returns the facts of a guardrail
// and stage, if a judge check left any.
func (rec *spanRecorder) takeJudgeGuardFactLocked(id, stage string) (evaltypes.JudgeGuardFact, bool) {
	for i, f := range rec.judged {
		if f.Guardrail == id && f.Stage == stage {
			rec.judged = append(rec.judged[:i], rec.judged[i+1:]...)
			return f, true
		}
	}
	return evaltypes.JudgeGuardFact{}, false
}
