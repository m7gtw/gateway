package gateway

import (
	"context"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Operational alert events. A background monitor, never the request
// path, compares in-process state between evaluations and records one event
// per state transition (detail state "firing", then "resolved") of each
// condition and subject, for the alert channels that subscribe to it. The
// request path only increments counters under the metrics mutex.
//
// It reads the same signals as the Prometheus rules in
// deploy/observability/alert-rules.yml, but per replica and without
// Prometheus: an installation without a Prometheus still gets told.
//
// The outbox lives in PostgreSQL, so an event that cannot be written (the
// database is the thing that is down) stays in a bounded in-memory queue and
// is retried at the next evaluation: database_down is delivered after the
// database is back, and the live signal for an outage is the
// GatewayDatabaseDown rule.
const (
	opsMaxConditions = 1024
	opsMaxPending    = 64
	opsWriteTimeout  = 2 * time.Second
)

const (
	opsFiring   = "firing"
	opsResolved = "resolved"
)

// opsStore is what the monitor needs from storage; *store.Store has both.
type opsStore interface {
	Ping(ctx context.Context) error
	RecordAlertEvent(ctx context.Context, event, subject string, detail map[string]string, dedupe string) error
}

type opsCondition struct {
	firing   bool
	lastEmit time.Time
	since    time.Time
}

type opsPending struct {
	event, subject, dedupe string
	detail                 map[string]string
}

// operationalMonitor holds the reported state of every condition. Only the
// monitor goroutine uses it; mu guards against a test or a second start.
type operationalMonitor struct {
	mu      sync.Mutex
	conds   map[string]*opsCondition
	pending []opsPending
	prev    *telemetry.OperationalSnapshot
	dropped uint64
	// untracked counts new conditions refused past opsMaxConditions.
	untracked uint64
	// replica names this process in every event: each replica judges its
	// own state, so its transitions and PagerDuty incidents are its own.
	replica string
	// errBase and latBase are the per-provider snapshots of the last
	// judgment; a provider with less than provider_min_attempts in one
	// interval accumulates up to opsMaxWindow intervals before it is judged.
	errBase, latBase map[string]opsBase
}

type opsBase struct {
	totals telemetry.ProviderTotals
	at     time.Time
}

// opsMaxWindow bounds, in intervals, how long low traffic accumulates.
const opsMaxWindow = 10

func newOperationalMonitor() *operationalMonitor {
	replica, err := os.Hostname()
	if err != nil || replica == "" {
		replica = "replica"
	}
	if len(replica) > 64 {
		replica = replica[:64]
	}
	return &operationalMonitor{conds: map[string]*opsCondition{}, replica: replica, errBase: map[string]opsBase{}, latBase: map[string]opsBase{}}
}

// opsInputs is one evaluation's view of the gateway.
type opsInputs struct {
	snapshot      telemetry.OperationalSnapshot
	breakers      []telemetry.BreakerSample
	secretEnabled bool
	secretFailing int
	dbChecked     bool
	dbUp          bool
}

// observe applies one observation. A start (firing) is reported only when
// the cooldown has passed since the last report of that condition; until
// then the reported state stays, and a later evaluation that still sees it
// reports it. An end (resolved) is reported at once, so a short incident is
// never left open for a cooldown. A flapping condition therefore yields at
// most one firing and one resolved per cooldown and always converges to the
// observed state.
func (m *operationalMonitor) observe(now time.Time, cooldown time.Duration, event, subject string, firing bool, detail map[string]string) {
	key := event + "\x00" + subject
	c := m.conds[key]
	if c == nil {
		if !firing {
			return
		}
		if len(m.conds) >= opsMaxConditions {
			m.untracked++
			return
		}
		c = &opsCondition{}
		m.conds[key] = c
	}
	if c.firing == firing || (firing && !c.lastEmit.IsZero() && now.Sub(c.lastEmit) < cooldown) {
		return
	}
	c.firing, c.lastEmit = firing, now
	state := opsResolved
	if firing {
		state, c.since = opsFiring, now
	}
	d := map[string]string{"state": state, "replica": m.replica}
	for k, v := range detail {
		d[k] = v
	}
	if !firing && !c.since.IsZero() {
		d["firing_since"] = c.since.UTC().Format(time.RFC3339)
	}
	// The bucket makes a retried write idempotent: two reports of one state
	// of one condition on one replica are at least a cooldown apart.
	dedupe := event + ":" + subject + ":" + m.replica + ":" + state + ":" + strconv.FormatInt(now.UTC().Truncate(cooldown).Unix(), 10)
	m.enqueue(opsPending{event: event, subject: subject, dedupe: dedupe, detail: d})
}

func (m *operationalMonitor) enqueue(p opsPending) {
	if len(m.pending) >= opsMaxPending {
		m.pending = m.pending[1:]
		m.dropped++
	}
	m.pending = append(m.pending, p)
}

// forget removes resolved conditions whose cooldown has passed, so the map
// only holds what may still need reporting.
func (m *operationalMonitor) forget(now time.Time, cooldown time.Duration) {
	for k, c := range m.conds {
		if !c.firing && now.Sub(c.lastEmit) >= cooldown {
			delete(m.conds, k)
		}
	}
}

func counterDelta(a, b uint64) uint64 {
	if a < b {
		return a // a counter that restarted: count from zero
	}
	return a - b
}

// latencyQuantile interpolates within the bucket holding quantile q, as
// histogram_quantile does; the open last bucket reports its lower bound.
func latencyQuantile(q float64, bounds []float64, cumulative []uint64, count uint64) float64 {
	if count == 0 {
		return math.NaN()
	}
	rank := q * float64(count)
	lower, below := 0.0, uint64(0)
	for i, bound := range bounds {
		if float64(cumulative[i]) >= rank {
			in := cumulative[i] - below
			if in == 0 {
				return bound
			}
			return lower + (bound-lower)*(rank-float64(below))/float64(in)
		}
		lower, below = bound, cumulative[i]
	}
	return bounds[len(bounds)-1]
}

// evaluate turns one view into transitions.
func (m *operationalMonitor) evaluate(now time.Time, a config.AppliedOperationalAlerts, in opsInputs) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cool := a.Cooldown
	if prev := m.prev; prev != nil {
		providers := make([]string, 0, len(in.snapshot.Providers))
		for p := range in.snapshot.Providers {
			providers = append(providers, p)
		}
		sort.Strings(providers)
		bounds := telemetry.LatencyBuckets()
		for _, p := range providers {
			cur, last := in.snapshot.Providers[p], prev.Providers[p]
			minAttempts := uint64(a.ProviderMinAttempts) // #nosec G115 -- validated to 1..MaxProviderMinAttempts
			window := time.Duration(opsMaxWindow) * a.Interval
			eb := m.baseline(m.errBase, p, last, now, window)
			attempts, errs := counterDelta(cur.Attempts, eb.Attempts), counterDelta(cur.Errors, eb.Errors)
			errs = min64(errs, attempts) // errors and attempts overflow to "other" apart
			switch {
			case attempts >= minAttempts:
				ratio := float64(errs) / float64(attempts)
				m.observe(now, cool, "provider_error_rate", p, ratio >= a.ProviderErrorRatio, map[string]string{"error_ratio": strconv.FormatFloat(ratio, 'f', 3, 64), "attempts": strconv.FormatUint(attempts, 10), "threshold": strconv.FormatFloat(a.ProviderErrorRatio, 'f', -1, 64)})
				m.errBase[p] = opsBase{cur, now}
			case cur.Attempts == last.Attempts:
				// No traffic at all (failed over, or removed from the
				// configuration): nothing is failing any more.
				m.observe(now, cool, "provider_error_rate", p, false, map[string]string{"reason": "no_traffic"})
				m.errBase[p] = opsBase{cur, now}
			}
			lb := m.baseline(m.latBase, p, last, now, window)
			count := counterDelta(cur.LatencyCount, lb.LatencyCount)
			switch {
			case count >= minAttempts:
				bins := make([]uint64, len(bounds))
				for i := range bins {
					bins[i] = counterDelta(cur.Latency[i], lb.Latency[i])
				}
				p95 := latencyQuantile(0.95, bounds, bins, count)
				m.observe(now, cool, "provider_slow", p, p95 > a.ProviderSlowP95.Seconds(), map[string]string{"p95_seconds": strconv.FormatFloat(p95, 'f', 3, 64), "threshold_seconds": strconv.FormatFloat(a.ProviderSlowP95.Seconds(), 'f', -1, 64)})
				m.latBase[p] = opsBase{cur, now}
			case cur.LatencyCount == last.LatencyCount:
				m.observe(now, cool, "provider_slow", p, false, map[string]string{"reason": "no_traffic"})
				m.latBase[p] = opsBase{cur, now}
			}
		}
		failures := counterDelta(in.snapshot.UsageWriteFailures, prev.UsageWriteFailures)
		m.observe(now, cool, "usage_write_failures", "usage", failures > 0, map[string]string{"failures": strconv.FormatUint(failures, 10)})
		for _, signal := range []string{"logs", "traces", "metrics"} {
			cur, ok := in.snapshot.Dropped[signal]
			if !ok {
				continue
			}
			dropped := counterDelta(cur, prev.Dropped[signal])
			m.observe(now, cool, "telemetry_export_drops", signal, dropped > 0, map[string]string{"dropped": strconv.FormatUint(dropped, 10)})
		}
	}
	snap := in.snapshot
	m.prev = &snap
	open := circuitSampleTotals(in.breakers)
	// A destination that left the snapshot (configuration change) is closed.
	for k, c := range m.conds {
		if event, subject := splitOpsKey(k); event == "provider_circuit_open" && c.firing {
			if _, ok := open[subject]; !ok {
				open[subject] = 0
			}
		}
	}
	subjects := make([]string, 0, len(open))
	for k := range open {
		subjects = append(subjects, k)
	}
	sort.Strings(subjects)
	for _, k := range subjects {
		m.observe(now, cool, "provider_circuit_open", k, open[k] > 0, map[string]string{"open_destinations": strconv.Itoa(open[k])})
	}
	if in.secretEnabled {
		m.observe(now, cool, "secret_manager_failures", "secret_manager", in.secretFailing > 0, map[string]string{"failing_secrets": strconv.Itoa(in.secretFailing)})
	}
	if in.dbChecked {
		m.observe(now, cool, "database_down", "postgresql", !in.dbUp, nil)
	}
	m.forget(now, cool)
}

// circuitSampleTotals preserves observed closed destinations and treats
// half-open destinations as unhealthy until a trial succeeds.
func circuitSampleTotals(samples []telemetry.BreakerSample) map[string]int {
	open := map[string]int{}
	for _, b := range samples {
		key := b.Provider + "/" + b.Model
		if _, ok := open[key]; !ok {
			open[key] = 0
		}
		// half_open is still a failing destination waiting for its trial:
		// counting it as closed would resolve and re-fire one outage.
		if b.State == "open" || b.State == "half_open" {
			open[key] += b.Destinations
		}
	}
	return open
}

// providerErrorClass names a failed provider attempt for
// gateway_provider_errors_total, or "" when the attempt says nothing bad
// about the provider: an answer below 500 other than 429, a client
// cancellation or an administrator stop.
func providerErrorClass(result string, status int) string {
	switch {
	case result == "transport_error":
		return telemetry.ProviderErrorTransport
	case result == "invalid_response":
		return telemetry.ProviderErrorInvalid
	case result != "response":
		return ""
	case status == http.StatusTooManyRequests:
		return telemetry.ProviderErrorStatus429
	case status >= 500:
		return telemetry.ProviderErrorStatus5xx
	}
	return ""
}

// baseline returns the totals a provider is judged against: the last
// judgment, or the previous evaluation when there was none or it is older
// than window (stale low traffic is dropped, not judged).
func (m *operationalMonitor) baseline(bases map[string]opsBase, p string, last telemetry.ProviderTotals, now time.Time, window time.Duration) telemetry.ProviderTotals {
	b, ok := bases[p]
	if !ok || now.Sub(b.at) > window {
		bases[p] = opsBase{last, now}
		return last
	}
	return b.totals
}

func min64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}

func splitOpsKey(k string) (string, string) {
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			return k[:i], k[i+1:]
		}
	}
	return k, ""
}

// flush writes the queued events in order, each a background database step
// (step is the server's backgroundStoreContext) with opsWriteTimeout as its
// own budget.
// It stops at the first failure and keeps the rest for the next evaluation;
// events no channel subscribes to are dropped unwritten.
func (m *operationalMonitor) flush(ctx context.Context, st opsStore, step func(context.Context, time.Duration) (context.Context, context.CancelFunc), subscribed func(string) bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.pending) > 0 {
		p := m.pending[0]
		if subscribed(p.event) {
			bounded, cancel := step(ctx, opsWriteTimeout)
			err := st.RecordAlertEvent(bounded, p.event, p.subject, p.detail, p.dedupe)
			cancel()
			if err != nil {
				return err
			}
		}
		m.pending = m.pending[1:]
	}
	return nil
}

func (m *operationalMonitor) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.conds, m.pending, m.prev = map[string]*opsCondition{}, nil, nil
	m.errBase, m.latBase = map[string]opsBase{}, map[string]opsBase{}
}

// operationalAlertsView is the effective monitor configuration for the API
// and the console: whether it runs, its applied thresholds and which are
// defaults. Every value applies from the next evaluation, without restart.
func operationalAlertsView(c *config.Config) map[string]any {
	o, a := c.Alerting.Operational, c.Alerting.Operational.Applied()
	source := func(set bool) string {
		if set {
			return "yaml"
		}
		return "default"
	}
	return map[string]any{
		"enabled":               c.Features["operational_alerts"] && c.Features["alert_channels"],
		"events":                config.OperationalAlertEvents,
		"restart_required":      false,
		"interval":              map[string]any{"value": a.Interval.String(), "source": source(o.Interval != "")},
		"cooldown":              map[string]any{"value": a.Cooldown.String(), "source": source(o.Cooldown != "")},
		"provider_error_ratio":  map[string]any{"value": a.ProviderErrorRatio, "source": source(o.ProviderErrorRatio != 0)},
		"provider_min_attempts": map[string]any{"value": a.ProviderMinAttempts, "source": source(o.ProviderMinAttempts != 0)},
		"provider_slow_p95":     map[string]any{"value": a.ProviderSlowP95.String(), "source": source(o.ProviderSlowP95 != "")},
	}
}

func alertSubscribed(c *config.Config, event string) bool {
	for _, ch := range c.Alerting.Channels {
		if ch.Disabled {
			continue
		}
		for _, e := range ch.Events {
			if e == event {
				return true
			}
		}
	}
	return false
}

func (s *Server) operationalStore() opsStore {
	if s.opsStoreOverride != nil {
		return s.opsStoreOverride
	}
	if s.store == nil {
		return nil
	}
	return s.store
}

// runOperationalAlerts is one evaluation. With the flag off, or alert
// channels off, it forgets every state, so turning it on starts clean.
func (s *Server) runOperationalAlerts(ctx context.Context, now time.Time) {
	c := s.config.Load()
	st := s.operationalStore()
	if c == nil || !c.Features["operational_alerts"] || !c.Features["alert_channels"] || st == nil {
		s.opsAlerts.reset()
		return
	}
	in := opsInputs{snapshot: s.metrics.Operational(), breakers: s.breakerSamples()}
	if sm := config.SecretManagerState(); sm.Enabled {
		in.secretEnabled = true
		for _, e := range sm.Entries {
			if e.Error != "" {
				in.secretFailing++
			}
		}
	}
	opts := c.Storage.Database.Normalized()
	ping, cancel := context.WithTimeout(ctx, opts.Duration(opts.AcquireTimeout))
	err := st.Ping(ping)
	cancel()
	if ctx.Err() != nil {
		return // shutting down: a cancelled ping is not an outage
	}
	in.dbChecked, in.dbUp = true, err == nil
	s.opsAlerts.evaluate(now, c.Alerting.Operational.Applied(), in)
	if err := s.opsAlerts.flush(ctx, st, s.backgroundStoreContext, func(e string) bool { return alertSubscribed(c, e) }); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "operational_alert_write_deferred", "error", err)
	}
	s.opsAlerts.mu.Lock()
	dropped, untracked := s.opsAlerts.dropped, s.opsAlerts.untracked
	s.opsAlerts.dropped, s.opsAlerts.untracked = 0, 0
	s.opsAlerts.mu.Unlock()
	if dropped > 0 {
		s.log.WarnContext(ctx, "operational_alerts_dropped", "count", dropped, "limit", opsMaxPending)
	}
	if untracked > 0 {
		s.log.WarnContext(ctx, "operational_alerts_untracked", "count", untracked, "limit", opsMaxConditions)
	}
}

// startOperationalAlerts runs the monitor until ctx ends. The interval is
// read before every wait, so a reload applies from the next evaluation.
func (s *Server) startOperationalAlerts(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "operationalAlerts")
		defer close(done)
		var webhookCircuits *operationalMonitor
		for {
			interval := config.DefaultOperationalInterval
			if c := s.config.Load(); c != nil {
				interval = c.Alerting.Operational.Applied().Interval
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case now := <-timer.C:
				s.runOperationalAlerts(ctx, now)
				c := s.config.Load()
				if c == nil || !c.Features[config.EventWebhooksFlag] || s.store == nil {
					webhookCircuits = nil
					continue
				}
				if webhookCircuits == nil {
					webhookCircuits = newOperationalMonitor()
				}
				webhookCircuits.evaluateWebhookCircuits(now, c.Alerting.Operational.Applied().Cooldown, s.breakerSamples())
				if err := webhookCircuits.flush(ctx, s.store, s.backgroundStoreContext, func(string) bool { return true }); err != nil && ctx.Err() == nil {
					s.log.WarnContext(ctx, "event_webhook_circuit_record_deferred", "error_class", "storage_unavailable")
				}
			}
		}
	}()
	return done
}

// evaluateWebhookCircuits reports recovery only for a destination observed
// closed. A removed destination has no health observation.
func (m *operationalMonitor) evaluateWebhookCircuits(now time.Time, cooldown time.Duration, samples []telemetry.BreakerSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	const event = "webhook_provider_circuit"
	open := circuitSampleTotals(samples)
	for key := range m.conds {
		_, target := splitOpsKey(key)
		if _, exists := open[target]; !exists {
			delete(m.conds, key)
		}
	}
	targets := make([]string, 0, len(open))
	for target := range open {
		targets = append(targets, target)
	}
	sort.Strings(targets)
	for _, target := range targets {
		m.observe(now, cooldown, event, target, open[target] > 0, nil)
	}
	m.forget(now, cooldown)
}
