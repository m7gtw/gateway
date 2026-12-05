package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestActiveResilienceSignedPinsPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := responsesServer(t, "http://origin.invalid")
	defer s.CloseIdleConnections()
	c := s.config.Load()
	c.Features["active_health_checks"], c.Features["health_based_routing"] = true, true
	c.Models[0].Targets[0].HealthCheck = &config.TargetHealthCheck{Path: "/metadata"}
	one := 1
	c.Resiliency.HealthChecks = &config.HealthChecksConfig{FailureThreshold: &one}
	s.SetStore(db, 0)
	var calls atomic.Int32
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"resp_fixture","status":"completed"}`)), Request: r}, nil
	})}
	dest, _, e := s.healthDestinations(c, &c.Models[0])
	if e != nil {
		t.Fatal(e)
	}
	token, claimed, e := db.ClaimTargetHealth(t.Context(), 0, dest[0], c.Resiliency.HealthSettings())
	if e != nil || !claimed {
		t.Fatal(e)
	}
	if e = db.CompleteTargetHealth(t.Context(), 0, dest[0], token, 503, false, c.Resiliency.HealthSettings()); e != nil {
		t.Fatal(e)
	}
	own := s.wrapResponseID(responseRef{Provider: "a", Upstream: "resp_fixture", Key: "test"})
	foreign := s.wrapResponseID(responseRef{Provider: "a", Upstream: "resp_fixture", Key: "other"})
	for _, tc := range []struct {
		id     string
		status int
	}{{own, 503}, {foreign, 404}, {own + "invalid", 404}} {
		raw, _ := json.Marshal(map[string]any{"model": "public", "input": "x", "previous_response_id": tc.id})
		w := callAs(s, testToken, "POST", "/v1/responses", string(raw))
		if w.Code != tc.status || calls.Load() != 0 {
			t.Fatal("all-excluded signed pin semantics", tc.status, w.Code, calls.Load(), w.Body.String())
		}
	}
	// Existing owned reads are pinned and remain available; health never reroutes.
	w := call(s, "GET", "/v1/responses/"+own, testToken, "")
	if w.Code != 200 || calls.Load() != 1 {
		t.Fatal("owned read was health-rerouted/refused", w.Code, calls.Load())
	}
}

type activeProbeFaultBody struct {
	entered  chan struct{}
	ctx      context.Context
	closed   *atomic.Bool
	deadline bool
}

func (b *activeProbeFaultBody) Read([]byte) (int, error) {
	if b.entered != nil {
		close(b.entered)
		b.entered = nil
	}
	if b.deadline {
		return 0, context.DeadlineExceeded
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}
func (b *activeProbeFaultBody) Close() error { b.closed.Store(true); return nil }
func TestActiveResilienceProbeReadFailureAndShutdownPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s := fixture(t, "http://origin.invalid")
	defer s.CloseIdleConnections()
	c := s.config.Load()
	c.Features["active_health_checks"] = true
	one := 1
	c.Resiliency.HealthChecks = &config.HealthChecksConfig{FailureThreshold: &one}
	c.Models[0].Targets[0].HealthCheck = &config.TargetHealthCheck{Path: "/metadata"}
	s.SetStore(db, 0)
	var closed atomic.Bool
	var calls atomic.Int32
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &activeProbeFaultBody{ctx: r.Context(), closed: &closed, deadline: true}, Request: r}, nil
	})}
	dest, _, e := s.healthDestinations(c, &c.Models[0])
	if e != nil {
		t.Fatal(e)
	}
	p, _, e := primaryCredentialCapture(&c.Providers[0])
	if e != nil {
		t.Fatal(e)
	}
	s.probeTargetHealth(t.Context(), c, 0, c.Models[0].Targets[0], p, dest[0], c.Resiliency.HealthSettings())
	_, items, e := db.TargetHealth(t.Context(), 0, []string{dest[0].ID}, c.Resiliency.HealthSettings().StaleAfter)
	if e != nil || len(items) != 1 || items[0].State != "unhealthy" || items[0].ConsecutiveFailures != 1 || !closed.Load() || calls.Load() != 1 {
		t.Fatal("200 plus body deadline became healthy", items, e)
	}
	// A stopped worker owns no result: release/expiry determines the next probe,
	// while no success/failure counter is invented after shutdown.
	target := c.Models[0].Targets[0]
	target.HealthCheck = &config.TargetHealthCheck{Path: "/cancel"}
	d := s.resilienceDestination(c, target, p, "/cancel", nil)
	entered := make(chan struct{})
	closed.Store(false)
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &activeProbeFaultBody{ctx: r.Context(), closed: &closed, entered: entered}, Request: r}, nil
	})}
	parent, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.probeTargetHealth(parent, c, 0, target, p, d, c.Resiliency.HealthSettings()); close(done) }()
	<-entered
	cancel()
	<-done
	_, items, e = db.TargetHealth(t.Context(), 0, []string{d.ID}, c.Resiliency.HealthSettings().StaleAfter)
	if e != nil || len(items) != 1 || items[0].State != "unknown" || items[0].ConsecutiveFailures != 0 || items[0].CheckedAt != nil || !closed.Load() {
		t.Fatal("shutdown fabricated health observation", items, e)
	}
	_, circuits, e := db.SharedCircuitStatus(t.Context(), 0, []string{d.Namespace, dest[0].Namespace})
	if e != nil || len(circuits) != 0 {
		t.Fatal("active probe changed passive circuit", e)
	}
	if !errors.Is(safeResilienceCause(context.DeadlineExceeded), context.DeadlineExceeded) {
		t.Fatal("sanitized cause lost deadline identity")
	}
}
