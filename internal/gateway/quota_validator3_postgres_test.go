package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// V-106: a budget overrun in money only (the provider bills more output
// than the limit while the input is far below its bound, so the token sum
// stays inside the reservation) is debited in full, shown on the ledger as
// overrun_usd, and alerted.
func TestValidatorUSDOverrunDebitedAndAlertedPostgres(t *testing.T) {
	if alerts := validatorUSDOverruns(t); alerts < 1 {
		t.Fatal("no overrun alert")
	}
}

// V-202: the overrun alert is deduplicated per model and minute (the
// generic operational-event bucket), so the second overrun of a model in
// the same minute produces no alert event; the alert names only the first
// reservation and the documentation does not say overruns collapse. Every
// overrun is a distinct defect of a bound and should reach operators.
func TestValidatorEveryOverrunIsAlertedPostgres(t *testing.T) {
	if alerts := validatorUSDOverruns(t); alerts != 2 {
		t.Fatalf("2 overruns produced %d alert event(s)", alerts)
	}
}

// validatorUSDOverruns sends two overrunning calls in one minute, checks
// the ledger and counters, and returns how many overrun alert events
// were recorded.
func validatorUSDOverruns(t *testing.T) int {
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}}`)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, false)
	for i := range base.Rates {
		base.Rates[i].InputUSDPerMillion, base.Rates[i].OutputUSDPerMillion = "0.01", "1000"
	}
	if err := config.ValidateQuotaConfig(base); err != nil {
		t.Fatal(err)
	}
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	t.Setenv("TEST_OVERRUN_HOOK", "https://hooks.example.invalid/overrun")
	s.base.Features["alert_channels"] = true
	s.base.Alerting = config.AlertingConfig{Channels: []config.AlertChannel{{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_OVERRUN_HOOK", Events: []string{"quota_reservation_overrun"}}}}
	validatorReload(t, s)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`
	for range 2 {
		if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	rows, err := db.QuotaLedger(context.Background(), 5, 0)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		// 10 x 0.01 + 100 x 1000 per million = 0.1000001 USD.
		if row.State != "settled" || row.OverrunTokens != 0 || row.OverrunUSD == "" || row.ActualUSD == nil || *row.ActualUSD != "0.1000001" {
			t.Fatalf("row %+v actual %v", row, row.ActualUSD)
		}
	}
	// A USD budget keeps a day and a month counter; each holds the full
	// amount of both calls.
	var low, high int64
	if err := conn.QueryRow(context.Background(), `SELECT min(used),max(used) FROM gateway_quota_counters WHERE dimension NOT IN ('tokens','tokens_day')`).Scan(&low, &high); err != nil {
		t.Fatal(err)
	}
	if low != 2*100_000_100_000 || high != low {
		t.Fatalf("money counters %d..%d, want the full 2 x 100000100000 each", low, high)
	}
	var alerts int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
		if alerts > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
	t.Logf("2 overruns in one minute produced %d alert event(s)", alerts)
	return alerts
}
