package gateway

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func authorQuotaBase() config.QuotaConfig {
	return config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "key_tpm", Subject: "key", SubjectID: "key_test", TPM: 100}, {ID: "team_usd", Subject: "team", SubjectID: "platform", BudgetUSD: "0.0001", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "openai", Model: "model", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved_1"}}}
}
func authorQuotaAdmission() store.QuotaAdmission {
	return store.QuotaAdmission{ID: corekit.RandomHex(16), RequestID: "client-repeatable", KeyID: "key_test", TeamID: "platform", Model: "public", ProviderID: "openai", UpstreamModel: "model", Connection: strings.Repeat("a", 64), InputTokens: 20, OutputTokens: 30, EnforceTPM: true, EnforceBudget: true}
}
func TestQuotaAuthorConcurrentReservationsAndImmutableRatesPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	base := authorQuotaBase()
	ctx := context.Background()
	// The key's TPM window is the database clock's minute: a run that crosses
	// into the next minute reads a new, empty window and fails for no product
	// reason (CI on 313b523). The test takes under a second.
	withinOneQuotaMinute(t, databaseURL, 10*time.Second)
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := db.ReserveQuota(ctx, base, authorQuotaAdmission())
			if e == nil {
				accepted.Add(1)
				return
			}
			var limit *store.QuotaExceeded
			if !errors.As(e, &limit) {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 2 {
		t.Fatal("concurrent all-or-none", accepted.Load())
	}
	status, e := db.QuotaStatus(ctx, base, true, true)
	if e != nil {
		t.Fatal(e)
	}
	for _, item := range status.Items {
		if item.ID == "key_tpm" && *item.TokensUsed != 100 {
			t.Fatal(item)
		}
		if item.ID == "team_usd" && *item.CommittedUSD != "0.0001" {
			t.Fatal(item)
		}
	}
	catalog, e := db.QuotaCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	updated := base.Policies[0]
	updated.TPM = 101
	if _, e = db.UpsertQuotaPolicy(ctx, base, updated, catalog.Version, catalog.BaseFingerprint, "policy-update"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.ReserveQuota(ctx, base, authorQuotaAdmission()); e == nil {
		t.Fatal("limit update reset consumption")
	}
	catalog, _ = db.QuotaCatalog(ctx, base)
	rates := append([]config.QuotaRate{}, base.Rates...)
	rates[0].InputUSDPerMillion = "2"
	if _, e = db.ReplaceQuotaRates(ctx, base, rates, catalog.Version, catalog.BaseFingerprint, "rate-change"); !errors.Is(e, store.ErrConflict) {
		t.Fatal("reused rate approval", e)
	}
}
func TestQuotaAuthorSettlementUnknownOverageAndBaseGuardPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	base := authorQuotaBase()
	a := authorQuotaAdmission()
	r, e := db.ReserveQuota(ctx, base, a)
	if e != nil {
		t.Fatal(e)
	}
	input, output := int64(5), int64(5)
	if e = db.SettleQuota(ctx, r.ID, &input, &output, true, false); e != nil {
		t.Fatal(e)
	}
	if e = db.SettleQuota(ctx, r.ID, &input, &output, true, false); e != nil {
		t.Fatal("idempotence", e)
	}
	ledger, e := db.QuotaLedger(ctx, 100, 0)
	if e != nil || len(ledger) != 1 || ledger[0].State != "settled" || ledger[0].ActualUSD == nil || *ledger[0].ActualUSD != "0.00001" || ledger[0].RequestID != "client-repeatable" {
		t.Fatal(ledger, e)
	}
	a.ID = corekit.RandomHex(16)
	r, e = db.ReserveQuota(ctx, base, a)
	if e != nil {
		t.Fatal(e)
	}
	if e = db.SettleQuota(ctx, r.ID, nil, nil, false, false); e != nil {
		t.Fatal(e)
	}
	if e = db.SettleQuota(ctx, r.ID, &input, &output, true, false); e != nil {
		t.Fatal(e)
	}
	ledger, e = db.QuotaLedger(ctx, 100, 0)
	if e != nil || len(ledger) != 2 || ledger[0].State != "unknown" {
		t.Fatal("unknown released", ledger, e)
	}
	changed := config.CloneQuotaConfig(base)
	changed.Policies[0].TPM = 200
	changed.Policies[1].BudgetUSD = "0.0002"
	a.ID = corekit.RandomHex(16)
	if _, e = db.ReserveQuota(ctx, changed, a); !errors.Is(e, store.ErrQuotaBaseMismatch) {
		t.Fatal("stale base accepted", e)
	}
	catalog, _ := db.QuotaCatalog(ctx, changed)
	if _, e = db.AdoptQuotaBase(ctx, changed, catalog.Version, catalog.BaseFingerprint, "adopt"); e != nil {
		t.Fatal(e)
	}
	if _, e = db.ReserveQuota(ctx, base, a); !errors.Is(e, store.ErrQuotaBaseMismatch) {
		t.Fatal("old replica accepted", e)
	}
	r, e = db.ReserveQuota(ctx, changed, a)
	if e != nil {
		t.Fatal(e)
	}
	input, output = 100, 100
	if e = db.SettleQuota(ctx, r.ID, &input, &output, true, false); e != nil {
		t.Fatal(e)
	}
	a.ID = corekit.RandomHex(16)
	if _, e = db.ReserveQuota(ctx, changed, a); e == nil {
		t.Fatal("overage failed to block later admission")
	}
}
func TestQuotaAuthorTextProfileAndResponseBoundaries(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c := s.config.Load()
	m := &c.Models[0]
	payload := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`
	a, reason := quotaProfile(c, m, "chat", []byte(payload))
	if reason != "" || a.InputTokens != int64(len(payload))+1024+4096 || a.OutputTokens != 8 {
		t.Fatal(a, reason)
	}
	for _, extra := range []string{`,"n":2`, `,"n":"1"`, `,"tools":[]`, `,"stream":true`, `,"max_completion_tokens":9`, `,"max_tokens":null`, `,"max_tokens":1e2`, `,"max_tokens":2`} {
		bad := strings.TrimSuffix(payload, "}") + extra + "}"
		if _, reason = quotaProfile(c, m, "chat", []byte(bad)); reason == "" {
			t.Fatal("ambiguous or unsupported accepted", bad)
		}
	}
	for _, finish := range []string{"stop", "length", "content_filter"} {
		u := &usageState{quota: &quotaRequest{reservation: &store.QuotaReservation{UpstreamModel: "model"}}}
		response := fmt.Sprintf(`{"model":"model","choices":[{"index":0,"finish_reason":%q,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, finish)
		observeQuotaResponse(u, []byte(response))
		if !u.quota.responseValid {
			t.Fatal("valid terminal unknown", finish)
		}
		for _, bad := range []string{strings.Replace(response, `"model":"model"`, `"model":"other"`, 1), strings.Replace(response, `"prompt_tokens":5`, `"prompt_tokens":5,"prompt_tokens":1`, 1), strings.Replace(response, `"completion_tokens":2`, `"completion_tokens":2,"completion_tokens_details":{"reasoning_tokens":1}`, 1)} {
			observeQuotaResponse(u, []byte(bad))
			if u.quota.responseValid {
				t.Fatal("unsafe refund", bad)
			}
		}
	}
}
