package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// V-007: an output limit is a reservation bound only where it bounds the
// model's reasoning too.
func TestQuotaReasoningNeedsALimitThatBoundsIt(t *testing.T) {
	s := fixture(t, "https://api.example.invalid/v1")
	c, m := s.base, &s.base.Models[0]
	withTokens := `{"model":"public","max_tokens":64,"reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`
	if _, reason := quotaProfile(c, m, "chat", []byte(withTokens)); reason != "reasoning_requires_max_completion_tokens" {
		t.Fatalf("openai-compatible reasoning under max_tokens: %q", reason)
	}
	withCompletion := strings.Replace(withTokens, "max_tokens", "max_completion_tokens", 1)
	if a, reason := quotaProfile(c, m, "chat", []byte(withCompletion)); reason != "" || a.OutputTokens != 64 || !a.ReasoningBounded {
		t.Fatalf("max_completion_tokens bounds reasoning: %q %+v", reason, a)
	}
	// Without reasoning asked, max_tokens stays enough, unless the rate
	// marks the model as reasoning (checked at reservation).
	plain := strings.Replace(withTokens, `"reasoning_effort":"high",`, ``, 1)
	if a, reason := quotaProfile(c, m, "chat", []byte(plain)); reason != "" || a.ReasoningBounded {
		t.Fatalf("plain max_tokens: %q %+v", reason, a)
	}
	// Cohere's thinking budget is added to the reservation.
	c.Providers[0].Protocol = "cohere"
	if a, reason := quotaProfile(c, m, "chat", []byte(withTokens)); reason != "" || a.OutputTokens != 64+16384 {
		t.Fatalf("cohere budget: %q %d", reason, a.OutputTokens)
	}
	// Providers whose own limit counts thinking keep max_tokens.
	for _, protocol := range []string{"anthropic", "gemini", "bedrock"} {
		c.Providers[0].Protocol = protocol
		if a, reason := quotaProfile(c, m, "chat", []byte(withTokens)); reason != "" || a.OutputTokens != 64 {
			t.Errorf("%s: %q %d", protocol, reason, a.OutputTokens)
		}
	}
	bad := config.QuotaRate{ProviderID: "openai", Model: "dall-e-3", Connection: strings.Repeat("a", 64), Unit: "image", Variant: "1024x1024_standard", UnitUSD: "0.04", Reasoning: true, Revision: "rev_1"}
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Rates: []config.QuotaRate{bad}}); err == nil {
		t.Fatal("a unit rate marked reasoning")
	}
}

// A provider that bills more than the reservation is debited in full, and
// the overrun shows in the proof and the ledger.
func TestQuotaOverrunIsDebitedAndVisibleWithPostgres(t *testing.T) {
	answer := `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":10,"completion_tokens":90000,"total_tokens":90010}}`
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	for i := range base.Rates {
		if base.Rates[i].ProviderID == "up-openai" {
			base.Rates[i].Reasoning = true
		}
	}
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	request := `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	// The rate marks the model as reasoning: max_tokens is not a bound.
	if got := sendIngress(s, "POST", "/v1/chat/completions", request); got.Code != 422 || !strings.Contains(got.Body.String(), "max_completion_tokens") {
		t.Fatalf("reasoning rate under max_tokens: %d %s", got.Code, got.Body.String())
	}
	got := sendIngress(s, "POST", "/v1/chat/completions", strings.Replace(request, "max_tokens", "max_completion_tokens", 1))
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" {
		t.Fatalf("%d %s", got.Code, got.Body.String())
	}
	var reserved int64
	var proof string
	if err := conn.QueryRow(context.Background(), `SELECT r.reserved_tokens,m.body::text FROM gateway_quota_reservations r JOIN gateway_quota_measurements m ON m.id=r.id WHERE r.id=$1`, id).Scan(&reserved, &proof); err != nil {
		t.Fatal(err)
	}
	state, units := quotaState(t, conn, id)
	if state != "settled" || units == nil || *units != 10*1_000_000+90000*2_000_000 {
		t.Fatalf("overrun not debited in full: %s %v", state, units)
	}
	if want := `"overrun_tokens": ` + strconv.FormatInt(90010-reserved, 10); !strings.Contains(proof, want) {
		t.Fatalf("proof %s lacks %s", proof, want)
	}
	ledger, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(ledger) == 0 || ledger[0].OverrunTokens != 90010-reserved {
		t.Fatalf("ledger overrun %+v %v", ledger, err)
	}
}

// V-106: a settlement can stay inside the reserved tokens and still cost
// more than the reserved money (more output than estimated, at a higher
// price): that overrun is recorded and shown too.
func TestQuotaUSDOverrunIsVisibleWithPostgres(t *testing.T) {
	answer := `{"id":"c1","object":"chat.completion","model":"model-1","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"x"}}],"usage":{"prompt_tokens":10,"completion_tokens":4000,"total_tokens":4010}}`
	u := &dialectUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(u.srv.Close)
	db, url := isolatedPostgresStore(t)
	conn := reviewQuotaConnection(t, url)
	base := quotaMatrixBase(t, u, true)
	base.Policies[0].TPM = 0 // a budget alone: the overrun is only money
	s := quotaServer(t, u, "chat", "openai", db, url, base)
	got := sendIngress(s, "POST", "/v1/chat/completions", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`)
	id := got.Header().Get("X-Gateway-Quota-Reservation")
	if got.Code != 200 || id == "" {
		t.Fatalf("%d %s", got.Code, got.Body.String())
	}
	var reserved int64
	var reservedUnits int64
	var proof string
	if err := conn.QueryRow(context.Background(), `SELECT r.reserved_tokens,r.reserved_units,m.body::text FROM gateway_quota_reservations r JOIN gateway_quota_measurements m ON m.id=r.id WHERE r.id=$1`, id).Scan(&reserved, &reservedUnits, &proof); err != nil {
		t.Fatal(err)
	}
	cost := int64(10*1_000_000 + 4000*2_000_000)
	if reserved < 4010 || cost <= reservedUnits {
		t.Fatalf("fixture does not overrun only in money: %d tokens, %d units", reserved, reservedUnits)
	}
	if state, units := quotaState(t, conn, id); state != "settled" || units == nil || *units != cost {
		t.Fatalf("not debited in full: %s %v", state, units)
	}
	want := `"overrun_usd": "` + config.QuotaUSD(cost-reservedUnits) + `"`
	if !strings.Contains(proof, want) || strings.Contains(proof, "overrun_tokens") {
		t.Fatalf("proof %s, want %s and no token overrun", proof, want)
	}
	ledger, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(ledger) == 0 || ledger[0].OverrunUSD != config.QuotaUSD(cost-reservedUnits) || ledger[0].OverrunTokens != 0 {
		t.Fatalf("ledger %+v %v", ledger, err)
	}
}
