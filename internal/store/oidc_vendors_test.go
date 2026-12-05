package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestNamedVendorOIDCGenerationSelection(t *testing.T) {
	base := []config.NamedOIDCProvider{{ID: "google", OIDC: config.OIDC{IssuerURL: config.GoogleOIDCIssuer}}, {ID: "microsoft", OIDC: config.OIDC{IssuerURL: "https://login.microsoftonline.com/12345678-1234-1234-1234-123456789abc/v2.0"}}, {ID: "keycloak", OIDC: config.OIDC{IssuerURL: "https://issuer.example/realm"}}}
	for _, vendor := range []string{"google", "microsoft"} {
		ids := namedOIDCVendorIDs(base, vendor+"_oidc_login")
		if len(ids) != 1 || ids[0] != vendor {
			t.Fatal("vendor generation domain mismatch")
		}
	}
	if len(namedOIDCVendorIDs(base, "unknown")) != 0 {
		t.Fatal("unrelated flag selected generations")
	}
}

func TestNamedVendorOIDCIsolatedFlagGenerationsPostgres(t *testing.T) {
	s, c, initial, admin := namedOIDCStoreFixture(t)
	ctx := WithAuditActor(t.Context(), admin)
	base := []config.NamedOIDCProvider{}
	for _, id := range []string{"google", "microsoft", "keycloak"} {
		p := initial[0]
		p.ID = id
		p.RedirectURL = "https://console.example/api/v1/admin/auth/oidc/" + id + "/callback"
		switch id {
		case "google":
			p.IssuerURL = config.GoogleOIDCIssuer
			p.AllowedEndpointOrigins = []string{"https://oauth2.googleapis.com", "https://www.googleapis.com"}
		case "microsoft":
			p.IssuerURL = "https://login.microsoftonline.com/12345678-1234-1234-1234-123456789abc/v2.0"
		}
		base = append(base, p)
	}
	c.Admin.OIDCProviders = base
	if e := c.ValidateNamedOIDCProviders(); e != nil {
		t.Fatal("invalid vendor fixture", e)
	}
	authority := WithOIDCProviderContext(WithCustomRoleContext(ctx, config.CustomRolesConfig{}, false), c, 0, base)
	version, e := s.AdoptOIDCProviderBase(authority, base, 0, config.NamedOIDCProvidersFingerprint(base), "vendor-fixture-adopt")
	if e != nil {
		t.Fatal(e)
	}
	generations := func() map[string]int64 {
		t.Helper()
		out := map[string]int64{}
		for _, p := range base {
			var g int64
			if e := s.pool.QueryRow(ctx, `SELECT generation FROM gateway_named_oidc_generations WHERE id=$1`, p.ID).Scan(&g); e != nil {
				t.Fatal(e)
			}
			out[p.ID] = g
		}
		return out
	}
	check := func(before map[string]int64, changed string) {
		t.Helper()
		after := generations()
		for id, g := range before {
			if id == changed {
				if after[id] <= g {
					t.Fatal("vendor generation did not advance")
				}
			} else if after[id] != g {
				t.Fatal("vendor switch revoked unrelated profile", id)
			}
		}
	}

	// Issuance uses the CURRENT control snapshot even for denied attempts. A
	// generation invalidates old session markers; it need not mutate revoked_at.
	sequence := 0
	issue := func(vendor string, generation int64, want error) {
		t.Helper()
		sequence++
		var now time.Time
		if e := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
			t.Fatal(e)
		}
		session := OIDCFederatedSession{SessionHash: fmt.Sprintf("%064x", sequence), IssuerKey: strings.Repeat("b", 64), TrustFingerprint: strings.Repeat("c", 32), UserID: base[0].SubjectUsers["same-subject"], SubjectHash: strings.Repeat("d", 64), TokenIssuedAt: now, CallbackStartedAt: now, ExpiresAt: now.Add(8 * time.Hour)}
		current := WithOIDCProviderContext(WithCustomRoleContext(ctx, config.CustomRolesConfig{}, false), c, version, base)
		err := s.CreateNamedOIDCFederatedSession(current, vendor, generation, "same-subject", session)
		if want == nil && err != nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("%s issuance error got %v, want %v", vendor, err, want)
		}
		var exists bool
		if e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_oidc_sessions WHERE session_hash=$1)`, session.SessionHash).Scan(&exists); e != nil {
			t.Fatal(e)
		}
		if exists != (want == nil) {
			t.Fatal("denied issuance inserted a session or permitted issuance did not persist")
		}
	}
	for _, vendor := range []string{"google", "microsoft"} {
		flag := vendor + "_oidc_login"
		before := generations()
		oldGeneration := before[vendor]
		issue(vendor, oldGeneration, nil)
		off := false
		stale := version
		version, e = s.SetFeatureOverride(ctx, flag, &off, version, "vendor-disable")
		if e != nil {
			t.Fatal(e)
		}
		check(before, vendor)
		if _, e = s.SetFeatureOverride(ctx, flag, &off, stale, "vendor-stale"); !errors.Is(e, ErrConflict) {
			t.Fatal("stale feature CAS accepted", e)
		}
		c.Features[flag] = false
		if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
			t.Fatal(e)
		}
		before = generations()
		issue(vendor, before[vendor], ErrIdentityNotFound)
		on := true
		version, e = s.SetFeatureOverride(ctx, flag, &on, version, "vendor-enable")
		if e != nil {
			t.Fatal(e)
		}
		check(before, vendor)
		c.Features[flag] = true
		if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
			t.Fatal(e)
		}
		check(before, vendor)
		issue(vendor, oldGeneration, ErrOIDCProviderAuthority)
		issue(vendor, generations()[vendor], nil)
	}
	before := generations()
	c.Features["google_oidc_login"] = false
	if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
		t.Fatal(e)
	}
	check(before, "google")
	before = generations()
	c.Features["google_oidc_login"] = true
	if e = s.EnsureOIDCProviderBase(ctx, base, version, c.Features); e != nil {
		t.Fatal(e)
	}
	check(before, "google")
}
