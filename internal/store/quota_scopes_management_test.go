package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"testing"
)

func TestQuotaScopesLicenseUnionAndReferenceCASPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	global := config.QuotaPolicy{ID: "global_limit", Subject: "global", SubjectID: "gateway", BudgetUSD: "10", BudgetPeriod: "month"}
	provider := global
	provider.ID = "provider_limit"
	provider.Subject = "provider"
	provider.SubjectID = "openai"
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{global}}
	v, e := s.QuotaCatalog(ctx, base)
	if e != nil {
		t.Fatal(e)
	}
	version, fp := v.Version, v.BaseFingerprint
	var cv int64
	if e = s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&cv); e != nil {
		t.Fatal(e)
	}
	guard := func(deny string) context.Context {
		return WithQuotaProviderRegistry(WithQuotaCalendarMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, actions []string) error {
			if slices.Contains(actions, deny) {
				return ErrEntitlementLicense
			}
			return nil
		}), cv, "", deny), cv), []string{"openai"})
	}
	legacy := global
	legacy.Subject = "key"
	legacy.SubjectID = "key_test"
	if _, e = s.UpsertQuotaPolicy(guard("global_budget_limits"), base, legacy, version, fp, "deny-convert"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("globalconversionbypass", e)
	}
	// A global-only restriction must not block an independently free provider policy.
	version, e = s.UpsertQuotaPolicy(guard("global_budget_limits"), base, provider, version, fp, "free-provider")
	if e != nil {
		t.Fatal(e)
	}
	missing := provider
	missing.SubjectID = "missing_provider"
	if _, e = s.UpsertQuotaPolicy(guard("global_budget_limits"), base, missing, version, fp, "missing-ref"); !errors.Is(e, ErrQuotaPolicyInvalid) {
		t.Fatal("missingproviderreference", e)
	}
	stale := WithQuotaCalendarMutation(guard("global_budget_limits"), cv-1)
	if _, e = s.UpsertQuotaPolicy(stale, base, provider, version, fp, "stale-registry"); !errors.Is(e, ErrConflict) {
		t.Fatal("registryversionnotfenced", e)
	}
	if _, e = s.DeleteQuotaPolicy(guard("provider_budget_limits"), base, provider.ID, version, fp, "deny-provider-delete"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("providerdeletebypass", e)
	}
	empty := config.QuotaConfig{}
	if _, e = s.AdoptQuotaBase(guard("global_budget_limits"), empty, version, config.QuotaBaseFingerprint(empty), "deny-old-global-base"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("hiddenadoptedglobalbasebypass", e)
	}
	current, e := s.QuotaCatalog(ctx, base)
	if e != nil || current.Version != version {
		t.Fatal("denialchangedquotaCAS", e)
	}
}
