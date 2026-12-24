package gateway

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	qr "github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
)

type selectedQuotaFailure struct {
	qr.Repository
	rpm, reserve, release int
	err                   error
}

func (q *selectedQuotaFailure) AdmitRPM(context.Context, []config.RatePolicy) error {
	q.rpm++
	return q.err
}
func (q *selectedQuotaFailure) ReserveQuota(context.Context, config.QuotaConfig, qr.QuotaAdmission) (*qr.QuotaReservation, error) {
	q.reserve++
	return nil, q.err
}
func (q *selectedQuotaFailure) SettleQuota(_ context.Context, _ string, _, _ *int64, known, noAttempt bool) error {
	if known || !noAttempt {
		panic("unsafe release")
	}
	q.release++
	return nil
}

func TestQuotaComponentSelectionNeverFallsBackOnFailure(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	if s.quotaRepository() != nil {
		t.Fatal("invented default store")
	}
	s.store = &store.Store{} // Unusable fallback: touching it would panic.
	s.SetIdentityRepository(&identityReaderFixture{}, 0)
	if s.quotaRepository() != s.store {
		t.Fatal("existing PostgreSQL fallback lost")
	}
	selected := &selectedQuotaFailure{err: errors.New("selected quota unavailable")}
	s.SetQuotaRepository(selected)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["rate_limits"] = true })
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.RatePolicies = []config.RatePolicy{{ID: "rpm", Subject: "key", SubjectID: s.config.Load().Keys[0].ID, RPM: 1}}
	})
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if s.enforceRPM(w, r, &s.config.Load().Keys[0]) || w.Code != 503 || selected.rpm != 1 {
		t.Fatal("selected RPM failure did not deny")
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["rate_limits"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["budget_limits"] = true })
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":1}`); got.Code != 503 || selected.reserve != 1 {
		t.Fatal("selected quota failure did not deny")
	}
	s.SetQuotaRepository(nil)
	if s.quotaRepository() != s.store {
		t.Fatal("reset lost established fallback")
	}
}

func TestQuotaComponentRealtimeReleaseWithoutPostgres(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	q := &selectedQuotaFailure{}
	s.SetQuotaRepository(q)
	rs := &rtSession{s: s, r: httptest.NewRequest("GET", "/v1/realtime", nil)}
	rs.releaseReservation(&rtResponse{reservation: &store.QuotaReservation{ID: "reserved-native"}})
	if q.release != 1 {
		t.Fatal("failed response did not release selected reservation")
	}
}
