package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// OTLP ingest of application spans and the public trace,
// evaluation and evaluator API, on both span engines, with two
// organizations: one tree with the gateway's spans, the key scopes, the
// organization rule on every read and write, the bounds, content under the
// app_spans purpose, and the evaluation result retention.

func TestOTLPIngestPostgres(t *testing.T)           { runOTLPIngest(t, false) }
func TestOTLPIngestPostgresClickHouse(t *testing.T) { runOTLPIngest(t, true) }

const (
	otlpIngestA = "gw_otlp_ingest_acme_key_long_enough"
	otlpReaderA = "gw_otlp_reader_acme_key_long_enough"
	otlpCIA     = "gw_otlp_cicd_acme_key_long_enough_x"
	otlpIngestB = "gw_otlp_ingest_globex_key_long_enough"
	otlpReaderB = "gw_otlp_reader_globex_key_long_enough"
)

func otlpKey(id, team, token string, scopes ...string) config.Key {
	h := sha256.Sum256([]byte(token))
	return config.Key{ID: id, Principal: id, Kind: "service_account", Team: team, SHA256: hex.EncodeToString(h[:]), AllowedModels: []string{"public"}, Scopes: scopes}
}

func (l *ladderLab) keyCall(token, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

type publicTraceRead struct {
	Spans []struct {
		store.SpanRow
		Evaluations []publicEvaluation `json:"evaluations"`
	} `json:"spans"`
	AppTotals   *appTotals         `json:"app_totals"`
	Evaluations []publicEvaluation `json:"evaluations"`
}

func (l *ladderLab) publicTrace(token, trace, fields string) (int, publicTraceRead) {
	l.t.Helper()
	path := "/v1/traces/" + trace
	if fields != "" {
		path += "?fields=" + fields
	}
	got := l.keyCall(token, "GET", path, "", nil)
	var v publicTraceRead
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v
}

func runOTLPIngest(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, otlpKey("ingest-a", l.acmeTeam, otlpIngestA, "traces:write"), otlpKey("reader-a", l.acmeTeam, otlpReaderA, "traces:read", "evaluations:read", "evaluators:read"),
			otlpKey("ci-a", l.acmeTeam, otlpCIA, "evaluators:write", "scores:write"), otlpKey("ingest-b", l.globTeam, otlpIngestB, "traces:write"), otlpKey("reader-b", l.globTeam, otlpReaderB, "traces:read", "evaluations:read"))
		c.Features["usage_tags"], c.Features[corekit.TraceQueryFlag], c.Features["usage_valuation"] = true, true, true
	})
	start := uint64(time.Now().Add(-time.Minute).UnixNano())
	upload := otlpProtobuf("shop", agentSpans(start))

	// --- 0. Flags off: the transcript route answers as before, the reads 404. ---
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/x-protobuf", upload); got.Code != 404 {
		t.Fatal("ingest with the flags off", got.Code, got.Body.String())
	}
	if got := l.keyCall(otlpReaderA, "GET", "/v1/traces", "", nil); got.Code != 404 {
		t.Fatal("public read with the flag off", got.Code, got.Body.String())
	}
	// The flag before the key, as the other flagged public routes answer:
	// an unauthenticated caller reads the same 404.
	for _, path := range []string{"/v1/traces", "/v1/evaluations", "/v1/evaluators"} {
		if got := l.keyCall("gw_not_a_key_at_all_but_long_enough", "GET", path, "", nil); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("unauthenticated read with the flag off", path, got.Code, got.Body.String())
		}
	}
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{otlpIngestFlag, publicTraceAPIFlag, evaltypes.EvaluatorsFlag, "evaluation_tracing", resultRetentionFlag, "metadata_retention"} {
			c.Features[f] = true
		}
	})
	if got := l.keyCall("gw_not_a_key_at_all_but_long_enough", "GET", "/v1/traces", "", nil); got.Code != 401 {
		t.Fatal("unauthenticated read", got.Code)
	}

	// --- 1. The application calls the gateway under its chat span, then exports. ---
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"where is my order"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("traceparent", "00-"+testTrace+"-"+testChat+"-01")
	r.Header.Set("X-Request-Id", "otlp-chat-1")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("gateway call", w.Code, w.Body.String())
	}
	l.waitFor("the gateway's spans", func() bool {
		code, v := l.publicTraceNoWait(otlpReaderA, testTrace)
		return code == 200 && len(v.Spans) >= 2
	})
	// Sent twice at once (an exporter's retry racing its first attempt):
	// the per-trace lock makes the second see the first, so it is stored
	// once.
	uploads := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range uploads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			uploads[i] = l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/x-protobuf", upload)
		}()
	}
	wg.Wait()
	for _, got := range uploads {
		if got.Code != 200 || got.Body.Len() != 0 || got.Header().Get("Content-Type") != "application/x-protobuf" {
			t.Fatal("protobuf ingest", got.Code, got.Body.String())
		}
	}
	got := uploads[0]
	code, tr := l.publicTrace(otlpReaderA, testTrace, "")
	if code != 200 {
		t.Fatal("public trace", code)
	}
	app, request := 0, ""
	for _, sp := range tr.Spans {
		if sp.Kind == store.SpanKindApp {
			app++
			if sp.Subkind == appSubkindTool && strings.Contains(string(sp.Attributes), "lookup_order") {
				t.Fatal("a key read a tool name (structure)")
			}
		}
		if sp.Kind == store.SpanKindRequest {
			request = sp.ParentSpanID
		}
	}
	if app != 3 || request != testChat {
		t.Fatalf("one tree: %d app spans, the gateway request under %q", app, request)
	}
	if tr.AppTotals == nil || tr.AppTotals.ServedByGateway != 1 || tr.AppTotals.ModelSpans != 0 {
		t.Fatalf("the gateway's call counted once: %+v", tr.AppTotals)
	}
	// fields=core: no attributes.
	if _, core := l.publicTrace(otlpReaderA, testTrace, "core"); len(core.Spans) == 0 || len(core.Spans[0].Attributes) != 0 || core.Spans[0].CostState != "" && core.Spans[0].CostState != "none" {
		t.Fatal("fields=core", core.Spans[0].Attributes, core.Spans[0].CostState)
	}

	// --- 2. Scopes: an ingest key cannot read, a reader cannot ingest. ---
	for _, path := range []string{"/v1/traces", "/v1/traces/" + testTrace, "/v1/evaluations", "/v1/evaluators"} {
		if got := l.keyCall(otlpIngestA, "GET", path, "", nil); got.Code != 403 {
			t.Fatal("an ingest key read", path, got.Code)
		}
	}
	if got := l.keyCall(otlpReaderA, "POST", "/v1/traces", "application/x-protobuf", upload); got.Code != 403 {
		t.Fatal("a reader ingested", got.Code)
	}

	// --- 3. Another organization's key names the same trace: stored as its own. ---
	other := otlpProtobuf("rival", []testSpan{{trace: testTrace, span: "00f067aa0ba902c1", parent: testChat, name: "chat", start: start + 7e8, end: start + 8e8, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "chat"), pbStrAttr("gen_ai.request.model", "m")}}})
	if got := l.keyCall(otlpIngestB, "POST", "/v1/traces", "application/x-protobuf", other); got.Code != 200 {
		t.Fatal("globex ingest", got.Code, got.Body.String())
	}
	_, tr = l.publicTrace(otlpReaderA, testTrace, "")
	for _, sp := range tr.Spans {
		if sp.SpanID == "00f067aa0ba902c1" {
			t.Fatal("Acme reads Globex's span in its trace")
		}
	}
	code, trB := l.publicTrace(otlpReaderB, testTrace, "")
	if code != 200 || len(trB.Spans) != 1 || trB.Spans[0].SpanID != "00f067aa0ba902c1" {
		t.Fatal("Globex reads only its span", code, len(trB.Spans))
	}
	var stored int
	if !analyticsStore {
		stored = l.count(`SELECT count(*) FROM gateway_spans WHERE trace_id=$1 AND kind='app' AND team_id=$2`, testTrace, l.acmeTeam)
		if stored != 3 {
			t.Fatal("stored once each", stored)
		}
		if n := l.count(`SELECT count(*) FROM gateway_spans WHERE trace_id=$1 AND kind='app' AND team_id=$2 AND organization_id=$3`, testTrace, l.globTeam, l.globex); n != 1 {
			t.Fatal("globex span recorded under globex", n)
		}
	}

	// --- 4. JSON, gzip, a malformed span: partial success and issues. ---
	body := `{"resourceSpans":[{"resource":{"attributes":[` + strKV("service.name", "shop") + `]},"scopeSpans":[{"spans":[` +
		tjSpan("00000000000000a1", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "gpt-4o-mini")+","+strKV("gen_ai.usage.input_tokens", "12")+","+strKV("gen_ai.input.messages", "{not json")) + "," +
		`{"traceId":"` + testTrace + `","spanId":"bad","startTimeUnixNano":"1","endTimeUnixNano":"2"}` + `]}]}]}`
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write([]byte(body))
	_ = zw.Close()
	rq := httptest.NewRequest("POST", "/v1/traces", &zipped)
	rq.Header.Set("Authorization", "Bearer "+otlpIngestA)
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Content-Encoding", "gzip")
	w = httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, rq)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"rejectedSpans":"1"`) || !strings.Contains(w.Body.String(), "invalid_id") {
		t.Fatal("partial success", w.Code, w.Body.String())
	}
	_, tr = l.publicTrace(otlpReaderA, testTrace, "")
	found := false
	for _, sp := range tr.Spans {
		if sp.SpanID == "00000000000000a1" {
			found = true
			if !strings.Contains(string(sp.Attributes), `"invalid_tokens"`) || !strings.Contains(string(sp.Attributes), `"input_malformed"`) || sp.InputTokens != nil {
				t.Fatal("issues", string(sp.Attributes))
			}
		}
	}
	if !found {
		t.Fatal("the good span of a partial upload was not stored")
	}
	// The query language finds it by issue, the spans scope pages.
	from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	list := l.keyCall(otlpReaderA, "GET", "/v1/traces?scope=spans&from="+from+"&q=issue:invalid_tokens", "", nil)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "00000000000000a1") || strings.Contains(list.Body.String(), testRoot) {
		t.Fatal("issue filter", list.Code, list.Body.String())
	}
	page := l.keyCall(otlpReaderA, "GET", "/v1/traces?scope=spans&limit=2&from="+from+"&q=span.kind:app", "", nil)
	var pg struct {
		Data []store.SpanRow `json:"data"`
		More bool            `json:"has_more"`
		Next string          `json:"next_cursor"`
	}
	_ = json.Unmarshal(page.Body.Bytes(), &pg)
	if page.Code != 200 || len(pg.Data) != 2 || !pg.More || pg.Next == "" {
		t.Fatal("cursor page", page.Code, page.Body.String())
	}
	if page = l.keyCall(otlpReaderA, "GET", "/v1/traces?scope=spans&limit=2&from="+from+"&q=span.kind:app&cursor="+pg.Next, "", nil); page.Code != 200 || strings.Contains(page.Body.String(), pg.Data[0].SpanID) {
		t.Fatal("next page", page.Code, page.Body.String())
	}
	if b := l.keyCall(otlpReaderB, "GET", "/v1/traces?scope=spans&from="+from+"&q=span.kind:app", "", nil).Body.String(); strings.Contains(b, testRoot) {
		t.Fatal("Globex lists Acme's spans")
	}

	// --- 5. Bounds: nothing of a refused upload is stored. ---
	big := make([]testSpan, 0, 3)
	for i := 0; i < 3; i++ {
		big = append(big, testSpan{trace: "11111111111111111111111111111111", span: "000000000000000" + string(rune('1'+i)), name: "chat", start: start, end: start + 1, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "chat")}})
	}
	editLiveConfig(l.s, func(c *config.Config) { c.OTLPIngest.MaxSpansPerRequest = 2 })
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/x-protobuf", otlpProtobuf("shop", big)); got.Code != 413 || !strings.Contains(got.Body.String(), "too_many_spans") {
		t.Fatal("too many spans", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.OTLPIngest.MaxSpansPerRequest = 0; c.OTLPIngest.MaxRequestBytes = 1024 })
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[],"pad":"`+strings.Repeat("x", 2000)+`"}`)); got.Code != 413 {
		t.Fatal("too large", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.OTLPIngest.MaxRequestBytes = 0 })
	if code, _ := l.publicTrace(otlpReaderA, "11111111111111111111111111111111", ""); code != 404 {
		t.Fatal("a refused upload stored spans", code)
	}
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "text/plain", []byte("x")); got.Code != 415 {
		t.Fatal("media type", got.Code)
	}

	// --- 6. Results: written by a key, read by the team only. ---
	score := `{"name":"helpfulness","data_type":"numeric","value":0.9,"trace_id":"` + testTrace + `","span_id":"` + testChat + `","metric_type":"score","source":"api"}`
	if got := l.keyCall(otlpCIA, "POST", "/v1/scores", "application/json", []byte(score)); got.Code != 201 && got.Code != 200 {
		t.Fatal("score", got.Code, got.Body.String())
	}
	ev := l.keyCall(otlpReaderA, "GET", "/v1/evaluations?q=trace_id:"+testTrace, "", nil)
	if ev.Code != 200 || !strings.Contains(ev.Body.String(), `"helpfulness"`) || strings.Contains(ev.Body.String(), "created_by") {
		t.Fatal("evaluations", ev.Code, ev.Body.String())
	}
	if ev := l.keyCall(otlpReaderB, "GET", "/v1/evaluations?q=trace_id:"+testTrace, "", nil); ev.Code != 200 || strings.Contains(ev.Body.String(), "helpfulness") {
		t.Fatal("Globex reads Acme's result", ev.Code, ev.Body.String())
	}
	_, tr = l.publicTrace(otlpReaderA, testTrace, "core,evaluations")
	attached := false
	for _, sp := range tr.Spans {
		if sp.SpanID == testChat && len(sp.Evaluations) == 1 && sp.Evaluations[0].Name == "helpfulness" {
			attached = true
		}
	}
	if !attached {
		t.Fatal("fields=evaluations did not attach the result to its span")
	}

	// --- 7. Evaluators as code: a draft version, published by the API, audited. ---
	def := `{"rule":{"type":"contains","value":"order"},"output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request"}`
	got = l.keyCall(otlpCIA, "PUT", "/v1/evaluators/has-order", "application/json", []byte(def))
	if got.Code != 201 {
		t.Fatal("create", got.Code, got.Body.String())
	}
	if got = l.keyCall(otlpCIA, "PUT", "/v1/evaluators/has-order", "application/json", []byte(strings.Replace(def, `"order"`, `"orders"`, 1))); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("new version", got.Code, got.Body.String())
	}
	if got = l.keyCall(otlpCIA, "POST", "/v1/evaluators/has-order/publish", "application/json", nil); got.Code != 200 || !strings.Contains(got.Body.String(), `"published_version":2`) {
		t.Fatal("publish", got.Code, got.Body.String())
	}
	if got = l.keyCall(otlpReaderA, "GET", "/v1/evaluators/has-order", "", nil); got.Code != 200 || !strings.Contains(got.Body.String(), `"filter":"span.kind:request"`) || !strings.Contains(got.Body.String(), `"updated_by":"key:ci-a"`) {
		t.Fatal("read back", got.Code, got.Body.String())
	}
	if got = l.keyCall(otlpReaderA, "PUT", "/v1/evaluators/has-order", "application/json", []byte(def)); got.Code != 403 {
		t.Fatal("a reader wrote an evaluator", got.Code)
	}
	if got = l.keyCall(otlpReaderB, "GET", "/v1/evaluators/has-order", "", nil); got.Code != 403 && got.Code != 404 {
		t.Fatal("Globex read Acme's evaluator", got.Code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_evaluator_events WHERE actor='key:ci-a'`); n < 2 {
		t.Fatal("evaluator writes not audited with the key", n)
	}

	// --- 7b. Counted once whatever the arrival order: the
	// app's model span first then the gateway's request under it, directly
	// or through the agent's HTTP call, or the request first. ---
	checkCountedOnce(t, l, testToken, otlpIngestA)

	// --- 8. Content: discarded without app_spans, stored with it. ---
	msg := tjSpan("00000000000000b1", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "gpt-4o-mini")+","+strKV("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"secret question"}]}]`))
	contentBody := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[` + msg + `]}]}]}`)
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/json", contentBody); got.Code != 200 {
		t.Fatal("content upload", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE operation='app_span'`); n != 0 {
		t.Fatal("content stored without app_spans", n)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.ContentCapture.Policies = append(c.ContentCapture.Policies, config.ContentCapturePolicy{Team: l.acmeTeam, Purposes: []string{config.ContentPurposeAppSpans}})
	})
	l.s.contentCache.invalidate()
	msg2 := strings.Replace(msg, "00000000000000b1", "00000000000000b2", 1)
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+msg2+`]}]}]}`)); got.Code != 200 {
		t.Fatal("content upload 2", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE operation='app_span' AND team_id=$1 AND request_id=$2`, l.acmeTeam, "otlp."+testTrace+".00000000000000b2"); n != 1 {
		t.Fatal("content not stored under app_spans", n)
	}
	// A policy kept only for application spans captures no inference
	// request of the team.
	r2 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"private question"}]}`))
	r2.Header.Set("Authorization", "Bearer "+testToken)
	r2.Header.Set("Content-Type", "application/json")
	r2.Header.Set("X-Request-Id", "otlp-chat-2")
	w2 := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w2, r2)
	if w2.Code != 200 {
		t.Fatal("chat", w2.Code)
	}
	time.Sleep(300 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='otlp-chat-2'`); n != 0 {
		t.Fatal("an app_spans-only policy captured an inference request", n)
	}

	// --- 8b. Judges read application content only under the evaluation
	// purpose, from the sent view, masked. ---
	// What a judge of a team would read of a span is what the evaluator
	// test pane's dry run shows a content reader: the same read, with no
	// judge call.
	editLiveConfig(l.s, evaluatorsLive)
	judgeReads := func(team, span string) (status, reason, input, output string) {
		t.Helper()
		got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators/draft/test", `{"mode":"manual","dry_run":true,"evaluator":{"team_id":"`+team+`","name":"reads","judge_model":"public","prompt":"{{input}} {{output}}","output":{"data_type":"boolean"},"scope":"span"},"target":{"trace_id":"`+testTrace+`","span_id":"`+span+`"}}`)
		var out struct {
			Rows []struct {
				Status       string            `json:"status"`
				StatusReason string            `json:"status_reason"`
				Variables    map[string]string `json:"variables"`
			} `json:"rows"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil || len(out.Rows) != 1 {
			t.Fatal("evaluator test", got.Code, got.Body.String())
		}
		row := out.Rows[0]
		return row.Status, row.StatusReason, row.Variables["input"], row.Variables["output"]
	}
	if status, reason, input, _ := judgeReads(l.acmeTeam, "00000000000000b2"); status != "skipped" || reason != "content_not_captured" || input != "" {
		t.Fatal("a judge read content kept for app_spans alone", status, reason, input)
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["guardrails"] = true
		c.Guardrails = append(c.Guardrails, config.Guardrail{ID: "mask-mail", Name: "mask mail", Mode: "mask", Detectors: []string{"email"}})
		for i := range c.ContentCapture.Policies {
			if c.ContentCapture.Policies[i].Team == l.acmeTeam {
				c.ContentCapture.Policies[i].Purposes = []string{config.ContentPurposeAppSpans, config.ContentPurposeEvaluation}
			}
		}
	})
	l.s.contentCache.invalidate()
	judged := tjSpan("00000000000000b3", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "gpt-4o-mini")+","+
		strKV("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"mail ana@example.com about it"}]}]`)+","+
		strKV("gen_ai.output.messages", `[{"role":"assistant","parts":[{"type":"text","content":"I wrote to ana@example.com"}]}]`))
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+judged+`]}]}]}`)); got.Code != 200 {
		t.Fatal("judged upload", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id=$1 AND 'evaluation'=ANY(purposes) AND request_view='both'`, "otlp."+testTrace+".00000000000000b3"); n != 1 {
		t.Fatal("the record is not judgeable", n)
	}
	status, reason, in, out := judgeReads(l.acmeTeam, "00000000000000b3")
	if status != "ok" || reason != "" {
		t.Fatal("a judge could not read the span", status, reason)
	}
	if !strings.Contains(in, "[REDACTED:email]") || strings.Contains(in, "ana@example.com") || out != "I wrote to [REDACTED:email]" {
		t.Fatal("the judge's view is not the masked sent view", in, out)
	}
	// Another team's judge never reads it.
	if status, _, in, out := judgeReads(l.globTeam, "00000000000000b3"); status == "ok" || in != "" || out != "" {
		t.Fatal("another team's judge read the span", status, in, out)
	}

	// --- 8c. Stored-content redaction covers application spans,
	// and the judge reads the markers. ---
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["stored_content_redaction"] = true
		for i := range c.ContentCapture.Policies {
			if c.ContentCapture.Policies[i].Team == l.acmeTeam {
				c.ContentCapture.Policies[i].Redaction = config.ContentRedaction{Level: config.ContentRedactionEssential}
			}
		}
	})
	l.s.contentCache.invalidate()
	redactedSpan := tjSpan("00000000000000b4", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "gpt-4o-mini")+","+
		strKV("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"my CPF is 529.982.247-25"}]}]`)+","+
		strKV("gen_ai.output.messages", `[{"role":"assistant","parts":[{"type":"text","content":"saved 52998224725"}]}]`))
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+redactedSpan+`]}]}]}`)); got.Code != 200 {
		t.Fatal("redacted upload", got.Code, got.Body.String())
	}
	status, reason, in, out = judgeReads(l.acmeTeam, "00000000000000b4")
	if status != "ok" || reason != "" {
		t.Fatal("a judge could not read the redacted span", status, reason)
	}
	if strings.Contains(in, "529.982.247-25") || !strings.Contains(in, "[BR_CPF_1]") || out != "saved [BR_CPF_1]" {
		t.Fatal("application span content stored in clear", in, out)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["stored_content_redaction"] = false })
	l.s.contentCache.invalidate()

	// --- 9. Result retention: old results go, annotations stay. ---
	if !analyticsStore {
		old := time.Now().AddDate(0, 0, -40)
		// An old API result, an old annotation, and an old API result on the
		// annotated request (kept with the annotation).
		for _, row := range [][]string{{"r-old-api", "api", "y"}, {"r-old-human", "annotation", "x"}, {"r-old-annotated", "api", "x"}, {"r-old-human-v2", "human", "z"}} {
			if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,created_by,created_at) VALUES($1,$2,'q','numeric',1,$3,'request',$5,'t',$4)`, row[0], l.acmeTeam, row[1], old, row[2]); err != nil {
				t.Fatal(err)
			}
		}
		// Two old finished runs: one holding only an automated item result,
		// one whose item result a person annotated (kept with its run, and
		// never picked again).
		for _, run := range []string{"run_old_plain", "run_old_annotated"} {
			if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_eval_datasets(id,team_id,name) VALUES($1,$2,$1) ON CONFLICT DO NOTHING`, "ds_"+run, l.acmeTeam); err != nil {
				t.Fatal(err)
			}
			if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,created_by,created_at) VALUES($1,$2,$1,$3,$4,'m','[]','completed','t',$4)`, run, l.acmeTeam, "ds_"+run, old); err != nil {
				t.Fatal(err)
			}
			if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,run_id,created_by,created_at) VALUES($1,$2,'q','numeric',1,'eval','run_item',$3,$4,'t',$5)`, "r-"+run, l.acmeTeam, run+"/i1", run, old); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_eval_scores(id,team_id,name,data_type,value,source,target_type,target_id,run_id,created_by,created_at) VALUES('r-human-run',$1,'q','numeric',1,'annotation','run_item','run_old_annotated/i1','run_old_annotated','t',$2)`, l.acmeTeam, old); err != nil {
			t.Fatal(err)
		}
		run, err := l.db.RunResultRetention(ctx, 30, 100, "otlp")
		if err != nil || run.DeletedResults != 2 || run.DeletedRuns != 1 {
			t.Fatal("retention", run, err)
		}
		if n := l.count(`SELECT count(*) FROM gateway_eval_runs WHERE id IN ('run_old_plain','run_old_annotated')`); n != 1 {
			t.Fatal("runs after retention", n)
		}
		if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE run_id='run_old_annotated'`); n != 2 {
			t.Fatal("the annotated run's results", n)
		}
		// Two teams may hold the same retained trace and span.
		for _, team := range []string{l.acmeTeam, l.globTeam} {
			if _, err := l.sql.Exec(ctx, `INSERT INTO gateway_spans_retained(copy_id,team_id,trace_id,span_id,trace_source,kind,name,origin,started_at,duration_us,status,cost_state) VALUES(1,$1,$2,'00f067aa0ba902b7','caller','app','x','app',$3,1,'ok','none')`, team, testTrace, old); err != nil {
				t.Fatal("retained span of", team, err)
			}
		}
		if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE id IN ('r-old-api','r-old-human','r-old-annotated','r-old-human-v2')`); n != 3 {
			t.Fatal("the annotation was purged or the old result kept", n)
		}
		if n := l.count(`SELECT count(*) FROM gateway_eval_scores WHERE name='helpfulness'`); n != 1 {
			t.Fatal("a recent result was purged", n)
		}
	}

	// --- 10. Settings: the override applies from the next upload, audited. ---
	set := l.asAdmin("GET", "/api/v1/admin/otlp-ingest/settings", "")
	var view struct {
		Version int64 `json:"version"`
	}
	_ = json.Unmarshal(set.Body.Bytes(), &view)
	if set.Code != 200 || !strings.Contains(set.Body.String(), `"missing_model"`) {
		t.Fatal("settings", set.Code, set.Body.String())
	}
	put := l.asAdmin("PUT", "/api/v1/admin/otlp-ingest/settings", `{"version":`+tItoa(view.Version)+`,"otlp_ingest":{"max_request_bytes":4194304,"max_spans_per_request":1,"max_traces_per_request":64,"max_concurrent_uploads":8,"keep":"genai"}}`)
	if put.Code != 204 {
		t.Fatal("put settings", put.Code, put.Body.String())
	}
	if got := l.keyCall(otlpIngestA, "POST", "/v1/traces", "application/x-protobuf", otlpProtobuf("shop", big[:2])); got.Code != 413 {
		t.Fatal("the override did not apply", got.Code)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='otlp_ingest.set'`); n != 1 {
		t.Fatal("settings not audited", n)
	}
}

// publicTraceNoWait is publicTrace for a wait loop: no fatal on a 404.
func (l *ladderLab) publicTraceNoWait(token, trace string) (int, publicTraceRead) {
	got := l.keyCall(token, "GET", "/v1/traces/"+trace, "", nil)
	var v publicTraceRead
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v
}

// checkCountedOnce: a trace's summary counts an application model call the
// gateway served once, at the ledger's cost, in either arrival order and
// through a connector.
func checkCountedOnce(t *testing.T, l *ladderLab, chatToken, ingestToken string) {
	t.Helper()
	now := time.Now().Add(-30 * time.Second).UnixNano()
	span := func(trace, id, parent, name string, kind int, attrs ...string) string {
		p := ""
		if parent != "" {
			p = `"parentSpanId":"` + parent + `",`
		}
		return `{"traceId":"` + trace + `","spanId":"` + id + `",` + p + `"name":"` + name + `","kind":` + strconv.Itoa(kind) + `,"startTimeUnixNano":"` + strconv.FormatInt(now, 10) + `","endTimeUnixNano":"` + strconv.FormatInt(now+2e9, 10) + `","attributes":[` + strings.Join(attrs, ",") + `]}`
	}
	chat := []string{strKV("gen_ai.operation.name", "chat"), strKV("gen_ai.request.model", "gpt-4o-mini"), intKV("gen_ai.usage.input_tokens", 100), intKV("gen_ai.usage.output_tokens", 20), `{"key":"gen_ai.usage.cost","value":{"doubleValue":0.5}}`}
	upload := func(spans ...string) {
		t.Helper()
		if got := l.keyCall(ingestToken, "POST", "/v1/traces", "application/json", []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+strings.Join(spans, ",")+`]}]}]}`)); got.Code != 200 {
			t.Fatal("upload", got.Code, got.Body.String())
		}
	}
	call := func(trace, parent, id string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"where is my order"}]}`))
		r.Header.Set("Authorization", "Bearer "+chatToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("traceparent", "00-"+trace+"-"+parent+"-03")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal("gateway call", w.Code, w.Body.String())
		}
	}
	type view struct {
		Summary struct {
			LLMCalls int     `json:"llm_calls"`
			CostUSD  *string `json:"cost_usd"`
			Requests int     `json:"requests"`
		} `json:"summary"`
		Spans []struct {
			SpanID     string          `json:"span_id"`
			Kind       string          `json:"kind"`
			Subkind    string          `json:"subkind"`
			CostState  string          `json:"cost_state"`
			CostUSD    *string         `json:"cost_usd"`
			Attributes json.RawMessage `json:"attributes"`
		} `json:"spans"`
	}
	read := func(trace string, ready func(view) bool) view {
		t.Helper()
		var v view
		l.waitFor("trace "+trace, func() bool {
			got := l.asAdmin("GET", "/api/v1/admin/traces/"+trace, "")
			v = view{}
			return got.Code == 200 && json.Unmarshal(got.Body.Bytes(), &v) == nil && ready(v)
		})
		return v
	}
	hasRequest := func(v view) bool { return v.Summary.Requests >= 1 }
	once := func(name, trace, app string) {
		t.Helper()
		v := read(trace, func(v view) bool {
			apps := 0
			for _, sp := range v.Spans {
				if sp.Kind == store.SpanKindApp && sp.Subkind == corekit.AppSubkindLLM {
					apps++
				}
			}
			return hasRequest(v) && apps == 1
		})
		var ledger *string
		for _, sp := range v.Spans {
			if sp.Kind == store.SpanKindRequest {
				ledger = sp.CostUSD
			}
			if sp.SpanID == app && (sp.CostState != "none" || !strings.Contains(string(sp.Attributes), `"cost_counted":"ledger"`)) {
				t.Fatalf("%s: the served app span is not marked: %s %s", name, sp.CostState, sp.Attributes)
			}
		}
		// The lab's model has no price: the ledger's cost is then none,
		// and the summary holds no part of the app's declared 0.5.
		want := "0"
		if ledger != nil {
			want = *ledger
		}
		costOK := v.Summary.CostUSD == nil && ledger == nil || v.Summary.CostUSD != nil && sameDecimal(*v.Summary.CostUSD, want)
		if v.Summary.LLMCalls != 1 || !costOK {
			got := "nil"
			if v.Summary.CostUSD != nil {
				got = *v.Summary.CostUSD
			}
			t.Fatalf("%s: counted %d calls at %s, the ledger %v", name, v.Summary.LLMCalls, got, ledger)
		}
	}
	// The app's span first, the gateway's request under it after.
	ta, ra, ca := "1a000000000000000000000000000001", "1a00000000000001", "1a00000000000002"
	upload(span(ta, ra, "", "agent.run", 1, strKV("gen_ai.operation.name", "invoke_agent")), span(ta, ca, ra, "chat", 3, chat...))
	read(ta, func(v view) bool { return v.Summary.LLMCalls == 1 })
	call(ta, ca, "counted-once-a")
	once("app first", ta, ca)
	// The same through the agent's HTTP call (a connector).
	tb, rb, cb, hb := "1b000000000000000000000000000001", "1b00000000000001", "1b00000000000002", "1b00000000000003"
	upload(span(tb, rb, "", "agent.run", 1, strKV("gen_ai.operation.name", "invoke_agent")), span(tb, cb, rb, "chat", 1, chat...), span(tb, hb, cb, "POST", 3, strKV("http.request.method", "POST")))
	read(tb, func(v view) bool { return v.Summary.LLMCalls == 1 })
	call(tb, hb, "counted-once-b")
	once("through a connector", tb, cb)
	// The gateway's request first, the app's span after.
	tc, rc, cc := "1c000000000000000000000000000001", "1c00000000000001", "1c00000000000002"
	call(tc, cc, "counted-once-c")
	read(tc, hasRequest)
	upload(span(tc, rc, "", "agent.run", 1, strKV("gen_ai.operation.name", "invoke_agent")), span(tc, cc, rc, "chat", 3, chat...))
	once("request first", tc, cc)
	// A second request under the same span does not take the call out twice.
	call(ta, ca, "counted-once-a2")
	v := read(ta, func(v view) bool { return v.Summary.Requests >= 2 })
	if v.Summary.LLMCalls != 2 {
		t.Fatalf("a second served request took the call out again: %d calls", v.Summary.LLMCalls)
	}
}

// A key publishes under the console's rule for an evaluator in use: a
// version a judge guardrail could not run (here a score with no pass
// criteria) is refused while an enabled guardrail runs the evaluator, and
// published once none does. A version the guardrail can run is published
// either way.
func TestPublicPublishOfAGuardingEvaluatorPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Keys = append(c.Keys, otlpKey("ci-a", l.acmeTeam, otlpCIA, "evaluators:write"))
		for _, f := range []string{publicTraceAPIFlag, corekit.TraceQueryFlag, evaltypes.EvaluatorsFlag, "evaluation_tracing", evaltypes.JudgeGuardrailsFlag} {
			c.Features[f] = true
		}
	})
	runnable := `{"judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}},"scope":"span","filter":"span.kind:request"}`
	unrunnable := strings.Replace(runnable, `{"data_type":"boolean","pass":{"op":"eq","value":1}}`, `{"data_type":"numeric","min":0,"max":1}`, 1)
	var ev struct {
		ID string `json:"id"`
	}
	if got := l.keyCall(otlpCIA, "PUT", "/v1/evaluators/polite", "application/json", []byte(runnable)); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil || ev.ID == "" {
		t.Fatal("create", got.Code, got.Body.String())
	}
	guarding := func(on bool) {
		editLiveConfig(l.s, func(c *config.Config) {
			c.Guardrails = []config.Guardrail{{ID: "polite-answers", Name: "Polite answers", Mode: "block", Disabled: !on, Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: ev.ID}}}
		})
	}
	guarding(true)
	if got := l.keyCall(otlpCIA, "POST", "/v1/evaluators/polite/publish", "application/json", nil); got.Code != 200 || !strings.Contains(got.Body.String(), `"published_version":1`) {
		t.Fatal("publishing a version the guardrail can run", got.Code, got.Body.String())
	}
	if got := l.keyCall(otlpCIA, "PUT", "/v1/evaluators/polite", "application/json", []byte(unrunnable)); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) {
		t.Fatal("a draft without pass criteria", got.Code, got.Body.String())
	}
	if got := l.keyCall(otlpCIA, "POST", "/v1/evaluators/polite/publish", "application/json", nil); got.Code != 409 || !strings.Contains(got.Body.String(), "evaluator_in_use") || !strings.Contains(got.Body.String(), "polite-answers") {
		t.Fatal("publishing a version the guardrail cannot run", got.Code, got.Body.String())
	}
	if got := l.keyCall(otlpCIA, "GET", "/v1/evaluators/polite", "", nil); got.Code != 200 || !strings.Contains(got.Body.String(), `"published_version":1`) {
		t.Fatal("the refused publish changed the published version", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT published_version FROM gateway_eval_evaluators WHERE id=$1`, ev.ID); n != 1 {
		t.Fatal("stored published version after the refusal", n)
	}
	guarding(false)
	if got := l.keyCall(otlpCIA, "POST", "/v1/evaluators/polite/publish", "application/json", nil); got.Code != 200 || !strings.Contains(got.Body.String(), `"published_version":2`) {
		t.Fatal("publishing it once no enabled guardrail runs the evaluator", got.Code, got.Body.String())
	}
}
