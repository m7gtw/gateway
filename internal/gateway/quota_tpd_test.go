package gateway

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestTokensPerDayQuotaPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_daily_tokens", Subject: "team", SubjectID: "platform", TPD: 120}, {ID: "other_daily_tokens", Subject: "team", SubjectID: "other", TPD: 120}}, Rates: authorQuotaBase().Rates}
	if err := config.ValidateQuotaConfig(base); err != nil {
		t.Fatal("a tpd-only policy must be valid", err)
	}
	admit := func(tpd bool, team string) (*store.QuotaReservation, error) {
		a := authorQuotaAdmission() // 20 input + 30 output tokens
		a.ID, a.TeamID, a.EnforceTPD = corekit.RandomHex(16), team, tpd
		return db.ReserveQuota(ctx, base, a)
	}
	exceeded := func(e error) *store.QuotaExceeded {
		var limit *store.QuotaExceeded
		if errors.As(e, &limit) {
			return limit
		}
		return nil
	}
	// With tpd_limits off the policy charges nothing.
	for range 4 {
		if r, e := admit(false, "platform"); e != nil || r != nil {
			t.Fatal("tpd applied while disabled", r, e)
		}
	}
	first, e := admit(true, "platform")
	if e != nil || first == nil {
		t.Fatal(e)
	}
	if _, e = admit(true, "platform"); e != nil {
		t.Fatal(e)
	}
	limit := exceeded(func() error { _, e := admit(true, "platform"); return e }())
	if limit == nil || limit.Dimension != "tokens_day" || limit.PolicyID != "team_daily_tokens" || limit.RetryAfter < 1 {
		t.Fatalf("third request must exceed the daily ceiling: %+v", limit)
	}
	// Settlement returns the unused reservation to the day window.
	in, out := int64(5), int64(5)
	if e = db.SettleQuota(ctx, first.ID, &in, &out, true, false); e != nil {
		t.Fatal(e)
	}
	if _, e = admit(true, "platform"); e != nil {
		t.Fatal("settled tokens must free the day window", e)
	}
	status, e := db.QuotaStatus(ctx, base, true, true)
	if e != nil || len(status.Items) != 2 {
		t.Fatal(status.Items, e)
	}
	for _, item := range status.Items {
		if item.ID == "team_daily_tokens" && (item.TokensDayUsed == nil || *item.TokensDayUsed != 110 || *item.TokensDayRemaining != 10 || item.DayResetsAt == nil || item.TokensUsed != nil) {
			t.Fatalf("status %+v", item)
		}
	}
	// Concurrent requests of another team never exceed its own ceiling.
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := admit(true, "other"); e == nil {
				accepted.Add(1)
			} else if exceeded(e) == nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 2 {
		t.Fatal("concurrent daily admissions", accepted.Load())
	}
	// Token ceilings never apply to non-token units.
	unit := authorQuotaAdmission()
	unit.ID, unit.EnforceTPD, unit.EnforceTPM, unit.EnforceBudget = corekit.RandomHex(16), true, false, false
	unit.InputTokens, unit.OutputTokens, unit.Unit, unit.UnitCount, unit.Variant = 0, 0, "image", 1, "standard"
	if _, e = db.ReserveQuota(ctx, base, unit); !errors.Is(e, store.ErrQuotaProfile) {
		t.Fatal("tpd applied to a non-token unit", e)
	}
	for _, bad := range []config.QuotaPolicy{{ID: "neg", Subject: "team", SubjectID: "platform", TPD: -1}, {ID: "huge", Subject: "team", SubjectID: "platform", TPD: 100_000_000_001}} {
		if config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{bad}}) == nil {
			t.Fatal("invalid tpd accepted", bad.TPD)
		}
	}
}
