package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderCooldownPolicyComparison(t *testing.T) {
	p := config.Provider{Credentials: []config.ProviderCredential{{ID: "a"}}, PrimaryCredentialID: "a"}
	q := p
	q.Credentials = config.CloneProviderCredentials(p.Credentials)
	q.Credentials[0].Cooldown = "30000ms"
	statuses := []int{429, 401}
	q.CredentialCooldownStatuses = &statuses
	if ProviderCooldownPolicyChanged(p, q, true) {
		t.Fatal("default spelling/order counted")
	}
	q.Credentials[0].Cooldown = "1.001s"
	if !ProviderCooldownPolicyChanged(p, q, false) {
		t.Fatal("custom duration ignored")
	}
	q.Credentials[0].Cooldown = ""
	q.Credentials = append(q.Credentials, config.ProviderCredential{ID: "new"})
	if ProviderCooldownPolicyChanged(p, q, false) || !ProviderCooldownPolicyChanged(p, q, true) {
		t.Fatal("activation expansion")
	}
	q.Credentials[1].Disabled = true
	if ProviderCooldownPolicyChanged(p, q, true) {
		t.Fatal("disabled staging is not activation")
	}
	q.Credentials = q.Credentials[:1]
	q.Credentials[0].Disabled = false
	p.Credentials[0].Disabled = true
	if !ProviderCooldownPolicyChanged(p, q, true) {
		t.Fatal("reenabled entry")
	}
	p.Credentials[0].Cooldown = "1s"
	if !ProviderCooldownPolicyChanged(p, config.Provider{}, false) {
		t.Fatal("custom removal bypass")
	}
}
func TestProviderPoolLicenseAtomicTerminalAndScopedMutationsPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	p := config.Provider{ID: "licensed-pool", Protocol: "openai", BaseURL: "https://api.openai.com/v1", Credentials: []config.ProviderCredential{{ID: "a", APIKey: "synthetic"}}, PrimaryCredentialID: "a"}
	v, e := s.UpsertProviderCredentials(ctx, p, nil, map[string][]byte{"a": []byte("synthetic-cipher")}, 0, "seed")
	if e != nil {
		t.Fatal(e)
	}
	snapshot := func() string {
		t.Helper()
		var value string
		if e := s.pool.QueryRow(ctx, `SELECT json_build_object('body',o.body,'secret',encode(o.secret,'hex'),'children',(SELECT json_agg(json_build_object('id',credential_id,'cipher',encode(secret,'hex'))ORDER BY credential_id)FROM gateway_provider_credentials WHERE provider_id=o.id),'version',(SELECT version FROM gateway_control_state WHERE id=1),'audit',(SELECT count(*)FROM gateway_control_audit))::text FROM gateway_provider_overrides o WHERE id=$1`, p.ID).Scan(&value); e != nil {
			t.Fatal(e)
		}
		return value
	}
	guard := func(denied string, active bool) context.Context {
		return WithProviderPoolMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
			if slices.Contains(after, denied) {
				return ErrEntitlementLicense
			}
			return nil
		}), v, "", denied), nil, active)
	}
	original := snapshot()
	weight := 2
	q := p
	q.Credentials = config.CloneProviderCredentials(p.Credentials)
	q.Credentials[0].Weight = &weight
	if _, e = s.UpsertProviderCredentials(guard("provider_credential_pools", false), q, nil, nil, v, "readonly-weight"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("parent", e)
	}
	scalar := config.Provider{ID: p.ID, Protocol: "openai", BaseURL: p.BaseURL, APIKey: "scalar"}
	if _, e = s.UpsertProviderCredentials(guard("provider_credential_pools", false), scalar, []byte("new-cipher"), nil, v, "readonly-exit"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("explicit exit", e)
	}
	if _, e = s.DeleteProviderOverride(guard("provider_credential_pools", false), p.ID, v, "readonly-delete"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("delete", e)
	}
	if snapshot() != original {
		t.Fatal("rejected mutation changed data/version/audit")
	}
	// Child-only classification cannot turn normalized defaults into paid edits.
	q.Credentials[0].Cooldown = "30000ms"
	statuses := []int{429, 401}
	q.CredentialCooldownStatuses = &statuses
	v, e = s.UpsertProviderCredentials(guard("provider_credential_cooldowns", true), q, nil, map[string][]byte{"a": []byte("rotated-synthetic")}, v, "free-parent")
	if e != nil {
		t.Fatal("free weight/secret", e)
	}
	original = snapshot()
	custom := q
	custom.Credentials = config.CloneProviderCredentials(q.Credentials)
	custom.Credentials[0].Cooldown = "1.001s"
	if _, e = s.UpsertProviderCredentials(guard("provider_credential_cooldowns", true), custom, nil, nil, v, "readonly-child"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("child policy", e)
	}
	enabled := q
	enabled.Credentials = append(config.CloneProviderCredentials(q.Credentials), config.ProviderCredential{ID: "new", APIKey: "new"})
	if _, e = s.UpsertProviderCredentials(guard("provider_credential_cooldowns", true), enabled, nil, map[string][]byte{"new": []byte("new-cipher")}, v, "readonly-expansion"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("child expansion", e)
	}
	if snapshot() != original {
		t.Fatal("child refusal changed state")
	}
	// Concurrent publication changed activation after the policy snapshot. A
	// false stale flag must not evade a child-only classification/version fence.
	stalePolicy := WithProviderPoolMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, after []string) error {
		if slices.Contains(after, "provider_credential_cooldowns") {
			return ErrEntitlementLicense
		}
		return nil
	}), v, "", "provider_credential_cooldowns"), nil, false, v-1)
	if _, e = s.UpsertProviderCredentials(stalePolicy, enabled, nil, map[string][]byte{"new": []byte("new-cipher")}, v, "stale-inactive-policy"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale false policy evaded version fence", e)
	}
	if snapshot() != original {
		t.Fatal("stale false policy changed state")
	}
	// The captured positive callback cannot bypass terminal durable trial state.
	trial, e := s.ObserveTrial(ctx, trialClaims("credentials-terminal"), strings.Repeat("a", 64), "activate")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_license_trials SET status='expired' WHERE license_id=$1`, trial.LicenseID); e != nil {
		t.Fatal(e)
	}
	stale := WithProviderPoolMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), v, trial.LicenseID, "provider_credential_pools"), nil, false)
	original = snapshot()
	if _, e = s.UpsertProviderCredentials(stale, q, nil, nil, v, "terminal-trial"); !errors.Is(e, ErrEntitlementLicense) {
		t.Fatal("terminal authority", e)
	}
	if snapshot() != original {
		t.Fatal("trial rejection changed state")
	}
	wrongVersion := WithProviderPoolMutation(WithEntitlementGrantVersion(WithEntitlementGrantGuard(ctx, func(_, _ []string) error { return nil }), v-1, "", "provider_credential_pools"), nil, false)
	if _, e = s.UpsertProviderCredentials(wrongVersion, q, nil, nil, v, "stale-authority"); !errors.Is(e, ErrConflict) {
		t.Fatal("authority version", e)
	}
	raw, _ := json.Marshal(q)
	if bytes.Contains(raw, []byte("synthetic")) {
		t.Fatal("private source serialized")
	}
}
