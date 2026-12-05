package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// On PostgreSQL: the lines of a retried request commit with its
// durable receipt and valuation, read back under the request's valuation,
// and add nothing to the request count.
func TestChargeLinesPersistWithTheReceiptPostgres(t *testing.T) {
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
	c.Storage.DatabaseURLEnv = "TEST_CHARGE_LINES_DB"
	t.Setenv("TEST_CHARGE_LINES_DB", url)
	s.setBase(c)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	chargeLineCall(t, s)
	ctx := context.Background()
	now := time.Now()
	report, err := db.UsageValuations(ctx, store.Filter{From: now.Add(-time.Hour), To: now.Add(time.Hour)}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.Coverage.Events != 1 || report.Coverage.Known != 1 || len(report.Items) != 1 {
		t.Fatalf("coverage %+v, %d items", report.Coverage, len(report.Items))
	}
	item := report.Items[0]
	if item.State != "known" || item.AmountUSD == nil || len(item.Lines) != 2 {
		t.Fatalf("item %+v", item.UsageValuation)
	}
	first, last := item.Lines[0], item.Lines[1]
	if first.Attempt != 1 || first.Outcome != store.LineProviderError || first.Status == nil || *first.Status != 503 || first.AmountUSD == nil || *first.AmountUSD != "0" || first.Rate == nil {
		t.Fatalf("first line %+v", first)
	}
	if !last.Final || last.AmountUSD == nil || last.InputTokens == nil || *last.InputTokens != 1_000_000 {
		t.Fatalf("final line %+v", last)
	}
	conn := reviewQuotaConnection(t, url)
	var receipts, lines int
	_ = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_durable_usage WHERE state='completed'`).Scan(&receipts)
	_ = conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_charge_lines`).Scan(&lines)
	if receipts != 1 || lines != 2 {
		t.Fatalf("receipts %d, lines %d", receipts, lines)
	}
}
