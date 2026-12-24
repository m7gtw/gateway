package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	qr "github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	ur "github.com/m7gtw/gateway/internal/usagerepo"
)

// slowAdmissionStore answers after delay unless the caller's deadline ends
// first, as a primary several round trips away does under contention. It
// records the bound each call received.
type slowAdmissionStore struct {
	qr.Repository
	delay time.Duration
	mu    sync.Mutex
	bound []time.Duration
}

func (q *slowAdmissionStore) wait(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); ok {
		q.mu.Lock()
		q.bound = append(q.bound, time.Until(deadline))
		q.mu.Unlock()
	}
	select {
	case <-time.After(q.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (q *slowAdmissionStore) AdmitRPM(ctx context.Context, _ []config.RatePolicy) error {
	return q.wait(ctx)
}
func (q *slowAdmissionStore) ReserveQuota(ctx context.Context, _ config.QuotaConfig, _ qr.QuotaAdmission) (*qr.QuotaReservation, error) {
	return nil, q.wait(ctx)
}

func (q *slowAdmissionStore) lastBound(t *testing.T) time.Duration {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.bound) == 0 {
		t.Fatal("the store call carried no deadline")
	}
	return q.bound[len(q.bound)-1]
}

func within(got, want time.Duration) bool {
	return got > want-250*time.Millisecond && got <= want
}

// storage.database.admission_timeout bounds the database admission of a
// request: a slower store than the bound still refuses with 503
// (fail-closed), and a bound raised above the store's latency admits it.
func TestDatabaseAdmissionTimeoutBoundsRPMAndQuota(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	if s.admissionBound() != 30*time.Second {
		t.Fatal("the fixture's admission bound", s.admissionBound())
	}
	slow := &slowAdmissionStore{delay: 600 * time.Millisecond}
	s.SetQuotaRepository(slow)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["rate_limits"] = true })
	editLiveConfig(s, func(cfg *config.Config) {
		cfg.RatePolicies = []config.RatePolicy{{ID: "rpm", Subject: "key", SubjectID: s.config.Load().Keys[0].ID, RPM: 1}}
	})

	s.databaseBounds.admission.Store(int64(300 * time.Millisecond))
	w := httptest.NewRecorder()
	start := time.Now()
	if s.enforceRPM(w, httptest.NewRequest("POST", "/v1/chat/completions", nil), &s.config.Load().Keys[0]) || w.Code != 503 {
		t.Fatal("an admission slower than its bound was not refused", w.Code)
	}
	if elapsed := time.Since(start); elapsed > 550*time.Millisecond || !within(slow.lastBound(t), 300*time.Millisecond) {
		t.Fatal("RPM admission was not bounded by admission_timeout", elapsed, slow.lastBound(t))
	}

	s.databaseBounds.admission.Store(int64(5 * time.Second))
	w = httptest.NewRecorder()
	if !s.enforceRPM(w, httptest.NewRequest("POST", "/v1/chat/completions", nil), &s.config.Load().Keys[0]) || !within(slow.lastBound(t), 5*time.Second) {
		t.Fatal("a raised admission_timeout did not admit a slow store", w.Code, slow.lastBound(t))
	}

	// The budget reservation of the same request uses the same bound.
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["rate_limits"] = false })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["budget_limits"] = true })
	s.databaseBounds.admission.Store(int64(300 * time.Millisecond))
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":1}`); got.Code != 503 || !within(slow.lastBound(t), 300*time.Millisecond) {
		t.Fatal("quota reservation was not bounded by admission_timeout", got.Code, slow.lastBound(t))
	}
}

// Managed key authentication is bounded the same way: a lookup that does
// not finish within admission_timeout answers 503 auth_unavailable.
func TestDatabaseAdmissionTimeoutBoundsManagedKeyLookup(t *testing.T) {
	s := fixture(t)
	s.databaseBounds.admission.Store(int64(400 * time.Millisecond))
	var bound time.Duration
	s.keyReader = keyReaderFunc(func(ctx context.Context, _ []byte) (*config.Key, error) {
		deadline, _ := ctx.Deadline()
		bound = time.Until(deadline)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	got := call(s, "GET", "/v1/models", unknownBearer, "")
	if got.Code != 503 || !within(bound, 400*time.Millisecond) {
		t.Fatal("managed key lookup was not bounded by admission_timeout", got.Code, bound)
	}
}

// slowReceiptStore writes a durable receipt after delay unless the caller's
// deadline ends first, recording the bound it received.
type slowReceiptStore struct {
	usageWriterFixture
	slow *slowAdmissionStore
}

func (u *slowReceiptStore) BeginDurableUsage(ctx context.Context, _ string, _ ur.UsageEvent, _ *ur.UsageValuation) error {
	u.begin++
	return u.slow.wait(ctx)
}

// The durable receipt written before the provider is called is a step of
// the request's admission, as a realtime response's is: a receipt
// slower than admission_timeout refuses with 503 and the provider is not
// called; a bound raised above the store's latency admits the request.
func TestDatabaseAdmissionTimeoutBoundsTheDurableReceipt(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["usage_analytics"], cfg.Features["durable_usage"] = true, true })
	s.store = &store.Store{} // Poisonous: only the selected writer may be used.
	s.SetIdentityRepository(&identityReaderFixture{}, 0)
	w := &slowReceiptStore{slow: &slowAdmissionStore{delay: 600 * time.Millisecond}}
	s.SetUsageRepository(w)
	requests := 0
	s.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("synthetic provider failure")
	})}
	s.clientHTTP1 = s.client
	body := `{"model":"public","messages":[{"role":"user","content":"hello"}]}`

	s.databaseBounds.admission.Store(int64(300 * time.Millisecond))
	start := time.Now()
	got := call(s, http.MethodPost, "/v1/chat/completions", testToken, body)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "durable_usage_unavailable") || requests != 0 {
		t.Fatal("a receipt slower than its bound was not refused before the provider", got.Code, got.Body.String(), requests)
	}
	if elapsed := time.Since(start); elapsed > 550*time.Millisecond || !within(w.slow.lastBound(t), 300*time.Millisecond) {
		t.Fatal("the durable receipt was not bounded by admission_timeout", elapsed, w.slow.lastBound(t))
	}

	s.databaseBounds.admission.Store(int64(5 * time.Second))
	got = call(s, http.MethodPost, "/v1/chat/completions", testToken, body)
	if requests == 0 || !within(w.slow.lastBound(t), 5*time.Second) {
		t.Fatal("a raised admission_timeout did not admit a slow receipt", got.Code, got.Body.String(), w.slow.lastBound(t))
	}
}

// New captures the configured value once, like every storage.database
// setting; a Server built in code keeps the default.
func TestDatabaseAdmissionTimeoutCapturedAtBoot(t *testing.T) {
	c := &config.Config{Version: 1, Features: map[string]bool{}, Storage: config.Storage{Database: config.DatabaseConfig{AdmissionTimeout: "750ms"}}}
	if s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil))); s.admissionBound() != 750*time.Millisecond {
		t.Fatal("configured admission_timeout not captured", s.admissionBound())
	}
	c.Storage.Database.AdmissionTimeout = ""
	if s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil))); s.admissionBound() != 2*time.Second {
		t.Fatal("default admission bound", s.admissionBound())
	}
	ctx, cancel := (&Server{}).admissionContext(context.Background())
	defer cancel()
	if deadline, ok := ctx.Deadline(); !ok || !within(time.Until(deadline), 2*time.Second) {
		t.Fatal("a Server without New lost the default bound")
	}
}

// Every usage write gets at least the admission bound the request's own
// admission steps had (a single charge also settles the quota in it), and
// never less than its own 1.5 s when the admission bound is lower.
func TestUsageWriteTimeoutFollowsTheAdmissionBound(t *testing.T) {
	s := &Server{}
	s.databaseBounds.admission.Store(int64(7 * time.Second))
	if got := s.usageWriteTimeout(); got != 7*time.Second {
		t.Fatal("usage write bound below a raised admission bound", got)
	}
	low := &Server{}
	low.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	if got := low.usageWriteTimeout(); got != 1500*time.Millisecond {
		t.Fatal("usage write bound below its own", got)
	}
	if got := (&Server{}).usageWriteTimeout(); got != 2*time.Second {
		t.Fatal("a Server without New lost the default bound", got)
	}
}

// infrastructure.database gains admission_timeout and failover_warning only
// for parameter_catalog_version 26 or later.
func TestInfrastructureDatabaseFieldsFollowTheCatalogVersion(t *testing.T) {
	s, cookie := adminFixture(t)
	for version, present := range map[string]bool{"": false, "?parameter_catalog_version=25": false, "?parameter_catalog_version=26": true} {
		res := adminGet(s, "/api/v1/admin/config"+version, cookie)
		var body struct {
			Infrastructure struct {
				Database map[string]any `json:"database"`
			} `json:"infrastructure"`
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &body) != nil || body.Infrastructure.Database == nil {
			t.Fatal("config", version, res.Code)
		}
		_, admission := body.Infrastructure.Database["admission_timeout"]
		warning, warned := body.Infrastructure.Database["failover_warning"]
		if admission != present || warned != present || warning != nil {
			t.Fatal("database summary shape", version, body.Infrastructure.Database)
		}
	}
}
