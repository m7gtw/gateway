package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
	"time"
)

func TestKeySecurityExpiryAndProspectiveRepair(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	p := config.KeyPolicy{MaxExpiringLifetime: "1h"}
	if expiry, e := resolveKeyExpiry(time.Time{}, "", now, &p); e != nil || expiry != nil {
		t.Fatal("Never forced to expire")
	}
	expiry, e := resolveKeyExpiry(time.Time{}, "1s", now, &p)
	if e != nil || !expiry.Equal(now.Add(time.Second)) {
		t.Fatal("one second expiry rejected")
	}
	if _, e = resolveKeyExpiry(time.Time{}, "3601s", now, &p); !errors.Is(e, ErrKeyPolicy) {
		t.Fatal("cap ignored")
	}
	if _, e = resolveKeyExpiry(now.Add(time.Minute), "1m", now, &p); !errors.Is(e, ErrKeyExpiry) {
		t.Fatal("dual intent")
	}
	c := &config.Config{Features: map[string]bool{"key_policies": true, "key_metadata_tags": true, "identity_ownership": true}, Security: config.SecurityConfig{KeyPolicy: &config.KeyPolicy{RequireOwner: true, RequiredTags: []string{"env"}}}}
	ctx := WithKeySecurityContext(context.Background(), c, 1)
	owner := &config.KeyOwner{Kind: "user", ID: "u"}
	if enforceKeyPolicy(ctx, owner, nil, true, false) != nil || enforceKeyPolicy(ctx, nil, map[string]string{"env": "prod"}, false, true) != nil {
		t.Fatal("legacy partial repair trapped")
	}
	if !errors.Is(enforceKeyPolicy(ctx, owner, nil, false, false), ErrKeyPolicy) || !errors.Is(enforceKeyPolicy(ctx, nil, map[string]string{"env": "prod"}, false, false), ErrKeyPolicy) {
		t.Fatal("full issuance bypass")
	}
	if enforceKeyPolicy(ctx, owner, map[string]string{"env": "prod"}, false, false) != nil {
		t.Fatal("complete key rejected")
	}
}
func TestKeyLifecycleBusinessDenialClassification(t *testing.T) {
	if !keyActivationPolicyError(ErrOwnerInvalid) || keyActivationErrorCode(ErrOwnerInvalid) != "identity_inactive" {
		t.Fatal("owner denial not terminal business block")
	}
	if !errors.Is(errKeySecuritySnapshot, ErrConflict) {
		t.Fatal("snapshot conflict compatibility")
	}
}
