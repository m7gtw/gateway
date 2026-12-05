package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	qr "github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	ur "github.com/m7gtw/gateway/internal/usagerepo"
)

type usageWriterFixture struct {
	record, valued, begin, finalize, renew, reconcile int
	errRecord, errValued, errBegin, errFinalize       error
	renewed                                           []string
	onRecord, onReconcile                             func()
}

func (u *usageWriterFixture) Record(context.Context, ur.UsageEvent) error {
	u.record++
	if u.onRecord != nil {
		u.onRecord()
	}
	return u.errRecord
}
func (u *usageWriterFixture) RecordValuedUsage(context.Context, string, ur.UsageEvent, ur.UsageValuation) error {
	u.valued++
	return u.errValued
}
func (u *usageWriterFixture) BeginDurableUsage(context.Context, string, ur.UsageEvent) error {
	u.begin++
	return u.errBegin
}
func (u *usageWriterFixture) FinalizeDurableUsage(context.Context, string, ur.UsageEvent, *ur.UsageValuation, bool) error {
	u.finalize++
	return u.errFinalize
}
func (u *usageWriterFixture) RenewDurableUsage(_ context.Context, ids []string) (int64, error) {
	u.renew++
	u.renewed = append(u.renewed, ids...)
	return int64(len(ids)), nil
}
func (u *usageWriterFixture) ReconcileDurableUsage(context.Context, int) (int64, error) {
	u.reconcile++
	if u.onReconcile != nil {
		u.onReconcile()
	}
	return 0, nil
}

func TestUsageComponentSelectionAndFailedFinalizationNeverFallBack(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	if s.usageRepository() != nil {
		t.Fatal("unset writer became a typed-nil store")
	}
	s.store = &store.Store{} // Poisonous fallback: any database operation panics.
	if s.usageRepository() != s.store {
		t.Fatal("default PostgreSQL writer changed")
	}
	rejected := errors.New("selected writer unavailable")
	w := &usageWriterFixture{errRecord: rejected, errValued: rejected, errFinalize: rejected}
	s.SetUsageRepository(w)
	if s.usageRepository() != w {
		t.Fatal("explicit writer was ignored")
	}
	c := s.config.Load()
	c.Features["usage_valuation"] = false
	u := &usageState{internalEventID: strings.Repeat("a", 32)}
	if err := s.recordUsage(t.Context(), store.UsageEvent{}, u, c); !errors.Is(err, rejected) || w.record != 1 {
		t.Fatal("ordinary write hid selected failure", err)
	}
	c.Features["usage_valuation"] = true
	if err := s.recordUsage(t.Context(), store.UsageEvent{}, u, c); !errors.Is(err, rejected) || w.valued != 1 {
		t.Fatal("valued write hid selected failure", err)
	}
	c.Features["usage_valuation"] = false
	released := 0
	u.durable = &durableReceipt{requestContext: context.Background(), release: func() { released++ }}
	if err := s.recordUsage(t.Context(), store.UsageEvent{}, u, c); !errors.Is(err, rejected) || w.finalize != 1 || w.record != 1 || w.valued != 1 || released != 1 {
		t.Fatal("failed finalization fell through or retained local lease", err)
	}
	s.SetUsageRepository(nil)
	if s.usageRepository() != s.store {
		t.Fatal("reset lost existing PostgreSQL fallback")
	}
	s.store = nil
	if s.usageRepository() != nil {
		t.Fatal("missing writer returned typed nil")
	}
	if err := s.recordUsage(t.Context(), store.UsageEvent{}, u, c); !errors.Is(err, errNoStorage) || released != 2 {
		t.Fatal("missing final writer became an ordinary write or retained lease", err)
	}
}

func TestUsageComponentDeferredWriteAndHeldBodyWithoutPostgres(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"] = true })
	w := &usageWriterFixture{}
	s.SetUsageRepository(w)
	requests := 0
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"model":"upstream-model","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))}, nil
	})
	s.client = &http.Client{Transport: transport}
	s.clientHTTP1 = s.client
	recorder := httptest.NewRecorder()
	w.onRecord = func() {
		if !strings.Contains(recorder.Body.String(), "ok") {
			t.Error("selected deferred writer changed established client-completion ordering")
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hello"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	s.Handler().ServeHTTP(recorder, r)
	if recorder.Code != 200 || requests != 1 || w.record != 1 || !strings.Contains(recorder.Body.String(), "ok") {
		t.Fatal("native-only selected event writer was skipped", recorder.Code, requests, w.record)
	}
}

func TestUsageComponentBeginFailureRefusesBeforeProvider(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["usage_analytics"], c.Features["durable_usage"] = true, true
	s.store = &store.Store{}
	w := &usageWriterFixture{errBegin: errors.New("selected durable admission unavailable")}
	s.SetUsageRepository(w)
	requests := 0
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { requests++; return nil, errors.New("unexpected dispatch") })}
	s.clientHTTP1 = s.client
	response := call(s, http.MethodPost, "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hello"}]}`)
	if response.Code != 503 || w.begin != 1 || requests != 0 || w.finalize != 0 {
		t.Fatal("failed selected receipt did not deny before provider", response.Code, w.begin, requests, w.finalize)
	}
}

func TestUsageComponentRenewalAndRecoveryUseSelectedWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture(t, "http://localhost:12345/v1")
		s.store = &store.Store{}
		w := &usageWriterFixture{}
		s.SetUsageRepository(w)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		drop := s.durableLeases.hold(ctx, strings.Repeat("a", 32))
		defer drop()
		cancelled, stop := context.WithCancel(ctx)
		s.durableLeases.hold(cancelled, strings.Repeat("b", 32))
		stop()
		w.onReconcile = cancel
		<-s.StartDurableUsageRecovery(ctx)
		if w.renew != 1 || len(w.renewed) != 1 || w.renewed[0] != strings.Repeat("a", 32) || w.reconcile != 1 {
			t.Fatal("selected renewal/recovery skipped or revived cancelled receipt")
		}
	})
}

type usageWriterQuota struct {
	qr.Repository
	released int
}

func (q *usageWriterQuota) ReserveQuota(context.Context, config.QuotaConfig, qr.QuotaAdmission) (*qr.QuotaReservation, error) {
	return &qr.QuotaReservation{ID: "selected-reservation"}, nil
}
func (q *usageWriterQuota) SettleQuota(_ context.Context, _ string, _, _ *int64, known, noAttempt bool) error {
	if known || !noAttempt {
		panic("invalid admitted-response release")
	}
	q.released++
	return nil
}

func TestUsageComponentRealtimeFailureAndFinalizationWithoutPostgres(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	c.Features["durable_usage"], c.Features["budget_limits"] = true, true
	w := &usageWriterFixture{errBegin: errors.New("selected durable admission unavailable")}
	s.SetUsageRepository(w)
	quota := &usageWriterQuota{}
	s.SetQuotaRepository(quota)
	rs := &rtSession{s: s, r: httptest.NewRequest(http.MethodGet, "/v1/realtime", nil), cfg: c, key: &c.Keys[0], usage: &usageState{keyID: "key", principal: "principal", model: "public", operation: "realtime"}}
	resp, refusal := rs.admit(nil, false, "event")
	if resp != nil || refusal == nil || refusal.code != "durable_usage_unavailable" || w.begin != 1 || quota.released != 1 {
		t.Fatal("realtime receipt failure leaked reserved response", refusal, w.begin, quota.released)
	}
	c.Features["budget_limits"] = false
	w.errBegin = nil
	resp, refusal = rs.admit(nil, false, "event-two")
	if refusal != nil || resp == nil || resp.durable == nil || w.begin != 2 {
		t.Fatal("selected realtime receipt requires PostgreSQL", refusal)
	}
	resp.started = time.Now()
	rs.settle(resp, rtOutcome{status: 200, ended: true})
	if w.finalize != 1 || w.record != 0 || w.valued != 0 {
		t.Fatal("realtime selected finalization skipped or used ordinary event fallback")
	}
}
