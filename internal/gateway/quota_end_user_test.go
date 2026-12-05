package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestEndUserQuotaPolicyPostgres(t *testing.T) {
	db, databaseURL := isolatedPostgresStore(t)
	ctx := context.Background()
	// Every admission below is meant for one TPM minute window (two
	// concurrent admissions were accepted once on a 2-vCPU runner, one on
	// each side of a minute boundary).
	withinOneQuotaMinute(t, databaseURL, 20*time.Second)
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "per_user_tpm", Subject: "end_user", SubjectID: "platform", TPM: 50}}, Rates: authorQuotaBase().Rates}
	admit := func(endUser string) error {
		a := authorQuotaAdmission()
		a.ID, a.EndUser = corekit.RandomHex(16), endUser
		_, e := db.ReserveQuota(ctx, base, a)
		return e
	}
	exceeded := func(e error) bool {
		var limit *store.QuotaExceeded
		return errors.As(e, &limit)
	}
	if e := admit("alice"); e != nil {
		t.Fatal("first alice request", e)
	}
	if e := admit("alice"); !exceeded(e) {
		t.Fatal("alice over her own TPM", e)
	}
	if e := admit("bob"); e != nil {
		t.Fatal("bob has an independent counter", e)
	}
	if e := admit(""); e != nil {
		t.Fatal("undeclared end user must not be charged", e)
	}
	// Concurrent requests of one end user never exceed the ceiling.
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := admit("carol"); e == nil {
				accepted.Add(1)
			} else if !exceeded(e) {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("concurrent end user admissions", accepted.Load())
	}
	other := authorQuotaAdmission()
	other.ID, other.EndUser, other.TeamID = corekit.RandomHex(16), "alice", "elsewhere"
	if _, e := db.ReserveQuota(ctx, base, other); e != nil {
		t.Fatal("policy of another team applied", e)
	}
	bad := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "bad_subject", Subject: "end_user", SubjectID: "Bad Team", TPM: 1}}}
	if config.ValidateQuotaConfig(bad) == nil || !strings.Contains(config.ValidateQuotaConfig(bad).Error(), "end_user") {
		t.Fatal("invalid end_user subject accepted")
	}
}
