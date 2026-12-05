package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// The journey of a retried request shows each provider send from its
// charge lines, read in the journey's own snapshot after the team filter;
// money follows the valuation permission and the coarse gap narrows to
// timing only.
func TestRequestJourneyUpstreamSendsPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, chargeLineAnswer)
	}))
	defer upstream.Close()
	db, url := isolatedPostgresStore(t)
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	for _, flag := range []string{"usage_analytics", "usage_valuation", "manual_price_catalog", "inference_retries", "durable_usage", "attempt_charge_lines"} {
		c.Features[flag] = true
	}
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: "20ms"}
	c.Storage.DatabaseURLEnv = "TEST_JOURNEY_SENDS_DB"
	t.Setenv("TEST_JOURNEY_SENDS_DB", url)
	s.setBase(c)
	s.SetStore(db, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 {
		t.Fatalf("status %d: %s", got.Code, got.Body.String())
	}
	id := got.Header().Get("X-Request-Id")
	if id == "" {
		t.Fatal("no request ID")
	}

	// Without the option the lines are not read at all.
	plain, err := db.RequestJourney(ctx, id, nil, false)
	if err != nil || len(plain.Events) != 1 || plain.Events[0].ChargeLines != nil {
		t.Fatalf("lines read without the option: %+v %v", plain, err)
	}
	records, err := db.RequestJourney(ctx, id, nil, true)
	if err != nil || len(records.Events) != 1 || len(records.Events[0].ChargeLines) != 2 {
		t.Fatalf("journey lines: %+v %v", records, err)
	}
	team := records.Events[0].Team
	// The team predicate runs before the lines: another team reads nothing.
	if _, err := db.RequestJourney(ctx, id, []string{"someone-else"}, true); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("foreign team: %v", err)
	}
	if scoped, err := db.RequestJourney(ctx, id, []string{team}, true); err != nil || len(scoped.Events[0].ChargeLines) != 2 {
		t.Fatalf("own team: %+v %v", scoped, err)
	}

	view := buildRequestJourney(id, records, journeyVisibility{Valuation: true, Sends: true})
	if len(view.UpstreamSends) != 2 || journeyHasGap(view, "attempt_detail_not_persisted") || !journeyHasGap(view, "attempt_timing_not_persisted") {
		t.Fatalf("sends view: %+v gaps %+v", view.UpstreamSends, view.Gaps)
	}
	first, last := view.UpstreamSends[0], view.UpstreamSends[1]
	if first.Attempt != 1 || first.Outcome != store.LineProviderError || first.Status == nil || *first.Status != 503 || first.Final || first.AmountUSD == nil || *first.AmountUSD != "0" {
		t.Fatalf("first send %+v", first)
	}
	if last.Attempt != 2 || !last.Final || last.Outcome != "answered" || last.State != "known" || last.InputTokens == nil {
		t.Fatalf("last send %+v", last)
	}
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), `"rate"`) || strings.Contains(string(raw), "per_million") {
		t.Fatalf("rate leaked: %s", raw)
	}
	// A logs reader without valuation access sees the sends without money.
	noMoney := buildRequestJourney(id, records, journeyVisibility{Sends: true})
	if len(noMoney.UpstreamSends) != 2 || noMoney.UpstreamSends[0].AmountUSD != nil || noMoney.UpstreamSends[1].InputTokens != nil || noMoney.UpstreamSends[1].State != "" {
		t.Fatalf("money without valuation: %+v", noMoney.UpstreamSends)
	}
	// Flag off: the old view, coarse gap included.
	off := buildRequestJourney(id, records, journeyVisibility{Valuation: true})
	if off.UpstreamSends != nil || !journeyHasGap(off, "attempt_detail_not_persisted") {
		t.Fatalf("flag off view: %+v", off)
	}
}

func TestRequestJourneySendsGapRules(t *testing.T) {
	one, two := 1, 2
	base := store.UsageEvent{At: time.Unix(10, 0), RequestID: "r", Team: "t", Model: "m", Provider: "p", Status: 200, DurationMS: 4}
	single := base
	single.Attempts = &one
	// A single send is the record itself: only its timing is unknown.
	v := buildRequestJourney("r", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: single}}}, journeyVisibility{Sends: true})
	if v.UpstreamSends != nil || journeyHasGap(v, "attempt_detail_not_persisted") || !journeyHasGap(v, "attempt_timing_not_persisted") {
		t.Fatalf("single send: %+v", v.Gaps)
	}
	// A retried record written before the lines existed keeps the coarse gap.
	retried := base
	retried.Attempts = &two
	v = buildRequestJourney("r", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: retried}}}, journeyVisibility{Sends: true})
	if !journeyHasGap(v, "attempt_detail_not_persisted") || journeyHasGap(v, "attempt_timing_not_persisted") {
		t.Fatalf("retried without lines: %+v", v.Gaps)
	}
	// A cache hit never reached a provider: nothing to narrow.
	cached := single
	cached.CacheKind = "exact"
	v = buildRequestJourney("r", store.RequestJourneyRecords{Events: []store.JourneyEvent{{UsageEvent: cached}}}, journeyVisibility{Sends: true})
	if !journeyHasGap(v, "attempt_detail_not_persisted") {
		t.Fatalf("cache hit: %+v", v.Gaps)
	}
}
