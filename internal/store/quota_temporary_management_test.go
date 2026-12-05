package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"testing"
)

func TestQuotaTemporaryLicensePresenceHistoryPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	ctx = WithQuotaTemporaryHistoryTrace(ctx, strings.Repeat("d", 32))
	p := config.QuotaPolicy{ID: "temp_limit", Subject: "key", SubjectID: "key_test", BudgetUSD: "1", BudgetPeriod: "month", TemporaryBudgetIncrease: &config.QuotaTemporaryBudgetIncrease{AmountUSD: "2", ExpiresAt: "2035-01-01T00:00:00.123456789Z"}}
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{p}}
	view, e := s.QuotaCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	v, fp := view.Version, view.BaseFingerprint
	var cv int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&cv); e != nil {
		t.Fatal(e)
	}
	guard := func() context.Context {
		return WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
			if slices.Contains(after, "temporary_budget_increases") {
				return ErrEntitlementLicense
			}
			return nil
		}), cv, "", "temporary_budget_increases"), cv)
	}
	cleared := p
	cleared.TemporaryBudgetIncrease = nil
	if _, e = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(guard(), true), base, cleared, v, fp, "denied-clear"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("clear bypass", e)
	}
	if _, e = s.DeleteQuotaPolicy(guard(), base, p.ID, v, fp, "denied-revert"); e != ErrQuotaPolicyNotFound && !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("unexpected revert", e)
	}
	edited := p
	edited.BudgetUSD = "3"
	edited.TemporaryBudgetIncrease = nil
	v, e = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, false), base, edited, v, fp, "preserve")
	if e != nil {
		t.Fatal(e)
	}
	view, e = s.QuotaCatalog(ctx, base)
	if e != nil || view.Policies[0].TemporaryBudgetIncrease == nil || view.Policies[0].TemporaryBudgetIncrease.AmountUSD != "2" {
		t.Fatal("omitted profile lost", e)
	}
	edited.TPM = 100
	edited.BudgetUSD = ""
	edited.BudgetPeriod = ""
	if _, e = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, false), base, edited, v, fp, "invalid-omitted-money"); !errors.Is(e, ErrQuotaPolicyInvalid) {
		t.Fatal("orphaned temp admitted", e)
	}
	v, e = s.UpsertQuotaPolicy(WithQuotaTemporaryIncreaseInput(ctx, true), base, edited, v, fp, "clear-to-tpm")
	if e != nil {
		t.Fatal(e)
	}
	history, e := s.QuotaTemporaryHistory(ctx, p.ID, 25, 0)
	if e != nil || history.Total != 2 || len(history.Items) != 2 {
		t.Fatal("history", history.Total, e)
	}
	row := history.Items[0]
	if row.Source != "effective" || row.BeforePolicy == nil || row.BeforePolicy.TemporaryBudgetIncrease == nil || row.AfterPolicy == nil || row.AfterPolicy.BudgetUSD != "" || row.AfterPolicy.TemporaryBudgetIncrease != nil || row.TraceID != strings.Repeat("d", 32) {
		t.Fatal("known context/clear history lost", row)
	}
	original := history.Total
	if _, e = s.AdoptQuotaBase(guard(), config.QuotaConfig{}, v, config.QuotaBaseFingerprint(config.QuotaConfig{}), "denied-adopt"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("adopt contextual base bypass", e)
	}
	history, e = s.QuotaTemporaryHistory(ctx, p.ID, 1, 0)
	if e != nil || history.Total != original || len(history.Items) != 1 || !history.Truncated {
		t.Fatal("coherent bounded history", e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_quota_temporary_history SET id=9007199254740993 WHERE id=(SELECT max(id) FROM gateway_quota_temporary_history)`); e != nil {
		t.Fatal(e)
	}
	history, e = s.QuotaTemporaryHistory(ctx, p.ID, 1, 0)
	if e != nil || history.Items[0].ID != "9007199254740993" {
		t.Fatal("opaque ID precision", e)
	}
}
func TestQuotaTemporaryInputDeepCopyAndPageBounds(t *testing.T) {
	p := config.QuotaPolicy{TemporaryBudgetIncrease: &config.QuotaTemporaryBudgetIncrease{AmountUSD: "1", ExpiresAt: "2035-01-01T00:00:00Z"}}
	var next config.QuotaPolicy
	preserveOmittedQuotaTemporaryIncrease(WithQuotaTemporaryIncreaseInput(context.Background(), false), &p, &next)
	next.TemporaryBudgetIncrease.AmountUSD = "2"
	if p.TemporaryBudgetIncrease.AmountUSD != "1" {
		t.Fatal("aliased profile")
	}
	for _, x := range []struct {
		l, o int
		id   string
	}{{0, 0, ""}, {101, 0, ""}, {25, 10001, ""}, {25, 0, "Bad"}} {
		if ValidQuotaTemporaryHistoryPage(x.id, x.l, x.o) {
			t.Fatal("invalid page admitted")
		}
	}
}
