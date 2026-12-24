package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

var errHealthUnavailable = errors.New("target health does not admit new work")
var errCircuitOpen = errors.New("provider circuit is open")

func (s *Server) resilienceVersion(c *config.Config) (int64, error) {
	// Production publication stores the immutable config before its version.
	// Fence shared state across a concurrent swap here and in PostgreSQL.
	version := s.version.Load()
	if s.config.Load() != c.Snapshot() || s.version.Load() != version {
		return 0, store.ErrConflict
	}
	return version, nil
}

// Private namespaces include actual captured account/pool and transport identity.
// No material-derived hash is returned by status APIs or emitted as a label.
func (s *Server) resilienceDestination(c *config.Config, t config.Target, p *config.Provider, path string, pool []byte) store.ResilienceDestination {
	raw, _ := json.Marshal([]any{p.ID, p.Protocol, p.BaseURL, p.APIVersion, p.Auth, p.HTTPVersion, p.Headers, t.Model, t.HealthCheck, c.Resiliency})
	h := sha256.New()
	h.Write(raw)
	h.Write([]byte{0})
	if pool == nil {
		h.Write(providerCredentialIdentity(p))
	} else {
		h.Write(pool)
		if p.Network != nil {
			stamp, e := p.Network.NetworkCaptureIdentity()
			if e == nil {
				h.Write(stamp[:])
			}
		}
	}
	if p.Network == nil {
		stamp := s.networkBoot.normalIdentity
		if p.UsesHTTP1() {
			stamp = s.networkBoot.forcedIdentity
		}
		h.Write(stamp[:])
	}
	namespace := hex.EncodeToString(h.Sum(nil))
	id := sha256.Sum256([]byte(namespace + "\x00" + path))
	return store.ResilienceDestination{ID: hex.EncodeToString(id[:]), Namespace: namespace, Retention: c.Resiliency.StateRetentionDuration(), ProviderID: p.ID, ModelID: t.Model}
}
func (s *Server) healthDestinations(c *config.Config, m *config.Model) ([]store.ResilienceDestination, []int, error) {
	out := []store.ResilienceDestination{}
	indexes := []int{}
	for i, t := range m.Targets {
		if t.HealthCheck == nil {
			continue
		}
		p := s.providerByID(c, t.Provider)
		if p == nil {
			return nil, nil, errors.New("target provider unavailable")
		}
		p, pool, e := primaryCredentialCapture(p)
		if e != nil {
			return nil, nil, e
		}
		out = append(out, s.resilienceDestination(c, t, p, t.HealthCheck.Path, pool))
		indexes = append(indexes, i)
	}
	return out, indexes, nil
}
func (s *Server) healthyTargetSet(ctx context.Context, c *config.Config, m *config.Model) (*config.Model, error) {
	if !c.Features["health_based_routing"] {
		return m, nil
	}
	dest, index, e := s.healthDestinations(c, m)
	if e != nil {
		return nil, e
	}
	if len(dest) == 0 {
		return m, nil
	}
	version, e := s.resilienceVersion(c)
	if e != nil {
		return nil, e
	}
	if s.store == nil {
		return nil, errNoStorage
	}
	ids := make([]string, len(dest))
	for i, d := range dest {
		ids[i] = d.ID
	}
	readCtx, cancel := context.WithTimeout(ctx, c.Resiliency.StateTimeoutDuration())
	_, rows, e := s.store.TargetHealth(readCtx, version, ids, c.Resiliency.HealthSettings().StaleAfter)
	cancel()
	if e != nil {
		return nil, safeResilienceCause(e)
	}
	states := map[string]string{}
	for _, v := range rows {
		states[v.ID] = v.State
	}
	blocked := map[int]bool{}
	for i, d := range dest {
		state := states[d.ID]
		blocked[index[i]] = state == "unhealthy" || state != "healthy" && c.Resiliency.HealthSettings().UnknownPolicy == "deny"
	}
	copy := *m
	copy.Targets = nil
	for i, t := range m.Targets {
		if !blocked[i] {
			copy.Targets = append(copy.Targets, t)
		}
	}
	if len(copy.Targets) == 0 {
		return nil, errHealthUnavailable
	}
	return &copy, nil
}
func (s *Server) filterHealthyTargets(w http.ResponseWriter, r *http.Request, m *config.Model) (*config.Model, bool) {
	if s.current(r).Features["health_based_routing"] {
		copy := *m
		copy.Targets = config.CloneTargets(m.Targets)
		*r = *r.WithContext(context.WithValue(r.Context(), healthIdentityKey{}, healthIdentitySnapshot{usageFor(r), &copy}))
	}
	out, e := s.healthyTargetSet(r.Context(), s.current(r), m)
	if e == nil {
		return out, true
	}
	if errors.Is(e, errHealthUnavailable) {
		if owner, ok := r.Context().Value(healthDeferredKey{}).(*usageState); ok && owner != nil && owner == usageFor(r) {
			empty := *m
			empty.Targets = nil
			return &empty, true
		}
		// gateway:problem-policy configured target health refuses new work without dispatch
		problem(w, 503, "target_unhealthy", "No eligible target has admissible health")
	} else {
		s.fail(w, r, 503, "health_state_unavailable", "Target health state unavailable", safeResilienceCause(e))
	}
	return nil, false
}

func (s *Server) beforeLocalAttemptAdmission(ctx context.Context, c *config.Config, t config.Target, p *config.Provider, path string) (func(int, error), error) {
	done, ok := s.beforeAttempt(ctx, c, t, p, path)
	if !ok {
		return func(int, error) {}, errCircuitOpen
	}
	return done, nil
}

func (s *Server) beforeAttemptAdmission(ctx context.Context, c *config.Config, t config.Target, p *config.Provider, path string) (func(int, error), error) {
	noop := func(int, error) {}
	// A local inference replica takes traffic only while its own
	// health check passes: one still loading its model, restarting,
	// stopped or blocked is skipped before any send, whatever the circuit.
	if replica, ready := s.localReplica(c, p); replica && !ready {
		return noop, errReplicaNotReady
	}
	if t.HealthCheck != nil && c.Features["health_based_routing"] {
		if _, e := s.healthyTargetSet(ctx, c, &config.Model{Targets: []config.Target{t}}); e != nil {
			return noop, e
		}
	}
	if !c.Features["shared_circuit_breaker"] || !c.Features["circuit_breaker"] {
		return s.beforeLocalAttemptAdmission(ctx, c, t, p, path)
	}
	if ctx.Err() != nil {
		return noop, ctx.Err()
	}
	version, e := s.resilienceVersion(c)
	if e != nil {
		// Shared circuit state belongs to the old generation.
		if errors.Is(e, store.ErrConflict) {
			return s.beforeLocalAttemptAdmission(ctx, c, t, p, path)
		}
		return noop, e
	}
	if s.store == nil {
		return noop, errNoStorage
	}
	pool := p.CredentialPoolIdentity()
	d := s.resilienceDestination(c, t, p, path, pool)
	admitCtx, cancel := context.WithTimeout(ctx, c.Resiliency.StateTimeoutDuration())
	admission, ok, e := s.store.AdmitSharedCircuit(admitCtx, version, d, c.Resiliency.SharedCircuitLease())
	cancel()
	if e != nil {
		if errors.Is(e, store.ErrConflict) {
			return s.beforeLocalAttemptAdmission(ctx, c, t, p, path)
		}
		return noop, safeResilienceCause(e)
	}
	if !ok {
		return noop, errCircuitOpen
	}
	var once, lateOnce sync.Once
	var answered atomic.Bool
	return func(status int, err error) {
		if cutErr, doneErr := errors.Is(err, errProviderStreamCut), errors.Is(err, errProviderAnswerDone); cutErr || doneErr {
			// The answer's late outcome: a cut is one more failure
			// of the destination, an answer relayed whole clears them. The
			// store drops it when the circuit moved since the answer, and
			// a request whose context ended says nothing about a cut.
			lateOnce.Do(func() {
				// A whole answer needs the store only when the row had
				// something to clear at admission: the usual answer adds
				// no transaction.
				if !answered.Load() || cutErr && ctx.Err() != nil || doneErr && !admission.Pending {
					return
				}
				threshold, duration := c.Resiliency.CircuitBreaker.Settings()
				finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.Resiliency.StateTimeoutDuration())
				defer cancel()
				if e := s.store.LateSharedCircuit(finishCtx, version, d, admission, cutErr, threshold, duration); e != nil {
					s.log.WarnContext(ctx, "shared_circuit_completion_failed", "provider", p.ID, "error", safeResilienceCause(e))
				}
			})
			return
		}
		once.Do(func() {
			lateFollows := errors.Is(err, errAnswerLateOutcome)
			if lateFollows {
				err = nil
			}
			neutral := ctx.Err() != nil || errors.Is(err, errAttemptNotSent)
			failure := err != nil || status == 429 || status >= 500
			answered.Store(lateFollows && !neutral && !failure)
			admission.Late = lateFollows
			threshold, duration := c.Resiliency.CircuitBreaker.Settings()
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.Resiliency.StateTimeoutDuration())
			defer cancel()
			if e := s.store.CompleteSharedCircuit(finishCtx, version, d, admission, failure, neutral, threshold, duration); e != nil {
				s.log.WarnContext(ctx, "shared_circuit_completion_failed", "provider", p.ID, "error", safeResilienceCause(e))
			}
		})
	}, nil
}

// circuitSkipReason names why circuit admission skipped a target, for its
// skipped attempt span and log line.
func circuitSkipReason(e error) string {
	switch {
	case errors.Is(e, errCircuitOpen):
		return "circuit_open"
	case errors.Is(e, errHealthUnavailable):
		return "target_unhealthy"
	case errors.Is(e, errReplicaNotReady):
		return "replica_not_ready"
	}
	return "circuit_admission_unavailable"
}

func (s *Server) attemptAdmissionFailed(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, errHealthUnavailable) {
		// gateway:problem-policy health recheck refuses without dispatch
		problem(w, 503, "target_unhealthy", "Target health no longer admits new work")
		return
	}
	if errors.Is(e, errReplicaNotReady) {
		// gateway:problem-policy replica readiness refuses without dispatch
		problem(w, 503, "replica_not_ready", "No local inference replica of this model is ready")
		return
	}
	if errors.Is(e, errCircuitOpen) {
		// gateway:problem-policy passive circuit state refuses without dispatch
		problem(w, 503, "circuit_open", "Provider circuit is open or a recovery probe is in progress")
		return
	}
	s.fail(w, r, 503, "shared_circuit_unavailable", "Circuit admission unavailable", e)
}

func (s *Server) StartActiveHealthChecks(parent context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "activeHealthChecks")
		for {
			if parent.Err() != nil {
				return
			}
			s.runActiveHealthChecks(parent)
			c := s.config.Load()
			interval := c.Resiliency.HealthSettings().Interval
			timer := time.NewTimer(interval)
			select {
			case <-parent.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}
func (s *Server) runActiveHealthChecks(parent context.Context) {
	c := s.config.Load()
	version, e := s.resilienceVersion(c)
	if e != nil {
		return
	}
	if s.store == nil || s.Panicked() {
		return
	}
	if c.Features["active_health_checks"] || c.Features["shared_circuit_breaker"] {
		pruneCtx, cancel := context.WithTimeout(parent, c.Resiliency.StateTimeoutDuration())
		if e := s.store.PruneResilienceState(pruneCtx, version, c.Resiliency.StateRetentionDuration()); e != nil && parent.Err() == nil {
			s.log.WarnContext(parent, "resilience_state_prune_failed", "error", safeResilienceCause(e))
		}
		cancel()
	}
	if !c.Features["active_health_checks"] {
		return
	}
	policy := c.Resiliency.HealthSettings()
	type work struct {
		t config.Target
		p *config.Provider
		d store.ResilienceDestination
	}
	jobs := []work{}
	seen := map[string]bool{}
	for _, m := range c.Models {
		if m.Disabled || m.IsAlias() {
			continue
		}
		for _, t := range m.Targets {
			if t.HealthCheck == nil {
				continue
			}
			p := s.providerByID(c, t.Provider)
			if p == nil {
				continue
			}
			captured, pool, e := primaryCredentialCapture(p)
			if e != nil {
				continue
			}
			d := s.resilienceDestination(c, t, captured, t.HealthCheck.Path, pool)
			if !seen[d.ID] {
				seen[d.ID] = true
				jobs = append(jobs, work{t, captured, d})
			}
		}
	}
	queue := make(chan work)
	var wg sync.WaitGroup
	for range policy.MaxConcurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer corekit.RecoverWorker(s.log, "targetHealthProbe")
			for job := range queue {
				s.probeTargetHealth(parent, c, version, job.t, job.p, job.d, policy)
			}
		}()
	}
	for _, job := range jobs {
		select {
		case <-parent.Done():
			close(queue)
			wg.Wait()
			return
		case queue <- job:
		}
	}
	close(queue)
	wg.Wait()
}
func (s *Server) probeTargetHealth(parent context.Context, c *config.Config, version int64, t config.Target, p *config.Provider, d store.ResilienceDestination, policy config.HealthCheckSettings) {
	if parent.Err() != nil {
		return
	}
	claimCtx, cancel := context.WithTimeout(parent, c.Resiliency.StateTimeoutDuration())
	token, claimed, e := s.store.ClaimTargetHealth(claimCtx, version, d, policy)
	cancel()
	if e != nil {
		if parent.Err() == nil {
			s.log.WarnContext(parent, "health_probe_claim_failed", "provider", p.ID, "error", safeResilienceCause(e))
		}
		return
	}
	if !claimed {
		return
	}
	request := (&http.Request{URL: &url.URL{Path: "/internal/health"}, Header: make(http.Header)}).WithContext(parent)
	request = s.withProviderNetworkSnapshot(request)
	if s.current(request) != c {
		return
	}
	root := telemetry.NewRoot("")
	root.RequestID = "health." + corekit.RandomHex(16)
	ctx := telemetry.ContextWithSpan(request.Context(), root)
	ctx, cancel = context.WithTimeout(ctx, policy.Timeout)
	started := time.Now()
	status := 0
	outcome := "unhealthy"
	kind := 3
	success := false
	defer func() {
		cancel()
		s.log.InfoContext(ctx, "target_health_probe", "provider", p.ID, "model", t.Model, "status", status, "healthy", success, "outcome", outcome)
		s.tracer.Record(telemetry.Span{Context: root, Name: "provider.health", Kind: kind, Started: started, Ended: time.Now(), StatusCode: status, RequestID: root.RequestID, Provider: p.ID, Model: t.Model})
	}()
	if parent.Err() != nil {
		outcome = "cancelled"
		kind = 1
		return
	}
	resp, e := s.forwardMethodProfile(ctx, t.HealthCheck.EffectiveMethod(), p, t.HealthCheck.Path, "", nil, make(http.Header))
	if resp != nil {
		status = resp.StatusCode
		_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		closeErr := resp.Body.Close()
		if e == nil {
			e = drainErr
		}
		if e == nil {
			e = closeErr
		}
	}
	if e == nil && ctx.Err() != nil {
		e = context.Cause(ctx)
	}
	if parent.Err() != nil {
		outcome = "cancelled"
		return
	}
	if providerNotSent(e) {
		outcome = "not_sent"
		kind = 1
		return
	}
	success = e == nil && t.HealthCheck.Successful(status)
	if success {
		outcome = "healthy"
	}
	if e != nil {
		s.log.WarnContext(ctx, "health_probe_failed", "provider", p.ID, "error", safeResilienceCause(e))
	}
	finishCtx, finish := context.WithTimeout(parent, c.Resiliency.StateTimeoutDuration())
	defer finish()
	if e := s.store.CompleteTargetHealth(finishCtx, version, d, token, status, success, policy); e != nil {
		s.log.WarnContext(ctx, "health_probe_record_failed", "provider", p.ID, "error", safeResilienceCause(e))
	}
}

// The cause remains inspectable by cancellation/retry owners; diagnostics only
// serialize a finite class/SQLSTATE and never a driver message or URL.
type resilienceCause struct {
	cause error
	class string
}

func (e *resilienceCause) Error() string { return "resilience state " + e.class }
func (e *resilienceCause) Unwrap() error { return e.cause }
func safeResilienceCause(e error) error {
	if e == nil {
		return nil
	}
	class := "unavailable"
	switch {
	case errors.Is(e, context.Canceled):
		class = "cancelled"
	case errors.Is(e, context.DeadlineExceeded):
		class = "deadline"
	case errors.Is(e, store.ErrConflict):
		class = "configuration_changed"
	default:
		var pg *pgconn.PgError
		if errors.As(e, &pg) && len(pg.Code) == 5 {
			valid := true
			for _, r := range pg.Code {
				valid = valid && (r >= '0' && r <= '9' || r >= 'A' && r <= 'Z')
			}
			if valid {
				class = "postgres_" + pg.Code
			}
		}
	}
	return &resilienceCause{e, class}
}

type healthIdentityKey struct{}
type healthIdentitySnapshot struct {
	owner *usageState
	model *config.Model
}

// The snapshot proves only already-authorized identity/condition membership;
// selecting a provider still uses the health-filtered targets.
func healthReferenceModel(r *http.Request, m *config.Model) *config.Model {
	v, ok := r.Context().Value(healthIdentityKey{}).(healthIdentitySnapshot)
	if ok && v.owner != nil && v.owner == usageFor(r) && v.model != nil && v.model.ID == m.ID {
		return v.model
	}
	return m
}
func healthPinnedAvailable(w http.ResponseWriter, m *config.Model, provider string) bool {
	if provider == "" {
		return true
	}
	for _, t := range m.Targets {
		if t.Provider == provider {
			return true
		}
	}
	// gateway:problem-policy a valid provider-owned continuation has no admissible healthy target
	problem(w, 503, "target_unhealthy", "The required provider is currently unavailable")
	return false
}

type healthDeferredKey struct{}

func deferHealthForOwnership(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), healthDeferredKey{}, usageFor(r)))
}
func healthTargetsRemain(w http.ResponseWriter, m *config.Model) bool {
	if len(m.Targets) > 0 {
		return true
	}
	// gateway:problem-policy ownership validation completed but every eligible target is unhealthy
	problem(w, 503, "target_unhealthy", "No eligible target has admissible health")
	return false
}
