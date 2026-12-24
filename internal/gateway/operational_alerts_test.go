package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type opsRecord struct {
	event, subject, dedupe string
	detail                 map[string]string
}

type fakeOpsStore struct {
	mu      sync.Mutex
	pingErr error
	failErr error
	block   bool
	pings   int
	records []opsRecord
}

func (f *fakeOpsStore) Ping(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pings++
	return f.pingErr
}

func (f *fakeOpsStore) RecordAlertEvent(ctx context.Context, event, subject string, detail map[string]string, dedupe string) error {
	f.mu.Lock()
	block, fail := f.block, f.failErr
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	if fail != nil {
		return fail
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, opsRecord{event, subject, dedupe, detail})
	return nil
}

func (f *fakeOpsStore) take() []opsRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.records
	f.records = nil
	return r
}

func opsApplied(cooldown time.Duration) config.AppliedOperationalAlerts {
	a := config.OperationalAlerts{}.Applied()
	a.Cooldown = cooldown
	return a
}

func allSubscribed(string) bool { return true }

// Only transitions are recorded: a condition that stays down records once,
// recovery records "resolved", and a repeat of the same state records nothing.
func TestOperationalAlertsRecordTransitionsOnly(t *testing.T) {
	m, st := newOperationalMonitor(), &fakeOpsStore{}
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	a := opsApplied(5 * time.Minute)
	step := func(at time.Duration, up bool) []opsRecord {
		m.evaluate(t0.Add(at), a, opsInputs{dbChecked: true, dbUp: up})
		if err := m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed); err != nil {
			t.Fatal(err)
		}
		return st.take()
	}
	if got := step(0, true); len(got) != 0 {
		t.Fatal("a healthy start recorded", got)
	}
	got := step(time.Minute, false)
	if len(got) != 1 || got[0].event != "database_down" || got[0].subject != "postgresql" || got[0].detail["state"] != "firing" {
		t.Fatal("down not recorded once", got)
	}
	for i := 2; i < 6; i++ {
		if got := step(time.Duration(i)*time.Minute, false); len(got) != 0 {
			t.Fatal("a sustained outage recorded again", got)
		}
	}
	got = step(7*time.Minute, true)
	if len(got) != 1 || got[0].detail["state"] != "resolved" || got[0].detail["firing_since"] != "2026-11-09T10:01:00Z" {
		t.Fatal("recovery not recorded", got)
	}
	if got := step(8*time.Minute, true); len(got) != 0 {
		t.Fatal("a healthy database recorded again", got)
	}
}

// A flapping condition records at most one event per cooldown and converges
// to the observed state once the cooldown has passed.
func TestOperationalAlertsRateLimitFlapping(t *testing.T) {
	m, st := newOperationalMonitor(), &fakeOpsStore{}
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	a := opsApplied(10 * time.Minute)
	open := func(at time.Duration, n int) {
		state := "closed"
		if n > 0 {
			state = "open"
		}
		m.evaluate(t0.Add(at), a, opsInputs{breakers: []telemetry.BreakerSample{{Provider: "p", Model: "m", State: state, Destinations: 1}}})
		if err := m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 9; i++ { // open, closed, open, ... every minute
		open(time.Duration(i)*time.Minute, (i+1)%2)
	}
	got := st.take()
	// One firing, its immediate resolve, then nothing until the cooldown.
	if len(got) != 2 || got[0].event != "provider_circuit_open" || got[0].subject != "p/m" || got[0].detail["state"] != "firing" || got[1].detail["state"] != "resolved" || got[0].detail["replica"] == "" {
		t.Fatal("flapping was not limited to one firing per cooldown", got)
	}
	open(11*time.Minute, 1) // still open after the cooldown: catches up
	got = st.take()
	if len(got) != 1 || got[0].detail["state"] != "firing" {
		t.Fatal("state did not converge after the cooldown", got)
	}
	// half_open is a failing destination awaiting its trial: still firing.
	m.evaluate(t0.Add(12*time.Minute), a, opsInputs{breakers: []telemetry.BreakerSample{{Provider: "p", Model: "m", State: "half_open", Destinations: 1}}})
	_ = m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed)
	if got := st.take(); len(got) != 0 {
		t.Fatal("half_open resolved a failing circuit", got)
	}
	// A destination that leaves the snapshot (configuration change) is closed.
	m.evaluate(t0.Add(33*time.Minute), a, opsInputs{})
	_ = m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed)
	if got := st.take(); len(got) != 1 || got[0].detail["state"] != "resolved" {
		t.Fatal("vanished destination not resolved", got)
	}
}

// Failed writes are kept and retried with the same deduplication key, so a
// retry (or another replica in the same bucket) never doubles an event; the
// queue is bounded.
func TestOperationalAlertsRetryWithStableDedupe(t *testing.T) {
	m, st := newOperationalMonitor(), &fakeOpsStore{failErr: errors.New("database down")}
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	a := opsApplied(5 * time.Minute)
	m.evaluate(t0, a, opsInputs{dbChecked: true, dbUp: false})
	if m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed) == nil || len(m.pending) != 1 {
		t.Fatal("a failed write was not kept")
	}
	key := m.pending[0].dedupe
	st.mu.Lock()
	st.failErr = nil
	st.mu.Unlock()
	m.evaluate(t0.Add(time.Minute), a, opsInputs{dbChecked: true, dbUp: false})
	if err := m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed); err != nil {
		t.Fatal(err)
	}
	got := st.take()
	if len(got) != 1 || got[0].dedupe != key || !strings.HasPrefix(key, "database_down:postgresql:"+m.replica+":firing:") {
		t.Fatal("retry changed the event or its key", got, key)
	}
	for i := 0; i < opsMaxPending+10; i++ {
		m.enqueue(opsPending{event: "database_down"})
	}
	if len(m.pending) != opsMaxPending || m.dropped != 10 {
		t.Fatal("pending queue is not bounded", len(m.pending), m.dropped)
	}
}

// Error ratio and latency are judged per provider over the interval delta,
// only with enough traffic; too little traffic keeps the reported state.
func TestOperationalAlertsProviderErrorRateAndLatency(t *testing.T) {
	m, st := newOperationalMonitor(), &fakeOpsStore{}
	t0 := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	a := opsApplied(time.Minute)
	bounds := telemetry.LatencyBuckets()
	snap := func(attempts, errs, answered uint64, slow bool) telemetry.OperationalSnapshot {
		var tot telemetry.ProviderTotals
		tot.Attempts, tot.Errors, tot.LatencyCount = attempts, errs, answered
		for i, b := range bounds {
			if !slow || b > 30 {
				tot.Latency[i] = answered
			}
		}
		return telemetry.OperationalSnapshot{Providers: map[string]telemetry.ProviderTotals{"openai": tot}}
	}
	run := func(at time.Duration, s telemetry.OperationalSnapshot) []opsRecord {
		m.evaluate(t0.Add(at), a, opsInputs{snapshot: s})
		_ = m.flush(context.Background(), st, (&Server{}).backgroundStoreContext, allSubscribed)
		return st.take()
	}
	run(0, snap(0, 0, 0, false))
	got := run(2*time.Minute, snap(100, 30, 70, true))
	events := map[string]string{}
	for _, r := range got {
		events[r.event] = r.detail["state"]
	}
	if events["provider_error_rate"] != "firing" || events["provider_slow"] != "firing" || len(got) != 2 {
		t.Fatal("error ratio or latency did not fire", got)
	}
	if got := run(4*time.Minute, snap(105, 31, 74, false)); len(got) != 0 {
		t.Fatal("five attempts changed the state", got)
	}
	got = run(6*time.Minute, snap(205, 32, 174, false))
	if len(got) != 2 || got[0].detail["state"] != "resolved" || got[1].detail["state"] != "resolved" {
		t.Fatal("recovery not recorded", got)
	}
	// Low traffic accumulates across intervals until it can be judged.
	for i, n := range []uint64{215, 225} { // 10 attempts per interval, all failing
		got = run(time.Duration(8+2*i)*time.Minute, snap(n, 32+n-205, 174, false))
	}
	if len(got) != 1 || got[0].event != "provider_error_rate" || got[0].detail["state"] != "firing" || got[0].detail["attempts"] != "20" {
		t.Fatal("low traffic was never judged", got)
	}
	// A provider that stops receiving traffic resolves instead of firing forever.
	got = run(30*time.Minute, snap(225, 52, 174, false))
	if len(got) != 1 || got[0].detail["state"] != "resolved" || got[0].detail["reason"] != "no_traffic" {
		t.Fatal("idle provider kept firing", got)
	}
}

// With the flag off nothing is pinged, evaluated or recorded; with it on, an
// event no channel subscribes to is not recorded either.
func TestOperationalAlertsFlagOffRecordsNothing(t *testing.T) {
	st := &fakeOpsStore{pingErr: errors.New("down")}
	c := &config.Config{Features: map[string]bool{"alert_channels": true}}
	s := New(c, nil)
	s.opsStoreOverride = st
	s.metrics.UsageWriteFailure()
	for i := 0; i < 3; i++ {
		s.runOperationalAlerts(context.Background(), time.Now().Add(time.Duration(i)*time.Hour))
	}
	if st.pings != 0 || len(st.take()) != 0 {
		t.Fatal("flag off still evaluated or recorded")
	}
	c.Features["operational_alerts"] = true
	c.Alerting.Channels = []config.AlertChannel{{ID: "ops", Events: []string{"mcp_health_failed"}}}
	s.runOperationalAlerts(context.Background(), time.Now())
	if st.pings != 1 || len(st.take()) != 0 {
		t.Fatal("unsubscribed event recorded")
	}
	c.Alerting.Channels[0].Events = []string{"database_down"}
	st.mu.Lock()
	st.pingErr = nil
	st.mu.Unlock()
	s.runOperationalAlerts(context.Background(), time.Now().Add(time.Hour))
	if got := st.take(); len(got) != 1 || got[0].event != "database_down" || got[0].detail["state"] != "resolved" {
		t.Fatal("subscribed event not recorded", got)
	}
	// Turning the flag off forgets the state.
	c.Features["operational_alerts"] = false
	s.runOperationalAlerts(context.Background(), time.Now())
	if len(s.opsAlerts.conds) != 0 || s.opsAlerts.prev != nil {
		t.Fatal("flag off kept state")
	}
}

// A storage write that hangs never holds the metrics lock: request-path
// counters and /metrics keep working while the monitor waits, and the
// evaluation ends with its context.
func TestOperationalAlertsDoNotBlockRequestPath(t *testing.T) {
	st := &fakeOpsStore{pingErr: errors.New("down"), block: true}
	c := &config.Config{Features: map[string]bool{"alert_channels": true, "operational_alerts": true}, Alerting: config.AlertingConfig{Channels: []config.AlertChannel{{ID: "ops", Events: []string{"database_down"}}}}}
	s := New(c, nil)
	s.opsStoreOverride = st
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.runOperationalAlerts(ctx, time.Now())
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st.mu.Lock()
		pinged := st.pings
		st.mu.Unlock()
		if pinged > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the write is now blocked
	finished := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			s.metrics.UsageWriteFailure()
			s.metrics.ProviderError("p", "m", telemetry.ProviderErrorTransport)
		}
		var b bytes.Buffer
		s.metrics.Write(&b)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("request-path metrics blocked behind the alert write")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("evaluation did not end with its context")
	}
}

func TestProviderErrorClass(t *testing.T) {
	for _, tc := range []struct {
		result string
		status int
		want   string
	}{{"response", 200, ""}, {"response", 404, ""}, {"response", 429, "status_429"}, {"response", 503, "status_5xx"}, {"transport_error", 0, "transport"}, {"invalid_response", 0, "invalid_response"}, {"client_cancelled", 499, ""}, {"gateway_panic", 503, ""}} {
		if got := providerErrorClass(tc.result, tc.status); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	m := telemetry.NewMetrics()
	m.Attempt("p", "m", "response", time.Second)
	m.Attempt("p", "m", "client_cancelled", time.Second)
	m.ProviderError("p", "m", "status_5xx")
	m.ProviderError("p", "m", "")
	snap := m.Operational().Providers["p"]
	if snap.Attempts != 1 || snap.Errors != 1 || snap.LatencyCount != 1 {
		t.Fatal("cancelled attempts or empty classes counted", snap)
	}
	var b bytes.Buffer
	m.Write(&b)
	for _, want := range []string{`gateway_provider_errors_total{provider="p",model="m",class="status_5xx"} 1`, "\ngateway_usage_write_failures_total 0\n"} {
		if !strings.Contains(b.String(), want) {
			t.Fatal("missing series", want)
		}
	}
}

// PagerDuty gets one incident per condition: firing triggers and resolved
// resolves the same dedup key.
func TestOperationalAlertPagerDutyResolves(t *testing.T) {
	c := &config.Config{}
	for state, action := range map[string]string{"firing": "trigger", "resolved": "resolve"} {
		detail, _ := json.Marshal(map[string]string{"state": state, "open_destinations": "1", "replica": "r1"})
		p := alertPayload{Event: "provider_circuit_open", DeliveryID: "d-" + state, Operational: &store.AlertEvent{Event: "provider_circuit_open", Subject: "p/m", Detail: detail}}
		b, err := alertBody(c, "pagerduty", p)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Action string `json:"event_action"`
			Dedup  string `json:"dedup_key"`
		}
		if json.Unmarshal(b, &body) != nil || body.Action != action || body.Dedup != "provider_circuit_open:p/m:r1" {
			t.Fatal(state, string(b))
		}
		if text := alertText(c, p); !strings.Contains(text, "circuit breaker for p/m") || !strings.HasSuffix(text, "(replica r1).") {
			t.Fatal(text)
		}
	}
}

// Every series the shipped alert rules use is one the gateway exports.
func TestAlertRulesUseExportedSeries(t *testing.T) {
	// The optional SLO rules are held to the same rule.
	for _, file := range []string{"alert-rules.yml", "slo-rules.yml"} {
		t.Run(file, func(t *testing.T) { testRulesUseExportedSeries(t, file) })
	}
}

func testRulesUseExportedSeries(t *testing.T, file string) {
	rules, err := os.ReadFile(filepath.Join("..", "..", "deploy", "observability", file))
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	for _, dir := range []string{".", filepath.Join("..", "telemetry")} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") {
				b, _ := os.ReadFile(f)
				source.Write(b)
			}
		}
	}
	// Label values and annotations are quoted; only series names remain.
	unquoted := regexp.MustCompile(`"[^"]*"`).ReplaceAllString(string(rules), "")
	names := regexp.MustCompile(`gateway_[a-z_]+`).FindAllString(unquoted, -1)
	if minimum := map[string]int{"alert-rules.yml": 7, "slo-rules.yml": 1}[file]; len(names) < minimum {
		t.Fatal("no series found in the rules")
	}
	for _, n := range names {
		n = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(n, "_bucket"), "_count"), "_sum")
		if !strings.Contains(source.String(), "# TYPE "+n+" ") {
			t.Fatal("alert rule uses a series the gateway does not export:", n)
		}
	}
}

func TestEventWebhookCircuitRecoveryRequiresClosedObservation(t *testing.T) {
	monitor, events := newOperationalMonitor(), &fakeOpsStore{}
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	step := func(i int, samples ...telemetry.BreakerSample) []opsRecord {
		t.Helper()
		monitor.evaluateWebhookCircuits(start.Add(time.Duration(i)*time.Minute), time.Minute, samples)
		if err := monitor.flush(context.Background(), events, (&Server{}).backgroundStoreContext, allSubscribed); err != nil {
			t.Fatal(err)
		}
		return events.take()
	}
	sample := telemetry.BreakerSample{Provider: "provider", Model: "model", State: "open", Destinations: 1}
	if got := step(0, sample); len(got) != 1 || got[0].event != "webhook_provider_circuit" || got[0].detail["state"] != "firing" {
		t.Fatal("open circuit did not emit an unhealthy event", got)
	}
	sample.State = "half_open"
	if got := step(1, sample); len(got) != 0 {
		t.Fatal("a half-open circuit did not prove recovery", got)
	}
	if got := step(2); len(got) != 0 {
		t.Fatal("a removed target did not prove recovery", got)
	}
	sample.State = "open"
	if got := step(3, sample); len(got) != 1 || got[0].detail["state"] != "firing" {
		t.Fatal("reintroduced target did not emit its open observation", got)
	}
	sample.State = "closed"
	if got := step(4, sample); len(got) != 1 || got[0].detail["state"] != "resolved" {
		t.Fatal("observed closed circuit did not emit recovery", got)
	}
}
