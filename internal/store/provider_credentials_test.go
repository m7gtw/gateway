package store

import (
	"encoding/json"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestStoredProviderAuthRetentionShape(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"auth":{"type":"bearer"}}`, true}, {`{}`, true}, {`{"auth":{}}`, true},
		{`{"auth":{"type":"header","header":"api-key"}}`, true},
		{`{"auth":{"type":"none"}}`, false}, {`{"auth":{"type":"unknown"}}`, false},
		{`{"AUTH":{}}`, false}, {`{"Auth":{"type":null}}`, false}, {`{"auth":null}`, false}, {`{"auth":{"type":null}}`, false},
		{`{"auth":{"unknown":"x"}}`, false}, {`{"auth":{"type":"bearer","scope":"unused"}}`, false},
		{`{"auth":{"type":"header","header":"api-key","scope":"unused"}}`, false},
	} {
		var p config.Provider
		if err := json.Unmarshal([]byte(tc.body), &p); err != nil {
			t.Fatal(err)
		}
		if got := storedProviderUsesStaticSecret([]byte(tc.body), p); got != tc.want {
			t.Fatalf("retention shape %s: %v", tc.body, got)
		}
	}
}

func TestProviderCredentialTransitionsWithPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	p := config.Provider{ID: "auth-transition", Protocol: "openai", BaseURL: "https://sample.openai.azure.com"}
	version, err := s.UpsertProvider(ctx, p, []byte("synthetic-cipher"), 0, "create")
	if err != nil {
		t.Fatal(err)
	}
	p.Auth = &config.ProviderAuth{Type: "header", Header: "api-key"}
	version, err = s.UpsertProvider(ctx, p, nil, version, "static-edit")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string, v int64, audits int) {
		t.Helper()
		var cipher []byte
		var actual int64
		var count int
		if err := s.pool.QueryRow(ctx, `SELECT secret FROM gateway_provider_overrides WHERE id=$1`, p.ID).Scan(&cipher); err != nil {
			t.Fatal(err)
		}
		if string(cipher) != want {
			t.Fatal("unexpected retained credential")
		}
		if err := s.pool.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if actual != v {
			t.Fatal("unexpected version")
		}
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != audits {
			t.Fatal("unexpected audit count")
		}
	}
	check("synthetic-cipher", version, 2)
	p.Auth = &config.ProviderAuth{Type: "azure_entra", Credential: "managed_identity"}
	if _, err := s.UpsertProvider(ctx, p, []byte("forbidden"), version, "bad-secret"); err == nil {
		t.Fatal("nonstatic cipher accepted")
	}
	check("synthetic-cipher", version, 2)
	invalid := p
	invalid.Auth = &config.ProviderAuth{Type: "azure_entra", Header: "unused"}
	if _, err := s.UpsertProvider(ctx, invalid, nil, version, "invalid"); err == nil {
		t.Fatal("unconsumed metadata accepted")
	}
	check("synthetic-cipher", version, 2)
	if _, err := s.UpsertProvider(ctx, p, nil, version-1, "stale"); err != ErrConflict {
		t.Fatalf("stale %v", err)
	}
	check("synthetic-cipher", version, 2)
	version, err = s.UpsertProvider(ctx, p, nil, version, "identity")
	if err != nil {
		t.Fatal(err)
	}
	check("", version, 3)
	// A legacy unused cipher is never eligible for blank static reactivation.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_provider_overrides SET secret=$1 WHERE id=$2`, []byte("legacy-unused"), p.ID); err != nil {
		t.Fatal(err)
	}
	p.Auth = nil
	if _, err := s.UpsertProvider(ctx, p, nil, version, "reactivate"); err == nil {
		t.Fatal("legacy credential reactivated")
	}
	check("legacy-unused", version, 3)
	version, err = s.UpsertProvider(ctx, p, []byte("fresh-cipher"), version, "fresh")
	if err != nil {
		t.Fatal(err)
	}
	check("fresh-cipher", version, 4)
}
