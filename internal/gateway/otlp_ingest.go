package gateway

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// OTLP ingest of application spans (otlp_ingest). An
// application instrumented with OpenTelemetry exports its own spans to POST
// /v1/traces; the GenAI ones (an agent run, a tool call, a model call, a
// retrieval) are stored as app spans in the key's team and organization,
// under the trace and span IDs the application gave them, so they and the
// gateway's own spans of the same trace form one tree: the gateway's
// request span is the child of the application's chat span when the
// application continued its traceparent.
//
// This is a write boundary an application controls, so:
//
//   - identity comes from the key, never from the upload: team,
//     organization, key and principal are the authenticated key's, and a
//     key without a team is refused (there is no catch-all team);
//   - spans of one team never reach another's reads: every read filters by
//     team before it builds a tree, so an upload naming another team's
//     trace ID adds spans only that team's own readers see;
//   - attributes are mapped from an allowlist; message content is never an
//     attribute: it is stored, encrypted, in the content store only when
//     the team's capture policy has the app_spans purpose, and discarded
//     otherwise;
//   - sizes, spans and traces per upload, concurrent uploads and the key's
//     requests-per-minute policies bound what one key can write.

const (
	otlpIngestFlag     = "otlp_ingest"
	publicTraceAPIFlag = "public_trace_api"
)

// Sub-kinds of app spans.
const (
	appSubkindEmbedding = "embedding"
	appSubkindTool      = "tool"
	appSubkindWorkflow  = "workflow"
	appSubkindRetrieval = "retrieval"
	appSubkindGuardrail = "guardrail"
	appSubkindEvaluator = "evaluator"
	appSubkindTask      = "task"
	appSubkindUntyped   = "untyped"
	appSubkindConnector = "connector"
)

// otlpAppSubkinds lists them in display order.
var otlpAppSubkinds = []string{corekit.AppSubkindAgent, appSubkindWorkflow, corekit.AppSubkindLLM, appSubkindEmbedding, appSubkindTool, appSubkindRetrieval, appSubkindGuardrail, appSubkindEvaluator, appSubkindTask, appSubkindUntyped, appSubkindConnector}

// otlpIngestAhead bounds how far in the future a span may start; the past
// is bounded by spans.retention_days.
const otlpIngestAhead = 5 * time.Minute

// otlpMaxSpanDuration caps a span's stored duration.
const otlpMaxSpanDuration = 24 * time.Hour

// otlpIngestHeader routes an upload to the transcript ingest while
// otlp_ingest is on.
const otlpIngestHeader = "X-Gateway-Ingest"

// ingestTraces answers POST /v1/traces: application spans with otlp_ingest
// on, the agent transcript ingest otherwise (or when the upload
// says it is a transcript).
func (s *Server) ingestTraces(w http.ResponseWriter, r *http.Request) {
	// The caller first: without a key that holds traces:write nobody learns
	// whether an ingest is on.
	k := s.callerFor(w, r, "traces:write")
	if k == nil {
		return
	}
	c := s.current(r)
	transcript := strings.EqualFold(strings.TrimSpace(r.Header.Get(otlpIngestHeader)), "transcript")
	if !c.Features[otlpIngestFlag] || transcript {
		// With otlp_ingest on, callerFor asked for no tenant right: the
		// transcript asks for its own here.
		if c.Features[otlpIngestFlag] && (!s.requireFeatureRight(w, r, k, "agent_sessions") || !s.requireFeatureRight(w, r, k, agentRecognitionFlag)) {
			return
		}
		s.ingestAgentTranscript(w, r, k)
		return
	}
	s.ingestApplicationSpans(w, r, k, c)
}

// otlpUploadSlots bounds the uploads one process stores at once; a full
// process answers 503 with Retry-After, which OTLP exporters retry.
func (s *Server) otlpUploadSlot(c *config.Config) (func(), bool) {
	limit := int64(c.OTLPIngest.Effective().MaxConcurrentUploads)
	if s.otlpInflight.Add(1) > limit {
		s.otlpInflight.Add(-1)
		return nil, false
	}
	return func() { s.otlpInflight.Add(-1) }, true
}

// readUploadBody reads an upload body, identity or gzip, within limit
// bytes on the wire and again after decompression, so a small compressed
// body cannot expand past the bound. It answers the refusal itself: 415 for
// another encoding, 400 for a body that is not gzip or cannot be read, 413
// with tooLarge past the bound.
func readUploadBody(w http.ResponseWriter, r *http.Request, limit int64, tooLarge string) ([]byte, bool) {
	var reader io.Reader = http.MaxBytesReader(w, r.Body, limit)
	var maxBytes *http.MaxBytesError
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(reader)
		if errors.As(err, &maxBytes) {
			// The bound cut the gzip header itself: the body is too
			// large, not malformed.
			problem(w, 413, "request_too_large", tooLarge)
			return nil, false
		}
		if err != nil {
			problem(w, 400, "invalid_request", "The body is not gzip")
			return nil, false
		}
		defer zr.Close()
		reader = io.LimitReader(zr, limit+1)
	default:
		problem(w, 415, "unsupported_media_type", "Content-Encoding must be gzip or absent")
		return nil, false
	}
	raw, err := io.ReadAll(reader)
	if errors.As(err, &maxBytes) || int64(len(raw)) > limit {
		problem(w, 413, "request_too_large", tooLarge)
		return nil, false
	}
	if err != nil {
		problem(w, 400, "invalid_request", "The body could not be read")
		return nil, false
	}
	return raw, true
}

// otlpBody reads and decodes the upload: protobuf or JSON, gzip or not,
// within the policy's byte bound also after decompression.
func otlpBody(w http.ResponseWriter, r *http.Request, limit int64, maxSpans int) ([]otlpIngestResource, bool, bool) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	protobuf := media == "application/x-protobuf" || media == "application/protobuf"
	if !protobuf && media != "application/json" {
		problem(w, 415, "unsupported_media_type", "Send OTLP/HTTP as application/x-protobuf or application/json")
		return nil, false, false
	}
	raw, ok := readUploadBody(w, r, limit, "The upload is larger than otlp_ingest.max_request_bytes ("+strconv.FormatInt(limit, 10)+" bytes)")
	if !ok {
		return nil, protobuf, false
	}
	var res []otlpIngestResource
	var err error
	d := newOTLPDecoder(maxSpans)
	if protobuf {
		res, err = decodeOTLPProtobuf(raw, d)
	} else {
		res, err = decodeOTLPJSON(raw, d)
	}
	switch {
	case errors.Is(err, errOTLPTooManySpans):
		problem(w, 413, "too_many_spans", "The upload carries more spans than otlp_ingest.max_spans_per_request ("+strconv.Itoa(maxSpans)+")")
		return nil, protobuf, false
	case errors.Is(err, errOTLPTooComplex):
		problem(w, 413, "too_many_values", "The upload carries more attribute values than its spans may (at most 256 per span on average); nothing was stored")
		return nil, protobuf, false
	case err != nil:
		problem(w, 400, "invalid_request", "The body is not an OTLP/HTTP trace export")
		return nil, protobuf, false
	}
	return res, protobuf, true
}

// ingestApplicationSpans stores an application's spans.
func (s *Server) ingestApplicationSpans(w http.ResponseWriter, r *http.Request, k *config.Key, c *config.Config) {
	if !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "OTLP ingest needs span_store")
		return
	}
	if s.store == nil || s.spans == nil {
		s.fail(w, r, 503, "storage_unavailable", "Span storage unavailable", errNoStorage)
		return
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Application spans belong to a team; use a key of a team")
		return
	}
	release, ok := s.otlpUploadSlot(c)
	if !ok {
		w.Header().Set("Retry-After", "1")
		s.log.WarnContext(r.Context(), "otlp_ingest_busy", "request_id", requestIDOf(r), "key_id", k.ID, "team_id", k.Team)
		// gateway:problem-logged otlp_ingest_busy owns this back-pressure answer
		problem(w, 503, "ingest_busy", "Too many uploads are being stored; send it again")
		return
	}
	defer release()
	p := c.OTLPIngest.Effective()
	resources, protobuf, ok := otlpBody(w, r, int64(p.MaxRequestBytes), p.MaxSpansPerRequest)
	if !ok {
		return
	}
	total := 0
	for _, rs := range resources {
		for _, ss := range rs.scopes {
			total += len(ss.spans)
		}
	}
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	now := time.Now().UTC()
	in := appIngest{team: k.Team, organization: organization, keyID: k.ID, principal: k.Principal, keep: p.Keep, maxAttrBytes: c.Spans.Effective().MaxAttributeBytes,
		oldest: now.AddDate(0, 0, -spanRetentionDays(c)), newest: now.Add(otlpIngestAhead)}
	cands, rejected := in.candidates(resources)
	traces := map[string]bool{}
	for _, cd := range cands {
		traces[cd.sp.traceID] = true
	}
	if len(traces) > p.MaxTracesPerRequest {
		problem(w, 413, "too_many_traces", "The upload touches "+strconv.Itoa(len(traces))+" traces; otlp_ingest.max_traces_per_request is "+strconv.Itoa(p.MaxTracesPerRequest))
		return
	}
	// A key-authenticated upload: the unreserved share, never the
	// console's, and the content inserts inside it reuse its slot.
	ctx, cancel := s.requestStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	traceList := make([]string, 0, len(traces))
	for t := range traces {
		traceList = append(traceList, t)
	}
	// One upload at a time per (team, trace): the read of what is stored
	// and the write happen under the lock, so two uploads of the same
	// spans arriving together store each span once.
	written := 0
	var failure *otlpFailure
	lockErr := s.store.WithSpanIngestLock(ctx, k.Team, traceList, func() error {
		var err error
		written, failure, err = s.storeApplicationSpans(ctx, c, k, organization, in, cands, traces, rejected)
		return err
	})
	if lockErr != nil && failure == nil {
		failure = &otlpFailure{"Span storage unavailable", lockErr}
	}
	if failure != nil {
		w.Header().Set("Retry-After", "1")
		s.failAs(w, r, "otlp_ingest_failed", 503, "storage_unavailable", failure.detail, failure.err)
		return
	}
	s.log.InfoContext(r.Context(), "otlp_spans_ingested", "request_id", requestIDOf(r), "key_id", k.ID, "team_id", k.Team, "organization_id", organization, "spans", total, "written", written, "rejected", rejected.total(), "traces", len(traces))
	writeOTLPResponse(w, protobuf, rejected)
}

// otlpFailure is a storage failure of an upload: nothing of it was stored.
type otlpFailure struct {
	detail string
	err    error
}

// storeApplicationSpans reads what the team holds of each trace, maps the
// candidates and writes the new spans; it runs under the upload's lock.
func (s *Server) storeApplicationSpans(ctx context.Context, c *config.Config, k *config.Key, organization string, in appIngest, cands []*appCandidate, traces map[string]bool, rejected otlpRejections) (int, *otlpFailure, error) {
	// What the team already holds of each trace: the spans an exporter
	// sends again are written once, and a gateway span whose parent is an
	// application span keeps that parent as a connector.
	stored := map[string]map[string]bool{}
	parents := map[string]map[string]bool{}
	in.ancestors = map[string]map[string]storedSpanRef{}
	var storedSpans []store.SpanRow
	for trace := range traces {
		read, _, err := s.readStoredTrace(ctx, trace, []string{k.Team})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, &otlpFailure{"Span storage unavailable", err}, nil
		}
		have, ref, known := map[string]bool{}, map[string]bool{}, map[string]storedSpanRef{}
		for _, sp := range read.Spans {
			have[sp.SpanID] = true
			known[sp.SpanID] = storedSpanRef{parent: sp.ParentSpanID, session: sp.SessionID, endUser: sp.EndUser}
			// Any stored span's parent: a gateway span's, or an application
			// span's that an earlier upload brought (exporters send a
			// parent after its children, often alone).
			if sp.ParentSpanID != "" {
				ref[sp.ParentSpanID] = true
			}
		}
		storedSpans = append(storedSpans, read.Spans...)
		stored[trace], parents[trace], in.ancestors[trace] = have, ref, known
	}
	rows, contents, dropped := in.rows(cands, stored, parents)
	rejected.add("non_genai", dropped)
	// A gateway request span under an application model span, directly
	// or through the upload's or the store's connectors: the gateway served
	// that call, and its ledger owns the cost.
	served := store.ServedAppSpans(append(append([]store.SpanRow(nil), storedSpans...), rows...))
	// Prices for the estimate on model spans: once per upload, only when
	// one needs it.
	var prices map[string]resolvedPrice
	for i := range rows {
		if rows[i].Subkind != corekit.AppSubkindLLM && rows[i].Subkind != appSubkindEmbedding || rows[i].Kind != store.SpanKindApp {
			continue
		}
		if prices == nil && (rows[i].InputTokens != nil || rows[i].OutputTokens != nil) {
			prices = s.reportPrices(ctx, c)
		}
		s.estimateAppSpanCost(c, prices, &rows[i])
		if req, ok := served[[3]string{rows[i].TeamID, rows[i].TraceID, rows[i].SpanID}]; ok {
			markServedByGateway(&rows[i], req)
		}
	}
	if len(rows) == 0 {
		return 0, nil, nil
	}
	days := map[int64]time.Time{}
	for _, row := range rows {
		t := row.StartedAt.UTC()
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		days[d.Unix()] = d
	}
	var missing []time.Time
	for _, d := range days {
		missing = append(missing, d)
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Before(missing[j]) })
	// The span names its content record by an ID derived from the team,
	// trace and span; the record is written once the span is.
	plan := s.planAppSpanContent(ctx, c, k, rows, contents)
	sink, conns := s.spans.sink, s.spans.cfg.MaxConnections
	if err := sink.EnsureSpanPartitions(ctx, missing, conns); err != nil {
		return 0, &otlpFailure{"Span storage unavailable", err}, nil
	}
	res, err := sink.WriteSpans(ctx, rows, c.Spans.Effective().MaxSpansPerTrace, conns)
	if err != nil {
		return 0, &otlpFailure{"The spans could not be stored; send them again", err}, nil
	}
	over := 0
	for _, n := range res.OverTrace {
		over += n
	}
	rejected.add("trace_full", over)
	rows = heldSpans(rows, res)
	s.storeAppSpanContents(ctx, plan, k, organization, rows, contents)
	s.observeEvaluatorSpans(rows)
	return res.Written, nil, nil
}

// otlpRejections counts the spans left out, by reason.
type otlpRejections map[string]int

func (r otlpRejections) add(reason string, n int) {
	if n > 0 {
		r[reason] += n
	}
}

func (r otlpRejections) total() int {
	n := 0
	for _, v := range r {
		n += v
	}
	return n
}

var otlpRejectionText = map[string]string{
	"invalid_id":     "unusable trace or span IDs",
	"invalid_time":   "missing or reversed start and end times",
	"out_of_window":  "a start before spans.retention_days or more than 5 minutes ahead",
	"non_genai":      "no GenAI attributes and no GenAI span below them",
	"trace_full":     "the trace already holds spans.max_spans_per_trace spans",
	"duplicate_span": "a span ID repeated in the upload",
}

func (r otlpRejections) message() string {
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, strconv.Itoa(r[k])+" "+k+" ("+otlpRejectionText[k]+")")
	}
	return "Spans not stored: " + strings.Join(parts, "; ")
}

// writeOTLPResponse answers in the upload's encoding: an empty export
// response on full success, partial_success otherwise.
func writeOTLPResponse(w http.ResponseWriter, protobuf bool, rejected otlpRejections) {
	n := rejected.total()
	if protobuf {
		w.Header().Set("Content-Type", "application/x-protobuf")
		if n == 0 {
			w.WriteHeader(200)
			return
		}
		msg := rejected.message()
		var inner []byte
		inner = binary.AppendUvarint(append(inner, 0x08), uint64(n)) // #nosec G115 -- a sum of span counts, positive here
		inner = binary.AppendUvarint(append(inner, 0x12), uint64(len(msg)))
		inner = append(inner, msg...)
		out := binary.AppendUvarint([]byte{0x0a}, uint64(len(inner)))
		_, _ = w.Write(append(out, inner...))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if n == 0 {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"partialSuccess": map[string]any{"rejectedSpans": strconv.Itoa(n), "errorMessage": rejected.message()}})
}

// --- mapping ---

// appIngest is one upload's identity and bounds.
type appIngest struct {
	team, organization, keyID, principal string
	keep                                 string
	maxAttrBytes                         int
	oldest, newest                       time.Time
	// ancestors are the team's stored spans of each trace, so a span
	// whose parent an earlier upload brought takes its session and end
	// user from there.
	ancestors map[string]map[string]storedSpanRef
}

// storedSpanRef is what a stored span lends its descendants.
type storedSpanRef struct{ parent, session, endUser string }

// appCandidate is an uploaded span that passed the ID and time checks.
type appCandidate struct {
	sp       *otlpIngestSpan
	resource *otlpIngestResource
	scope    *otlpIngestScope
	attrs    map[string]otlpAny
	subkind  string // empty: not a GenAI span
	dialect  string
	vendor   string // a type attribute of a dialect the gateway does not map
}

// otlpContentKeys carry conversation content: never an attribute.
var otlpContentKeys = map[string]bool{"gen_ai.input.messages": true, "gen_ai.output.messages": true, "gen_ai.system_instructions": true, "gen_ai.tool.call.arguments": true, "gen_ai.tool.call.result": true,
	"gen_ai.prompt": true, "gen_ai.completion": true, "input.value": true, "output.value": true, "llm.prompts": true, "gen_ai.tool.definitions": true, "llm.tools": true, "tool.parameters": true}

// otlpContentPrefixes are flattened content attributes.
var otlpContentPrefixes = []string{"gen_ai.prompt.", "gen_ai.completion.", "llm.input_messages.", "llm.output_messages.", "embedding.embeddings.", "retrieval.documents.", "reranker.input_documents.", "reranker.output_documents.", "llm.prompt_template."}

func otlpContentKey(k string) bool {
	if otlpContentKeys[k] {
		return true
	}
	for _, p := range otlpContentPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// otlpVendorType reports an attribute that types a span in a dialect the
// gateway does not map: it is kept as an attribute and flagged, never read
// as a type.
func otlpVendorType(k string) bool {
	l := strings.ToLower(k)
	if l == "openinference.span.kind" {
		return false
	}
	return strings.HasSuffix(l, ".observation.type") || strings.HasSuffix(l, ".span.kind") || strings.HasSuffix(l, ".span_type") || strings.HasSuffix(l, ".spantype") || strings.HasSuffix(l, ".span.type")
}

// vendorSubkind maps the value of another dialect's type attribute
// (`<vendor>.observation.type` or `<vendor>.span.kind`) to a sub-kind,
// untyped when the value is not one these dialects write.
func vendorSubkind(key, value string) string {
	switch strings.ToLower(value) {
	case "generation", "llm":
		return corekit.AppSubkindLLM
	case "embedding":
		return appSubkindEmbedding
	case "agent":
		return corekit.AppSubkindAgent
	case "tool":
		return appSubkindTool
	case "chain", "workflow":
		return appSubkindWorkflow
	case "retriever":
		return appSubkindRetrieval
	case "guardrail":
		return appSubkindGuardrail
	case "evaluator":
		return appSubkindEvaluator
	case "task", "span", "event":
		return appSubkindTask
	}
	return appSubkindUntyped
}

func genAIOperationSubkind(op string) string {
	switch op {
	case "chat", "text_completion", "generate_content":
		return corekit.AppSubkindLLM
	case "embeddings":
		return appSubkindEmbedding
	case "execute_tool":
		return appSubkindTool
	case "invoke_agent", "create_agent":
		return corekit.AppSubkindAgent
	case "invoke_workflow", "rerank":
		return appSubkindWorkflow
	case "retrieval":
		return appSubkindRetrieval
	}
	return ""
}

func openInferenceSubkind(kind string) string {
	switch strings.ToUpper(kind) {
	case "LLM":
		return corekit.AppSubkindLLM
	case "EMBEDDING":
		return appSubkindEmbedding
	case "TOOL":
		return appSubkindTool
	case "AGENT":
		return corekit.AppSubkindAgent
	case "CHAIN", "RERANKER":
		return appSubkindWorkflow
	case "RETRIEVER":
		return appSubkindRetrieval
	case "GUARDRAIL":
		return appSubkindGuardrail
	case "EVALUATOR":
		return appSubkindEvaluator
	}
	return appSubkindTask
}

// candidates checks IDs and times and types each span.
func (in appIngest) candidates(resources []otlpIngestResource) ([]*appCandidate, otlpRejections) {
	rejected := otlpRejections{}
	var out []*appCandidate
	for ri := range resources {
		res := &resources[ri]
		for si := range res.scopes {
			scope := &res.scopes[si]
			for pi := range scope.spans {
				sp := &scope.spans[pi]
				if sp.badID || !validHexID(sp.traceID, 32) || !validHexID(sp.spanID, 16) || sp.parentID != "" && !validHexID(sp.parentID, 16) {
					rejected.add("invalid_id", 1)
					continue
				}
				if !sp.timed || sp.end < sp.start || sp.start > math.MaxInt64 || sp.end > math.MaxInt64 {
					rejected.add("invalid_time", 1)
					continue
				}
				started := time.Unix(0, int64(sp.start)).UTC()
				if started.Before(in.oldest) || started.After(in.newest) {
					rejected.add("out_of_window", 1)
					continue
				}
				cd := &appCandidate{sp: sp, resource: res, scope: scope, attrs: map[string]otlpAny{}}
				genai := false
				for _, kv := range sp.attrs {
					if _, seen := cd.attrs[kv.key]; !seen {
						cd.attrs[kv.key] = kv.value
					}
					if strings.HasPrefix(kv.key, "gen_ai.") {
						genai = true
					}
					if cd.vendor == "" && otlpVendorType(kv.key) {
						cd.vendor = kv.key
					}
				}
				if op := cd.text("gen_ai.operation.name"); op != "" || genai {
					cd.dialect, cd.subkind = "genai", genAIOperationSubkind(op)
					if cd.subkind == "" {
						cd.subkind = appSubkindTask
					}
				} else if kind := cd.text("openinference.span.kind"); kind != "" {
					cd.dialect, cd.subkind = "openinference", openInferenceSubkind(kind)
				} else if cd.vendor != "" {
					// Another dialect's type attribute: the
					// observation and span kinds two common dialects write
					// are mapped by value; any other value stays untyped.
					cd.dialect, cd.subkind = "other", vendorSubkind(cd.vendor, cd.text(cd.vendor))
				}
				out = append(out, cd)
			}
		}
	}
	return out, rejected
}

func (cd *appCandidate) text(k string) string {
	if v, ok := cd.attrs[k]; ok && v.kind == 's' {
		return v.str
	}
	return ""
}

func (cd *appCandidate) resourceText(k string) string {
	for _, kv := range cd.resource.attrs {
		if kv.key == k && kv.value.kind == 's' {
			return kv.value.str
		}
	}
	return ""
}

// appContent is the content one span carried, kept apart from its row
// until the capture policy decides.
type appContent struct {
	input, output []byte
	// rawIn and rawOut are the message attributes as the application
	// sent them, by attribute name: the received view keeps them beside
	// the normalized messages.
	rawIn, rawOut map[string]json.RawMessage
	// seen marks a span that carried content, readable or not.
	seen bool
}

// rows decides which candidates are kept, maps them and returns the rows,
// their content by span and how many non-GenAI spans were left out.
func (in appIngest) rows(cands []*appCandidate, stored, storedParents map[string]map[string]bool) ([]store.SpanRow, map[[2]string]appContent, int) {
	key := func(trace, span string) [2]string { return [2]string{trace, span} }
	byKey := map[[2]string]*appCandidate{}
	for _, cd := range cands {
		if _, dup := byKey[key(cd.sp.traceID, cd.sp.spanID)]; !dup {
			byKey[key(cd.sp.traceID, cd.sp.spanID)] = cd
		}
	}
	// The spans that connect: every ancestor (in the upload) of a GenAI
	// span or of a span a stored gateway span names as its parent.
	needed := map[[2]string]bool{}
	mark := func(cd *appCandidate) {
		for p := cd; p != nil && p.sp.parentID != ""; {
			pk := key(p.sp.traceID, p.sp.parentID)
			if needed[pk] {
				break
			}
			needed[pk] = true
			p = byKey[pk]
		}
	}
	// underGenAI: a GenAI span of the upload is above the span.
	underGenAI := func(cd *appCandidate) bool {
		seen := 0
		for p := byKey[key(cd.sp.traceID, cd.sp.parentID)]; p != nil && seen < otlpMaxDepthWalk; p = byKey[key(p.sp.traceID, p.sp.parentID)] {
			if p.subkind != "" {
				return true
			}
			seen++
		}
		return false
	}
	for _, cd := range byKey {
		if cd.subkind != "" {
			mark(cd)
		}
		// An outgoing call (span kind client) made inside a GenAI span is
		// kept too: the gateway's request it made is written on the
		// gateway's own clock and may be stored after this upload, and
		// without its parent the gateway's half would hang off a span the
		// trace does not have (found running an agent
		// framework).
		if storedParents[cd.sp.traceID][cd.sp.spanID] || cd.subkind == "" && cd.sp.kind == otlpSpanKindClient && underGenAI(cd) {
			needed[key(cd.sp.traceID, cd.sp.spanID)] = true
			mark(cd)
		}
	}
	var rows []store.SpanRow
	contents := map[[2]string]appContent{}
	dropped := 0
	written := map[[2]string]bool{}
	for _, cd := range cands {
		k := key(cd.sp.traceID, cd.sp.spanID)
		if written[k] || stored[cd.sp.traceID][cd.sp.spanID] {
			// Sent again: stored once.
			continue
		}
		connector := cd.subkind == "" && in.keep == config.OTLPIngestKeepGenAIAndAncestors && needed[k]
		if cd.subkind == "" && !connector {
			dropped++
			continue
		}
		written[k] = true
		row, content := in.mapSpan(cd, connector, byKey)
		rows = append(rows, row)
		if len(content.input) > 0 || len(content.output) > 0 {
			contents[k] = content
		}
	}
	return rows, contents, dropped
}

// otlpSpanKindClient is OTLP's SPAN_KIND_CLIENT; otlpMaxDepthWalk bounds
// a walk up a span's ancestors in one upload.
const (
	otlpSpanKindClient = 3
	otlpMaxDepthWalk   = 256
)

// otlpIssue is one instrumentation problem of a span: the attribute, what
// it costs and how to fix it.
type otlpIssue struct {
	Code      string `json:"code"`
	Attribute string `json:"attribute,omitempty"`
	Effect    string `json:"effect"`
	Fix       string `json:"fix"`
	Detail    string `json:"detail,omitempty"`
}

// otlpIssueCatalog is the one table of issue codes: the span panel, the
// settings API and https://m7gtw.com/docs/features/otlp-ingest/ all read it (a test compares the
// page with it).
var otlpIssueCatalog = []otlpIssue{
	{Code: "missing_model", Attribute: "gen_ai.request.model", Effect: "The span has no model: its cost cannot be estimated and model facets leave it out", Fix: "Set gen_ai.request.model (and gen_ai.response.model) on model and embedding spans"},
	{Code: "invalid_tokens", Attribute: "gen_ai.usage.input_tokens", Effect: "The token count is stored as unknown, never as zero, and the cost is unknown", Fix: "Send token counts as non-negative integers (intValue), not strings or negative numbers"},
	{Code: "model_not_priced", Attribute: "gen_ai.response.model", Effect: "No price of the gateway's price book matches the model: the cost is unknown", Fix: "Use a model alias of the gateway, or price the model in the price book"},
	{Code: "input_malformed", Attribute: "gen_ai.input.messages", Effect: "The input messages are not a JSON array of messages: nothing is stored or shown as a chat, and evaluators that read structured input skip this span", Fix: "Send gen_ai.input.messages as a JSON array of {role, parts} or {role, content} objects"},
	{Code: "output_malformed", Attribute: "gen_ai.output.messages", Effect: "The output messages are not a JSON array of messages: nothing is stored or shown as a chat", Fix: "Send gen_ai.output.messages as a JSON array of {role, parts} or {role, content} objects"},
	{Code: "tags_malformed", Attribute: "gateway.tags", Effect: "The tags were not read: the span carries none", Fix: "Send gateway.tags as a map (kvlistValue) of string values, an array of strings, or one of those written as a JSON string"},
	{Code: "invalid_session", Attribute: "gen_ai.conversation.id", Effect: "The session ID is not usable: the span is in no session", Fix: "Send 1 to 128 printable characters"},
	{Code: "unknown_operation", Attribute: "gen_ai.operation.name", Effect: "The operation is not one the gateway maps: the span is typed task", Fix: "Use chat, text_completion, generate_content, embeddings, execute_tool, invoke_agent, create_agent, invoke_workflow, rerank or retrieval"},
	{Code: "unsupported_dialect", Effect: "The span is typed by an attribute of a dialect the gateway does not map: it is kept as untyped with that attribute", Fix: "Add the OpenTelemetry GenAI attributes (gen_ai.operation.name) or OpenInference ones (openinference.span.kind)"},
	{Code: "attributes_dropped", Effect: "Attributes outside the gateway's allowlist were not stored; the span counts them in dropped_attributes", Fix: "Nothing to fix unless you need one: put what the gateway should keep in gen_ai.* attributes, which are kept (truncated to 256 characters)"},
	{Code: "content_not_captured", Effect: "The span carried message content and the team's capture policy has no app_spans purpose: the content was discarded", Fix: "Give the team's content capture policy the app_spans purpose to store it, encrypted"},
}

func otlpIssueOf(code string) otlpIssue {
	for _, is := range otlpIssueCatalog {
		if is.Code == code {
			return is
		}
	}
	return otlpIssue{Code: code}
}

// otlpMaxTokens bounds a token count: more is not a count.
const otlpMaxTokens = 1_000_000_000_000

// otlpMaxIssues bounds the issues one span keeps.
const otlpMaxIssues = 8

// otlpAllowedText are the string attributes kept under their own name.
var otlpAllowedText = map[string]string{"gen_ai.operation.name": "operation", "gen_ai.agent.name": "agent", "gen_ai.agent.id": "agent_id", "gen_ai.agent.description": "",
	"gen_ai.response.id": "response_id", "gen_ai.request.model": "request_model", "gen_ai.response.model": "response_model", "gen_ai.tool.type": "tool_type", "gen_ai.output.type": "output_type",
	"gen_ai.data_source.id": "data_source", "openinference.span.kind": "openinference_kind", "llm.model_name": "request_model", "embedding.model_name": "request_model", "tool.name": "", "llm.provider": "", "llm.system": ""}

// otlpAllowedNumber are the numeric request parameters kept.
var otlpAllowedNumber = map[string]string{"gen_ai.request.temperature": "temperature", "gen_ai.request.top_p": "top_p", "gen_ai.request.max_tokens": "max_tokens", "gen_ai.request.frequency_penalty": "frequency_penalty",
	"gen_ai.request.presence_penalty": "presence_penalty", "gen_ai.request.seed": "seed", "gen_ai.request.choice.count": "choice_count"}

// The token attributes, each with its alternatives in order.
var (
	otlpInputTokens      = []string{"gen_ai.usage.input_tokens", "gen_ai.usage.prompt_tokens", "llm.token_count.prompt"}
	otlpOutputTokens     = []string{"gen_ai.usage.output_tokens", "gen_ai.usage.completion_tokens", "llm.token_count.completion"}
	otlpCacheReadTokens  = []string{"gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_read_input_tokens", "llm.token_count.prompt_details.cache_read"}
	otlpCacheWriteTokens = []string{"gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_creation_input_tokens", "llm.token_count.prompt_details.cache_write"}
	otlpReasoningTokens  = []string{"gen_ai.usage.reasoning.output_tokens", "gen_ai.usage.reasoning_tokens", "llm.token_count.completion_details.reasoning"}
	otlpDeclaredCost     = []string{"gen_ai.usage.cost", "gen_ai.usage.cost.amount", "llm.cost.total"}
	otlpTokenKeys        = map[string]bool{}
)

func init() {
	for _, list := range [][]string{otlpInputTokens, otlpOutputTokens, otlpCacheReadTokens, otlpCacheWriteTokens, otlpReasoningTokens, otlpDeclaredCost, {"llm.token_count.total", "gen_ai.usage.total_tokens"}} {
		for _, k := range list {
			otlpTokenKeys[k] = true
		}
	}
}

// otlpMapped are the attributes the mapping reads into columns.
var otlpMapped = map[string]bool{"gen_ai.conversation.id": true, "session.id": true, "user.id": true, "enduser.id": true, "gen_ai.provider.name": true, "gen_ai.system": true, "gen_ai.tool.name": true,
	"gen_ai.tool.call.id": true, "error.type": true, "gateway.prompt.id": true, "gateway.prompt.version": true, "gateway.tags": true, "gen_ai.response.finish_reasons": true, "http.response.status_code": true, "http.status_code": true, "tool_call.id": true}

// mapSpan turns a kept candidate into a row: columns and allowlisted
// attributes, the issues and the content kept apart.
func (in appIngest) mapSpan(cd *appCandidate, connector bool, byKey map[[2]string]*appCandidate) (store.SpanRow, appContent) {
	sp := cd.sp
	started := time.Unix(0, int64(min(sp.start, math.MaxInt64))).UTC()
	duration := time.Duration(min(sp.end-sp.start, uint64(otlpMaxSpanDuration)))
	row := store.SpanRow{TeamID: in.team, OrganizationID: corekit.BoundText(in.organization, 256), TraceID: sp.traceID, SpanID: sp.spanID, ParentSpanID: sp.parentID, TraceSource: "caller", Origin: "app",
		Kind: store.SpanKindApp, StartedAt: started, DurationUS: duration.Microseconds(), Status: "unset", CostState: "none", KeyID: in.keyID, Principal: in.principal, CostResolved: true}
	switch sp.statusCode {
	case 1:
		row.Status = "ok"
	case 2:
		row.Status = "error"
	}
	if status := otlpStatusCode(cd); status != 0 {
		row.HTTPStatus = intPtr(status)
	}
	name := otlpSpanName(sp.name)
	if connector {
		// A connector keeps the tree whole and nothing else: no
		// attributes, no content.
		row.Subkind = appSubkindConnector
		row.Name = orName(name, "span")
		row.Attributes, _ = json.Marshal(map[string]any{"source": "otlp"})
		return row, appContent{}
	}
	row.Subkind = cd.subkind
	attrs := map[string]any{"source": "otlp", "dialect": cd.dialect}
	var issues []otlpIssue
	issue := func(code, attribute, detail string) {
		for _, is := range issues {
			if is.Code == code {
				return
			}
		}
		if len(issues) < otlpMaxIssues {
			is := otlpIssueOf(code)
			if attribute != "" {
				is.Attribute = attribute
			}
			is.Detail = corekit.BoundText(detail, 200)
			issues = append(issues, is)
		}
	}
	if cd.vendor != "" {
		attrs["dialect_type"] = corekit.BoundText(cd.vendor+"="+anyText(cd.attrs[cd.vendor]), 128)
		if cd.dialect == "other" && cd.subkind == appSubkindUntyped {
			issue("unsupported_dialect", cd.vendor, "")
		}
	}
	if op := cd.text("gen_ai.operation.name"); op != "" && genAIOperationSubkind(op) == "" {
		issue("unknown_operation", "gen_ai.operation.name", corekit.BoundText(op, 64))
	}
	// Who and where the span comes from.
	setAttr(attrs, "service", corekit.BoundText(cd.resourceText("service.name"), 128))
	setAttr(attrs, "service_version", corekit.BoundText(cd.resourceText("service.version"), 64))
	setAttr(attrs, "scope", corekit.BoundText(cd.scope.name, 128))
	setAttr(attrs, "scope_version", corekit.BoundText(cd.scope.version, 64))
	if sdk := cd.resourceText("telemetry.sdk.name"); sdk != "" {
		attrs["sdk"] = corekit.BoundText(strings.TrimSpace(sdk+" "+cd.resourceText("telemetry.sdk.language")+" "+cd.resourceText("telemetry.sdk.version")), 128)
	}
	// Model and provider: identifiers only, response model first.
	model := modelIdentifier(cd.text("gen_ai.response.model"))
	if model == "" {
		model = modelIdentifier(cd.text("gen_ai.request.model"))
	}
	if model == "" {
		model = modelIdentifier(cd.text("llm.model_name"))
	}
	if model == "" {
		model = modelIdentifier(cd.text("embedding.model_name"))
	}
	row.Model = model
	if model == "" && (cd.subkind == corekit.AppSubkindLLM || cd.subkind == appSubkindEmbedding) {
		issue("missing_model", "", "")
	}
	for _, k := range []string{"gen_ai.provider.name", "gen_ai.system", "llm.provider", "llm.system"} {
		if v := structureName(cd.text(k)); v != "" {
			row.Provider = corekit.BoundText(v, 256)
			break
		}
	}
	// Tokens: integers only; anything else is unknown and an issue.
	readTokens := func(keys []string) *int64 {
		for _, k := range keys {
			v, ok := cd.attrs[k]
			if !ok {
				continue
			}
			switch {
			case v.kind == 'i' && v.num >= 0 && v.num <= otlpMaxTokens:
				n := v.num
				return &n
			case v.kind == 'd' && v.float >= 0 && v.float == math.Trunc(v.float) && v.float <= otlpMaxTokens:
				n := int64(v.float)
				return &n
			}
			issue("invalid_tokens", k, "")
			return nil
		}
		return nil
	}
	row.InputTokens, row.OutputTokens = readTokens(otlpInputTokens), readTokens(otlpOutputTokens)
	row.CacheReadTokens, row.CacheWriteTokens, row.ReasoningTokens = readTokens(otlpCacheReadTokens), readTokens(otlpCacheWriteTokens), readTokens(otlpReasoningTokens)
	for _, k := range otlpDeclaredCost {
		if v, ok := cd.attrs[k]; ok && (v.kind == 'd' || v.kind == 'i') {
			f := v.float
			if v.kind == 'i' {
				f = float64(v.num)
			}
			if f >= 0 && f < 1e9 {
				// Declared by the application: shown, never added to a
				// total, never mixed with the ledger.
				attrs["declared_cost_usd"] = strconv.FormatFloat(f, 'f', -1, 64)
			}
			break
		}
	}
	// Session and end user: the span's own, else the nearest ancestor's in
	// the upload (an exporter sets them on the root only). Asserted by the
	// application, marked so.
	session, user := otlpInherited(cd, byKey, []string{"gen_ai.conversation.id", "session.id"}), otlpInherited(cd, byKey, []string{"user.id", "enduser.id"})
	if session == "" || user == "" {
		s2, u2 := in.storedInherited(cd, byKey)
		if session == "" {
			session = s2
		}
		if user == "" {
			user = u2
		}
	}
	if session != "" {
		if corekit.ValidEndUser(session) {
			row.SessionID, attrs["session_declared"] = session, true
		} else {
			issue("invalid_session", "gen_ai.conversation.id", "")
		}
	}
	if user != "" && corekit.ValidEndUser(user) {
		row.EndUser = user
	}
	if agent := agentNameOf(cd.text("gen_ai.agent.name")); agent != "" {
		row.AgentID = agent
	}
	if cd.subkind == corekit.AppSubkindLLM || cd.subkind == appSubkindEmbedding {
		row.LLMCall = true
	}
	// The tool a span ran is structure: in the attributes a read withholds
	// without content_structure:read, never in the span's name.
	if cd.subkind == appSubkindTool {
		tool := structureName(cd.text("gen_ai.tool.name"))
		if tool == "" {
			tool = structureName(cd.text("tool.name"))
		}
		setAttr(attrs, "tool", tool)
		call := cd.text("gen_ai.tool.call.id")
		if call == "" {
			call = cd.text("tool_call.id")
		}
		setAttr(attrs, "call_id", boundCallID(call))
	}
	if code := structureName(cd.text("error.type")); code != "" {
		row.ErrorCode = corekit.BoundText(code, 64)
	}
	if id := cd.text("gateway.prompt.id"); id != "" {
		if p := structureName(id); p != "" {
			attrs["prompt_id"], attrs["prompt_source"] = corekit.BoundText(p, 128), "declared"
			if v, ok := cd.attrs["gateway.prompt.version"]; ok {
				if n, err := strconv.Atoi(anyText(v)); err == nil && n > 0 && n <= 1000000 {
					attrs["prompt_revision"] = n
				}
			}
		}
	}
	if v, ok := cd.attrs["gen_ai.response.finish_reasons"]; ok {
		var reasons []string
		for _, x := range v.list {
			if r := structureName(x.str); r != "" && len(reasons) < 8 {
				reasons = append(reasons, r)
			}
		}
		if v.kind == 's' {
			if r := structureName(v.str); r != "" {
				reasons = append(reasons, r)
			}
		}
		if len(reasons) > 0 {
			attrs["finish_reasons"] = reasons
		}
	}
	if key, v, ok := otlpTagsAttr(cd.attrs); ok {
		tags := map[string]string{}
		if v.kind == 's' {
			// A JSON array or object written as a string.
			v = otlpTagsFromJSON(v.str)
		}
		switch v.kind {
		case 'k':
			for _, kv := range v.value() {
				if kv.value.kind == 's' && config.ValidUsageTagToken(kv.key) && len(kv.value.str) <= 128 && len(tags) < 16 {
					tags[kv.key] = kv.value.str
				}
			}
		case 'a':
			for _, x := range v.list {
				if x.kind == 's' && config.ValidUsageTagToken(x.str) && len(tags) < 16 {
					tags[x.str] = "true"
				}
			}
		default:
			issue("tags_malformed", key, "")
		}
		if len(tags) > 0 {
			row.Tags = tags
		}
	}
	for k, name := range otlpAllowedText {
		if v := cd.text(k); v != "" && name != "" {
			if _, set := attrs[name]; !set {
				attrs[name] = corekit.BoundText(v, 256)
			}
		}
	}
	for k, name := range otlpAllowedNumber {
		if v, ok := cd.attrs[k]; ok && (v.kind == 'd' || v.kind == 'i') {
			if v.kind == 'i' {
				attrs[name] = v.num
			} else {
				attrs[name] = v.float
			}
		}
	}
	if cd.subkind == appSubkindRetrieval {
		if docs := otlpDocuments(cd); len(docs) > 0 {
			attrs["documents"] = docs
		}
	}
	// What is left: other gen_ai.* attributes kept, cut to 256 characters
	// with a mark; everything else counted and named in an issue.
	extra := map[string]any{}
	var droppedKeys []string
	dropped := 0
	var content appContent
	keys := make([]string, 0, len(cd.attrs))
	for k := range cd.attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := cd.attrs[k]
		switch {
		case otlpContentKey(k):
			content.add(cd, k, v, issue)
		case otlpMapped[k] || otlpTokenKeys[k] || k == cd.vendor || otlpTagsKey(k):
		case containsKey(otlpAllowedText, k):
		case otlpAllowedNumber[k] != "":
		case strings.HasPrefix(k, "gen_ai.") && len(extra) < 16 && otlpExtraValue(k, v) != nil:
			extra[k] = otlpExtraValue(k, v)
		default:
			dropped++
			if len(droppedKeys) < 8 {
				droppedKeys = append(droppedKeys, corekit.BoundText(k, 64))
			}
		}
	}
	if len(extra) > 0 {
		attrs["extra"] = extra
	}
	if dropped > 0 {
		attrs["dropped_attributes"] = dropped
		issue("attributes_dropped", "", strings.Join(droppedKeys, ", "))
	}
	// Name: the application's span name, bounded and printable.
	row.Name = orName(name, cd.subkind)
	// A tool span's name usually carries the tool's name (execute_tool
	// <tool>), which is structure: the operation names it instead.
	if cd.subkind == appSubkindTool {
		row.Name = "execute_tool"
	}
	row.Events = otlpEvents(sp)
	row.Links = otlpLinks(sp)
	if len(content.input) > 0 || len(content.output) > 0 || content.seen {
		attrs["content"] = "not_captured"
	}
	attrs = boundAppAttributes(attrs, in.maxAttrBytes)
	if len(issues) > 0 {
		// Issues are kept whole, beside the bounded attributes.
		attrs["issues"] = issues
	}
	row.Attributes, _ = json.Marshal(attrs)
	content.seen = content.seen || len(content.input) > 0 || len(content.output) > 0
	return row, content
}

// otlpTagsAttr finds the tags of a span: gateway.tags, else another
// dialect's `<vendor>.trace.tags` or `<vendor>.tags` (one word before the
// dot), the first in name order.
func otlpTagsAttr(attrs map[string]otlpAny) (string, otlpAny, bool) {
	if v, ok := attrs["gateway.tags"]; ok {
		return "gateway.tags", v, true
	}
	keys := make([]string, 0, 2)
	for k := range attrs {
		if otlpTagsKey(k) && k != "gateway.tags" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", otlpAny{}, false
	}
	sort.Strings(keys)
	return keys[0], attrs[keys[0]], true
}

// otlpTagsKey reports an attribute that carries tags.
func otlpTagsKey(k string) bool {
	return strings.HasSuffix(k, ".trace.tags") && strings.Count(k, ".") == 2 || strings.HasSuffix(k, ".tags") && strings.Count(k, ".") == 1
}

// otlpTagsFromJSON reads tags written as a JSON array of strings or an
// object of string values; anything else is not tags.
func otlpTagsFromJSON(text string) otlpAny {
	var list []string
	if json.Unmarshal([]byte(text), &list) == nil {
		out := otlpAny{kind: 'a'}
		for _, x := range list {
			out.list = append(out.list, otlpAny{kind: 's', str: x})
		}
		return out
	}
	var m map[string]string
	if json.Unmarshal([]byte(text), &m) == nil {
		out := otlpAny{kind: 'k'}
		for k, v := range m {
			out.kvs = append(out.kvs, otlpKV{key: k, value: otlpAny{kind: 's', str: v}})
		}
		return out
	}
	return otlpAny{}
}

// otlpExtraWords mark a gen_ai.* attribute that may carry text a person or
// a model wrote (an explanation, a description, a message, a tool's name):
// never kept as an extra attribute.
var otlpExtraWords = []string{"message", "prompt", "completion", "content", "explanation", "description", "instruction", "input", "output", "argument", "result", "text", "document", "query", "tool", "reason", "name", "system"}

// otlpExtraValue is the value an unmapped gen_ai.* attribute keeps: a number
// or a boolean, or a string that is an identifier of at most 64 bytes
// (a mode, a tier, an ID), cut with a mark past 64; nil for anything else.
func otlpExtraValue(k string, v otlpAny) any {
	lower := strings.ToLower(k)
	for _, w := range otlpExtraWords {
		if strings.Contains(lower, w) {
			return nil
		}
	}
	switch v.kind {
	case 'i':
		return v.num
	case 'd':
		return v.float
	case 'b':
		return v.flag
	case 's':
		text := v.str
		cut := false
		if len(text) > 64 {
			text, cut = corekit.BoundText(text, 64), true
		}
		if structureName(text) == "" {
			return nil
		}
		if cut {
			return text + "…[truncated]"
		}
		return text
	}
	return nil
}

func containsKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func (v otlpAny) value() []otlpKV { return v.kvs }

// anyText writes a value as text: strings as they are, the rest as JSON.
func anyText(v otlpAny) string {
	switch v.kind {
	case 's', 'y':
		return v.str
	case 'b':
		return strconv.FormatBool(v.flag)
	case 'i':
		return strconv.FormatInt(v.num, 10)
	case 'd':
		return strconv.FormatFloat(v.float, 'g', -1, 64)
	case 'a':
		parts := make([]string, 0, len(v.list))
		for _, x := range v.list {
			parts = append(parts, anyText(x))
		}
		b, _ := json.Marshal(parts)
		return string(b)
	case 'k':
		m := map[string]string{}
		for _, kv := range v.kvs {
			m[kv.key] = anyText(kv.value)
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	return ""
}

// storedInherited climbs from the span's nearest ancestor that is not in
// the upload through the team's stored spans of the trace, to the first
// with a session (and end user).
func (in appIngest) storedInherited(cd *appCandidate, byKey map[[2]string]*appCandidate) (session, user string) {
	p := cd
	for depth := 0; p != nil && depth < 64; depth++ {
		next := byKey[[2]string{p.sp.traceID, p.sp.parentID}]
		if next == nil {
			break
		}
		p = next
	}
	if p == nil || p.sp.parentID == "" {
		return "", ""
	}
	known := in.ancestors[cd.sp.traceID]
	id := p.sp.parentID
	for depth := 0; id != "" && depth < 64; depth++ {
		ref, ok := known[id]
		if !ok {
			break
		}
		if session == "" {
			session = ref.session
		}
		if user == "" {
			user = ref.endUser
		}
		if session != "" && user != "" {
			break
		}
		id = ref.parent
	}
	return session, user
}

// otlpInherited reads the first of keys on the span or its nearest
// ancestor in the upload that has one.
func otlpInherited(cd *appCandidate, byKey map[[2]string]*appCandidate, keys []string) string {
	for p, depth := cd, 0; p != nil && depth < 64; depth++ {
		for _, k := range keys {
			if v := p.text(k); v != "" {
				return v
			}
		}
		if p.sp.parentID == "" {
			break
		}
		p = byKey[[2]string{p.sp.traceID, p.sp.parentID}]
	}
	return ""
}

func otlpStatusCode(cd *appCandidate) int {
	for _, k := range []string{"http.response.status_code", "http.status_code"} {
		if v, ok := cd.attrs[k]; ok && v.kind == 'i' && v.num >= 100 && v.num <= 599 {
			return int(v.num)
		}
	}
	return 0
}

// otlpSpanName keeps a printable name of at most 200 bytes.
func otlpSpanName(v string) string {
	var b strings.Builder
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteRune(c)
	}
	return strings.TrimSpace(corekit.BoundText(b.String(), 200))
}

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}

// otlpEvents keeps the span's events by name and time, at most 16; an
// exception keeps its type, never its message or stack (content).
func otlpEvents(sp *otlpIngestSpan) json.RawMessage {
	var events []spanEvent
	for _, e := range sp.events {
		if len(events) >= 16 {
			break
		}
		name := otlpSpanName(e.name)
		if name == "" {
			continue
		}
		ev := spanEvent{Name: corekit.BoundText(name, 64), Time: time.Unix(0, int64(min(e.time, math.MaxInt64))).UTC()}
		if e.time == 0 {
			ev.Time = time.Unix(0, int64(min(sp.start, math.MaxInt64))).UTC()
		}
		if name == "exception" {
			for _, kv := range e.attrs {
				if kv.key == "exception.type" && kv.value.kind == 's' {
					if t := structureName(strings.ReplaceAll(kv.value.str, " ", "")); t != "" {
						ev.Attributes = map[string]any{"type": corekit.BoundText(t, 128)}
					}
				}
			}
		}
		events = append(events, ev)
	}
	return encodeSpanEvents(events)
}

// otlpLinks keeps at most 8 links, relation caller.
func otlpLinks(sp *otlpIngestSpan) json.RawMessage {
	if len(sp.links) == 0 {
		return nil
	}
	var out []map[string]string
	for _, l := range sp.links {
		if len(out) >= 8 {
			break
		}
		if validHexID(l.traceID, 32) && validHexID(l.spanID, 16) {
			out = append(out, map[string]string{"trace_id": l.traceID, "span_id": l.spanID, "relation": "link"})
		}
	}
	if len(out) == 0 {
		return nil
	}
	b, _ := json.Marshal(out)
	return b
}

// otlpDocuments reads a retrieval span's documents by ID and score,
// never their text.
func otlpDocuments(cd *appCandidate) []map[string]any {
	type doc struct {
		id    string
		score *float64
	}
	byIndex := map[int]*doc{}
	for k, v := range cd.attrs {
		if !strings.HasPrefix(k, "retrieval.documents.") {
			continue
		}
		rest := strings.TrimPrefix(k, "retrieval.documents.")
		dot := strings.IndexByte(rest, '.')
		if dot < 0 {
			continue
		}
		i, err := strconv.Atoi(rest[:dot])
		if err != nil || i < 0 || i >= 16 {
			continue
		}
		d := byIndex[i]
		if d == nil {
			d = &doc{}
			byIndex[i] = d
		}
		switch rest[dot+1:] {
		case "document.id":
			d.id = corekit.BoundText(anyText(v), 128)
		case "document.score":
			if v.kind == 'd' || v.kind == 'i' {
				f := v.float
				if v.kind == 'i' {
					f = float64(v.num)
				}
				d.score = &f
			}
		}
	}
	idx := make([]int, 0, len(byIndex))
	for i := range byIndex {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	var out []map[string]any
	for _, i := range idx {
		d := byIndex[i]
		m := map[string]any{"index": i}
		if d.id != "" {
			m["id"] = d.id
		}
		if d.score != nil {
			m["score"] = *d.score
		}
		out = append(out, m)
	}
	return out
}

// boundAppAttributes drops what does not fit spans.max_attribute_bytes:
// the extra gen_ai.* values first, then documents, then request
// parameters, with a mark.
func boundAppAttributes(attrs map[string]any, max int) map[string]any {
	size := func() int {
		b, _ := json.Marshal(attrs)
		return len(b)
	}
	if size() <= max {
		return attrs
	}
	for _, k := range []string{"extra", "documents", "finish_reasons", "temperature", "top_p", "max_tokens", "frequency_penalty", "presence_penalty", "seed", "choice_count", "dialect_type", "response_id", "service_version", "scope_version", "sdk"} {
		if _, ok := attrs[k]; ok {
			delete(attrs, k)
			attrs["attributes_truncated"] = true
			if size() <= max {
				return attrs
			}
		}
	}
	return attrs
}

// --- content ---

func (c *appContent) add(cd *appCandidate, k string, v otlpAny, issue func(code, attribute, detail string)) {
	c.seen = true
	switch k {
	case "gen_ai.input.messages", "gen_ai.system_instructions":
		c.rawIn = keepRaw(c.rawIn, k, v)
		if msgs, ok := normalizeGenAIMessages(v); ok {
			c.input = mergeMessages(c.input, msgs)
		} else if k == "gen_ai.input.messages" {
			issue("input_malformed", k, "")
		}
	case "gen_ai.output.messages":
		c.rawOut = keepRaw(c.rawOut, k, v)
		if msgs, ok := normalizeGenAIMessages(v); ok {
			c.output = mergeMessages(c.output, msgs)
		} else {
			issue("output_malformed", k, "")
		}
	case "input.value", "gen_ai.prompt", "gen_ai.tool.call.arguments":
		if v.kind == 's' && len(c.input) == 0 {
			c.input = textMessages("user", v.str)
		}
	case "output.value", "gen_ai.completion", "gen_ai.tool.call.result":
		if v.kind == 's' && len(c.output) == 0 {
			c.output = textMessages("assistant", v.str)
		}
	}
}

// keepRaw records a message attribute as sent: a JSON string as its JSON,
// any other string or an array as JSON text.
func keepRaw(m map[string]json.RawMessage, k string, v otlpAny) map[string]json.RawMessage {
	var raw json.RawMessage
	switch v.kind {
	case 's':
		if json.Valid([]byte(v.str)) {
			raw = json.RawMessage(v.str)
		} else {
			raw, _ = json.Marshal(v.str)
		}
	case 'a':
		items := make([]json.RawMessage, 0, len(v.list))
		for _, x := range v.list {
			items = append(items, keepRaw(nil, "", x)[""])
		}
		raw, _ = json.Marshal(items)
	default:
		return m
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	m[k] = raw
	return m
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// normalizeGenAIMessages reads GenAI messages, as a JSON string or as an
// OTLP array, in the parts form ({role, parts:[{type, content}]}) or the
// chat form ({role, content}), and writes them as {"messages":[{role,
// content}]}, text joined and other parts kept as their type. A value that
// is neither is malformed.
func normalizeGenAIMessages(v otlpAny) ([]chatMessage, bool) {
	var raw []map[string]any
	switch v.kind {
	case 's':
		if json.Unmarshal([]byte(v.str), &raw) != nil {
			var one map[string]any
			if json.Unmarshal([]byte(v.str), &one) != nil || one == nil {
				return nil, false
			}
			raw = []map[string]any{one}
		}
	case 'a':
		for _, x := range v.list {
			var m map[string]any
			if x.kind != 's' || json.Unmarshal([]byte(x.str), &m) != nil {
				return nil, false
			}
			raw = append(raw, m)
		}
	default:
		return nil, false
	}
	out := make([]chatMessage, 0, len(raw))
	for _, m := range raw {
		role, _ := m["role"].(string)
		if role == "" {
			return nil, false
		}
		if text, ok := m["content"].(string); ok {
			out = append(out, chatMessage{Role: role, Content: text})
			continue
		}
		parts, _ := m["parts"].([]any)
		var texts []string
		var other []map[string]any
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			typ, _ := pm["type"].(string)
			if typ == "text" {
				if t, ok := pm["content"].(string); ok {
					texts = append(texts, t)
				}
				continue
			}
			if typ != "" {
				o := map[string]any{"type": typ}
				if name, ok := pm["name"].(string); ok {
					o["name"] = name
				}
				other = append(other, o)
			}
		}
		if len(other) == 0 {
			out = append(out, chatMessage{Role: role, Content: strings.Join(texts, "\n")})
			continue
		}
		blocks := []map[string]any{}
		for _, t := range texts {
			blocks = append(blocks, map[string]any{"type": "text", "text": t})
		}
		out = append(out, chatMessage{Role: role, Content: append(blocks, other...)})
	}
	return out, true
}

func mergeMessages(prev []byte, msgs []chatMessage) []byte {
	var doc struct {
		Messages []chatMessage `json:"messages"`
	}
	if len(prev) > 0 {
		_ = json.Unmarshal(prev, &doc)
	}
	doc.Messages = append(doc.Messages, msgs...)
	b, _ := json.Marshal(doc)
	return b
}

func textMessages(role, text string) []byte {
	b, _ := json.Marshal(map[string]any{"messages": []chatMessage{{Role: role, Content: text}}})
	return b
}

// appCapturePlan is the team's policy for the content of an upload's
// spans, decided before the spans are written.
type appCapturePlan struct {
	policy  config.ContentCapturePolicy
	key     config.ContentKey
	capture map[[2]string]bool
	cfg     *config.Config
}

// appContentRecordID names the content record of a span: derived from the
// team, trace and span, so the span can name it before it is written and a
// span is never given two.
func appContentRecordID(team, trace, span string) string {
	sum := sha256.Sum256([]byte("otlp-content\x00" + team + "\x00" + trace + "\x00" + span))
	return "cc_" + hex.EncodeToString(sum[:16])
}

// planAppSpanContent decides, for each span that carried content, whether
// the team's policy keeps it: content_capture and its views on, the
// app_spans purpose, the policy's keys, models and sample rate, and an
// encryption key. A kept span names its record and says content captured;
// the others say not_captured, with the issue when no policy allows it.
func (s *Server) planAppSpanContent(ctx context.Context, c *config.Config, k *config.Key, rows []store.SpanRow, contents map[[2]string]appContent) *appCapturePlan {
	if len(contents) == 0 {
		return nil
	}
	plan := &appCapturePlan{capture: map[[2]string]bool{}, cfg: c}
	allowed := false
	if c.Features["content_capture"] && c.Features["content_capture_evaluation"] {
		if policies, ok := s.contentPolicies(ctx, c); ok {
			plan.policy, allowed = policies[k.Team]
			allowed = allowed && plan.policy.HasPurpose(config.ContentPurposeAppSpans) && (len(plan.policy.Keys) == 0 || corekit.ContainsString(plan.policy.Keys, k.ID))
		}
	}
	if allowed {
		keys, err := config.ContentEncryptionKeys(c.Storage)
		if err != nil || len(keys) == 0 {
			allowed = false
			s.log.ErrorContext(ctx, "content_capture_failed", "reason", "encryption key unavailable", "team_id", k.Team)
		} else {
			plan.key = keys[0]
		}
	}
	for i := range rows {
		row := &rows[i]
		ref := [2]string{row.TraceID, row.SpanID}
		if _, ok := contents[ref]; !ok {
			continue
		}
		state := "not_captured"
		if allowed && (len(plan.policy.Models) == 0 || corekit.ContainsString(plan.policy.Models, row.Model)) && contentSampled(*plan.policy.SampleRate) {
			plan.capture[ref] = true
			row.CaptureID, state = appContentRecordID(k.Team, row.TraceID, row.SpanID), "captured"
		}
		var attrs map[string]any
		if json.Unmarshal(row.Attributes, &attrs) == nil {
			attrs["content"] = state
			if !allowed {
				is, _ := attrs["issues"].([]any)
				if len(is) < otlpMaxIssues {
					attrs["issues"] = append(is, otlpIssueOf("content_not_captured"))
				}
			}
			row.Attributes, _ = json.Marshal(attrs)
		}
	}
	return plan
}

// storeAppSpanContents writes the planned records of the spans that were
// stored. A record that cannot be written leaves its span naming a record
// that does not exist, which a reveal reports as not found.
func (s *Server) storeAppSpanContents(ctx context.Context, plan *appCapturePlan, k *config.Key, organization string, rows []store.SpanRow, contents map[[2]string]appContent) {
	if plan == nil {
		return
	}
	for i := range rows {
		row := &rows[i]
		ref := [2]string{row.TraceID, row.SpanID}
		if !plan.capture[ref] {
			continue
		}
		if _, err := s.storeAppSpanContent(ctx, plan.cfg, plan.key, plan.policy, k, organization, row, contents[ref]); err != nil {
			s.log.ErrorContext(ctx, "content_capture_failed", "reason", "storage", "team_id", k.Team, "error", err)
		}
	}
}

func (s *Server) storeAppSpanContent(ctx context.Context, c *config.Config, key config.ContentKey, p config.ContentCapturePolicy, k *config.Key, organization string, row *store.SpanRow, content appContent) (string, error) {
	limit := p.MaxBytes
	doc := contentPlain{Version: 1}
	rec := store.ContentCapture{ID: appContentRecordID(k.Team, row.TraceID, row.SpanID), RequestID: "otlp." + row.TraceID + "." + row.SpanID, TeamID: k.Team, KeyID: k.ID, Organization: organization, Model: orName(row.Model, "app"),
		Operation: "app_span", Status: 200, Captured: "both", OccurredAt: row.StartedAt.Truncate(time.Microsecond),
		ExpiresAt: time.Now().UTC().Add(time.Duration(p.RetentionDays) * 24 * time.Hour).Truncate(time.Microsecond), RequestView: config.ContentViewReceived, Purposes: []string{config.ContentPurposeAppSpans}}
	if p.Capture == "response" {
		content.input = nil
	}
	if p.Capture == "request" {
		content.output = nil
	}
	if len(content.input) == 0 && len(content.output) == 0 {
		return "", errors.New("the policy keeps no side this span carried")
	}
	// What a judge reads: with the evaluation purpose too, a
	// sent view of the normalized messages and the answer, masked by the
	// team's local guardrails. Only a span with both sides whole is
	// judgeable, as a gateway request is only with its sent view and its
	// answer.
	var sent []byte
	if p.HasPurpose(config.ContentPurposeEvaluation) && len(content.input) > 0 && len(content.output) > 0 &&
		len(content.input) <= limit && len(content.output) <= limit && p.Evaluation.Allows(row.Model, "app_span") &&
		evaltypes.Sampled(row.TraceID+"."+row.SpanID, "capture:"+k.Team, p.Evaluation.Rate()) {
		sent = appSentView(appSpanGuardrails(c, k, row.Model), content.input, content.output)
	}
	// The attributes as sent go beside the normalized messages when both
	// fit the policy's max_bytes; otherwise the normalized messages alone,
	// whole, rather than both cut.
	for _, side := range []struct {
		doc *[]byte
		raw map[string]json.RawMessage
	}{{&content.input, content.rawIn}, {&content.output, content.rawOut}} {
		if both := withRaw(*side.doc, side.raw); len(both) <= limit || len(*side.doc) > limit {
			*side.doc = both
		}
	}
	if len(content.input) > 0 {
		body, cut := content.input, false
		if len(body) > limit {
			body, cut = body[:limit], true
		}
		doc.Request = contentSideOf("application/json", "body", body, cut)
		rec.RequestBytes, rec.RequestTruncated = len(content.input), cut
	}
	if len(content.output) > 0 {
		body, cut := content.output, false
		if len(body) > limit {
			body, cut = body[:limit], true
		}
		doc.Response = contentSideOf("application/json", "body", body, cut)
		rec.ResponseBytes, rec.ResponseTruncated = len(content.output), cut
	}
	switch {
	case doc.Request == nil:
		rec.Captured, rec.RequestView = "response", contentViewNone
	case doc.Response == nil:
		rec.Captured = "request"
	}
	if sent != nil {
		doc.Sent = contentSideOf("application/json", "body", sent, false)
		doc.Sent.Dialect = "chat"
		rec.RequestView, rec.SentBytes = config.ContentViewBoth, len(sent)
		rec.Purposes = append(rec.Purposes, config.ContentPurposeEvaluation)
		if p.Evaluation.RetentionDays > 0 && p.Evaluation.RetentionDays < p.RetentionDays {
			until := time.Now().UTC().Add(time.Duration(p.Evaluation.RetentionDays) * 24 * time.Hour).Truncate(time.Microsecond)
			rec.EvaluationExpiresAt = &until
		}
	}
	plain, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	plain, ok := s.redactStored(ctx, c, p, plain, k.Team, rec.RequestID, true)
	if !ok {
		return "", errContentRedaction
	}
	defer clear(plain)
	rec.KeyRef = key.Ref
	if rec.WrappedKey, rec.Ciphertext, err = sealContent(key, rec, plain); err != nil {
		return "", err
	}
	ctx, cancel := s.requestStoreContext(ctx, 3*time.Second)
	defer cancel()
	if err := s.store.InsertContentCapture(ctx, rec); err != nil {
		return "", err
	}
	return rec.ID, nil
}

// withRaw adds the attributes as sent to a normalized messages document.
func withRaw(doc []byte, raw map[string]json.RawMessage) []byte {
	if len(doc) == 0 || len(raw) == 0 {
		return doc
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(doc, &m) != nil {
		return doc
	}
	m["raw"], _ = json.Marshal(raw)
	out, err := json.Marshal(m)
	if err != nil {
		return doc
	}
	return out
}

// appSpanGuardrails are the local guardrails the gateway would run for
// the team, key and model, at any stage: a judge reads an application's
// messages masked as the strictest of them would mask them. External
// guardrails only block and cannot mask; a monitor never changes text.
func appSpanGuardrails(c *config.Config, k *config.Key, model string) []config.Guardrail {
	if c == nil || !c.Features["guardrails"] {
		return nil
	}
	on, _, _ := c.ActiveGuardrails(k.Team, k.ID, model)
	var out []config.Guardrail
	for _, g := range c.Guardrails {
		if on[g.ID] && g.Provider == nil && !g.Monitor() {
			out = append(out, g)
		}
	}
	return out
}

// appSentView is the sent view of an application span: its messages and
// its answer's text, each text masked by the guardrails, as
// {"messages":[...],"answer":"..."}.
func appSentView(guards []config.Guardrail, input, output []byte) []byte {
	mask := func(text string) string {
		for _, g := range guards {
			text, _ = g.Scan(text)
		}
		return text
	}
	var in, out struct {
		Messages []chatMessage `json:"messages"`
	}
	if json.Unmarshal(input, &in) != nil || json.Unmarshal(output, &out) != nil || len(in.Messages) == 0 {
		return nil
	}
	// Every string a message carries is masked, in a block list too (a
	// text part beside an image, a tool call's arguments): only a block's
	// type is left as it is.
	var maskAll func(v any, key string) any
	maskAll = func(v any, key string) any {
		switch x := v.(type) {
		case string:
			if key == "type" {
				return x
			}
			return mask(x)
		case []any:
			for i := range x {
				x[i] = maskAll(x[i], "")
			}
		case map[string]any:
			for k := range x {
				x[k] = maskAll(x[k], k)
			}
		}
		return v
	}
	for i := range in.Messages {
		in.Messages[i].Content = maskAll(in.Messages[i].Content, "")
	}
	var answer []string
	for _, m := range out.Messages {
		switch c := m.Content.(type) {
		case string:
			if c != "" {
				answer = append(answer, c)
			}
		case []any:
			for _, block := range c {
				if b, ok := block.(map[string]any); ok && b["type"] == "text" {
					if text, ok := b["text"].(string); ok && text != "" {
						answer = append(answer, text)
					}
				}
			}
		}
	}
	if len(answer) == 0 {
		return nil
	}
	b, err := json.Marshal(map[string]any{"messages": in.Messages, "answer": mask(strings.Join(answer, "\n"))})
	if err != nil {
		return nil
	}
	return b
}

// --- cost ---

// estimateAppSpanCost values an application model span: a
// cost the application declared in US dollars (cost_source declared),
// else the gateway's price book applied to its tokens (cost_source
// price_book_estimate, also kept as estimated_cost_usd), else unknown,
// never zero. The value is the span's cost; it enters trace and session
// totals only when no gateway request span served the call
// (markServedByGateway, and store.traceDeltas for a batch).
func (s *Server) estimateAppSpanCost(c *config.Config, prices map[string]resolvedPrice, row *store.SpanRow) {
	var attrs map[string]any
	if json.Unmarshal(row.Attributes, &attrs) != nil {
		return
	}
	row.CostState, row.CostUSD = "unknown", nil
	attrs["cost_source"] = "unknown"
	in, out, ok := appSpanRates(c, prices, row.Model, row.InputTokens)
	if row.Model != "" && !ok {
		if is, _ := attrs["issues"].([]any); len(is) < otlpMaxIssues {
			attrs["issues"] = append(is, otlpIssueOf("model_not_priced"))
		}
	}
	// Every token count the price applies to must be known: a model call
	// without its output count is not priced as if it had none.
	complete := row.InputTokens != nil && (row.OutputTokens != nil || row.Subkind == appSubkindEmbedding)
	if ok && complete {
		cost := new(big.Rat).Mul(new(big.Rat).SetInt64(*row.InputTokens), in)
		if row.OutputTokens != nil {
			cost.Add(cost, new(big.Rat).Mul(new(big.Rat).SetInt64(*row.OutputTokens), out))
		}
		cost.Quo(cost, big.NewRat(1000000, 1))
		text := decimalText(cost)
		attrs["estimated_cost_usd"], attrs["cost_source"] = text, "price_book_estimate"
		row.CostState, row.CostUSD = "known", &text
	}
	if declared, ok := attrs["declared_cost_usd"].(string); ok {
		if v, good := new(big.Rat).SetString(declared); good && v.Sign() >= 0 {
			text := decimalText(v)
			attrs["cost_source"] = "declared"
			row.CostState, row.CostUSD = "known", &text
		}
	}
	attrs["cost_counted"] = "span"
	row.Attributes, _ = json.Marshal(attrs)
}

// decimalText writes an exact decimal without trailing zeros.
func decimalText(v *big.Rat) string {
	text := strings.TrimRight(strings.TrimRight(v.FloatString(12), "0"), ".")
	if text == "" {
		return "0"
	}
	return text
}

// markServedByGateway notes on an application model span that a gateway
// request span served its call: the ledger's cost is the one any total
// counts, and the span shows both values. A declared cost
// that disagrees with the ledger loses.
func markServedByGateway(row *store.SpanRow, req store.SpanRow) {
	store.MarkServed(row, req)
}

// appSpanRates finds the input and output price per million of a model:
// a gateway alias first, else a price book entry of that model ID (the
// first by provider, so the same upload always prices the same way).
func appSpanRates(c *config.Config, prices map[string]resolvedPrice, model string, inputTokens *int64) (*big.Rat, *big.Rat, bool) {
	if model == "" {
		return nil, nil, false
	}
	pick := func(item resolvedPrice) (*big.Rat, *big.Rat, bool) {
		if item.Status != "available" || item.Stale {
			return nil, nil, false
		}
		rate := store.RateSnapshot{InputPerMillion: item.InputPerMillion, OutputPerMillion: item.OutputPerMillion}
		if inputTokens == nil {
			return nil, nil, false
		}
		if catalogTextPrices(item.Source, item.textPriceEvidence(), &rate) != "" {
			return nil, nil, true
		}
		selected, reason := rate.TokenPricesForInput(*inputTokens)
		if reason != "" {
			// This rate matched, but has no price for the measured input.
			return nil, nil, true
		}
		in, ok1 := new(big.Rat).SetString(selected.Input)
		out, ok2 := new(big.Rat).SetString(selected.Output)
		if !ok1 || !ok2 || in.Sign() < 0 || out.Sign() < 0 {
			return nil, nil, false
		}
		return in, out, true
	}
	if m, _ := c.ResolveModel(model); m != nil && len(m.Targets) > 0 {
		if item, ok := prices[priceKey(m.Targets[0].Provider, m.Targets[0].Model)]; ok {
			if in, out, matched := pick(item); matched {
				return in, out, in != nil
			}
		}
	}
	keys := make([]string, 0, len(prices))
	for k, item := range prices {
		if item.ModelID == model || item.Alias == model {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if in, out, matched := pick(prices[k]); matched {
			return in, out, in != nil
		}
	}
	return nil, nil, false
}
