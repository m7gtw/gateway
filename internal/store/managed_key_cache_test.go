package store

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestManagedKeyCacheCredentialProofUsesCredentialDeadlinePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, e := s.CreateTeam(ctx, "Cache proof synthetic", "proof-team")
	if e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte("synthetic managed proof secret"))
	expires := time.Now().Add(time.Hour)
	if e = s.CreateManagedKey(ctx, ManagedKey{ID: "sa_proof", Alias: "Proof", Kind: "service_account", Principal: "synthetic", Team: team.ID, AllowedModels: []string{"model"}, Scopes: []string{"route:chat"}, ExpiresAt: &expires}, digest[:], "proof-create", 0); e != nil {
		t.Fatal(e)
	}
	// Parent expiry is deliberately distinct from the active credential's
	// retirement; rotation can replace the parent's current expiry.
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_managed_keys SET expires_at=now()+interval '1 minute' WHERE id='sa_proof'; UPDATE gateway_key_credentials SET expires_at=now()+interval '30 minutes',retire_at=now()+interval '5 minutes' WHERE key_id='sa_proof'`); e != nil {
		t.Fatal(e)
	}
	key, e := s.LookupManagedKey(ctx, digest[:])
	if e != nil || key == nil {
		t.Fatal("proof lookup", e)
	}
	remaining := key.ManagedNotAfter.Sub(key.ManagedObservedAt)
	if !key.ManagedCredentialProof || key.ManagedObservedAt.IsZero() || remaining <= 0 || remaining > 5*time.Minute {
		t.Fatal("missing or incorrect database clock proof", remaining)
	}
	raw, e := json.Marshal(key)
	if e != nil {
		t.Fatal(e)
	}
	for _, private := range []string{"ManagedCredentialProof", "ManagedObservedAt", "ManagedNotAfter", "managed_observed_at", "managed_not_after"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private proof serialized")
		}
	}
	if _, e = s.pool.Exec(ctx, `UPDATE gateway_key_credentials SET retire_at=now()-interval '1 second' WHERE key_id='sa_proof'`); e != nil {
		t.Fatal(e)
	}
	if key, e = s.LookupManagedKey(ctx, digest[:]); e != nil || key != nil {
		t.Fatal("expired credential accepted", e)
	}
}
