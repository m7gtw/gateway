package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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

// viewsUpstream answers chat completions (buffered, or streamed when the
// request asks), Responses creates, and judge calls (response_format set)
// with a passing verdict. It records what the provider and the judge were
// sent, so a test can prove a masked secret reached neither.
type viewsUpstream struct {
	mu     sync.Mutex
	judged []string
	sent   []string
}

const (
	viewsSecret       = "ana.secret@example.com"
	viewsAnswer       = "The capital is Lisbon"
	viewsStreamAnswer = "Streamed: Lisbon it is"
	viewsRespAnswer   = "Responses say Lisbon"
)

func (u *viewsUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in struct {
			Stream         bool            `json:"stream"`
			ResponseFormat json.RawMessage `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		u.mu.Lock()
		if len(in.ResponseFormat) > 0 {
			u.judged = append(u.judged, string(raw))
		} else {
			u.sent = append(u.sent, string(raw))
		}
		u.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/responses") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_views","object":"response","created_at":1,"status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + viewsRespAnswer + `","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`))
			return
		}
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, part := range []string{"Streamed: ", "Lisbon it is"} {
				_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"` + part + `"}}]}` + "\n\n"))
			}
			_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		content := viewsAnswer
		if len(in.ResponseFormat) > 0 {
			content = `{"explanation":"looks right","score":1}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (u *viewsUpstream) all(judged bool) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if judged {
		return strings.Join(u.judged, "\n")
	}
	return strings.Join(u.sent, "\n")
}

// viewsLab is the two-organization lab with content capture, live
// evaluation, evaluation results, the span store and an input guardrail
// that masks e-mail addresses.
type viewsLab struct {
	*tenantLab
	up *viewsUpstream
}

func newViewsLab(t *testing.T, analyticsStore, views bool) *viewsLab {
	t.Helper()
	up := &viewsUpstream{}
	l := &viewsLab{tenantLab: newTenantLab(t, up.serve(t)), up: up}
	t.Setenv("TEST_VIEWS_PROVIDER_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_VIEWS_CONTENT_KEY", strings.Repeat("5c", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_VIEWS_PROVIDER_KEY"
		c.Storage.ContentEncryptionKeyEnv = "TEST_VIEWS_CONTENT_KEY"
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		for _, f := range []string{"evals", "eval_capture", "durable_usage", evaltypes.EvaluationResultsFlag, "span_store", "request_journey", "content_capture", "guardrails", "openai_responses", "session_tracking"} {
			c.Features[f] = true
		}
		c.Features["content_capture_evaluation"] = views
		evaluatorsLive(c)
		c.Guardrails = []config.Guardrail{{ID: "pii-in", Name: "PII in", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"input"}}}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}},
			config.Model{ID: "resp", Capabilities: []string{"responses"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}})
		addTestTextPrices(c, "a", "judge-model")
		for i := range c.Keys {
			c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "resp")
		}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		var ev store.EvalEvaluator
		if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"helpful","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
			t.Fatal("evaluator", got.Code, got.Body.String())
		}
		// The team's answered requests: a refused one is not judged.
		goLive(t, l.s, l.db, ev.ID, "span.kind:request status:ok", 1)
	}
	startEvaluatorQueue(t, l.s)
	return l
}

func (l *viewsLab) policy(team, body string) *httptest.ResponseRecorder {
	return l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, body)
}

// record reads and decrypts the newest content record of a team's request.
func (l *viewsLab) record(team, requestID string) (store.ContentCapture, contentPlain) {
	l.t.Helper()
	var id string
	if err := l.sql.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE team_id=$1 AND request_id=$2 ORDER BY occurred_at DESC LIMIT 1`, team, requestID).Scan(&id); err != nil {
		l.t.Fatal("record of", requestID, err)
	}
	rec, err := l.db.RevealContentCapture(store.WithAuditActor(context.Background(), "test"), store.ContentCaptureFilter{All: true, ID: id}, "test", func(string) string { return "test" })
	if err != nil {
		l.t.Fatal(err)
	}
	keys, err := config.ContentEncryptionKeys(l.s.config.Load().Storage)
	if err != nil {
		l.t.Fatal(err)
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		l.t.Fatal("open", requestID, err)
	}
	var doc contentPlain
	if err := json.Unmarshal(plain, &doc); err != nil {
		l.t.Fatal(err)
	}
	return rec, doc
}

func (l *viewsLab) waitRecord(team, requestID string) {
	l.t.Helper()
	l.waitFor("the content record of "+requestID, func() bool {
		return l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1 AND request_id=$2`, team, requestID) > 0
	})
}

func (l *viewsLab) waitJob(team, requestID string) {
	l.t.Helper()
	l.waitFor("the judge job of "+requestID, func() bool {
		return requestJobs(l.t, l.sql, team, requestID) == 1
	})
}

// judge runs the pending job of a team's request on the worker's own path
// and returns the result it left.
func (l *viewsLab) judge(team, requestID string) store.EvalScore {
	l.t.Helper()
	ctx := l.t.Context()
	// A team whose policy keeps no evaluation copy has no capture to wait
	// for: its run reports content_not_captured.
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := l.db.GetCapture(ctx, team, requestID, false, []string{team}); err == nil {
			break
		}
	}
	if jobs := runRequestJobs(l.t, l.s, l.db, l.sql, team, requestID); jobs != 1 {
		l.t.Fatal("claim", requestID, jobs)
	}
	results := listPage(l.t, l.s, l.admin, "request_id="+requestID+"&team_id="+team+"&include_invalid=true").Data
	if len(results) != 1 {
		l.t.Fatal("result of", requestID, len(results))
	}
	return results[0].EvalScore
}

func (l *viewsLab) captureState(team, requestID string) (string, string) {
	l.t.Helper()
	var traceID, spanID string
	l.waitFor("the spans of "+requestID, func() bool {
		var err error
		traceID, spanID, _, err = evalsHost(l.s).TraceOfRequest(l.t.Context(), requestID, []string{team})
		return err == nil
	})
	got := adminGet(l.s, "/api/v1/admin/traces/"+traceID+"/spans/"+spanID, l.admin)
	var v struct {
		CaptureState string `json:"capture_state"`
		Span         struct {
			CaptureID string `json:"capture_id"`
		} `json:"span"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil {
		l.t.Fatal("span of", requestID, got.Code, got.Body.String())
	}
	return v.CaptureState, v.Span.CaptureID
}

func TestContentCaptureEvaluationPostgres(t *testing.T) { runContentCaptureEvaluation(t, false) }
func TestContentCaptureEvaluationPostgresClickHouse(t *testing.T) {
	runContentCaptureEvaluation(t, true)
}

// On both span engines, with two organizations. Acme keeps its
// requests for audit and evaluation, Globex for audit alone. A judge reads
// the sent view (after the masking guardrail) and the answer, of a buffered
// chat, a streamed chat and a Responses call; the secret the guardrail
// masked stays in the received view and reaches neither the provider nor
// the judge. Globex's rule reports content_not_captured, and neither
// organization reads the other's captures, even under the same request ID.
func runContentCaptureEvaluation(t *testing.T, analyticsStore bool) {
	l := newViewsLab(t, analyticsStore, true)
	// A policy that could not serve what it promises is refused.
	for name, body := range map[string]string{
		"evaluation without the answer":    `{"capture":"request","purposes":["audit","evaluation"]}`,
		"evaluation without the sent view": `{"capture":"both","request_view":"received","purposes":["evaluation"]}`,
		"unknown purpose":                  `{"purposes":["training"]}`,
		"unknown view":                     `{"request_view":"masked"}`,
		"unknown operation":                `{"operations":["embeddings"]}`,
		"repeated operation":               `{"operations":["chat","chat"]}`,
	} {
		if got := l.policy(l.acmeTeam, body); got.Code != 400 {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	if got := l.policy(l.acmeTeam, `{"capture":"both","purposes":["audit","evaluation"]}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"request_view":"both"`) {
		t.Fatal("acme policy", got.Code, got.Body.String())
	}
	if got := l.policy(l.globTeam, `{"capture":"both"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"request_view":"received"`) || !strings.Contains(got.Body.String(), `"purposes":["audit"]`) {
		t.Fatal("globex policy", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/content-capture", l.admin); got.Code != 200 || !strings.Contains(got.Body.String(), `"views":true`) || !strings.Contains(got.Body.String(), `"live_evaluation":true`) {
		t.Fatal("content capture page", got.Code, got.Body.String())
	}

	// 1. A buffered chat whose question carries a secret the guardrail masks.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "shared-1", `{"model":"public","messages":[{"role":"user","content":"Capital of Portugal? Reply to `+viewsSecret+`"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.acmeTeam, "shared-1")
	rec, doc := l.record(l.acmeTeam, "shared-1")
	if rec.RequestView != "both" || strings.Join(rec.Purposes, ",") != "audit,evaluation" || rec.SentBytes == 0 || !rec.ForEvaluation() {
		t.Fatalf("record %+v", rec)
	}
	if doc.Request == nil || !strings.Contains(doc.Request.Body, viewsSecret) {
		t.Fatal("the received view must hold what the client sent")
	}
	if doc.Sent == nil || doc.Sent.SameAsReceived || doc.Sent.Dialect != "chat" || strings.Contains(doc.Sent.Body, viewsSecret) || !strings.Contains(doc.Sent.Body, "Capital of Portugal") {
		t.Fatalf("sent view %+v", doc.Sent)
	}
	if res := l.judge(l.acmeTeam, "shared-1"); res.Status != "ok" || res.Assessment != "pass" {
		t.Fatalf("judged %+v", res)
	}
	if judged := l.up.all(true); strings.Contains(judged, viewsSecret) || !strings.Contains(judged, "Capital of Portugal") || !strings.Contains(judged, viewsAnswer) {
		t.Fatal("the judge must read the sent view and the answer, never the secret:", judged)
	}
	if strings.Contains(l.up.all(false), viewsSecret) {
		t.Fatal("the provider received the masked secret")
	}

	// 2. A streamed chat no guardrail changed: the sent view is the body the
	// input stage let through all the same (a judge always reads the same
	// shape), the answer is the stream's text, and it is judged.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "stream-1", `{"model":"public","stream":true,"messages":[{"role":"user","content":"Stream the capital of Portugal"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), "Lisbon it is") {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.acmeTeam, "stream-1")
	rec, doc = l.record(l.acmeTeam, "stream-1")
	if !rec.Stream || doc.Sent == nil || doc.Sent.SameAsReceived || doc.Sent.Dialect != "chat" || !strings.Contains(doc.Sent.Body, "Stream the capital of Portugal") || doc.Response == nil || doc.Response.Format != "stream_text" || doc.Response.Body != viewsStreamAnswer {
		t.Fatalf("stream record %+v sent %+v response %+v", rec, doc.Sent, doc.Response)
	}
	if res := l.judge(l.acmeTeam, "stream-1"); res.Status != "ok" {
		t.Fatalf("streamed chat judged %+v", res)
	}
	if judged := l.up.all(true); !strings.Contains(judged, "Stream the capital of Portugal") || !strings.Contains(judged, viewsStreamAnswer) {
		t.Fatal("the judge must read the streamed answer:", judged)
	}

	// 3. A Responses call with a secret in its input.
	if got := l.send(testToken, "POST", "/v1/responses", "resp-1", `{"model":"resp","instructions":"Be brief","input":"Where is Lisbon? Mail `+viewsSecret+`"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.acmeTeam, "resp-1")
	rec, doc = l.record(l.acmeTeam, "resp-1")
	if rec.Operation != "responses" || doc.Sent == nil || strings.Contains(doc.Sent.Body, viewsSecret) || !strings.Contains(doc.Request.Body, viewsSecret) {
		t.Fatalf("responses record %+v sent %+v", rec, doc.Sent)
	}
	if res := l.judge(l.acmeTeam, "resp-1"); res.Status != "ok" {
		t.Fatalf("responses judged %+v", res)
	}
	if judged := l.up.all(true); strings.Contains(judged, viewsSecret) || !strings.Contains(judged, "Where is Lisbon?") || !strings.Contains(judged, "Be brief") {
		t.Fatal("the judge of a Responses call reads its sent view:", judged)
	}

	// 4. Globex keeps the same request ID for audit alone: its rule says so
	// and no judge runs.
	before := len(l.up.judged)
	if got := l.send(globexToken, "POST", "/v1/chat/completions", "shared-1", `{"model":"public","messages":[{"role":"user","content":"Globex private question"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.globTeam, "shared-1")
	rec, doc = l.record(l.globTeam, "shared-1")
	if rec.RequestView != "received" || rec.ForEvaluation() || doc.Sent != nil || doc.Request == nil {
		t.Fatalf("globex record %+v", rec)
	}
	if res := l.judge(l.globTeam, "shared-1"); res.Status != "skipped" || res.StatusReason != "content_not_captured" {
		t.Fatalf("an audit-only capture must be skipped: %+v", res)
	}
	if len(l.up.judged) != before || strings.Contains(l.up.all(true), "Globex private question") {
		t.Fatal("no judge may read a capture kept for audit alone")
	}

	// 4b. A request the input guardrail stage refuses has no sent view: its
	// record is kept for audit and is not an evaluation record.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Guardrails = append(c.Guardrails, config.Guardrail{ID: "no-ticket", Name: "No ticket", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "ticket", Regex: `TCK-\d{6}`}}, Stages: []string{"input"}})
	})
	if got := l.send(testToken, "POST", "/v1/chat/completions", "refused-1", `{"model":"public","messages":[{"role":"user","content":"About TCK-123456, reply to `+viewsSecret+`"}]}`); got.Code != 400 {
		t.Fatal("the blocking guardrail", got.Code, got.Body.String())
	}
	l.waitRecord(l.acmeTeam, "refused-1")
	rec, doc = l.record(l.acmeTeam, "refused-1")
	if rec.RequestView != "received" || rec.ForEvaluation() || strings.Join(rec.Purposes, ",") != "audit" || doc.Sent != nil || doc.Request == nil || rec.Status != 400 {
		t.Fatalf("refused request record %+v", rec)
	}
	if state, _ := l.captureState(l.acmeTeam, "refused-1"); state != "audit_only" {
		t.Fatal("a refused request is not captured for evaluation:", state)
	}
	if l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE request_id='refused-1'`) != 0 {
		t.Fatal("a refused request is not queued for a judge")
	}

	// 5. Organization isolation of the evaluation reads, under one request ID.
	var list struct {
		Data []store.Capture `json:"data"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil || len(list.Data) != 3 {
		t.Fatal("acme captures", got.Code, got.Body.String())
	}
	for _, c := range list.Data {
		if c.TeamID != l.acmeTeam || c.Store != store.CaptureStoreContent || c.CaptureID == "" {
			t.Fatalf("acme lists %+v", c)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures", l.globexUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil || len(list.Data) != 0 {
		t.Fatal("globex has no capture kept for evaluation", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/shared-1", l.globexUser); got.Code != 404 {
		t.Fatal("globex must not read a capture through evaluation", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/shared-1?team="+l.acmeTeam, l.globexUser); got.Code != 404 && got.Code != 403 {
		t.Fatal("globex must not read acme's capture", got.Code, got.Body.String())
	}
	audited := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:sent%'`)
	got := adminGet(l.s, "/api/v1/admin/evals/captures/shared-1", l.acmeUser)
	if got.Code != 200 || strings.Contains(got.Body.String(), viewsSecret) || strings.Contains(got.Body.String(), "Globex private question") || !strings.Contains(got.Body.String(), "Capital of Portugal") || !strings.Contains(got.Body.String(), viewsAnswer) {
		t.Fatal("acme reads the sent view of its own capture", got.Code, got.Body.String())
	}
	if l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:sent%'`) != audited+1 {
		t.Fatal("a person's read of a content record through evaluation is audited")
	}

	// 5b. The other evaluation surfaces read the same records: a backfill
	// finds each captured request once, and a dataset built from captures
	// gets the sent view, with the read audited.
	var ev store.EvalEvaluator
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"second","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
		t.Fatal("evaluator", got.Code, got.Body.String())
	}
	goLive(t, l.s, l.db, ev.ID, "span.kind:request capture:evaluation", 1)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+ev.ID+"/backfill", `{"since":"`+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+`","dry_run":true}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"matched":3`) {
		t.Fatal("backfill over the captured requests", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/evaluators/"+ev.ID+"/status", `{"status":"paused"}`); got.Code != 200 {
		t.Fatal("pause", got.Code, got.Body.String())
	}
	l.s.refreshLiveEvaluators(t.Context())
	var dataset store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"from captures"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &dataset) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	audited = l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:sent%'`)
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/from-captures", `{"request_ids":["shared-1","resp-1"]}`); got.Code != 200 || strings.Contains(got.Body.String(), viewsSecret) || strings.Contains(got.Body.String(), "Globex private question") || !strings.Contains(got.Body.String(), "Capital of Portugal") || !strings.Contains(got.Body.String(), "Where is Lisbon?") {
		t.Fatal("a dataset from captures holds the sent view", got.Code, got.Body.String())
	}
	if l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:sent%'`) != audited+2 {
		t.Fatal("each record copied into a dataset is an audited read")
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/from-captures", `{"request_ids":["shared-1"]}`); got.Code == 200 {
		t.Fatal("globex must not import into acme's dataset", got.Code, got.Body.String())
	}

	// 5c. A review queue item and a session transcript show a reviewer the
	// sent view only, each read audited; the other organization cannot
	// queue a request it keeps for audit alone, nor read this session.
	for _, id := range []string{"turn-1", "turn-2"} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"Session question `+id+`, write to `+viewsSecret+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		r.Header.Set("X-Gateway-Session-Id", "sess-views")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
		l.waitJob(l.acmeTeam, id)
	}
	l.waitFor("the session's usage rows", func() bool {
		return l.count(`SELECT count(DISTINCT request_id) FROM gateway_usage_events WHERE team=$1 AND session_id='sess-views'`, l.acmeTeam) == 2
	})
	next := func(cookie, csrf, team string, target string) (int, string) {
		t.Helper()
		if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team+`","name":"quality-`+corekit.RandomHex(3)+`","data_type":"numeric"}`); got.Code != 201 {
			t.Fatal("score config", got.Code, got.Body.String())
		} else {
			var sc store.EvalScoreConfig
			_ = json.Unmarshal(got.Body.Bytes(), &sc)
			var q store.AnnotationQueue
			if got := l.do(cookie, csrf, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team+`","name":"review `+corekit.RandomHex(3)+`","score_names":["`+sc.Name+`"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &q) != nil {
				t.Fatal("queue", got.Code, got.Body.String())
			}
			if got := l.do(cookie, csrf, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/items", `{"targets":[`+target+`]}`); got.Code != 200 {
				return got.Code, got.Body.String()
			}
			got := l.do(cookie, csrf, "POST", "/api/v1/admin/evals/queues/"+q.ID+"/next", `{}`)
			return got.Code, got.Body.String()
		}
		return 0, ""
	}
	sentReads := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE '%view:sent%'`)
	}
	audited = sentReads()
	if code, body := next(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `{"type":"request","id":"shared-1"}`); code != 200 || strings.Contains(body, viewsSecret) || strings.Contains(body, "Globex private question") || !strings.Contains(body, "Capital of Portugal") || !strings.Contains(body, viewsAnswer) {
		t.Fatal("a review queue item shows the sent view", code, body)
	}
	if sentReads() != audited+1 {
		t.Fatal("showing a queue item is one audited read", sentReads()-audited)
	}
	audited = sentReads()
	if code, body := next(l.acmeUser, l.acmeUserCSRF, l.acmeTeam, `{"type":"session","id":"sess-views"}`); code != 200 || strings.Contains(body, viewsSecret) || !strings.Contains(body, "Session question turn-1") || !strings.Contains(body, "Session question turn-2") || strings.Index(body, "turn-1") > strings.Index(body, "turn-2") {
		t.Fatal("a session transcript shows the sent view of each turn, in order", code, body)
	}
	if sentReads() != audited+2 {
		t.Fatal("each turn shown is an audited read", sentReads()-audited)
	}
	audited = sentReads()
	if code, body := next(l.globexUser, l.globexUserCSRF, l.globTeam, `{"type":"request","id":"shared-1"}`); code != 400 || strings.Contains(body, "Capital of Portugal") {
		t.Fatal("a request kept for audit alone cannot be queued for review", code, body)
	}
	if code, body := next(l.globexUser, l.globexUserCSRF, l.globTeam, `{"type":"session","id":"sess-views"}`); code != 400 || strings.Contains(body, "Session question") {
		t.Fatal("another organization's session cannot be queued", code, body)
	}
	if sentReads() != audited {
		t.Fatal("a refused target is not a read")
	}

	// 6. The request span says what was kept, on the engine in use.
	if state, id := l.captureState(l.acmeTeam, "stream-1"); state != "evaluation" || !strings.HasPrefix(id, "cc_") {
		t.Fatal("acme span capture state", state, id)
	}
	if state, _ := l.captureState(l.globTeam, "shared-1"); state != "audit_only" {
		t.Fatal("globex span capture state", state)
	}

	// 7. The evaluation capture policy API is a read-only view.
	var policies struct {
		Data []store.CapturePolicy `json:"data"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/capture-policies", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &policies) != nil || len(policies.Data) != 1 || policies.Data[0].TeamID != l.acmeTeam || !policies.Data[0].Enabled {
		t.Fatal("acme policy alias", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/capture-policies", l.globexUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &policies) != nil || len(policies.Data) != 0 {
		t.Fatal("globex policy alias", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/capture-policies/"+l.acmeTeam, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 409 || !strings.Contains(got.Body.String(), "capture_policy_moved") {
		t.Fatal("the evaluation capture policy is read-only", got.Code, got.Body.String())
	}
	if l.count(`SELECT count(*) FROM gateway_eval_team_captures`) != 0 {
		t.Fatal("the second capture store must not be written with the views on")
	}

	// 8. A capture of before stays readable until it expires.
	plain, _ := json.Marshal(map[string]any{"input": json.RawMessage(`[{"role":"user","content":"an older question"}]`), "output": "an older answer"})
	sealed, err := evalsHost(l.s).EncryptProviderSecret(l.s.base, store.CaptureAAD(store.CaptureContextTeam, l.acmeTeam, "old-1"), string(plain))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.db.StoreCapture(t.Context(), store.Capture{RequestID: "old-1", TeamID: l.acmeTeam, Model: "public", Content: sealed, ExpiresAt: time.Now().Add(time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/old-1", l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), "an older answer") || !strings.Contains(got.Body.String(), `"store":"evaluation_capture"`) {
		t.Fatal("a capture of before", got.Code, got.Body.String())
	}

	// 9. A request longer than max_bytes is not judged from half of itself,
	// and an operation the policy leaves out is not captured.
	if got := l.policy(l.acmeTeam, `{"capture":"both","purposes":["audit","evaluation"],"max_bytes":1024,"operations":["chat"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "long-1", `{"model":"public","messages":[{"role":"user","content":"`+strings.Repeat("long question ", 200)+`"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.acmeTeam, "long-1")
	if res := l.judge(l.acmeTeam, "long-1"); res.Status != "skipped" || res.StatusReason != "content_truncated" {
		t.Fatalf("a truncated capture must be skipped: %+v", res)
	}
	if got := l.send(testToken, "POST", "/v1/responses", "resp-2", `{"model":"resp","input":"not captured"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "after-resp-2", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitRecord(l.acmeTeam, "after-resp-2")
	if l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id='resp-2'`) != 0 {
		t.Fatal("an operation outside the policy must not be captured")
	}
	if state, id := l.captureState(l.acmeTeam, "resp-2"); state != "not_captured" || id != "" {
		t.Fatal("a request that kept nothing says so on its span", state, id)
	}
}

// With content_capture_evaluation off a policy is what it was: the request
// as received, for audit, in a record of the first form; a policy for
// evaluation alone is idle; the span carries no capture state and the
// evaluation capture of before still writes.
func TestContentCaptureEvaluationOffPostgres(t *testing.T) {
	l := newViewsLab(t, false, false)
	if got := l.policy(l.acmeTeam, `{"capture":"both","purposes":["audit","evaluation"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.policy(l.globTeam, `{"capture":"both","purposes":["evaluation"]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PUT", "/api/v1/admin/evals/capture-policies/"+l.acmeTeam, `{"enabled":true,"sample_rate":1,"retention_days":7}`); got.Code != 200 {
		t.Fatal("the evaluation capture policy still writes with the flag off", got.Code, got.Body.String())
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "off-1", `{"model":"public","messages":[{"role":"user","content":"Reply to `+viewsSecret+`"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.send(globexToken, "POST", "/v1/chat/completions", "off-2", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitJob(l.acmeTeam, "off-1")
	rec, doc := l.record(l.acmeTeam, "off-1")
	if rec.RequestView != "" || len(rec.Purposes) != 0 || rec.SentBytes != 0 || doc.Sent != nil || doc.Request == nil || !strings.Contains(doc.Request.Body, viewsSecret) {
		t.Fatalf("record with the flag off %+v", rec)
	}
	if l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1`, l.globTeam) != 0 {
		t.Fatal("a policy for evaluation alone is idle with the flag off")
	}
	if l.count(`SELECT count(*) FROM gateway_eval_team_captures WHERE team_id=$1 AND request_id='off-1'`, l.acmeTeam) != 1 {
		t.Fatal("the evaluation capture of before must still write with the flag off")
	}
	if state, id := l.captureState(l.acmeTeam, "off-1"); state != "not_captured" || id != "" {
		t.Fatal("span capture state with the flag off", state, id)
	}
	if l.count(`SELECT count(*) FROM gateway_content_capture_folds`) != 0 {
		t.Fatal("nothing is folded with the flag off")
	}
	// A policy written to keep less than the audit of before (only the sent
	// view, or only some operations) is idle with the flag off: turning the
	// flag off never stores what the policy leaves out.
	for name, body := range map[string]string{
		"sent view only":  `{"capture":"both","request_view":"sent"}`,
		"some operations": `{"capture":"both","operations":["responses"]}`,
	} {
		if got := l.policy(l.acmeTeam, body); got.Code != 200 {
			t.Fatal(name, got.Code, got.Body.String())
		}
		before := l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1`, l.acmeTeam)
		if got := l.send(testToken, "POST", "/v1/chat/completions", "", `{"model":"public","messages":[{"role":"user","content":"Reply to `+viewsSecret+`"}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		if got := l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1`, l.acmeTeam); got != before {
			t.Fatal(name, "must be idle with the flag off", got, before)
		}
	}
}

// The fold of the evaluation capture policies over the four combinations
// of an evaluation policy and a content policy, and its edges: no capture
// becomes broader than either policy allowed.
func TestContentCaptureFoldPostgres(t *testing.T) {
	l := newViewsLab(t, false, false)
	ctx := t.Context()
	teams := map[string]string{}
	for _, name := range []string{"eval-only", "both", "content-only", "neither", "eval-off-content-on", "one-side", "yaml-audit", "eval-disabled-alone", "content-disabled", "sent-only", "later"} {
		teams[name] = l.team("Fold "+name, l.acme)
	}
	evalPolicy := func(team string, enabled bool, rate float64, models ...string) {
		t.Helper()
		if _, err := l.db.PutCapturePolicy(ctx, store.CapturePolicy{TeamID: team, Enabled: enabled, SampleRate: rate, Models: models, RetentionDays: 14, UpdatedBy: "test"}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	rate := func(v float64) *float64 { return &v }
	content := func(p config.ContentCapturePolicy) {
		t.Helper()
		if err := l.db.PutContentPolicyOverride(ctx, p, "test"); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(team, id string, rate float64, models ...string) {
		t.Helper()
		if models == nil {
			models = []string{}
		}
		l.exec(`INSERT INTO gateway_eval_rules(id,team_id,name,evaluator_id,sample_rate,models,status,created_by) VALUES($1,$2,'r','ev',$3,$4,'active','test')`, id, team, rate, models)
	}
	evalPolicy(teams["eval-only"], true, 0.25, "public")
	evalPolicy(teams["both"], true, 0.5, "public", "other")
	content(config.ContentCapturePolicy{Team: teams["both"], Capture: "both", SampleRate: rate(0.8), RetentionDays: 365, MaxBytes: 2048, Keys: []string{"k1"}, Identifiers: config.ContentIdentifiersHashed})
	rule(teams["both"], "fold-r-open", 1)
	rule(teams["both"], "fold-r-public", 0.5, "public", "third")
	rule(teams["both"], "fold-r-disjoint", 1, "third")
	content(config.ContentCapturePolicy{Team: teams["content-only"], Capture: "request", RetentionDays: 30})
	evalPolicy(teams["eval-off-content-on"], false, 1)
	content(config.ContentCapturePolicy{Team: teams["eval-off-content-on"], Capture: "both"})
	evalPolicy(teams["one-side"], true, 1)
	content(config.ContentCapturePolicy{Team: teams["one-side"], Capture: "response"})
	evalPolicy(teams["yaml-audit"], true, 1)
	evalPolicy(teams["eval-disabled-alone"], false, 0.1)
	evalPolicy(teams["content-disabled"], true, 0.3)
	content(config.ContentCapturePolicy{Team: teams["content-disabled"], Capture: "both", Disabled: true, RetentionDays: 400, Identifiers: config.ContentIdentifiersHashed})
	evalPolicy(teams["sent-only"], true, 1)
	content(config.ContentCapturePolicy{Team: teams["sent-only"], Capture: "both", RequestView: config.ContentViewSent})
	editLiveConfig(l.s, func(c *config.Config) {
		c.ContentCapture.Policies = []config.ContentCapturePolicy{{Team: teams["yaml-audit"], Capture: "both", RetentionDays: 60, SampleRate: rate(0.4)}}
		c.Features["content_capture_evaluation"] = true
	})
	// Reading the page folds once; a second read changes nothing.
	var page struct {
		Migrated []store.ContentFold `json:"migrated"`
		Policies []contentPolicyView `json:"policies"`
	}
	for i := 0; i < 2; i++ {
		got := adminGet(l.s, "/api/v1/admin/content-capture", l.admin)
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	folds := map[string]store.ContentFold{}
	for _, f := range page.Migrated {
		folds[f.TeamID] = f
	}
	policies := map[string]contentPolicyView{}
	for _, p := range page.Policies {
		policies[p.Policy.Team] = p
	}
	if len(folds) != 8 {
		t.Fatalf("folds %+v", folds)
	}
	for name, want := range map[string]string{"sent-only": store.ContentFoldMerged, "eval-only": store.ContentFoldCreated, "both": store.ContentFoldMerged, "eval-off-content-on": store.ContentFoldKeptAudit, "one-side": store.ContentFoldKeptAudit, "yaml-audit": store.ContentFoldMerged, "eval-disabled-alone": store.ContentFoldCreated, "content-disabled": store.ContentFoldCreated} {
		if folds[teams[name]].Outcome != want {
			t.Fatalf("%s: outcome %q, want %q (%+v)", name, folds[teams[name]].Outcome, want, folds[teams[name]])
		}
	}
	for _, name := range []string{"content-only", "neither"} {
		if _, ok := folds[teams[name]]; ok {
			t.Fatal(name, "has no evaluation policy to fold")
		}
	}
	// A fold never drops what the team's policy said about its identifiers,
	// whether it merges into the policy or writes a new one over a
	// disabled one.
	for _, name := range []string{"both", "content-disabled"} {
		if got := policies[teams[name]].Policy.Identifiers; got != config.ContentIdentifiersHashed {
			t.Fatalf("%s: identifiers %q after the fold", name, got)
		}
	}
	// Evaluation alone: its own sampling, models and retention, the sent
	// view only, no audit.
	p := policies[teams["eval-only"]].Policy
	if p.Rate() != 0.25 || p.RetentionDays != 14 || strings.Join(p.Models, ",") != "public" || p.RequestView != "sent" || strings.Join(p.Purposes, ",") != "evaluation" || p.Capture != "both" || p.Disabled {
		t.Fatalf("eval-only %+v", p)
	}
	// Only the operation the evaluation capture covered.
	if strings.Join(p.Operations, ",") != "chat" {
		t.Fatalf("eval-only operations %v", p.Operations)
	}
	// Both: the audit policy's sampling, retention, bound and keys are kept.
	p = policies[teams["both"]].Policy
	if p.Rate() != 0.8 || p.RetentionDays != 365 || p.MaxBytes != 2048 || strings.Join(p.Keys, ",") != "k1" || len(p.Models) != 0 || p.RequestView != "both" || strings.Join(p.Purposes, ",") != "audit,evaluation" {
		t.Fatalf("both %+v", p)
	}
	// The evaluation purpose keeps the evaluation policy's own limits, so
	// judges and reviewers read what they read before, and no rule changes.
	if l := p.Evaluation; l.Rate() != 0.5 || l.RetentionDays != 14 || strings.Join(l.Models, ",") != "public,other" || strings.Join(l.Operations, ",") != "chat" {
		t.Fatalf("both: evaluation limits %+v", l)
	}
	if d := folds[teams["both"]].Detail; d.Limits == nil || d.Limits.Rate() != 0.5 || d.ContentSource != "console" {
		t.Fatalf("fold note %+v", d)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_rules WHERE team_id=$1 AND status='active' AND ((id='fold-r-open' AND sample_rate=1 AND models='{}') OR (id='fold-r-public' AND sample_rate=0.5) OR (id='fold-r-disjoint' AND sample_rate=1))`, teams["both"]); n != 3 {
		t.Fatal("the fold must leave the team's rules as they were", n)
	}
	// A policy written to keep only the sent view keeps only it.
	if p := policies[teams["sent-only"]].Policy; p.RequestView != "sent" || strings.Join(p.Purposes, ",") != "audit,evaluation" {
		t.Fatalf("sent-only %+v", p)
	}
	// Left as they were: content alone, a disabled evaluation policy beside
	// an audit policy, and an audit policy that keeps one side.
	if p := policies[teams["content-only"]].Policy; p.Capture != "request" || strings.Join(p.Purposes, ",") != "audit" || p.RequestView != "received" {
		t.Fatalf("content-only %+v", p)
	}
	for _, name := range []string{"eval-off-content-on", "one-side"} {
		if p := policies[teams[name]].Policy; p.HasPurpose(config.ContentPurposeEvaluation) || p.RequestView != "received" {
			t.Fatalf("%s must not gain evaluation: %+v", name, p)
		}
	}
	// A YAML audit policy is copied into a console policy that adds the
	// purpose, with the YAML's sampling and retention.
	if v := policies[teams["yaml-audit"]]; v.Source != "console" || v.Policy.Rate() != 0.4 || v.Policy.RetentionDays != 60 || strings.Join(v.Policy.Purposes, ",") != "audit,evaluation" || folds[teams["yaml-audit"]].Detail.ContentSource != "yaml" {
		t.Fatalf("yaml-audit %+v", v)
	}
	// A disabled evaluation policy stays disabled; a disabled audit policy
	// stays off (the new policy is for evaluation alone).
	if p := policies[teams["eval-disabled-alone"]].Policy; !p.Disabled || strings.Join(p.Purposes, ",") != "evaluation" {
		t.Fatalf("eval-disabled-alone %+v", p)
	}
	if p := policies[teams["content-disabled"]].Policy; p.Disabled || strings.Join(p.Purposes, ",") != "evaluation" || p.Rate() != 0.3 || p.HasPurpose(config.ContentPurposeAudit) {
		t.Fatalf("content-disabled %+v", p)
	}
	if r := folds[teams["content-disabled"]].Detail.Replaced; r == nil || !r.Disabled || r.RetentionDays != 400 {
		t.Fatalf("the policy a fold replaced is kept in its note: %+v", r)
	}
	if _, ok := policies[teams["neither"]]; ok {
		t.Fatal("a team with no policy gets none")
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.policy.fold'`); n != 8 {
		t.Fatal("each fold is audited once", n)
	}
	// The flag goes off and comes back: an evaluation policy written
	// meanwhile is folded then, and the teams folded before are not folded
	// twice.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["content_capture_evaluation"] = false })
	if got := l.send(testToken, "POST", "/v1/chat/completions", "", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	evalPolicy(teams["later"], true, 0.6)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["content_capture_evaluation"] = true })
	if got := adminGet(l.s, "/api/v1/admin/content-capture", l.admin); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil || len(page.Migrated) != 9 {
		t.Fatal("the fold after the flag came back", got.Code, len(page.Migrated))
	}
	for _, v := range page.Policies {
		if v.Policy.Team == teams["later"] && (v.Policy.Rate() != 0.6 || strings.Join(v.Policy.Purposes, ",") != "evaluation") {
			t.Fatalf("later %+v", v.Policy)
		}
		if v.Policy.Team == teams["both"] && v.Policy.Rate() != 0.8 {
			t.Fatalf("both was folded twice: %+v", v.Policy)
		}
	}
}

// A stored record's purposes and view are bound to its content: adding the
// evaluation purpose to an audit record, or relabelling its view, makes it
// undecryptable. A record written before the views keeps the first form.
func TestContentEnvelopeBindsViewAndPurposes(t *testing.T) {
	kek := testContentKey(t, strings.Repeat("7b", 32))
	now := time.Now().UTC().Truncate(time.Microsecond)
	rec := store.ContentCapture{ID: "cc_" + strings.Repeat("ab", 16), RequestID: "r1", TeamID: "t1", KeyID: "k1", Model: "m", Operation: "chat", Status: 200, Captured: "both",
		OccurredAt: now, ExpiresAt: now.Add(time.Hour), KeyRef: kek.Ref, RequestView: "received", Purposes: []string{"audit"}}
	var err error
	if rec.WrappedKey, rec.Ciphertext, err = sealContent(kek, rec, []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := openContent([]config.ContentKey{kek}, rec); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*store.ContentCapture){
		"purpose added":   func(c *store.ContentCapture) { c.Purposes = []string{"audit", "evaluation"} },
		"view relabelled": func(c *store.ContentCapture) { c.RequestView = "both" },
		"view erased":     func(c *store.ContentCapture) { c.RequestView, c.Purposes = "", nil },
		"sent size":       func(c *store.ContentCapture) { c.SentBytes = 10 },
		"evaluation kept longer": func(c *store.ContentCapture) {
			later := now.Add(48 * time.Hour)
			c.EvaluationExpiresAt = &later
		},
	} {
		tampered := rec
		change(&tampered)
		if _, err := openContent([]config.ContentKey{kek}, tampered); err == nil {
			t.Fatal(name, "must not decrypt")
		}
	}
	old := rec
	old.RequestView, old.Purposes = "", nil
	if old.WrappedKey, old.Ciphertext, err = sealContent(kek, old, []byte(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	if string(contentAAD(old)[:27]) != "gateway-content-capture:v1\x00" {
		t.Fatal("a record without a view keeps the first form")
	}
}

// sentViewOf reads only the sent view: every dialect's conversation
// and answer, and never the received copy when the two differ.
func TestEvaluationViewDialects(t *testing.T) {
	side := func(dialect, body string) *contentSide {
		return &contentSide{Format: "body", Encoding: "utf8", Body: body, Dialect: dialect}
	}
	for name, tc := range map[string]struct {
		doc       contentPlain
		operation string
		input     string
		output    string
	}{
		"chat": {contentPlain{Sent: side("chat", `{"messages":[{"role":"user","content":"hi"}]}`), Response: side("", `{"choices":[{"message":{"content":"yo"}}]}`)}, "chat", `[{"role":"user","content":"hi"}]`, "yo"},
		"messages": {contentPlain{Sent: side("messages", `{"system":"be kind","messages":[{"role":"user","content":"hi"}]}`), Response: side("", `{"content":[{"type":"text","text":"yo"},{"type":"tool_use","id":"t"}]}`)}, "messages",
			`[{"content":"be kind","role":"system"},{"role":"user","content":"hi"}]`, "yo"},
		"responses string": {contentPlain{Sent: side("responses", `{"instructions":"be kind","input":"hi"}`), Response: side("", `{"output":[{"type":"reasoning"},{"type":"message","content":[{"type":"output_text","text":"yo"}]}]}`)}, "responses",
			`[{"content":"be kind","role":"system"},{"content":"hi","role":"user"}]`, "yo"},
		"generate_content": {contentPlain{Sent: side("generate_content", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), Response: side("", `{"candidates":[{"content":{"parts":[{"text":"hm","thought":true},{"text":"yo"}]}}]}`)}, "generate_content",
			`[{"role":"user","parts":[{"text":"hi"}]}]`, "yo"},
		"translated messages, stream": {contentPlain{Sent: side("chat", `{"messages":[{"role":"user","content":"masked"}]}`), Request: side("", `{"messages":[{"role":"user","content":"secret"}]}`), Response: &contentSide{Format: "stream_text", Encoding: "utf8", Body: "yo"}}, "messages",
			`[{"role":"user","content":"masked"}]`, "yo"},
		"same as received": {contentPlain{Sent: &contentSide{Format: "body", Encoding: "utf8", SameAsReceived: true, Dialect: "chat"}, Request: side("", `{"messages":[{"role":"user","content":"hi"}]}`), Response: side("", `{"choices":[{"message":{"content":"yo"}}]}`)}, "chat",
			`[{"role":"user","content":"hi"}]`, "yo"},
	} {
		got, err := sentViewOf(tc.doc, tc.operation)
		if err != nil || string(got.Input) != tc.input || got.Output != tc.output {
			t.Fatalf("%s: %s / %q, %v", name, got.Input, got.Output, err)
		}
	}
	for name, doc := range map[string]contentPlain{
		"no sent view":      {Request: side("", `{"messages":[{"role":"user","content":"secret"}]}`), Response: side("", `{"choices":[{"message":{"content":"yo"}}]}`)},
		"no answer":         {Sent: side("chat", `{"messages":[{"role":"user","content":"hi"}]}`)},
		"tool calls only":   {Sent: side("chat", `{"messages":[{"role":"user","content":"hi"}]}`), Response: side("", `{"choices":[{"message":{"content":""}}]}`)},
		"reference to none": {Sent: &contentSide{Format: "body", SameAsReceived: true, Dialect: "chat"}, Response: side("", `{"choices":[{"message":{"content":"yo"}}]}`)},
	} {
		if _, err := sentViewOf(doc, "chat"); err != evaltypes.ErrCaptureNotForEvaluation {
			t.Fatal(name, err)
		}
	}
	cut := contentPlain{Sent: side("chat", `{"messages":[{"role":"user","content":"hi"}]}`), Response: side("", `{"choices":[{"message":{"content":"yo"}}]}`)}
	cut.Response.Truncated = true
	if _, err := sentViewOf(cut, "chat"); err != evaltypes.ErrCaptureTruncated {
		t.Fatal("a truncated answer", err)
	}
}

// The fold is lossless for a team that had both policies: audit goes on
// under the audit policy, and judges and evaluation reviewers read exactly
// what the evaluation capture let them read (its sampling by request ID,
// its models, its retention, the chat operation). Two organizations: the
// other one had an evaluation policy alone.
func TestContentCaptureFoldLosslessPostgres(t *testing.T) {
	l := newViewsLab(t, false, false)
	ctx := t.Context()
	// Before: Acme audits everything for 90 days and evaluates half of the
	// "public" chat requests for 7; Globex only evaluates.
	if got := l.policy(l.acmeTeam, `{"capture":"both","retention_days":90}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if _, err := l.db.PutCapturePolicy(ctx, store.CapturePolicy{TeamID: l.acmeTeam, Enabled: true, SampleRate: 0.5, Models: []string{"public"}, RetentionDays: 7, UpdatedBy: "test"}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.db.PutCapturePolicy(ctx, store.CapturePolicy{TeamID: l.globTeam, Enabled: true, SampleRate: 1, RetentionDays: 7, UpdatedBy: "test"}, "test"); err != nil {
		t.Fatal(err)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features["content_capture_evaluation"] = true })
	// Acme's evaluator judges the requests captured for evaluation alone.
	var acmeEv string
	if err := l.sql.QueryRow(ctx, `SELECT id FROM gateway_eval_evaluators WHERE team_id=$1`, l.acmeTeam).Scan(&acmeEv); err != nil {
		t.Fatal(err)
	}
	goLive(t, l.s, l.db, acmeEv, "span.kind:request capture:evaluation", 1)
	var page struct {
		Policies []contentPolicyView `json:"policies"`
	}
	if got := adminGet(l.s, "/api/v1/admin/content-capture", l.admin); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &page) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, v := range page.Policies {
		if v.Policy.Team == l.acmeTeam {
			if e := v.Policy.Evaluation; v.Policy.RetentionDays != 90 || v.Policy.Rate() != 1 || e.Rate() != 0.5 || e.RetentionDays != 7 || strings.Join(e.Models, ",") != "public" || strings.Join(e.Operations, ",") != "chat" {
				t.Fatalf("acme merged policy %+v", v.Policy)
			}
		}
	}
	// Ten chat requests, one Responses call: every one is audited; only the
	// chat requests the evaluation sampling picks are evaluation records.
	// The sample depends on the request ID and the team, whose ID is new on
	// every run, so ten fixed IDs fell all on one side about twice in a
	// thousand runs (seen in an isolated Linux runner). The tenth ID is
	// chosen to split them when the first nine did not.
	ids := []string{}
	for i := 0; i < 9; i++ {
		ids = append(ids, "lossless-"+string(rune('a'+i)))
	}
	first := evaltypes.Sampled(ids[0], "capture:"+l.acmeTeam, 0.5)
	split := false
	for _, id := range ids {
		split = split || evaltypes.Sampled(id, "capture:"+l.acmeTeam, 0.5) != first
	}
	for i := 0; len(ids) < 10; i++ {
		id := "lossless-j" + strconv.Itoa(i)
		if split || evaltypes.Sampled(id, "capture:"+l.acmeTeam, 0.5) != first {
			ids = append(ids, id)
		}
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = evaltypes.Sampled(id, "capture:"+l.acmeTeam, 0.5)
		if got := l.send(testToken, "POST", "/v1/chat/completions", id, `{"model":"public","messages":[{"role":"user","content":"Question `+id+`"}]}`); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	if got := l.send(testToken, "POST", "/v1/responses", "lossless-resp", `{"model":"resp","input":"A Responses question"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := l.send(globexToken, "POST", "/v1/chat/completions", "lossless-a", `{"model":"public","messages":[{"role":"user","content":"Globex question"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitFor("the audit records", func() bool {
		return l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1`, l.acmeTeam) == 11
	})
	l.waitJob(l.globTeam, "lossless-a")
	picked := 0
	for id, eval := range want {
		rec, _ := l.record(l.acmeTeam, id)
		if rec.ForEvaluation() != eval || rec.ExpiresAt.Sub(rec.OccurredAt) < 89*24*time.Hour {
			t.Fatalf("%s: evaluation %v, want %v (%+v)", id, rec.ForEvaluation(), eval, rec)
		}
		if eval {
			picked++
			if rec.EvaluationExpiresAt == nil || rec.EvaluationExpiresAt.Sub(rec.OccurredAt) > 8*24*time.Hour || rec.EvaluationExpiresAt.Sub(rec.OccurredAt) < 6*24*time.Hour {
				t.Fatalf("%s: evaluation must end after the evaluation policy's 7 days: %+v", id, rec.EvaluationExpiresAt)
			}
			l.waitJob(l.acmeTeam, id)
		}
		// An evaluation reviewer reads the picked requests and no other.
		code := 404
		if eval {
			code = 200
		}
		if got := adminGet(l.s, "/api/v1/admin/evals/captures/"+id+"?team="+l.acmeTeam, l.acmeUser); got.Code != code {
			t.Fatal(id, "evaluation read", got.Code, "want", code)
		}
	}
	if picked == 0 || picked == 10 {
		t.Fatal("the sample must split the requests", picked)
	}
	if rec, _ := l.record(l.acmeTeam, "lossless-resp"); rec.ForEvaluation() || rec.EvaluationExpiresAt != nil {
		t.Fatalf("a Responses call was never evaluated before: %+v", rec)
	}
	// Requests the limits leave out are neither queued nor reported.
	if n := l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE evaluator_id IS NOT NULL AND team_id=$1`, l.acmeTeam); n != picked {
		t.Fatal("jobs", n, "picked", picked)
	}
	var list struct {
		Data []store.Capture `json:"data"`
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures", l.acmeUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil || len(list.Data) != picked {
		t.Fatal("acme evaluation captures", len(list.Data), "picked", picked)
	}
	// The other organization: its own request only, and nothing of Acme's.
	if got := adminGet(l.s, "/api/v1/admin/evals/captures", l.globexUser); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil || len(list.Data) != 1 || list.Data[0].TeamID != l.globTeam {
		t.Fatal("globex evaluation captures", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/lossless-a", l.globexUser); got.Code != 200 || !strings.Contains(got.Body.String(), "Globex question") || strings.Contains(got.Body.String(), "Question lossless-a") {
		t.Fatal("globex reads its own capture of a shared request ID", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/lossless-a", l.acmeUser); strings.Contains(got.Body.String(), "Globex question") {
		t.Fatal("acme must not read globex's capture")
	}
	// When the evaluation retention ends, evaluation stops reading the
	// record and the audit record stays.
	var gone string
	for id, eval := range want {
		if eval {
			gone = id
			break
		}
	}
	l.exec(`UPDATE gateway_content_captures SET evaluation_expires_at=now() - interval '1 minute' WHERE team_id=$1 AND request_id=$2`, l.acmeTeam, gone)
	if got := adminGet(l.s, "/api/v1/admin/evals/captures/"+gone+"?team="+l.acmeTeam, l.acmeUser); got.Code != 404 {
		t.Fatal("evaluation must not read past its retention", got.Code)
	}
	if l.count(`SELECT count(*) FROM gateway_content_captures WHERE team_id=$1 AND request_id=$2 AND expires_at>now()`, l.acmeTeam, gone) != 1 {
		t.Fatal("the audit record outlives the evaluation purpose")
	}
}
