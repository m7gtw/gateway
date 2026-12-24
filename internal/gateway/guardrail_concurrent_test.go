package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/testwait"
)

// checkService is a stand-in for a generic guardrail API. behave decides
// what one call does: it may hold the request (through testwait) and
// returns the action it answers, or "" to fail with 500. It records the
// texts it was sent; peak is the most calls in flight at once across the
// services that share it.
type checkService struct {
	*httptest.Server
	mu    sync.Mutex
	texts [][]string
}

func newCheckService(t *testing.T, peak *atomic.Int32, flying *atomic.Int32, behave func(r *http.Request) string) *checkService {
	t.Helper()
	c := &checkService{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in struct{ Texts []string }
		_ = json.Unmarshal(body, &in)
		c.mu.Lock()
		c.texts = append(c.texts, in.Texts)
		c.mu.Unlock()
		// The peak is raised by compare-and-swap: a load followed by a store
		// lets a slower call write its lower count over a faster one's, and
		// the race detector's scheduling made that happen in the daily run.
		for now, seen := flying.Add(1), peak.Load(); now > seen && !peak.CompareAndSwap(seen, now); seen = peak.Load() {
		}
		action := behave(r)
		flying.Add(-1)
		if action == "" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`{"action":"` + action + `"}`))
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *checkService) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.texts)
}

func blockRail(id, endpoint string, stages ...string) config.Guardrail {
	return config.Guardrail{ID: id, Name: id, Mode: "block", Stages: stages, Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: endpoint}}
}

// signalHandler calls seen when a record with message is logged.
type signalHandler struct {
	slog.Handler
	message string
	seen    func()
}

func (h signalHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.message {
		h.seen()
	}
	return h.Handler.Handle(ctx, r)
}

// concurrentLab is a gateway in front of a chat upstream that counts its
// calls and answers a fixed JSON answer.
type concurrentLab struct {
	s        *Server
	c        *config.Config
	upstream atomic.Int64
	events   func() []map[string]any
	// moderate, when set, runs before the upstream answers a moderation.
	moderate func(r *http.Request)
}

func newConcurrentLab(t *testing.T) *concurrentLab {
	t.Helper()
	lab := &concurrentLab{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/moderations") {
			if lab.moderate != nil {
				lab.moderate(r)
			}
			_, _ = w.Write([]byte(`{"id":"modr","model":"omni","results":[{"flagged":false,"categories":{},"category_scores":{}}]}`))
			return
		}
		lab.upstream.Add(1)
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"the answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`))
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	lab.events = attachEvents(t, lab.s)
	lab.c = lab.s.config.Load()
	lab.c.Features["guardrails"] = true
	return lab
}

func (lab *concurrentLab) rails(t *testing.T, together bool, rails ...config.Guardrail) {
	t.Helper()
	lab.c.Features[config.ConcurrentChecksFlag] = together
	lab.c.Guardrails = rails
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func (lab *concurrentLab) chat(text string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": "public", "messages": []map[string]string{{"role": "user", "content": text}}})
	return call(lab.s, "POST", "/v1/chat/completions", testToken, string(body))
}

// lastRails is the guardrail record of the latest client request. Reading
// the events closes their writer, so the lab gets a new one for the
// requests that follow.
func (lab *concurrentLab) lastRails(t *testing.T) []map[string]any {
	t.Helper()
	all := eventRails(t, lab.events())
	lab.events = attachEvents(t, lab.s)
	if len(all) == 0 {
		t.Fatal("no request event")
	}
	return all[len(all)-1]
}

// meet returns a behaviour that holds each call until n calls are in
// flight at once: only checks made together ever get an answer.
func meet(t *testing.T, n int) func(r *http.Request) string {
	arrived, all := make(chan struct{}, n), make(chan struct{})
	go func() {
		for range n {
			<-arrived
		}
		close(all)
	}()
	return func(r *http.Request) string {
		arrived <- struct{}{}
		if !testwait.Hold(t, r, all, "every check of the stage to be in flight") {
			return ""
		}
		return "NONE"
	}
}

// With guardrail_concurrent_checks the block checks of a stage are in
// flight at once, on input and on output; without it they run one after
// the other, as before.
func TestConcurrentChecksAreInFlightTogether(t *testing.T) {
	for _, stage := range []string{"input", "output"} {
		lab := newConcurrentLab(t)
		var peak, flying atomic.Int32
		// Three services that answer only once all three were called.
		together := meet(t, 3)
		a, b, c := newCheckService(t, &peak, &flying, together), newCheckService(t, &peak, &flying, together), newCheckService(t, &peak, &flying, together)
		lab.rails(t, true, blockRail("a", a.URL, stage), blockRail("b", b.URL, stage), blockRail("c", c.URL, stage))
		if got := lab.chat("hello"); got.Code != 200 || !strings.Contains(got.Body.String(), "the answer") || peak.Load() != 3 {
			t.Fatalf("%s, together: %d %s peak=%d", stage, got.Code, got.Body, peak.Load())
		}
		rails := lab.lastRails(t)
		for _, id := range []string{"a", "b", "c"} {
			if outcome, _ := railOutcome(rails, id, stage); outcome != "passed" {
				t.Fatalf("%s, together: %s recorded %q in %v", stage, id, outcome, rails)
			}
		}

		// Off: never two in flight, and the same records.
		peak.Store(0)
		one := func(*http.Request) string { return "NONE" }
		a, b, c = newCheckService(t, &peak, &flying, one), newCheckService(t, &peak, &flying, one), newCheckService(t, &peak, &flying, one)
		lab.rails(t, false, blockRail("a", a.URL, stage), blockRail("b", b.URL, stage), blockRail("c", c.URL, stage))
		if got := lab.chat("hello"); got.Code != 200 || peak.Load() != 1 || a.calls()+b.calls()+c.calls() != 3 {
			t.Fatalf("%s, one by one: %d peak=%d", stage, got.Code, peak.Load())
		}
		rails = lab.lastRails(t)
		for _, id := range []string{"a", "b", "c"} {
			if outcome, _ := railOutcome(rails, id, stage); outcome != "passed" {
				t.Fatalf("%s, one by one: %s recorded %q", stage, id, outcome)
			}
		}
	}
}

// A moderation alias, an internal call of the gateway as the caller, is
// made together with the other checks like any of them.
func TestConcurrentChecksIncludeAModerationAlias(t *testing.T) {
	lab := newConcurrentLab(t)
	var peak, flying atomic.Int32
	together := meet(t, 2)
	lab.moderate = func(r *http.Request) { together(r) }
	service := newCheckService(t, &peak, &flying, together)
	lab.c.Models = append(lab.c.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	addTestTextPrices(lab.c, "a", "omni-moderation-latest")
	lab.rails(t, true, config.Guardrail{ID: "moderation", Name: "Moderation", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}, blockRail("service", service.URL))
	if got := lab.chat("plan a picnic"); got.Code != 200 || lab.upstream.Load() != 1 {
		t.Fatalf("moderation with a service: %d %s", got.Code, got.Body)
	}
	rails := lab.lastRails(t)
	for _, id := range []string{"moderation", "service"} {
		if outcome, _ := railOutcome(rails, id, "input"); outcome != "passed" {
			t.Fatalf("%s recorded %q in %v", id, outcome, rails)
		}
	}
}

// A request its quota admission is certain to refuse is answered before
// the first moderation check, as before. Together, nothing of the run was
// sent, so every check of it is incomplete; one by one, the checks before
// the moderation ran and keep their outcome.
func TestConcurrentChecksQuotaPrecheckLeavesTheRunIncomplete(t *testing.T) {
	lab := newConcurrentLab(t)
	var peak, flying atomic.Int32
	service := newCheckService(t, &peak, &flying, func(*http.Request) string { return "NONE" })
	lab.c.Models = append(lab.c.Models, config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	addTestTextPrices(lab.c, "a", "omni-moderation-latest")
	rails := []config.Guardrail{blockRail("service", service.URL), {ID: "moderation", Name: "Moderation", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	for together, want := range map[bool]string{true: "service=incomplete moderation=incomplete", false: "service=passed moderation=incomplete"} {
		lab.rails(t, together, rails...)
		u := &usageState{}
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, u))
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"hello"}]}`), &body)
		prechecks := 0
		if lab.s.applyInputGuardrails(httptest.NewRecorder(), r, []string{"public"}, "chat", body, func(time.Duration) bool { prechecks++; return false }) {
			t.Fatalf("together=%v: the refused request went on", together)
		}
		var got []string
		for _, g := range u.guardrails {
			got = append(got, g.ID+"="+g.Outcome)
		}
		if strings.Join(got, " ") != want || prechecks != 1 || service.calls() != map[bool]int{true: 0, false: 1}[together] {
			t.Fatalf("together=%v: recorded %v (want %s), prechecks %d, service calls %d", together, got, want, prechecks, service.calls())
		}
		service = newCheckService(t, &peak, &flying, func(*http.Request) string { return "NONE" })
		rails[0] = blockRail("service", service.URL)
	}
}

// The first refusal wins whatever its place in the list: the checks still
// running are cancelled and recorded as incomplete, a check that had
// already answered keeps its own outcome, the provider is never called on
// input, and a monitor the refusal cut off is incomplete, as before.
func TestConcurrentChecksFirstRefusalWins(t *testing.T) {
	lab := newConcurrentLab(t)
	var peak, flying atomic.Int32
	gone := func(r *http.Request) string {
		// Never answers: it returns when the gateway cancels the call.
		testwait.Gone(t, r)
		return ""
	}
	// The blocker answers only once the gateway has settled the failing
	// check, which it says in its log.
	failed := make(chan struct{})
	lab.s.log = slog.New(signalHandler{Handler: slog.NewTextHandler(io.Discard, nil), message: "guardrail_provider_failed", seen: sync.OnceFunc(func() { close(failed) })})
	slow := newCheckService(t, &peak, &flying, gone)
	fails := newCheckService(t, &peak, &flying, func(*http.Request) string { return "" })
	blocks := newCheckService(t, &peak, &flying, func(r *http.Request) string {
		testwait.Hold(t, r, failed, "the failing check to answer")
		return "BLOCKED"
	})
	watch := newCheckService(t, &peak, &flying, func(*http.Request) string { return "NONE" })
	allowed := blockRail("fails-open", fails.URL)
	allowed.Provider.OnError = "allow"
	monitor := blockRail("watch", watch.URL)
	monitor.Mode = "monitor"
	lab.rails(t, true, blockRail("slow", slow.URL), allowed, blockRail("blocks", blocks.URL), monitor)
	got := lab.chat("hello")
	if got.Code != 400 || !strings.Contains(got.Body.String(), "Request blocked by guardrail blocks") || lab.upstream.Load() != 0 || watch.calls() != 0 {
		t.Fatalf("first block: %d %s upstream=%d", got.Code, got.Body, lab.upstream.Load())
	}
	rails := lab.lastRails(t)
	for id, want := range map[string]string{"slow": "incomplete", "fails-open": "error_allowed", "blocks": "blocked", "watch": "incomplete"} {
		if outcome, _ := railOutcome(rails, id, "input"); outcome != want {
			t.Fatalf("%s recorded %q, want %q, in %v", id, outcome, want, rails)
		}
	}

	// A required check that fails refuses too (503), and cuts the rest.
	slow = newCheckService(t, &peak, &flying, gone)
	fails = newCheckService(t, &peak, &flying, func(*http.Request) string { return "" })
	lab.rails(t, true, blockRail("slow", slow.URL), blockRail("required", fails.URL))
	got = lab.chat("hello")
	if got.Code != 503 || !strings.Contains(got.Body.String(), "guardrail_unavailable") || lab.upstream.Load() != 0 {
		t.Fatalf("required check failed: %d %s", got.Code, got.Body)
	}
	rails = lab.lastRails(t)
	if slowOutcome, _ := railOutcome(rails, "slow", "input"); slowOutcome != "incomplete" {
		t.Fatalf("slow recorded %q in %v", slowOutcome, rails)
	}
	if outcome, _ := railOutcome(rails, "required", "input"); outcome != "unavailable" {
		t.Fatalf("required recorded %q in %v", outcome, rails)
	}

	// On output the block replaces the answer with the refusal, and the
	// check it cut short is incomplete.
	slow = newCheckService(t, &peak, &flying, gone)
	blocks = newCheckService(t, &peak, &flying, func(*http.Request) string { return "BLOCKED" })
	lab.rails(t, true, blockRail("slow", slow.URL, "output"), blockRail("blocks", blocks.URL, "output"))
	got = lab.chat("hello")
	if got.Code != 200 || strings.Contains(got.Body.String(), "the answer") || !strings.Contains(got.Body.String(), "content_filter") {
		t.Fatalf("output block: %d %s", got.Code, got.Body)
	}
	rails = lab.lastRails(t)
	if a, _ := railOutcome(rails, "slow", "output"); a != "incomplete" {
		t.Fatalf("slow recorded %q in %v", a, rails)
	}
	if b, findings := railOutcome(rails, "blocks", "output"); b != "blocked" || findings != 1 {
		t.Fatalf("blocks recorded %q %v in %v", b, findings, rails)
	}
}

// A check that rewrites the text keeps its place: the checks before it are
// made together on the text as sent, the ones after it on what it left.
func TestConcurrentChecksKeepARewriteInItsPlace(t *testing.T) {
	lab := newConcurrentLab(t)
	var peak, flying atomic.Int32
	before := meet(t, 2)
	after := meet(t, 2)
	a, b := newCheckService(t, &peak, &flying, before), newCheckService(t, &peak, &flying, before)
	c, d := newCheckService(t, &peak, &flying, after), newCheckService(t, &peak, &flying, after)
	analyzer := newSpanAnalyzer(t, map[string]string{"Maria Silva": "PERSON"})
	lab.c.Features[config.PresidioMaskFlag] = true
	lab.rails(t, true, blockRail("a", a.URL), blockRail("b", b.URL), presidioMaskRail(analyzer.URL), blockRail("c", c.URL), blockRail("d", d.URL))
	if got := lab.chat("Maria Silva chegou"); got.Code != 200 || got.Header().Get("X-Gateway-Guardrails") != "names=1" || peak.Load() != 2 {
		t.Fatalf("rewrite between two runs: %d %q peak=%d", got.Code, got.Header().Get("X-Gateway-Guardrails"), peak.Load())
	}
	for name, svc := range map[string]*checkService{"a": a, "b": b} {
		if svc.calls() != 1 || svc.texts[0][0] != "Maria Silva chegou" {
			t.Fatalf("%s read %q", name, svc.texts)
		}
	}
	for name, svc := range map[string]*checkService{"c": c, "d": d} {
		if svc.calls() != 1 || svc.texts[0][0] != "[REDACTED:PERSON] chegou" {
			t.Fatalf("%s read %q", name, svc.texts)
		}
	}
}

// A stream's window is read by its block checks together, and a block in
// one of them ends the stream.
func TestConcurrentChecksReadAStreamWindowTogether(t *testing.T) {
	var peak, flying atomic.Int32
	together := meet(t, 2)
	a, b := newCheckService(t, &peak, &flying, together), newCheckService(t, &peak, &flying, together)
	guard := func(rails ...config.Guardrail) *streamGuard {
		s := fixture(t, "http://127.0.0.1:1/v1")
		c := s.config.Load()
		c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"], c.Features[config.ConcurrentChecksFlag] = true, true, true, true
		c.Guardrails = rails
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		return s.newStreamGuard(httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", "chat")
	}
	g := guard(blockRail("a", a.URL, "output"), blockRail("b", b.URL, "output"))
	out := run(t, g, chatStream("One short answer. "), 4096)
	if chatText(t, out) != "One short answer. " || peak.Load() != 2 {
		t.Fatalf("window: %q peak=%d", out, peak.Load())
	}
	slow := newCheckService(t, &peak, &flying, func(r *http.Request) string { testwait.Gone(t, r); return "" })
	blocks := newCheckService(t, &peak, &flying, func(*http.Request) string { return "BLOCKED" })
	g = guard(blockRail("slow", slow.URL, "output"), blockRail("blocks", blocks.URL, "output"))
	out = run(t, g, chatStream("One short answer. "), 4096)
	if strings.Contains(string(out), "One short answer") || !strings.Contains(string(out), "guardrail_blocked_output") || g.blocked != "blocks" || g.checked["slow"] {
		t.Fatalf("window block: %q blocked=%q", out, g.blocked)
	}
}

// A check that panics on its own goroutine never passes: it is a check
// that did not run, whatever on_error says.
func TestConcurrentChecksTreatAPanicAsAFailedCheck(t *testing.T) {
	lab := newConcurrentLab(t)
	// A rail without a provider is not a provider check: reading its
	// settings panics, as a defect in a check would.
	broken := config.Guardrail{ID: "broken"}
	var peak, flying atomic.Int32
	fine := newCheckService(t, &peak, &flying, func(*http.Request) string { return "NONE" })
	var errs []error
	settled := lab.s.checkTogether(context.Background(), []config.Guardrail{broken, blockRail("fine", fine.URL)}, []string{"text"}, func(config.Guardrail) guardCall { return guardCall{} },
		func(rail, n int, _ []string, err error) bool {
			if rail == 0 {
				errs = append(errs, err)
			}
			return false
		})
	if len(errs) != 1 || errs[0] != errGuardrailCheckPanicked || !settled[0] || !settled[1] {
		t.Fatalf("panic verdict %v settled %v", errs, settled)
	}
}

// TestConcurrentChecksLatency measures what the flag buys with two slow
// stand-ins: each holds its answer for the same delay, so one after the
// other the stage waits for both and together for one. The figures are
// logged; the assertions are the two bounds that do not depend on the
// machine (the sum when one by one, less than the sum when together).
func TestConcurrentChecksLatency(t *testing.T) {
	const delay = 200 * time.Millisecond
	lab := newConcurrentLab(t)
	var peak, flying atomic.Int32
	held := func(r *http.Request) string {
		testwait.Hold(t, r, time.After(delay), "the stand-in's delay")
		return "NONE"
	}
	a, b := newCheckService(t, &peak, &flying, held), newCheckService(t, &peak, &flying, held)
	measure := func(together bool) time.Duration {
		lab.rails(t, together, blockRail("a", a.URL), blockRail("b", b.URL))
		best := time.Duration(0)
		for range 5 {
			started := time.Now()
			if got := lab.chat("hello"); got.Code != 200 {
				t.Fatalf("together=%v: %d %s", together, got.Code, got.Body)
			}
			if took := time.Since(started); best == 0 || took < best {
				best = took
			}
		}
		return best
	}
	oneByOne, atOnce := measure(false), measure(true)
	t.Logf("two checks of %v each: one by one %v, together %v (best of 5)", delay, oneByOne.Round(time.Millisecond), atOnce.Round(time.Millisecond))
	if oneByOne < 2*delay || atOnce < delay || atOnce >= 2*delay {
		t.Fatalf("one by one %v (want at least %v), together %v (want %v to under %v)", oneByOne, 2*delay, atOnce, delay, 2*delay)
	}
}

// TestConcurrentChecksFlagKeepsTheUsageRecordPostgres is the data-integrity
// evidence of guardrail_concurrent_checks: the same request under the same
// two provider checks records the same usage row (the 11 input and 7
// output tokens the upstream reported) and the same guardrail outcomes
// with the flag on and off. Only when the checks are made differs.
func TestConcurrentChecksFlagKeepsTheUsageRecordPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	lab := newConcurrentLab(t)
	lab.s.SetStore(db, 0)
	t.Setenv("TEST_CONCURRENT_CHECKS_DATABASE_URL", url)
	lab.c.Storage.DatabaseURLEnv = "TEST_CONCURRENT_CHECKS_DATABASE_URL"
	lab.c.Features["usage_analytics"] = true
	var peak, flying atomic.Int32
	pass := func(*http.Request) string { return "NONE" }
	a, b := newCheckService(t, &peak, &flying, pass), newCheckService(t, &peak, &flying, pass)
	outcomes := map[bool]string{}
	for _, on := range []bool{true, false} {
		lab.rails(t, on, blockRail("a", a.URL), blockRail("b", b.URL))
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hello"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", map[bool]string{true: "concurrentchecks-on", false: "concurrentchecks-off"}[on])
		w := httptest.NewRecorder()
		lab.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("flag %v: %d %s", on, w.Code, w.Body)
		}
		rails := lab.lastRails(t)
		oa, _ := railOutcome(rails, "a", "input")
		ob, _ := railOutcome(rails, "b", "input")
		outcomes[on] = oa + "/" + ob
	}
	if outcomes[true] != "passed/passed" || outcomes[false] != outcomes[true] {
		t.Fatalf("outcomes %v", outcomes)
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
		q, err := conn.Query(ctx, `SELECT request_id, model||'/'||coalesce(input_tokens,-1)::text||'/'||coalesce(output_tokens,-1)::text FROM gateway_usage_events WHERE request_id LIKE 'concurrentchecks-%'`)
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
	if rows["concurrentchecks-on"] != "public/11/7" || rows["concurrentchecks-off"] != rows["concurrentchecks-on"] {
		t.Fatalf("usage rows %v", rows)
	}
}

// A judge that another check's refusal cuts short decided nothing: the
// request answers at once with the block, records the judge as incomplete,
// and the evaluator gets no result for it (a later check that ran does).
func TestConcurrentChecksCutAJudgeShortPostgres(t *testing.T) {
	l := newRouteExperimentLab(t, false)
	var peak, flying atomic.Int32
	blocks := newCheckService(t, &peak, &flying, func(*http.Request) string { return "BLOCKED" })
	judge := config.Guardrail{ID: "no-cards", Name: "No cards", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID}}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[evaltypes.JudgeGuardrailsFlag], c.Features[config.ConcurrentChecksFlag] = true, true
		c.Guardrails = []config.Guardrail{judge, blockRail("blocks", blocks.URL)}
	})
	events := attachEvents(t, l.s)
	// The judge model takes two seconds; the service blocks at once.
	l.up.set(2 * time.Second)
	started := time.Now()
	got := l.send(testToken, "POST", "/v1/chat/completions", "cut-1", l.chatBody("hello"))
	if got.Code != 400 || !strings.Contains(got.Body.String(), "Request blocked by guardrail blocks") || time.Since(started) > 1500*time.Millisecond {
		t.Fatal("a block while the judge is answering", got.Code, time.Since(started), got.Body.String())
	}
	var rails []map[string]any
	for _, e := range events() {
		if e["request_id"] == "cut-1" {
			list, _ := e["guardrails"].([]any)
			for _, item := range list {
				rails = append(rails, item.(map[string]any))
			}
		}
	}
	if outcome, _ := railOutcome(rails, "no-cards", "input"); outcome != "incomplete" {
		t.Fatalf("the judge recorded %q in %v", outcome, rails)
	}
	if outcome, _ := railOutcome(rails, "blocks", "input"); outcome != "blocked" {
		t.Fatalf("the service recorded %q in %v", outcome, rails)
	}
	// A later request the judge does answer gets its result; the cut one
	// never does.
	l.up.set(0)
	l.setGuardrail(judge)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "cut-2", l.chatBody("hello")); got.Code != 200 {
		t.Fatal("the judge alone", got.Code, got.Body.String())
	}
	l.waitFor("the later result", func() bool { return l.guardResults(l.acmeEv.ID)["cut-2"].Status != "" })
	if r, ok := l.guardResults(l.acmeEv.ID)["cut-1"]; ok {
		t.Fatalf("a judge that was cut short wrote a result: %+v %s", r, r.Metadata)
	}
}
