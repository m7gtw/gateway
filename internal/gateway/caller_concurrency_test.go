package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

const secondConcurrencyToken = "gw_test_second_token_with_enough_entropy"

// concurrencyUpstream answers chat completions. A request whose prompt is
// "hold" signals entered and waits for release (or for its own
// cancellation); "fail" gets a provider error; the model "small" refuses
// with a context-window error so the alias falls back to "big".
type concurrencyUpstream struct {
	entered     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	server      *httptest.Server
}

func (u *concurrencyUpstream) unblock() { u.releaseOnce.Do(func() { close(u.release) }) }

func newConcurrencyUpstream(t *testing.T) *concurrencyUpstream {
	t.Helper()
	u := &concurrencyUpstream{entered: make(chan struct{}, 16), release: make(chan struct{})}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompt := ""
		if len(body.Messages) > 0 {
			prompt = body.Messages[0].Content
		}
		switch {
		case body.Model == "small":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":"context_length_exceeded","message":"maximum context length"}}`))
			return
		case prompt == "fail":
			w.WriteHeader(500)
			return
		}
		hold := prompt == "hold"
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n")
			w.(http.Flusher).Flush()
		}
		if hold {
			u.entered <- struct{}{}
			holdLimit := testwait.NewDeadline(t, r, "u.release")
			defer holdLimit.Stop()
			select {
			case <-u.release:
			case <-r.Context().Done():
				return
			case <-holdLimit.C:
			}
		}
		if body.Stream {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	// Unblock before closing: Close waits for the handlers it serves.
	t.Cleanup(func() { u.unblock(); u.server.Close() })
	return u
}

// concurrencyFixture is a gateway in front of the upstream, served over a
// real listener so a client going away cancels its request, with a second
// key of the same team.
func concurrencyFixture(t *testing.T, policies ...config.RatePolicy) (*Server, *config.Config, *concurrencyUpstream, *httptest.Server) {
	t.Helper()
	u := newConcurrencyUpstream(t)
	s := fixture(t, u.server.URL+"/v1")
	c := s.config.Load()
	c.Features["concurrency_limits"] = true
	c.Features["semantic_fallbacks"] = true
	c.Keys[0].Team = "t1"
	c.Keys[0].AllowedModels = []string{"public", "big"}
	hash := sha256.Sum256([]byte(secondConcurrencyToken))
	c.Keys = append(c.Keys, config.Key{ID: "second", Principal: "app2", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), Team: "t1", AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	c.Models = append(c.Models, config.Model{ID: "big", Targets: []config.Target{{Provider: "a", Model: "big"}}})
	addTestTextPrices(c, "a", "big")
	c.RatePolicies = policies
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { u.unblock(); srv.Close() })
	return s, c, u, srv
}

func concurrencyRequest(ctx context.Context, t *testing.T, srv *httptest.Server, token, model, prompt string, stream bool) (*http.Response, error) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"model": model, "stream": stream, "messages": []map[string]string{{"role": "user", "content": prompt}}})
	r, err := http.NewRequestWithContext(ctx, "POST", srv.URL+"/v1/chat/completions", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	return srv.Client().Do(r)
}

// finished runs one request to its end and returns its status and body.
func finished(t *testing.T, srv *httptest.Server, token, model, prompt string, stream bool) (int, http.Header, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := concurrencyRequest(ctx, t, srv, token, model, prompt, stream)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func waitEntered(t *testing.T, u *concurrencyUpstream) {
	t.Helper()
	select {
	case <-u.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the held request never reached the provider")
	}
}

func inFlight(s *Server, c *config.Config, id string) int {
	for _, v := range s.concurrencyStatuses(c) {
		if v.ID == id {
			return v.InFlight
		}
	}
	return -1
}

func waitInFlight(t *testing.T, s *Server, c *config.Config, id string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for inFlight(s, c, id) != want {
		if time.Now().After(deadline) {
			t.Fatalf("policy %s: in flight %d, want %d", id, inFlight(s, c, id), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func assertConcurrencyRefused(t *testing.T, label string, status int, h http.Header, body, subject string) {
	t.Helper()
	var p struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &p)
	if status != 429 || p.Error.Code != "concurrency_limit_exceeded" || h.Get("Retry-After") != "1" || !strings.Contains(p.Error.Message, "for this "+subject) {
		t.Fatalf("%s: want 429 concurrency_limit_exceeded for the %s with Retry-After, got %d %q %s", label, subject, status, h.Get("Retry-After"), body)
	}
}

// held starts a request that the provider holds, and returns a function
// that releases the provider and checks the request's answer.
func held(t *testing.T, srv *httptest.Server, u *concurrencyUpstream, token string, stream bool) func() {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := concurrencyRequest(ctx, t, srv, token, "public", "hold", stream)
		if err != nil {
			done <- err.Error()
			return
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			done <- res.Status + " " + string(b)
			return
		}
		if stream && !strings.Contains(string(b), "[DONE]") {
			done <- "stream did not end: " + string(b)
			return
		}
		done <- ""
	}()
	waitEntered(t, u)
	return func() {
		t.Helper()
		u.unblock()
		if msg := <-done; msg != "" {
			t.Fatal("held request:", msg)
		}
	}
}

func TestConcurrencyKeyCapRefusesAndReleasesAfterAnswerAndStream(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := map[bool]string{false: "answer", true: "stream"}[stream]
		t.Run(name, func(t *testing.T) {
			s, c, u, srv := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
			finish := held(t, srv, u, testToken, stream)
			waitInFlight(t, s, c, "key_cap", 1)
			status, h, body := finished(t, srv, testToken, "public", "hi", stream)
			assertConcurrencyRefused(t, "second request of the key", status, h, body, "key")
			// Another key of the team has no cap of its own.
			if status, _, body := finished(t, srv, secondConcurrencyToken, "public", "hi", stream); status != 200 {
				t.Fatalf("a key without a cap: %d %s", status, body)
			}
			finish()
			waitInFlight(t, s, c, "key_cap", 0)
			if status, _, body := finished(t, srv, testToken, "public", "hi", stream); status != 200 {
				t.Fatalf("after the %s ended: %d %s", name, status, body)
			}
			waitInFlight(t, s, c, "key_cap", 0)
		})
	}
}

func TestConcurrencyReleasedAfterProviderErrorAndClientCancel(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
	for i := 0; i < 3; i++ {
		if status, _, body := finished(t, srv, testToken, "public", "fail", false); status < 500 {
			t.Fatalf("provider error %d: %d %s", i, status, body)
		}
	}
	waitInFlight(t, s, c, "key_cap", 0)

	// A client that goes away mid-stream gives its slot back although the
	// provider never finishes.
	ctx, cancel := context.WithCancel(context.Background())
	res, err := concurrencyRequest(ctx, t, srv, testToken, "public", "hold", true)
	if err != nil {
		t.Fatal(err)
	}
	waitEntered(t, u)
	line, _ := bufio.NewReader(res.Body).ReadString('\n')
	if !strings.HasPrefix(line, "data:") {
		t.Fatalf("the stream did not start: %q", line)
	}
	waitInFlight(t, s, c, "key_cap", 1)
	cancel()
	res.Body.Close()
	waitInFlight(t, s, c, "key_cap", 0)
	if status, _, body := finished(t, srv, testToken, "public", "hi", true); status != 200 {
		t.Fatalf("after the client went away: %d %s", status, body)
	}
}

func TestConcurrencyTeamCapIsSharedByItsKeys(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t, config.RatePolicy{ID: "team_cap", Subject: "team", SubjectID: "t1", MaxConcurrent: 1})
	finish := held(t, srv, u, testToken, true)
	waitInFlight(t, s, c, "team_cap", 1)
	status, h, body := finished(t, srv, secondConcurrencyToken, "public", "hi", false)
	assertConcurrencyRefused(t, "another key of the team", status, h, body, "team")
	// A key outside the team is not counted.
	c.Keys[1].Team = "t2"
	if status, _, body := finished(t, srv, secondConcurrencyToken, "public", "hi", false); status != 200 {
		t.Fatalf("a key of another team: %d %s", status, body)
	}
	finish()
	waitInFlight(t, s, c, "team_cap", 0)
}

func TestConcurrencyKeyAndTeamCapsBothApply(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t,
		config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 5},
		config.RatePolicy{ID: "team_cap", Subject: "team", SubjectID: "t1", MaxConcurrent: 1})
	finish := held(t, srv, u, testToken, false)
	waitInFlight(t, s, c, "key_cap", 1)
	waitInFlight(t, s, c, "team_cap", 1)
	status, h, body := finished(t, srv, testToken, "public", "hi", false)
	assertConcurrencyRefused(t, "the key is under its cap but the team is full", status, h, body, "team")
	// A refused request takes no slot of the cap it did fit.
	if got := inFlight(s, c, "key_cap"); got != 1 {
		t.Fatalf("a refused request kept a key slot: %d", got)
	}
	finish()
	waitInFlight(t, s, c, "key_cap", 0)
	waitInFlight(t, s, c, "team_cap", 0)
}

// A semantic fallback runs inside the client's request, which already holds
// its slot: with a cap of one it must neither be refused nor wait for it.
func TestConcurrencySemanticFallbackDoesNotCountTwice(t *testing.T) {
	s, c, _, srv := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
	c.Models[0].Targets = []config.Target{{Provider: "a", Model: "small"}}
	addTestTextPrices(c, "a", "small")
	c.Models[0].ContextWindowFallback = "big"
	status, h, body := finished(t, srv, testToken, "public", "hi", false)
	if status != 200 || h.Get("X-Gateway-Fallback") != "context_window:big" || h.Get("X-Gateway-Fallback-Refused") != "" {
		t.Fatalf("fallback under a cap of one: %d %q %q %s", status, h.Get("X-Gateway-Fallback"), h.Get("X-Gateway-Fallback-Refused"), body)
	}
	waitInFlight(t, s, c, "key_cap", 0)
}

// The gateway's own in-process calls (evaluations, guardrails, cache
// embeddings, Ask AI, batch lines) take no slot. A call with the client's
// own credential outside a counted request of that key takes one; inside
// such a request (vector store embeddings and OCR) it is part of that
// request (withCountedParent, TestVectorStoreRequestCountsOncePostgres).
func TestConcurrencyInternalCallsAreExempt(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
	finish := held(t, srv, u, testToken, false)
	waitInFlight(t, s, c, "key_cap", 1)
	body := []byte(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
	if rec := s.internalCall(context.Background(), "POST", "/v1/chat/completions", body, &c.Keys[0], "own-work"); rec.Code != 200 {
		t.Fatalf("in-process call at the cap: %d %s", rec.Code, rec.Body.String())
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body))).WithContext(withInternalOrigin(context.Background()))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), "concurrency_limit_exceeded") {
		t.Fatalf("call with the client's credential at the cap: %d %s", rec.Code, rec.Body.String())
	}
	// A vector store file's OCR relays that refusal with its Retry-After.
	c.Features["ocr"] = true
	outer := httptest.NewRequest("POST", "/v1/vector_stores/vs/files", nil)
	outer.Header.Set("Authorization", "Bearer "+testToken)
	relayed := httptest.NewRecorder()
	if _, ok := s.ocrText(relayed, outer, "image/png", []byte{1}); ok || relayed.Code != 429 || relayed.Header().Get("Retry-After") != "1" || !strings.Contains(relayed.Body.String(), "concurrency_limit_exceeded") {
		t.Fatalf("OCR refusal relayed as %d %q %s", relayed.Code, relayed.Header().Get("Retry-After"), relayed.Body.String())
	}
	if got := inFlight(s, c, "key_cap"); got != 1 {
		t.Fatalf("an in-process call took a slot: %d", got)
	}
	finish()
	waitInFlight(t, s, c, "key_cap", 0)
}

// panicWriter fails the first body write, as a broken connection or a
// defect in a writer would.
type panicWriter struct {
	header   http.Header
	panicked bool
}

func (w *panicWriter) Header() http.Header { return w.header }
func (w *panicWriter) WriteHeader(int)     {}
func (w *panicWriter) Write(b []byte) (int, error) {
	if !w.panicked {
		w.panicked = true
		panic("write failed")
	}
	return len(b), nil
}

func TestConcurrencyReleasedAfterPanic(t *testing.T) {
	s, c, _, _ := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := &panicWriter{header: http.Header{}}
	func() {
		defer func() { _ = recover() }()
		s.Handler().ServeHTTP(w, r)
	}()
	if !w.panicked {
		t.Fatal("the writer never failed")
	}
	if got := inFlight(s, c, "key_cap"); got != 0 {
		t.Fatalf("a panicking request kept its slot: %d", got)
	}
}

func TestConcurrencyFlagOffAndSecondAdmissionOfOneRequest(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t, config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1})
	c.Features["concurrency_limits"] = false
	finish := held(t, srv, u, testToken, false)
	if status, _, body := finished(t, srv, testToken, "public", "hi", false); status != 200 {
		t.Fatalf("flag off: %d %s", status, body)
	}
	finish()

	// A handler that admits its caller twice holds one slot, not two.
	c.Features["concurrency_limits"] = true
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	usage := &usageState{}
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), usageContextKey{}, usage), configContextKey{}, c))
	for i := 0; i < 2; i++ {
		if !s.admitConcurrency(httptest.NewRecorder(), r, &c.Keys[0]) {
			t.Fatalf("admission %d refused the request because of itself", i)
		}
	}
	if got := inFlight(s, c, "key_cap"); got != 1 {
		t.Fatalf("one request holds %d slots", got)
	}
	usage.releaseConcurrency()
	usage.releaseConcurrency()
	if got := inFlight(s, c, "key_cap"); got != 0 {
		t.Fatalf("released twice: %d", got)
	}
}

func TestConcurrencyMetricsAndRPMOnlyPolicies(t *testing.T) {
	s, c, u, srv := concurrencyFixture(t,
		config.RatePolicy{ID: "key_cap", Subject: "key", SubjectID: "test", MaxConcurrent: 1},
		config.RatePolicy{ID: "rpm_only", Subject: "team", SubjectID: "t1", RPM: 60})
	finish := held(t, srv, u, testToken, false)
	waitInFlight(t, s, c, "key_cap", 1)
	if status, _, _ := finished(t, srv, testToken, "public", "hi", false); status != 429 {
		t.Fatalf("second request: %d", status)
	}
	res, err := srv.Client().Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	metrics := string(b)
	for _, line := range []string{`gateway_caller_concurrency_in_flight{subject="key"} 1`, `gateway_caller_concurrency_in_flight{subject="team"} 0`, `gateway_caller_concurrency_admission_total{result="admitted"} 1`, `gateway_caller_concurrency_admission_total{result="refused"} 1`} {
		if !strings.Contains(metrics, line+"\n") {
			t.Fatalf("metrics lack %q", line)
		}
	}
	finish()
	// An RPM-only policy is no cap, and a max_concurrent-only policy has
	// no minute counter.
	if got := inFlight(s, c, "rpm_only"); got != -1 {
		t.Fatalf("rpm-only policy listed as a cap: %d", got)
	}
	c.Features["rate_limits"] = true
	for _, p := range rpmPolicies(c, &c.Keys[0], nil) {
		if p.ID == "key_cap" {
			t.Fatal("a max_concurrent-only policy got a minute counter")
		}
	}
}
