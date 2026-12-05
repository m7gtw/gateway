package gateway

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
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
)

// Agent transcript ingest (agent_transcript_ingest). A coding
// agent keeps a transcript of its own session, and a plugin of the client
// can upload it after each turn as OpenTelemetry spans in the GenAI
// conventions: invoke_agent for a turn, chat for a model call,
// execute_tool for a tool. POST /v1/traces accepts that upload (OTLP/HTTP,
// JSON) from a key that holds traces:write, and files the spans under the
// run named by gen_ai.conversation.id, in the key's team and organization.
// It adds what the traffic alone cannot show: turns the gateway never
// served, tools whose result never came back in a request, the subagent a
// span belongs to, and a compaction the client marks.
//
// This is a write boundary a client controls, so:
//
//   - nothing in the upload is trusted as identity: team, organization, key
//     and principal are the authenticated key's;
//   - the stored trace and span IDs are keyed digests of the uploaded ones
//     within the team, so an upload can neither name nor collide with a
//     span of another team, and an upload repeated after the next turn (a
//     plugin sends the whole session again) writes each span once;
//   - names are rebuilt from allowlisted attributes, never copied;
//   - message content (gen_ai.input.messages, gen_ai.output.messages, tool
//     arguments and results) is discarded: a run keeps no content;
//   - sizes are bounded by agent_recognition.transcript_ingest, and uploads
//     count in the key's requests-per-minute policies (rate_limits).

const agentTranscriptIngestFlag = "agent_transcript_ingest"

// Span sub-kinds of an agent run.
const (
	spanSubkindClientTool           = "client_tool"
	spanSubkindTranscriptTurn       = "transcript_turn"
	spanSubkindTranscriptCall       = "transcript_call"
	spanSubkindTranscriptTool       = "transcript_tool"
	spanSubkindTranscriptCompaction = "transcript_compaction"
)

const (
	// agentIngestMaxTraces bounds the traces of one upload: a transcript is
	// one session, a few when it carries subagents apart.
	agentIngestMaxTraces = 16
	// agentIngestMaxAge and agentIngestMaxAhead bound a span's start.
	agentIngestMaxAhead = 5 * time.Minute
	agentIngestMaxSpan  = 24 * time.Hour
)

func (s *Server) agentTranscriptRoutes(mux *http.ServeMux) {
	// One route, two ingests: application spans with otlp_ingest,
	// the transcript otherwise (ingestTraces).
	mux.HandleFunc("POST /v1/traces", s.ingestTraces)
}

// otlpValue is an OTLP AnyValue as OTLP/HTTP JSON writes it.
type otlpValue struct {
	StringValue *string         `json:"stringValue"`
	IntValue    json.RawMessage `json:"intValue"`
	BoolValue   *bool           `json:"boolValue"`
	DoubleValue *float64        `json:"doubleValue"`
}

type otlpKeyValue struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpSpan struct {
	TraceID           string          `json:"traceId"`
	SpanID            string          `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId"`
	StartTimeUnixNano json.RawMessage `json:"startTimeUnixNano"`
	EndTimeUnixNano   json.RawMessage `json:"endTimeUnixNano"`
	Attributes        []otlpKeyValue  `json:"attributes"`
	Status            struct {
		Code json.RawMessage `json:"code"`
	} `json:"status"`
}

type otlpTraces struct {
	ResourceSpans []struct {
		Resource struct {
			Attributes []otlpKeyValue `json:"attributes"`
		} `json:"resource"`
		ScopeSpans []struct {
			Spans []otlpSpan `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

// otlpNumber reads an OTLP JSON integer, written as a number or a string.
func otlpNumber(raw json.RawMessage) (int64, bool) {
	text := strings.Trim(string(raw), `"`)
	if text == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// otlpAttrs indexes the attributes the ingest reads: strings and integers
// of bounded size. Everything else, message content included, is dropped
// here and reaches nothing.
type otlpAttrs struct {
	text    map[string]string
	number  map[string]int64
	content bool
}

// agentIngestContentKeys are the attributes that carry conversation
// content; their presence is counted and their value never read.
var agentIngestContentKeys = map[string]bool{"gen_ai.input.messages": true, "gen_ai.output.messages": true, "gen_ai.system_instructions": true, "gen_ai.tool.call.arguments": true, "gen_ai.tool.call.result": true, "gen_ai.prompt": true, "gen_ai.completion": true}

// agentIngestTextKeys are the string attributes the ingest reads.
var agentIngestTextKeys = map[string]bool{"gen_ai.operation.name": true, "gen_ai.conversation.id": true, "gen_ai.agent.name": true, "gen_ai.agent.id": true, "gen_ai.request.model": true, "gen_ai.response.model": true,
	"gen_ai.tool.name": true, "gen_ai.tool.call.id": true, "service.name": true}

var agentIngestNumberKeys = map[string]bool{"gen_ai.usage.input_tokens": true, "gen_ai.usage.output_tokens": true, "gen_ai.usage.cache_read.input_tokens": true, "gen_ai.usage.cache_creation.input_tokens": true}

func readOTLPAttrs(list []otlpKeyValue) otlpAttrs {
	a := otlpAttrs{text: map[string]string{}, number: map[string]int64{}}
	for _, kv := range list {
		switch {
		case agentIngestContentKeys[kv.Key]:
			a.content = true
		case agentIngestTextKeys[kv.Key]:
			if kv.Value.StringValue != nil && len(*kv.Value.StringValue) <= 256 {
				a.text[kv.Key] = *kv.Value.StringValue
			}
		case agentIngestNumberKeys[kv.Key]:
			if n, ok := otlpNumber(kv.Value.IntValue); ok && n >= 0 {
				a.number[kv.Key] = n
			}
		}
	}
	return a
}

// modelIdentifier keeps a model name that is an identifier (letters,
// digits and _ - . : / @, at most 256 bytes, as providers write theirs);
// any other value is not a model name and is left out.
func modelIdentifier(v string) string {
	if v == "" || len(v) > 256 {
		return ""
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_-.:/@", c)) {
			return ""
		}
	}
	return v
}

// agentNameOf writes a client-given agent name as an agent name: lowercase
// letters, digits, dots, underscores and dashes, at most 64.
func agentNameOf(v string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(v) {
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-':
			b.WriteRune(c)
		case c == ' ' || c == '/':
			b.WriteByte('-')
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

func validHexID(v string, n int) bool {
	if len(v) != n {
		return false
	}
	zero := true
	for _, c := range v {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
		zero = zero && c == '0'
	}
	return !zero
}

// transcriptRun is what an upload says of one run.
type transcriptRun struct {
	runID, parentRunID string
	agent, agentType   string
	first, last        time.Time
	calls, tools       int
	turns, compactions int
	errors             int
}

// ingestAgentTranscript answers POST /v1/traces for a transcript, after
// ingestTraces authenticated the key k.
func (s *Server) ingestAgentTranscript(w http.ResponseWriter, r *http.Request, k *config.Key) {
	c := s.current(r)
	if !agentRecognitionOn(c) || !c.Features[agentTranscriptIngestFlag] || !c.Features["span_store"] {
		problem(w, 404, "feature_disabled", "Agent transcript ingest is disabled")
		return
	}
	if s.store == nil || s.spans == nil {
		s.fail(w, r, 503, "storage_unavailable", "Span storage unavailable", errNoStorage)
		return
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "A transcript belongs to a team; use a key of a team")
		return
	}
	// An upload is one request in the requests-per-minute counters of the
	// key, its team, its organization and its end user, the ones an
	// inference request of the key counts in: callerFor counts only route:
	// scopes, so the ingest asks for it by name. Before the body is read.
	if !s.enforceRPM(w, r, k) {
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		problem(w, 415, "unsupported_media_type", "Send OTLP/HTTP as JSON (Content-Type: application/json)")
		return
	}
	limit := int64(c.AgentRecognition.IngestBytes())
	var reader io.Reader = http.MaxBytesReader(w, r.Body, limit)
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(reader)
		if err != nil {
			problem(w, 400, "invalid_request", "The body is not gzip")
			return
		}
		defer zr.Close()
		// The same bound applies to what the body expands to.
		reader = io.LimitReader(zr, limit+1)
	default:
		problem(w, 415, "unsupported_media_type", "Content-Encoding must be gzip or absent")
		return
	}
	raw, err := io.ReadAll(reader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || int64(len(raw)) > limit {
		problem(w, 413, "request_too_large", "The upload is larger than agent_recognition.transcript_ingest.max_request_bytes")
		return
	}
	if err != nil {
		problem(w, 400, "invalid_request", "The body could not be read")
		return
	}
	var payload otlpTraces
	if err := json.Unmarshal(raw, &payload); err != nil {
		problem(w, 400, "invalid_request", "The body is not an OTLP/HTTP JSON trace export")
		return
	}
	total := 0
	for _, rs := range payload.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			total += len(ss.Spans)
		}
	}
	if total > c.AgentRecognition.IngestSpans() {
		problem(w, 413, "too_many_spans", "The upload carries more spans than agent_recognition.transcript_ingest.max_spans")
		return
	}
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	key, _ := s.agentRunKey()
	now := time.Now().UTC()
	oldest := now.AddDate(0, 0, -spanRetentionDays(c))
	rows, runs, rejected, content := buildTranscriptRows(payload, key, agentScope{organization: organization, team: k.Team, keyID: k.ID}, k.Principal, oldest, now.Add(agentIngestMaxAhead))
	traces := map[string]bool{}
	for _, row := range rows {
		traces[row.TraceID] = true
	}
	if len(traces) > agentIngestMaxTraces {
		problem(w, 400, "invalid_request", "One upload may carry at most "+strconv.Itoa(agentIngestMaxTraces)+" traces")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// A plugin uploads the whole session after every turn: only the spans
	// not stored yet are written, and only they count.
	fresh := rows[:0:0]
	for trace := range traces {
		stored, _, err := s.readStoredTrace(ctx, trace, []string{k.Team})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.failAs(w, r, "agent_transcript_failed", 503, "storage_unavailable", "Span storage unavailable", err)
			return
		}
		// Past what one read returns, the stored spans cannot all be told
		// from new ones: the trace takes no more.
		if stored.Truncated || len(stored.Spans) >= store.SpanTraceLimit {
			problem(w, 413, "trace_too_large", "This transcript's trace already holds the most spans one trace is read with; start a new session or upload less")
			return
		}
		have := map[string]bool{}
		for _, sp := range stored.Spans {
			have[sp.SpanID] = true
		}
		for _, row := range rows {
			if row.TraceID == trace && !have[row.SpanID] {
				have[row.SpanID] = true // also a span the upload repeats
				fresh = append(fresh, row)
			}
		}
	}
	written := 0
	if len(fresh) > 0 {
		sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].StartedAt.Before(fresh[j].StartedAt) })
		days := map[int64]time.Time{}
		for _, row := range fresh {
			t := row.StartedAt.UTC()
			d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
			days[d.Unix()] = d
		}
		var missing []time.Time
		for _, d := range days {
			missing = append(missing, d)
		}
		sink, conns := s.spans.sink, s.spans.cfg.MaxConnections
		if err := sink.EnsureSpanPartitions(ctx, missing, conns); err != nil {
			s.failAs(w, r, "agent_transcript_failed", 503, "storage_unavailable", "Span storage unavailable", err)
			return
		}
		res, err := sink.WriteSpans(ctx, fresh, c.Spans.Effective().MaxSpansPerTrace, conns)
		if err != nil {
			// Two uploads of one transcript at once: the second finds the
			// spans written under it. Nothing of it was stored; it may be
			// sent again.
			s.failAs(w, r, "agent_transcript_failed", 503, "storage_unavailable", "The transcript could not be stored; send it again", err)
			return
		}
		written = res.Written
		for _, n := range res.OverTrace {
			rejected += n
		}
		// The spans of a trace the per-trace bound left out are not
		// stored: they add no counters, and the others count. The live
		// evaluators see the stored ones, as they see every
		// batch the span writer stores.
		fresh = heldSpans(fresh, res)
		s.observeEvaluatorSpans(fresh)
	}
	// The runs the upload names, with the counters of the spans it added.
	added := map[string]*transcriptRun{}
	for _, row := range fresh {
		t := added[row.SessionID]
		if t == nil {
			t = &transcriptRun{}
			added[row.SessionID] = t
		}
		switch row.Subkind {
		case spanSubkindTranscriptCall:
			t.calls++
		case spanSubkindTranscriptTool:
			t.tools++
		case spanSubkindTranscriptTurn:
			t.turns++
		case spanSubkindTranscriptCompaction:
			t.compactions++
		}
		if row.Status == "error" {
			t.errors++
		}
	}
	for _, run := range runs {
		o := store.AgentRunObservation{TeamID: k.Team, OrganizationID: organization, RunID: run.runID, KeyID: k.ID, Principal: k.Principal, Agent: run.agent, AgentType: run.agentType,
			RunBasis: store.AgentRunBasisTranscript, ParentRunID: run.parentRunID, At: run.first, Until: run.last, Transcript: true}
		if run.parentRunID != "" {
			o.ParentBasis = store.AgentRunBasisTranscript
		}
		if t := added[run.runID]; t != nil {
			o.ModelCalls, o.ToolSteps, o.Turns, o.Compactions, o.Errors = t.calls, t.tools, t.turns, t.compactions, t.errors
		}
		if err := s.store.RecordAgentRun(ctx, o); err != nil {
			s.failAs(w, r, "agent_transcript_failed", 503, "storage_unavailable", "The transcript's runs could not be recorded; send it again", err)
			return
		}
	}
	s.log.InfoContext(r.Context(), "agent_transcript_ingested", "request_id", requestIDOf(r), "key_id", k.ID, "team_id", k.Team, "spans", total, "written", written, "rejected", rejected, "runs", len(runs), "content_discarded", content)
	// OTLP's own answer: empty on full success, partialSuccess otherwise.
	w.Header().Set("Content-Type", "application/json")
	if rejected == 0 {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"partialSuccess": map[string]any{"rejectedSpans": strconv.Itoa(rejected),
		"errorMessage": "Spans without gen_ai.conversation.id, with an operation other than invoke_agent, chat, execute_tool or compaction, with unusable IDs or times, or past the per-trace bound were not stored"}})
}

// buildTranscriptRows turns an upload into span rows and the runs it names.
// Identity comes from scope and principal, never from the upload. rejected
// counts the spans left out; content the spans whose message content was
// discarded.
func buildTranscriptRows(payload otlpTraces, key []byte, scope agentScope, principal string, oldest, newest time.Time) (rows []store.SpanRow, runs []*transcriptRun, rejected, content int) {
	byRun := map[string]*transcriptRun{}
	type pending struct {
		row    store.SpanRow
		parent string // the uploaded parent span ID
		upload string // the uploaded trace and span ID
	}
	var kept []pending
	// The run of each uploaded span, so a child's parent run is the run of
	// its parent span.
	runOf := map[string]string{}
	for _, rs := range payload.ResourceSpans {
		resource := readOTLPAttrs(rs.Resource.Attributes)
		clientName := agentNameOf(resource.text["gen_ai.agent.name"])
		if clientName == "" {
			clientName = agentNameOf(resource.text["service.name"])
		}
		for _, ss := range rs.ScopeSpans {
			for _, sp := range ss.Spans {
				a := readOTLPAttrs(sp.Attributes)
				if a.content {
					content++
				}
				traceID, spanID, parentID := strings.ToLower(sp.TraceID), strings.ToLower(sp.SpanID), strings.ToLower(sp.ParentSpanID)
				conversation := a.text["gen_ai.conversation.id"]
				start, okStart := otlpNumber(sp.StartTimeUnixNano)
				end, okEnd := otlpNumber(sp.EndTimeUnixNano)
				var subkind string
				switch a.text["gen_ai.operation.name"] {
				case "invoke_agent":
					subkind = spanSubkindTranscriptTurn
				case "chat":
					subkind = spanSubkindTranscriptCall
				case "execute_tool":
					subkind = spanSubkindTranscriptTool
				case "compaction":
					subkind = spanSubkindTranscriptCompaction
				}
				started := time.Unix(0, start).UTC()
				if subkind == "" || !corekit.ValidEndUser(conversation) || !validHexID(traceID, 32) || !validHexID(spanID, 16) || parentID != "" && !validHexID(parentID, 16) ||
					!okStart || !okEnd || end < start || started.Before(oldest) || started.After(newest) {
					rejected++
					continue
				}
				duration := time.Duration(end - start)
				if duration > agentIngestMaxSpan {
					duration = agentIngestMaxSpan
				}
				// The run: the conversation, or, for an agent the upload
				// names apart from it, that agent's own run under it (the
				// same ID the traffic gives a subagent).
				runID, parentRun := conversation, ""
				agentID := a.text["gen_ai.agent.id"]
				if agentID != "" && agentID != conversation && corekit.ValidEndUser(conversation+"."+agentID) {
					runID, parentRun = conversation+"."+agentID, conversation
				}
				run := byRun[runID]
				if run == nil {
					run = &transcriptRun{runID: runID, parentRunID: parentRun, first: started, last: started.Add(duration)}
					byRun[runID] = run
					runs = append(runs, run)
				}
				if started.Before(run.first) {
					run.first = started
				}
				if e := started.Add(duration); e.After(run.last) {
					run.last = e
				}
				name := agentNameOf(a.text["gen_ai.agent.name"])
				if parentRun != "" {
					if run.agentType == "" {
						run.agentType = name
					}
					if run.agent == "" {
						run.agent = clientName
					}
				} else if run.agent == "" {
					run.agent = name
					if run.agent == "" {
						run.agent = clientName
					}
				}
				row := store.SpanRow{TeamID: scope.team, OrganizationID: corekit.BoundText(scope.organization, 256), TraceSource: "caller", Origin: "app", Kind: store.SpanKindApp, Subkind: subkind,
					// Stored IDs are digests within the team: the upload names
					// no stored span, its own included.
					TraceID: agentDigest(key, "transcript-trace", scope.organization, scope.team, traceID)[:32], SpanID: agentDigest(key, "transcript-span", scope.organization, scope.team, traceID, spanID)[:16],
					StartedAt: started, DurationUS: duration.Microseconds(), Status: "ok", CostState: "none", KeyID: scope.keyID, Principal: principal, SessionID: runID, AgentID: name, CostResolved: true}
				if code, ok := otlpNumber(sp.Status.Code); ok && code == 2 {
					row.Status = "error"
				}
				attrs := map[string]any{"source": "transcript"}
				setAttr(attrs, "agent", name)
				switch subkind {
				case spanSubkindTranscriptTurn:
					row.Name = "invoke_agent"
					if name != "" {
						row.Name = corekit.BoundText("invoke_agent "+name, 200)
					}
				case spanSubkindTranscriptCall:
					model := a.text["gen_ai.request.model"]
					if model == "" {
						model = a.text["gen_ai.response.model"]
					}
					// An identifier only: the model lands in a column, a span
					// name and a facet, none of which may carry free text.
					model = modelIdentifier(model)
					row.Model, row.Name = model, "chat"
					if model != "" {
						row.Name = corekit.BoundText("chat "+model, 200)
					}
					if n, ok := a.number["gen_ai.usage.input_tokens"]; ok {
						row.InputTokens = &n
					}
					if n, ok := a.number["gen_ai.usage.output_tokens"]; ok {
						row.OutputTokens = &n
					}
					if n, ok := a.number["gen_ai.usage.cache_read.input_tokens"]; ok {
						row.CacheReadTokens = &n
					}
					if n, ok := a.number["gen_ai.usage.cache_creation.input_tokens"]; ok {
						row.CacheWriteTokens = &n
					}
				case spanSubkindTranscriptTool:
					// The tool's name is structure: in the attributes a read
					// redacts, never in the span's name.
					tool := structureName(a.text["gen_ai.tool.name"])
					row.Name = "transcript tool"
					setAttr(attrs, "tool", tool)
					setAttr(attrs, "call_id", boundCallID(a.text["gen_ai.tool.call.id"]))
				case spanSubkindTranscriptCompaction:
					row.Name = "compaction"
				}
				if a.content {
					attrs["content"] = "discarded"
				}
				row.Attributes, _ = json.Marshal(attrs)
				upload := traceID + "/" + spanID
				runOf[upload] = runID
				p := ""
				if parentID != "" {
					p = traceID + "/" + parentID
				}
				kept = append(kept, pending{row: row, parent: p, upload: upload})
			}
		}
	}
	for _, p := range kept {
		row := p.row
		if p.parent != "" {
			// Only a parent the upload itself carries is a parent: a span
			// ID the client names is never looked up among stored spans.
			if parentRun, ok := runOf[p.parent]; ok {
				parts := strings.SplitN(p.parent, "/", 2)
				row.ParentSpanID = agentDigest(key, "transcript-span", scope.organization, scope.team, parts[0], parts[1])[:16]
				if run := byRun[row.SessionID]; run != nil && run.parentRunID != "" && parentRun != row.SessionID {
					run.parentRunID = parentRun
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, runs, rejected, content
}
