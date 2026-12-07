package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// overrunUpstream is an OpenAI-shaped provider that bills far more input
// than any reservation bounds (a provider that ignores its limits, or a
// bound that does not hold), optionally holding each call until released.
func overrunUpstream(t *testing.T, promptTokens int64, hold <-chan struct{}, arrived *atomic.Int32) *dialectUpstream {
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if arrived != nil {
			arrived.Add(1)
		}
		if hold != nil {
			holdLimit := testwait.NewDeadline(t, r, "hold")
			defer holdLimit.Stop()
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			case <-holdLimit.C:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		p := strconv.FormatInt(promptTokens, 10)
		total := strconv.FormatInt(promptTokens+5, 10)
		io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":`+p+`,"completion_tokens":5,"total_tokens":`+total+`}}`)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// Held: an overrun is debited in full on every dimension, recorded on the
// ledger row, and the next call in the window is refused; it cannot be
// repeated inside the window.
func TestValidatorOverrunIsDebitedAndBlocksTheWindowPostgres(t *testing.T) {
	var calls atomic.Int32
	u := overrunUpstream(t, 500_000, nil, &calls)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, false)
	_, _, body := quotaIngressRequest("chat", false, false)
	probe := quotaServer(t, u, "chat", "openai", db, url, base)
	a, reason := quotaProfile(probe.base, &probe.base.Models[0], "chat", []byte(body))
	if reason != "" {
		t.Fatal(reason)
	}
	per := a.InputTokens + a.OutputTokens
	base.Policies[0].TPM = 3 * per
	base.Policies[0].BudgetUSD = "100"
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	adoptQuotaServerBase(t, db, s)
	startInOneTokenWindow(t)
	first := sendIngress(s, "POST", "/v1/chat/completions", body)
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	rows, err := db.QuotaLedger(context.Background(), 5, 0)
	if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].OverrunTokens != 500_005-per {
		t.Fatalf("overrun row %+v %v", rows, err)
	}
	var used int64
	if err := conn.QueryRow(context.Background(), `SELECT used FROM gateway_quota_counters WHERE dimension='tokens' ORDER BY window_start DESC LIMIT 1`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used != 500_005 {
		t.Fatalf("TPM counter %d, want the full 500005", used)
	}
	for range 3 {
		if got := sendIngress(s, "POST", "/v1/chat/completions", body); got.Code != 429 {
			t.Fatalf("call after an overrun admitted: %d", got.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("provider called %d times", calls.Load())
	}
}

// Held, with a bounded consequence: concurrent calls near the ceiling are
// admitted only while their reservations fit, so the overspend of
// overrunning calls is bounded by the calls already in flight.
func TestValidatorConcurrentOverrunsBoundedByAdmissionPostgres(t *testing.T) {
	release := make(chan struct{})
	var arrived atomic.Int32
	u := overrunUpstream(t, 100_000, release, &arrived)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, false)
	_, _, body := quotaIngressRequest("chat", false, false)
	probe := quotaServer(t, u, "chat", "openai", db, url, base)
	a, _ := quotaProfile(probe.base, &probe.base.Models[0], "chat", []byte(body))
	per := a.InputTokens + a.OutputTokens
	base.Policies[0].TPM = 2*per + per/2
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	adoptQuotaServerBase(t, db, s)
	codes := make([]int, 10)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = sendIngress(s, "POST", "/v1/chat/completions", body).Code
		}(i)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && arrived.Load() < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if arrived.Load() > 2 {
		t.Fatalf("%d calls in flight under a ceiling of 2", arrived.Load())
	}
	close(release)
	wg.Wait()
	admitted := 0
	for _, c := range codes {
		if c == 200 {
			admitted++
		}
	}
	var used int64
	_ = conn.QueryRow(context.Background(), `SELECT used FROM gateway_quota_counters WHERE dimension='tokens' ORDER BY window_start DESC LIMIT 1`).Scan(&used)
	if admitted > 2 || used != int64(admitted)*100_005 {
		t.Fatalf("admitted %d, counter %d", admitted, used)
	}
	t.Logf("ceiling %d tokens, %d calls admitted, %d tokens debited (overspend bounded by in-flight admissions)", base.Policies[0].TPM, admitted, used)
}

// Held: a request's images are reserved at the rate's per-image ceiling,
// max_images is enforced, and without a ceiling an image is refused even
// under a token ceiling alone.
func TestValidatorImageCeilingReservedPostgres(t *testing.T) {
	u := newDialectUpstream(t)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	img := `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="}}`
	body := func(n int) string {
		parts := []string{`{"type":"text","text":"Hi"}`}
		for range n {
			parts = append(parts, img)
		}
		return `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[` + strings.Join(parts, ",") + `]}]}`
	}
	withCeiling := quotaMatrixBase(t, u, true)
	for i := range withCeiling.Rates {
		withCeiling.Rates[i].ImageInputTokens, withCeiling.Rates[i].MaxImages = 1500, 2
	}
	if err := config.ValidateQuotaConfig(withCeiling); err != nil {
		t.Fatal(err)
	}
	s := quotaServer(t, u, "chat", "openai", db, url, withCeiling)
	a, reason := quotaProfile(s.base, &s.base.Models[0], "chat", []byte(body(2)))
	if reason != "" || a.Images != 2 {
		t.Fatalf("profile %q %d", reason, a.Images)
	}
	got := sendIngress(s, "POST", "/v1/chat/completions", body(2))
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var reserved int64
	if err := conn.QueryRow(context.Background(), `SELECT reserved_tokens FROM gateway_quota_reservations WHERE id=$1`, got.Header().Get("X-Gateway-Quota-Reservation")).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if reserved != a.InputTokens+3000+a.OutputTokens {
		t.Fatalf("reserved %d, want %d", reserved, a.InputTokens+3000+a.OutputTokens)
	}
	before := u.count()
	if got := sendIngress(s, "POST", "/v1/chat/completions", body(3)); got.Code != 422 || u.count() != before {
		t.Fatalf("three images under max_images 2: %d", got.Code)
	}
	tpmOnly := quotaMatrixBase(t, u, true)
	tpmOnly.Policies[0].BudgetUSD, tpmOnly.Policies[0].BudgetPeriod = "", ""
	tpmOnly.Rates = nil
	if err := config.ValidateQuotaConfig(tpmOnly); err != nil {
		t.Fatal(err)
	}
	// A fresh database: a different YAML base on the same one is a
	// divergence the gateway refuses with 503 until adopted.
	db2, url2 := isolatedPostgresStore(t)
	s = quotaServer(t, u, "chat", "openai", db2, url2, tpmOnly)
	if got := sendIngress(s, "POST", "/v1/chat/completions", body(1)); got.Code != 422 || u.count() != before {
		t.Fatalf("image under a token ceiling without an approved rate: %d", got.Code)
	}
	if got := sendIngress(s, "POST", "/v1/chat/completions", body(0)); got.Code != 200 {
		t.Fatalf("text under a token ceiling: %d %s", got.Code, got.Body.String())
	}
}

// startInOneTokenWindow waits for the next calendar minute when less than
// twenty seconds of the current one are left. A token window is a calendar
// minute, so a sequence that crosses the boundary meets an empty window and is
// rightly admitted again: on a loaded machine that made this test fail.
func startInOneTokenWindow(t *testing.T) {
	t.Helper()
	now := time.Now()
	left := now.Truncate(time.Minute).Add(time.Minute).Sub(now)
	if left >= 20*time.Second {
		return
	}
	timer := time.NewTimer(left + 50*time.Millisecond)
	defer timer.Stop()
	<-timer.C
}
