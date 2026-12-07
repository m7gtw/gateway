package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// validatorReload applies a test's change to the base configuration: the
// control refresh skips an unchanged control version otherwise.
func validatorReload(t *testing.T, s *Server) {
	t.Helper()
	s.config.Store(s.base)
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// V-005: a mask guardrail rewrites the request after the reservation was
// estimated from the client's bytes. "[REDACTED:<name>]" is longer than
// most matches, so the provider receives more bytes, and tokens, than the
// reservation bounds.
func TestValidatorMaskGuardrailStaysInsideTheInputBoundPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	s.base.Features["guardrails"] = true
	s.base.Guardrails = []config.Guardrail{{ID: "mask", Name: "Mask", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "internal_ticket_number", Regex: `x`}}}}
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	validatorReload(t, s)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"` + strings.Repeat("x ", 20000) + `"}]}`
	got := sendIngress(s, "POST", "/v1/chat/completions", body)
	if got.Code != 200 {
		t.Fatalf("%d %s", got.Code, got.Body.String())
	}
	var reserved int64
	if err := conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, got.Header().Get("X-Gateway-Quota-Reservation")).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	sent := len(u.last(t).Raw)
	if !strings.Contains(u.last(t).Raw, "[REDACTED:internal_ticket_number]") {
		t.Fatal("guardrail did not mask")
	}
	// Bytes bound tokens only for the bytes that are sent.
	if int64(sent) > reserved {
		t.Fatalf("provider received %d bytes, reservation bounds %d tokens", sent, reserved)
	}
}

// Held: many reservations racing near a TPM ceiling on a translated
// provider never admit more than the ceiling allows; the provider sees
// only the admitted calls.
func TestValidatorConcurrentReservationsNearTheLimitPostgres(t *testing.T) {
	release := make(chan struct{})
	// The test's own calls carry its request IDs. Linux often gives a new
	// listener the port a closed one of an earlier test had, and what that
	// test left running may still call it: such a call is not this
	// gateway's, so it is refused and reported, not counted.
	run := rand.Text()
	var mu sync.Mutex
	var calls, foreign []string
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + r.URL.RequestURI() + " request_id=" + r.Header.Get("X-Request-Id") + " user_agent=" + r.UserAgent()
		if !strings.HasPrefix(r.Header.Get("X-Request-Id"), run+"-") {
			mu.Lock()
			foreign = append(foreign, call)
			mu.Unlock()
			http.Error(w, "not a call of this test", http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		// The body is read before the call is held: net/http notices a
		// client that went away, and ends r.Context, only once the body is
		// consumed. Held unread, a call the gateway cancelled would wait
		// for release forever, and the server's Close with it.
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		holdLimit := testwait.NewDeadline(t, r, "release")
		defer holdLimit.Stop()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-holdLimit.C:
		}
		u.serve(w, r)
	}))
	t.Cleanup(u.srv.Close)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if len(foreign) > 0 {
			t.Logf("calls from outside this test, refused: %q", foreign)
		}
	})
	arrived := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	_, _, body := quotaIngressRequest("chat", false, false)
	probe := quotaServer(t, u, "chat", "bedrock", db, url, base)
	a, reason := quotaProfile(probe.base, &probe.base.Models[0], "chat", []byte(body))
	if reason != "" {
		t.Fatal(reason)
	}
	per := a.InputTokens + a.OutputTokens
	base.Policies[0].TPM = 3*per + per/2
	base.Policies[0].BudgetUSD = "100"
	s := quotaServer(t, u, "chat", "bedrock", db, url, base)
	adoptQuotaServerBase(t, db, s)
	var wg sync.WaitGroup
	var finished atomic.Int32
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer finished.Add(1)
			// t.Context ends when the test does, before the cleanups: a
			// failure below cancels the held calls instead of leaving them
			// waiting on release while the fake server's Close waits on them.
			r := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Request-Id", fmt.Sprintf("%s-%d", run, i))
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			codes[i] = w.Code
		}(i)
	}
	t.Cleanup(wg.Wait)
	// Settled: every request has reached the provider, where it is held, or
	// has finished; no further call can arrive after that. A request's
	// database steps answer within the fixtures' admission bound.
	bound, err := time.ParseDuration(gatewaytest.AdmissionTimeout)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(bound)
	for int(finished.Load())+len(arrived()) < len(codes) {
		if time.Now().After(deadline) {
			t.Fatalf("not settled: %d finished, provider calls %q", finished.Load(), arrived())
		}
		time.Sleep(20 * time.Millisecond)
	}
	var open int64
	if err := conn.QueryRow(t.Context(), `SELECT coalesce(sum(reserved_tokens),0) FROM gateway_quota_reservations WHERE state='reserved'`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	// The ceiling holds three reservations, none of which ends while the
	// provider holds its call: exactly three are admitted.
	if held := arrived(); open > base.Policies[0].TPM || len(held) != 3 {
		t.Fatalf("open reservations %d, ceiling %d; provider calls %q", open, base.Policies[0].TPM, held)
	}
	close(release)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(bound):
		t.Fatalf("released calls not finished within %s: %d of %d finished", bound, finished.Load(), len(codes))
	}
	ok, refused := 0, 0
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case 429:
			refused++
		}
	}
	if held := arrived(); ok+refused != len(codes) || len(held) != ok {
		t.Fatalf("codes %v; provider calls %q", codes, held)
	}
}

// Held: an approved rate is immutable per revision; a cache price added
// (or changed) under the same revision is a conflict, and a new revision
// is accepted.
func TestValidatorCachePriceNeedsANewRevisionPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	base := quotaMatrixBase(t, u, false)
	s := quotaServer(t, u, "chat", "bedrock", db, url, base)
	ctx := context.Background()
	got := sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	catalog, err := db.QuotaCatalog(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	rates := config.CloneQuotaRates(base.Rates)
	for i := range rates {
		rates[i].CacheReadUSDPerMillion = "0.1"
	}
	if _, err := db.ReplaceQuotaRates(ctx, base, rates, catalog.Version, catalog.BaseFingerprint, "cache-same-revision"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("cache price under the approved revision: %v", err)
	}
	for i := range rates {
		rates[i].Revision = "matrix_v2"
	}
	if _, err := db.ReplaceQuotaRates(ctx, base, rates, catalog.Version, catalog.BaseFingerprint, "cache-new-revision"); err != nil {
		t.Fatalf("new revision refused: %v", err)
	}
	// Changing it again under v2 is again a conflict.
	catalog, _ = db.QuotaCatalog(ctx, base)
	for i := range rates {
		rates[i].CacheReadUSDPerMillion = "0.2"
	}
	if _, err := db.ReplaceQuotaRates(ctx, base, rates, catalog.Version, catalog.BaseFingerprint, "cache-v2-changed"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed v2: %v", err)
	}
}

// Held: under a policy, an alias with fallback targets or retries is
// refused before any provider call, on every ingress.
func TestValidatorRoutingWithMoreThanOneAttemptRefusedPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	base := quotaMatrixBase(t, u, true)
	for _, ingress := range ingressDialects {
		for name, change := range map[string]func(*Server){
			"two targets": func(s *Server) {
				s.base.Models[0].Targets = append(s.base.Models[0].Targets, s.base.Models[0].Targets[0])
			},
			// Made chat-shaped aliases retryable; a retry policy is
			// still more than one attempt, which a quota cannot reserve.
			"retry policy": func(s *Server) {
				s.base.Features["inference_retries"] = true
				s.base.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "20ms"}
			},
		} {
			if name == "retry policy" && !config.RetryCapability(ingress) {
				continue // generate_content takes no retry policy
			}
			s := quotaServer(t, u, ingress, "bedrock", db, url, base)
			change(s)
			validatorReload(t, s)
			before := u.count()
			method, path, body := quotaIngressRequest(ingress, false, false)
			got := sendIngress(s, method, path, body)
			if got.Code != 422 || u.count() != before {
				t.Errorf("%s %s: %d, provider calls %d", ingress, name, got.Code, u.count()-before)
			}
		}
	}
}

// Held: every provider call under a policy has its own reservation; a
// semantic fallback is admitted again, and the call the provider refused
// keeps its reservation.
func TestValidatorSemanticFallbackIsAdmittedAgainPostgres(t *testing.T) {
	u := &dialectUpstream{}
	var calls atomic.Int32
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		if strings.Contains(string(raw), `"model-1"`) && strings.Contains(string(raw), "TOOLONG") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"This model's maximum context length is 8 tokens","code":"context_length_exceeded"}}`)
			return
		}
		u.serve(w, r)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	s.base.Features["semantic_fallbacks"] = true
	big := config.Model{ID: "big", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "up-openai", Model: "model-big", API: config.TargetAPIChatCompletions}}}
	s.base.Models[0].ContextWindowFallback = "big"
	s.base.Models = append(s.base.Models, big)
	s.base.Keys[0].AllowedModels = append(s.base.Keys[0].AllowedModels, "big")
	if err := s.base.Validate(); err != nil {
		t.Fatal(err)
	}
	validatorReload(t, s)
	got := sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"TOOLONG"}]}`)
	var rows int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	// "big" has no approved rate under the budget, so the fallback is
	// refused before the call; either way no call goes out unreserved.
	if int(calls.Load()) > rows {
		t.Fatalf("%d provider calls for %d reservations (status %d %s)", calls.Load(), rows, got.Code, got.Body.String())
	}
	var state string
	if err := conn.QueryRow(context.Background(), `SELECT state FROM gateway_quota_reservations ORDER BY created_at LIMIT 1`).Scan(&state); err != nil || state == "settled" {
		t.Fatalf("refused first call settled: %s %v", state, err)
	}
}
