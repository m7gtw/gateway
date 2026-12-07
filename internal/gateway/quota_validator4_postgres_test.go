package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// V-302: an overrun alert is written by a bounded pool of 16 background
// writers; when more overruns settle at once, recordAlertEvent drops the
// rest with a log line ("alert_event_dropped"). A burst of overruns, the
// moment operators most need to see, loses alerts. The ledger still shows
// every overrun, so no money is lost; only the alert is.
func TestValidatorOverrunAlertsSurviveABurstPostgres(t *testing.T) {
	settled, alerts := validatorOverrunBurst(t, 64)
	if alerts != settled {
		t.Fatalf("%d overruns settled, %d alert events", settled, alerts)
	}
}

// validatorOverrunBurst sends n concurrent calls that each overrun their
// reservation in money and returns how many settled and how many overrun
// alert events were recorded.
func validatorOverrunBurst(t *testing.T, n int) (int, int) {
	release := make(chan struct{})
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		testwait.Hold(t, r, release, "release")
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
	base.Policies[0].BudgetUSD = "1000"
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	t.Setenv("TEST_OVERRUN_HOOK", "https://hooks.example.invalid/overrun")
	s.base.Features["alert_channels"] = true
	s.base.Alerting = config.AlertingConfig{Channels: []config.AlertChannel{{ID: "ops", Name: "Ops", Kind: "webhook", URLEnv: "TEST_OVERRUN_HOOK", Events: []string{"quota_reservation_overrun"}}}}
	validatorReload(t, s)
	body := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"Hi"}]}`
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sendIngress(s, "POST", "/v1/chat/completions", body)
		}()
	}
	time.Sleep(500 * time.Millisecond)
	close(release)
	wg.Wait()
	time.Sleep(2 * time.Second)
	var settled, alerts int
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations WHERE state='settled'`).Scan(&settled)
	_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_alert_events WHERE event='quota_reservation_overrun'`).Scan(&alerts)
	t.Logf("%d overruns settled, %d alert events", settled, alerts)
	return settled, alerts
}
