package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// spanAnalyzer is a stand-in for a Presidio analyzer: it answers one
// finding per occurrence of each needle, with offsets counted in characters
// as the analyzer counts them. answer, when set, replaces what it would
// say. It records the texts it was sent.
type spanAnalyzer struct {
	*httptest.Server
	mu      sync.Mutex
	texts   []string
	needles map[string]string
	answer  atomic.Value
}

func newSpanAnalyzer(t *testing.T, needles map[string]string) *spanAnalyzer {
	t.Helper()
	a := &spanAnalyzer{needles: needles}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in struct{ Text string }
		_ = json.Unmarshal(body, &in)
		a.mu.Lock()
		a.texts = append(a.texts, in.Text)
		a.mu.Unlock()
		if fixed, _ := a.answer.Load().(string); fixed != "" {
			_, _ = w.Write([]byte(fixed))
			return
		}
		out := []map[string]any{}
		for needle, entity := range a.needles {
			for from := 0; ; {
				i := strings.Index(in.Text[from:], needle)
				if i < 0 {
					break
				}
				start := len([]rune(in.Text[:from+i]))
				out = append(out, map[string]any{"entity_type": entity, "start": start, "end": start + len([]rune(needle)), "score": 0.9})
				from += i + len(needle)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *spanAnalyzer) sent() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.texts...)
}

func presidioMaskRail(endpoint string, stages ...string) config.Guardrail {
	return config.Guardrail{ID: "names", Name: "Names", Mode: "mask", Stages: stages,
		Provider: &config.GuardrailProvider{Type: "presidio", Endpoint: endpoint, Entities: []string{"PERSON", "LOCATION"}}}
}

// presidioGuard is guardFor with guardrail_presidio_mask on.
func presidioGuard(t *testing.T, dialect string, rail config.Guardrail, settings config.GuardrailStreaming) *streamGuard {
	t.Helper()
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"], c.Features[config.PresidioMaskFlag] = true, true, true, true
	c.GuardrailStreaming = settings
	c.Guardrails = []config.Guardrail{rail}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	g := s.newStreamGuard(httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", dialect)
	if g == nil {
		t.Fatal("no guard")
	}
	return g
}

// A Presidio guardrail in mask mode replaces each finding in the request
// text, by the analyzer's character offsets, and the provider receives the
// rewritten request. Block mode keeps refusing; a finding the gateway
// cannot place follows on_error.
func TestPresidioMaskRewritesTheRequestInPlace(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(body))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return sent[len(sent)-1]
	}
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON", "Curitiba": "LOCATION", "2024": "DATE_TIME"})
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{
		{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}},
		presidioMaskRail(analyzer.URL),
	}
	// The mode needs its flag.
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "guardrail names masks with presidio: requires guardrail_presidio_mask") {
		t.Fatalf("mask without the flag: %v", err)
	}
	c.Features[config.PresidioMaskFlag] = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	chat := func(texts ...string) *httptest.ResponseRecorder {
		var messages []map[string]string
		for _, text := range texts {
			messages = append(messages, map[string]string{"role": "user", "content": text})
		}
		body, _ := json.Marshal(map[string]any{"model": "public", "messages": messages})
		return call(s, "POST", "/v1/chat/completions", testToken, string(body))
	}

	// Two messages, characters of several bytes before each finding, a
	// local mask before the analyzer, and an entity nobody asked for.
	got := chat("Olá, ação em São Paulo: Maria Silva (ana@example.com) em 2024.", "Ela mora em Curitiba ☀️ e Maria Silva viaja.")
	if got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "names=3,pii=1" {
		t.Fatalf("masked request: %d %q %s", got.Code, got.Header().Get("X-Gateway-Guardrails"), got.Body)
	}
	var upstreamBody struct {
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal([]byte(last()), &upstreamBody); err != nil || len(upstreamBody.Messages) != 2 {
		t.Fatalf("upstream body %s", last())
	}
	if upstreamBody.Messages[0].Content != "Olá, ação em São Paulo: [REDACTED:PERSON] ([REDACTED:email]) em 2024." || upstreamBody.Messages[1].Content != "Ela mora em [REDACTED:LOCATION] ☀️ e [REDACTED:PERSON] viaja." {
		t.Fatalf("upstream texts %q", upstreamBody.Messages)
	}
	// The analyzer read the text after the local mask, in one call.
	if texts := analyzer.sent(); len(texts) != 1 || strings.Contains(texts[0], "ana@example.com") || !strings.Contains(texts[0], "[REDACTED:email]") {
		t.Fatalf("analyzer texts %q", texts)
	}

	// Nothing found: the request goes on as sent, without the header.
	clean := "Qual é a capital do Paraná?"
	if got := chat(clean); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "" || !strings.Contains(last(), clean) {
		t.Fatalf("clean request: %d %q %s", got.Code, got.Header().Get("X-Gateway-Guardrails"), last())
	}

	// A placeholder an earlier mask left is not a finding, even when the
	// analyzer says so; findings that overlap are replaced once.
	analyzer.answer.Store(`[{"entity_type":"PERSON","start":10,"end":16,"score":0.9},{"entity_type":"PERSON","start":18,"end":29,"score":0.9},{"entity_type":"LOCATION","start":24,"end":41,"score":0.8}]`)
	if got := chat("[REDACTED:PERSON] Maria Silva de Curitiba fica."); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "names=1" || !strings.Contains(last(), `"[REDACTED:PERSON] [REDACTED:PERSON] fica."`) {
		t.Fatalf("placeholder and overlap: %d %q %s", got.Code, got.Header().Get("X-Gateway-Guardrails"), last())
	}

	// Only the guardrail's own placeholders are left alone: a value a
	// client wraps in brackets is still a finding, and is masked. Offsets
	// written as 18.0 are the same offsets.
	analyzer.answer.Store(`[{"entity_type":"PERSON","start":18.0,"end":28.0,"score":0.9}]`)
	if got := chat("contact [REDACTED:MariaSilva] now"); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "names=1" || strings.Contains(last(), "MariaSilva") || !strings.Contains(last(), `"contact [REDACTED:[REDACTED:PERSON]] now"`) {
		t.Fatalf("a value wrapped as a placeholder: %d %q %s", got.Code, got.Header().Get("X-Gateway-Guardrails"), last())
	}
	analyzer.answer.Store(`[{"entity_type":"PERSON","start":13,"end":24,"score":0.9}]`)
	if got := chat("id [REDACTED:123-45-6789] here"); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "names=1" || strings.Contains(last(), "123-45") {
		t.Fatalf("a number wrapped as a placeholder: %d %q %s", got.Code, got.Header().Get("X-Gateway-Guardrails"), last())
	}

	// A finding that runs over the end of one text into the next is
	// replaced in both.
	analyzer.answer.Store(`[{"entity_type":"PERSON","start":4,"end":15,"score":0.9}]`)
	if got := chat("Sra Maria", "Silva chegou"); got.Code != 200 || strings.Contains(last(), "Maria") || strings.Contains(last(), "Silva") || !strings.Contains(last(), `"Sra [REDACTED:PERSON]"`) || !strings.Contains(last(), `"[REDACTED:PERSON] chegou"`) {
		t.Fatalf("finding over two texts: %d %s", got.Code, last())
	}

	// Offsets the text does not have, or none at all, cannot be placed:
	// the check failed, and on_error decides.
	calls := len(sent)
	for _, bad := range []string{
		`[{"entity_type":"PERSON","start":2,"end":900,"score":0.9}]`,
		`[{"entity_type":"PERSON","start":5,"end":5,"score":0.9}]`,
		`[{"entity_type":"PERSON","start":-1,"end":3,"score":0.9}]`,
		`[{"entity_type":"PERSON","start":0.5,"end":3,"score":0.9}]`,
		`[{"entity_type":"PERSON","score":0.9}]`,
	} {
		analyzer.answer.Store(bad)
		if got := chat("Maria Silva chegou"); got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || len(sent) != calls {
			t.Fatalf("%s: %d %s", bad, got.Code, got.Body)
		}
	}
	c.Guardrails[1].Provider.OnError = "allow"
	if got := chat("Maria Silva chegou"); got.Code != 200 || len(sent) != calls+1 {
		t.Fatalf("on_error allow: %d", got.Code)
	}
	c.Guardrails[1].Provider.OnError = ""

	// Block mode is unchanged: a finding refuses the request, and needs no
	// offsets to do it.
	c.Guardrails[1].Mode = "block"
	calls = len(sent)
	if got := chat("Maria Silva chegou"); got.Code != 400 || !strings.Contains(got.Body.String(), "guardrail_blocked") || len(sent) != calls {
		t.Fatalf("block mode: %d %s", got.Code, got.Body)
	}
}

// The same mask on a JSON answer: the visible text is rewritten in place,
// and a finding where no rewrite is possible (a tool call) withholds the
// answer with the refusal.
func TestPresidioMaskRewritesAnAnswer(t *testing.T) {
	var answer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer upstream.Close()
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
	s := fixture(t, upstream.URL+"/v1")
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"], c.Features[config.PresidioMaskFlag] = true, true
	c.Guardrails = []config.Guardrail{presidioMaskRail(analyzer.URL, "output")}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ask := `{"model":"public","messages":[{"role":"user","content":"quem?"}]}`
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"É a Sra. Maria Silva, de São Paulo."},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":3}}`)
	got := call(s, "POST", "/v1/chat/completions", testToken, ask)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"É a Sra. [REDACTED:PERSON], de São Paulo."`) || got.Header().Get("X-Gateway-Guardrails-Output") != "names=1" || !strings.Contains(got.Body.String(), `"finish_reason":"stop"`) {
		t.Fatalf("masked answer: %d %v %s", got.Code, got.Header(), got.Body)
	}
	if outcome, findings := railOutcome(eventRails(t, events())[0], "names", "output"); outcome != "masked" || findings != 1 {
		t.Fatalf("recorded %s %v", outcome, findings)
	}
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"calling","tool_calls":[{"id":"t","type":"function","function":{"name":"f","arguments":"{\"q\":\"Maria Silva\"}"}}]},"finish_reason":"tool_calls"}]}`)
	got = call(s, "POST", "/v1/chat/completions", testToken, ask)
	if got.Code != 200 || strings.Contains(got.Body.String(), "Maria Silva") || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("finding in a tool call: %d %s", got.Code, got.Body)
	}
	answer.Store(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"Nada a mascarar."},"finish_reason":"stop"}]}`)
	if got := call(s, "POST", "/v1/chat/completions", testToken, ask); got.Code != 200 || !strings.Contains(got.Body.String(), "Nada a mascarar.") || got.Header().Get("X-Gateway-Guardrails-Output") != "" {
		t.Fatalf("clean answer: %d %v %s", got.Code, got.Header(), got.Body)
	}
}

// In a stream the mask works window by window: a name cut across deltas
// never reaches the client, whatever the read size, and the rest of the
// text arrives as generated.
func TestPresidioMaskRewritesAStream(t *testing.T) {
	parts := append(sentences(6, "", -1), "Fale com Mar", "ia Sil", "va", " hoje. ")
	parts = append(parts, sentences(6, "", -1)...)
	data := chatStream(parts...)
	want := strings.ReplaceAll(strings.Join(parts, ""), "Maria Silva", "[REDACTED:PERSON]")
	for _, step := range []int{1, 5, 4096} {
		analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
		g := presidioGuard(t, "chat", presidioMaskRail(analyzer.URL, "output"), config.GuardrailStreaming{WindowBytes: 64})
		out := run(t, g, data, step)
		if strings.Contains(string(out), "Maria") || strings.Contains(string(out), "Sil") {
			t.Fatalf("step %d leaked the name: %q", step, out)
		}
		if got := chatText(t, out); got != want {
			t.Fatalf("step %d text:\n%q\nwant\n%q", step, got, want)
		}
		if !strings.HasSuffix(string(out), "data: [DONE]\n\n") || g.total["names"] != 1 {
			t.Fatalf("step %d: stream end or findings changed: %d", step, g.total["names"])
		}
		g.finish()
	}
}

// What a stream cannot rewrite ends it, as for a local mask: a finding
// that starts in text already sent, any finding in a native Responses
// stream without guardrail_stream_responses_mask, and an analyzer that
// cannot answer.
func TestPresidioMaskEndsAStreamItCannotRewrite(t *testing.T) {
	zero := 0
	settings := config.GuardrailStreaming{WindowBytes: 64, HoldbackBytes: &zero, Boundary: "bytes"}
	lead := strings.Repeat("a", 60)
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
	rail := presidioMaskRail(analyzer.URL, "output")
	g := presidioGuard(t, "chat", rail, settings)
	out := string(run(t, g, chatStream(lead+" Maria S", "ilva chegou. "), 4096))
	if !strings.Contains(out, "Maria S") || strings.Contains(streamedText(out), "ilva") || !strings.Contains(out, `"code":"guardrail_blocked_output"`) {
		t.Fatalf("finding in released text: %q", out)
	}

	responses := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"Fale com Maria Silva hoje. \"}\n\n"
	g = presidioGuard(t, "responses", rail, config.GuardrailStreaming{})
	out = string(run(t, g, []byte(responses), 4096))
	if strings.Contains(out, "Maria") || !strings.Contains(out, "guardrail_blocked_output") {
		t.Fatalf("responses stream without its mask flag: %q", out)
	}

	analyzer.Close()
	g = presidioGuard(t, "chat", rail, config.GuardrailStreaming{})
	out = string(run(t, g, chatStream("Fale com Maria Silva hoje. "), 4096))
	if strings.Contains(out, "Maria") || !strings.Contains(out, "guardrail_unavailable") {
		t.Fatalf("analyzer down: %q", out)
	}
}

// A monitor that would mask records would_mask and changes nothing.
func TestPresidioMaskMonitorRecordsWouldMask(t *testing.T) {
	var sent atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent.Store(string(body))
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
	s := fixture(t, upstream.URL+"/v1")
	events := attachEvents(t, s)
	c := s.config.Load()
	c.Features["guardrails"], c.Features[config.PresidioMaskFlag] = true, true
	rail := presidioMaskRail(analyzer.URL)
	rail.Mode, rail.MonitorAction = "monitor", "mask"
	c.Guardrails = []config.Guardrail{rail}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"Maria Silva chegou"}]}`)
	if got.Code != 200 || !strings.Contains(sent.Load().(string), "Maria Silva") || got.Header().Get("X-Gateway-Guardrails") != "" {
		t.Fatalf("monitor changed the request: %d %v", got.Code, sent.Load())
	}
	if outcome, findings := railOutcome(eventRails(t, events())[0], "names", "input"); outcome != "would_mask" || findings != 1 {
		t.Fatalf("recorded %s %v", outcome, findings)
	}
	// The compliance run reports the same: would_mask for the monitor, and
	// for the enforcing guardrail the text masked for whatever runs next.
	_, _, text, results := s.runGuardrailStack(context.Background(), []config.Guardrail{rail}, "Maria Silva chegou", guardCall{})
	if text != "Maria Silva chegou" || len(results) != 1 || results[0].Outcome != "would_mask" || results[0].Mode != "monitor" {
		t.Fatalf("compliance, monitor: %q %+v", text, results)
	}
	enforcing := presidioMaskRail(analyzer.URL)
	verdict, _, text, results := s.runGuardrailStack(context.Background(), []config.Guardrail{enforcing, {ID: "names-left", Name: "Names left", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "name", Regex: `Maria`}}}}, "Maria Silva chegou", guardCall{})
	if verdict != "masked" || text != "[REDACTED:PERSON] chegou" || results[0].Outcome != "masked" || results[0].Mode != "mask" || results[0].Findings != 1 || results[1].Outcome != "allowed" {
		t.Fatalf("compliance, mask: %s %q %+v", verdict, text, results)
	}
	// Any other provider type still only blocks.
	other := config.Guardrail{ID: "x", Name: "x", Mode: "mask", Provider: &config.GuardrailProvider{Type: "lakera_guard", APIKeyEnv: "LAKERA_KEY"}}
	if err := other.Validate(nil); err == nil || !strings.Contains(err.Error(), "only presidio also masks") {
		t.Fatalf("mask with another provider: %v", err)
	}
}

// TestPresidioMaskFlagKeepsTheUsageRecordPostgres is the data-integrity
// evidence of guardrail_presidio_mask: the flag decides whether a mask
// guardrail may be configured, and a request under one records the same
// usage row (the 11 input and 7 output tokens the upstream reported) as the
// same request under the block-free configuration the flag off allows.
// Only the guardrail outcome and the text sent differ.
func TestPresidioMaskFlagKeepsTheUsageRecordPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`))
	}))
	defer upstream.Close()
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
	s := fixture(t, upstream.URL+"/v1")
	s.SetStore(db, 0)
	t.Setenv("TEST_PRESIDIO_MASK_DATABASE_URL", url)
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_PRESIDIO_MASK_DATABASE_URL"
	c.Features["usage_analytics"], c.Features["guardrails"] = true, true
	send := func(id string, on bool) (int, string) {
		c.Features[config.PresidioMaskFlag] = on
		c.Guardrails = nil
		if on {
			c.Guardrails = []config.Guardrail{presidioMaskRail(analyzer.URL)}
		}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"Maria Silva chegou"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code, w.Header().Get("X-Gateway-Guardrails")
	}
	if code, header := send("presidiomask-on", true); code != 200 || header != "names=1" {
		t.Fatalf("flag on: %d %q", code, header)
	}
	if code, header := send("presidiomask-off", false); code != 200 || header != "" {
		t.Fatalf("flag off: %d %q", code, header)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows := map[string]string{}
	waitFor(t, "both usage rows", func() bool {
		q, err := conn.Query(ctx, `SELECT request_id, model||'/'||coalesce(input_tokens,-1)::text||'/'||coalesce(output_tokens,-1)::text FROM gateway_usage_events WHERE request_id LIKE 'presidiomask-%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		for q.Next() {
			var id, v string
			_ = q.Scan(&id, &v)
			rows[id] = v
		}
		return len(rows) == 2
	})
	if rows["presidiomask-on"] != "public/11/7" || rows["presidiomask-off"] != rows["presidiomask-on"] {
		t.Fatalf("usage rows %v", rows)
	}
}
