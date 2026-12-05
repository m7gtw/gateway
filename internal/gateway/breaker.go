package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type breakerEntry struct {
	provider, model, signature string
	failures                   int
	openUntil                  time.Time
	probing                    bool
	epoch                      uint64
	// cutPending says the latest failures came from answers the provider
	// cut after they started; see beforeAttempt.
	cutPending bool
}

type circuitBreakers struct {
	mu         sync.Mutex
	snapshot   *config.Config
	revision   int64
	allowed    map[string]bool
	entries    map[string]*breakerEntry
	instanceID string
	now        func() time.Time
}

func newCircuitBreakers() *circuitBreakers {
	return &circuitBreakers{entries: map[string]*breakerEntry{}, allowed: map[string]bool{}, instanceID: requestID(""), now: time.Now}
}

func breakerSignature(c *config.Config, target config.Target, provider *config.Provider, revision int64) string {
	if provider == nil {
		return ""
	}
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	// No credential, payload, key ID or user-controlled request identifier enters the key.
	identity, _ := json.Marshal([]any{provider.ID, provider.Protocol, provider.BaseURL, provider.APIVersion, target.Model, threshold, duration.String(), revision})
	sum := sha256.Sum256(identity)
	return hex.EncodeToString(sum[:])
}

// reconcileLocked resets process-local observations when a configuration revision changes.
// An obsolete completion cannot resurrect an entry removed by this replacement.
func (b *circuitBreakers) reconcileLocked(c *config.Config, revision int64) {
	if b.snapshot == c.Snapshot() && b.revision == revision {
		return
	}
	b.snapshot, b.revision = c.Snapshot(), revision
	b.entries = map[string]*breakerEntry{}
	b.allowed = map[string]bool{}
	providers := map[string]*config.Provider{}
	for i := range c.Providers {
		providers[c.Providers[i].ID] = &c.Providers[i]
	}
	for _, model := range c.Models {
		if model.Disabled {
			continue
		}
		for _, target := range model.Targets {
			b.allowed[breakerSignature(c, target, providers[target.Provider], revision)] = true
		}
	}
}

// errAttemptNotSent completes an admitted attempt that ended before anything
// reached the provider: the client's request cannot be expressed in the
// provider's format (a translation 422), or a gateway-side check refused it.
// That says nothing about the provider's health. Counting it as a failure
// let any key open the circuit for every caller with a few malformed
// requests, and closing on it would hide a real outage, so the completion
// only gives back a half-open probe it held.
var errAttemptNotSent = errors.New("attempt not sent to the provider")

// errProviderStreamCut is the second, late outcome of an attempt whose
// answer started (so the attempt completed as a response) and whose stream
// the provider then broke before its end. The completion functions
// of beforeAttempt and beforeAttemptAdmission take it once, after the
// first outcome, and count one failure: a replica that accepts requests
// and drops their streams must be able to open its circuit.
var errProviderStreamCut = errors.New("provider stream cut after the answer started")

// errAnswerLateOutcome is passed as the first outcome of an attempt that
// answered with a success status and whose caller will report the answer's
// end (errProviderStreamCut or errProviderAnswerDone). It is a success; it
// only says that failures left by cut answers must wait for that end
// instead of being cleared now. A caller that reports no late outcome
// passes nil and clears them, as before this change, so they can never stay
// pending behind traffic that has no end to report.
var errAnswerLateOutcome = errors.New("answer started; its end is reported later")

// attemptOutcome is the first outcome an attempt hands its circuit
// completion: err, or errAnswerLateOutcome for a success answer that
// armProviderCut is about to arm.
func attemptOutcome(status int, err error, answered bool) error {
	if err == nil && answered && status < 400 {
		return errAnswerLateOutcome
	}
	return err
}

// errProviderAnswerDone is the other late outcome: the answer was relayed
// whole. It clears the failures that cut streams left pending.
var errProviderAnswerDone = errors.New("provider answer relayed whole")

// beforeAttempt returns one completion callback per admitted network attempt.
// The caller must invoke it once after response headers or transport failure, before copying a stream.
func (s *Server) beforeAttempt(ctx context.Context, c *config.Config, target config.Target, provider *config.Provider, path string) (func(int, error), bool) {
	noop := func(int, error) {}
	if provider != nil && provider.AuthType() == config.AuthClientSubscription {
		// Each request carries its own person's credential, so a
		// 401 or a 429 says nothing about the destination for anyone else:
		// it neither waits on a circuit nor counts toward one.
		return noop, true
	}
	if !c.Features["circuit_breaker"] || providerBatchCallOf(ctx) != nil {
		// A provider batch line makes no network attempt: it neither
		// waits on a circuit nor counts toward one.
		return noop, true
	}
	if ctx.Err() != nil || provider == nil {
		return noop, false
	}
	b := s.breakers
	if b == nil {
		return noop, false
	} // New initializes the owner; fail closed if an invalid server bypasses it.
	b.mu.Lock()
	current, revision := s.config.Load(), s.version.Load()
	b.reconcileLocked(current, revision)
	signature := breakerSignature(c, target, provider, revision)
	if !b.allowed[signature] {
		b.mu.Unlock()
		return noop, false
	}
	digest := sha256.Sum256([]byte(signature + "\x00" + path))
	key := hex.EncodeToString(digest[:])
	entry := b.entries[key]
	if entry == nil {
		if len(b.entries) >= config.MaxBreakerDestinations {
			b.mu.Unlock()
			return noop, false
		}
		entry = &breakerEntry{provider: provider.ID, model: target.Model, signature: signature}
		b.entries[key] = entry
	}
	now := b.now()
	if !entry.openUntil.IsZero() {
		if now.Before(entry.openUntil) || entry.probing {
			b.mu.Unlock()
			return noop, false
		}
		entry.probing = true
		entry.epoch++
	}
	wasProbe := entry.probing
	attemptEpoch := entry.epoch
	b.mu.Unlock()
	var once sync.Once
	// answered is set, with the epoch the entry was left at, once the
	// attempt completed as a success; only then may the answer's late
	// outcome count, and only once (late). Both are guarded by b.mu.
	answered, late, answeredEpoch := false, false, uint64(0)
	return func(status int, err error) {
		if cutErr, doneErr := errors.Is(err, errProviderStreamCut), errors.Is(err, errProviderAnswerDone); cutErr || doneErr {
			b.mu.Lock()
			defer b.mu.Unlock()
			// The same fences as the first outcome: the entry, its epoch
			// and the configuration are the ones that answered.
			if !answered || late || b.entries[key] != entry || entry.epoch != answeredEpoch || b.snapshot != s.config.Load() || b.revision != s.version.Load() {
				return
			}
			if doneErr {
				// The answer arrived whole: the destination is healthy.
				late = true
				entry.failures, entry.cutPending = 0, false
				return
			}
			// A request whose context ended is neutral, as before the answer.
			if ctx.Err() != nil {
				return
			}
			late = true
			entry.failures++
			entry.cutPending = true
			threshold, duration := c.Resiliency.CircuitBreaker.Settings()
			// A half-open probe whose own answer was cut reopens at once:
			// its headers closed the circuit, its stream says otherwise.
			if entry.failures >= threshold || wasProbe {
				entry.openUntil = b.now().Add(duration)
				entry.epoch++
			}
			return
		}
		lateFollows := errors.Is(err, errAnswerLateOutcome)
		if lateFollows {
			err = nil
		}
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.entries[key] != entry || entry.epoch != attemptEpoch || b.snapshot != s.config.Load() || b.revision != s.version.Load() {
				return
			}
			if ctx.Err() != nil || errors.Is(err, errAttemptNotSent) {
				if wasProbe {
					entry.probing = false
					entry.epoch++
				}
				return
			}
			failure := err != nil || status == 429 || status >= 500
			if !failure {
				// An answer that only started does not clear the failures
				// its predecessors' cut streams left: a destination that
				// accepts requests and drops their streams would otherwise
				// never open. The answer's own end decides; a
				// half-open probe still closes the circuit on its answer.
				if !entry.cutPending || wasProbe || !lateFollows {
					entry.failures, entry.cutPending = 0, false
				}
				entry.openUntil = time.Time{}
				entry.probing = false
				if wasProbe {
					entry.epoch++
				}
				answered, answeredEpoch = lateFollows, entry.epoch
				return
			}
			entry.failures++
			threshold, duration := c.Resiliency.CircuitBreaker.Settings()
			if entry.failures >= threshold || wasProbe {
				entry.openUntil = b.now().Add(duration)
				entry.epoch++
			}
			if wasProbe {
				entry.probing = false
			}
		})
	}, true
}

type breakerStatus struct {
	DestinationID string     `json:"destination_id"`
	ProviderID    string     `json:"provider_id"`
	ModelID       string     `json:"model_id"`
	State         string     `json:"state"`
	FailureCount  int        `json:"failure_count"`
	NextProbeAt   *time.Time `json:"next_probe_at,omitempty"`
	ProbeInFlight bool       `json:"probe_in_flight"`
}

func (s *Server) adminResilience(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	version := r.URL.Query()["version"]
	if len(version) > 1 || len(version) == 1 && (version[0] != "1" && version[0] != "2") {
		problem(w, 400, "invalid_version", "Unsupported resilience API version")
		return
	}
	if len(version) == 1 && version[0] == "2" {
		s.resilienceStatusV2(w, r)
		return
	}
	c := s.current(r)
	if !c.Features["circuit_breaker"] {
		problem(w, 404, "feature_disabled", "Circuit breaker is disabled")
		return
	}
	b := s.breakers
	b.mu.Lock()
	b.reconcileLocked(s.config.Load(), s.version.Load())
	items := make([]breakerStatus, 0, len(b.entries))
	now := b.now()
	for key, entry := range b.entries {
		item := breakerStatus{DestinationID: key, ProviderID: entry.provider, ModelID: entry.model, State: "closed", FailureCount: entry.failures, ProbeInFlight: entry.probing}
		if !entry.openUntil.IsZero() {
			item.State = "open"
			next := entry.openUntil
			item.NextProbeAt = &next
			if !now.Before(entry.openUntil) {
				item.State = "half_open"
			}
		}
		items = append(items, item)
	}
	instanceID := b.instanceID
	b.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].DestinationID < items[j].DestinationID })
	threshold, duration := c.Resiliency.CircuitBreaker.Settings()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"scope": "process", "process_instance_id": instanceID, "observed_at": time.Now().UTC(), "failure_threshold": threshold, "open_duration_ms": duration.Milliseconds(), "max_destinations": config.MaxBreakerDestinations, "configuration_revision": strconv.FormatInt(s.version.Load(), 10), "items": items})
}
