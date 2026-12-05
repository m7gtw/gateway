package gateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The legacy OIDC session epoch only moves forward. The latest epoch
// boots again; a new one advances; an earlier one or an empty one after a
// recorded epoch refuses startup, so retired cookies cannot become valid.
func TestOIDCSessionEpochGuardPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	t.Setenv("TEST_EPOCH_DB", url)
	c := &config.Config{Features: map[string]bool{"oidc_login": true}, Admin: config.Admin{OIDC: &config.OIDC{SessionEpoch: "e1"}}}
	c.Storage.DatabaseURLEnv = "TEST_EPOCH_DB"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// A boot checks early and records after every other step.
	boot := func(epoch string) error {
		c.Admin.OIDC.SessionEpoch = epoch
		if err := CheckOIDCSessionEpoch(ctx, db, c); err != nil {
			return err
		}
		return RecordOIDCSessionEpoch(ctx, db, c, nil)
	}
	// Flag off: nothing is recorded, any epoch boots.
	if err := boot("e1"); err != nil {
		t.Fatal(err)
	}
	if err := boot("e0"); err != nil {
		t.Fatal(err)
	}
	c.Features["oidc_epoch_guard"] = true
	if err := boot(""); err != nil {
		t.Fatal("empty epoch with nothing recorded", err)
	}
	for _, step := range []struct {
		epoch string
		want  error
	}{
		{"e1", nil}, {"e1", nil}, {"e2", nil}, {"e2", nil},
		{"e1", store.ErrOIDCEpochRetired},
		{"", store.ErrOIDCEpochRemoved},
		{"e3", nil},
		{"e2", store.ErrOIDCEpochRetired},
		{"e3", nil},
	} {
		if err := boot(step.epoch); !errors.Is(err, step.want) {
			t.Fatalf("epoch %q: got %v, want %v", step.epoch, err, step.want)
		}
	}
	// A boot that passes the check and then fails records nothing: rolling
	// back to the latest epoch still starts.
	c.Admin.OIDC.SessionEpoch = "e9"
	if err := CheckOIDCSessionEpoch(ctx, db, c); err != nil {
		t.Fatal(err)
	}
	if err := boot("e3"); err != nil {
		t.Fatal("a failed boot advanced the epoch", err)
	}
	// The flag gates the refusal: turning it off boots an old epoch again
	// (documented), and turning it back on refuses it.
	c.Features["oidc_epoch_guard"] = false
	if err := boot("e1"); err != nil {
		t.Fatal(err)
	}
	c.Features["oidc_epoch_guard"] = true
	if err := boot("e1"); !errors.Is(err, store.ErrOIDCEpochRetired) {
		t.Fatal(err)
	}
	// Replicas advancing at once agree on one order: exactly one sequence
	// per new epoch, and every replica of the winning epoch boots.
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = db.AdmitOIDCSessionEpoch(ctx, "e4")
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal("concurrent advance", err)
		}
	}
	status, err := db.AdmitOIDCSessionEpoch(ctx, "e4")
	if err != nil || status.Advanced || status.Sequence != 4 {
		t.Fatalf("latest after concurrent advance: %+v %v", status, err)
	}
	// Without the legacy OIDC block the check does nothing.
	c.Admin.OIDC = nil
	if err := CheckOIDCSessionEpoch(ctx, db, c); err != nil {
		t.Fatal(err)
	}
	if err := RecordOIDCSessionEpoch(ctx, db, c, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOIDCEpochGuardRequiresOIDCAndPostgres(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"oidc_epoch_guard": true}}
	if c.ValidateOIDCLogout() == nil {
		t.Fatal("guard without oidc_login accepted")
	}
	c.Features["oidc_login"] = true
	if c.ValidateOIDCLogout() == nil {
		t.Fatal("guard without PostgreSQL accepted")
	}
	if config.RuntimeMutableFeature("oidc_epoch_guard") {
		t.Fatal("the guard is a startup flag")
	}
}
