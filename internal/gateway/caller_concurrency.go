package gateway

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
)

// Caller concurrency (concurrency_limits). A rate policy with
// max_concurrent caps the requests of one key, of every key of one team
// together, or of every key of one organization's teams together, that are
// in flight at the same time. Every request that counts in the key's limits
// takes a slot (scope_admission.go): inference, agents, MCP tools, files,
// vector stores and the other key routes alike. A request takes
// its slot in callerFor, after the attribution check and before the RPM
// counter, and gives it back when the root handler finishes it: after the
// whole answer, a stream to its end, an error, a panic or the client going
// away, since every one of them returns from the handler. Over the cap the
// request is refused at once with 429 concurrency_limit_exceeded; there is
// no queue, because the cap exists to push back on a caller, and the
// destination limiter already queues in front of a provider.
//
// The count is per process, like the destination and instance limits: with
// N replicas the effective cap is N times the configured one.
//
// The gateway's own in-process calls (internalCall: semantic fallbacks,
// guardrails, cache embeddings, routing classifiers, evaluations, Ask AI,
// batch lines) run inside a request that already holds its slot, or for which
// no client waits, so taking another would count one request twice and could
// refuse a request because of itself. The embedding and OCR calls a vector
// store request makes with the client's own credential are part of that
// request, which holds the slot (withCountedParent).

type callerConcurrency struct {
	mu      sync.Mutex
	entries map[string]*concurrencyEntry
	// admitted and refused count admissions that met at least one cap.
	admitted, refused uint64
}

type concurrencyEntry struct {
	subject  string
	inflight int
}

// concurrencyIdentity names one counter: the policy and the subject it
// counts, so an edited policy that moves to another subject starts afresh
// while its earlier holders still release the counter they took.
func concurrencyIdentity(p config.RatePolicy) string {
	return p.ID + "\x00" + p.Subject + "\x00" + p.SubjectID
}

// concurrencySubject names who a cap counts, in messages and metric
// labels: the tenant subject is the organization.
func concurrencySubject(subject string) string {
	if subject == config.TenantSubject {
		return "organization"
	}
	return subject
}

// concurrencyPolicies are the active caps that count a request of k. The
// organization is the one read with the key's team at authentication; a
// tenant cap is the ceiling of all its teams' keys together.
func concurrencyPolicies(c *config.Config, k *config.Key, u *usageState) []config.RatePolicy {
	if !c.Features["concurrency_limits"] {
		return nil
	}
	var out []config.RatePolicy
	for _, p := range c.RatePolicies {
		if p.Disabled || p.MaxConcurrent < 1 {
			continue
		}
		if (p.Subject == "key" && p.SubjectID == k.ID) || (p.Subject == "team" && k.Team != "" && p.SubjectID == k.Team) {
			out = append(out, p)
		}
		if tenantPolicyCounts(c, p, u) {
			out = append(out, p)
		}
	}
	return out
}

// admitConcurrency takes a slot of every cap that counts the request, or
// none: one full cap refuses it. The release is recorded on the request's
// usage state, which the root handler releases when the request ends.
func (s *Server) admitConcurrency(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	u := usageFor(r)
	if u == nil || u.concurrencyRelease != nil || isInternalCall(r) || countedByParent(r, k) {
		return true
	}
	policies := concurrencyPolicies(s.current(r), k, u)
	if len(policies) == 0 {
		return true
	}
	m := &s.callers
	m.mu.Lock()
	if m.entries == nil {
		m.entries = map[string]*concurrencyEntry{}
	}
	for _, p := range policies {
		if e := m.entries[concurrencyIdentity(p)]; e != nil && e.inflight >= p.MaxConcurrent {
			m.refused++
			m.mu.Unlock()
			w.Header().Set("Retry-After", "1")
			problem(w, http.StatusTooManyRequests, "concurrency_limit_exceeded", "Too many concurrent requests for this "+concurrencySubject(p.Subject)+"; retry when one finishes")
			return false
		}
	}
	held := make([]*concurrencyEntry, 0, len(policies))
	keys := make([]string, 0, len(policies))
	for _, p := range policies {
		key := concurrencyIdentity(p)
		e := m.entries[key]
		if e == nil {
			e = &concurrencyEntry{subject: concurrencySubject(p.Subject)}
			m.entries[key] = e
		}
		e.inflight++
		held = append(held, e)
		keys = append(keys, key)
	}
	m.admitted++
	m.mu.Unlock()
	var once sync.Once
	u.concurrencyRelease = func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			for i, e := range held {
				e.inflight--
				if e.inflight == 0 && m.entries[keys[i]] == e {
					delete(m.entries, keys[i])
				}
			}
		})
	}
	return true
}

// releaseConcurrency gives back the request's slots, if it holds any.
func (u *usageState) releaseConcurrency() {
	if u != nil && u.concurrencyRelease != nil {
		u.concurrencyRelease()
	}
}

// concurrencyStatus names the policy only, like the RPM counters of the
// same status answer: who it counts stays in the configuration view.
type concurrencyStatus struct {
	ID            string `json:"id"`
	MaxConcurrent int    `json:"max_concurrent"`
	InFlight      int    `json:"in_flight"`
}

// concurrencyStatuses are the active caps of c with what this process
// holds of each.
func (s *Server) concurrencyStatuses(c *config.Config) []concurrencyStatus {
	out := []concurrencyStatus{}
	if !c.Features["concurrency_limits"] {
		return out
	}
	s.callers.mu.Lock()
	defer s.callers.mu.Unlock()
	for _, p := range c.RatePolicies {
		if p.Disabled || p.MaxConcurrent < 1 || p.Subject == "end_user" {
			continue
		}
		v := concurrencyStatus{ID: p.ID, MaxConcurrent: p.MaxConcurrent}
		if e := s.callers.entries[concurrencyIdentity(p)]; e != nil {
			v.InFlight = e.inflight
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// writeConcurrencyMetrics adds the process's caller slots to /metrics, by
// subject kind only: a key or team ID is not a bounded label.
func (s *Server) writeConcurrencyMetrics(w io.Writer, c *config.Config) {
	if !c.Features["concurrency_limits"] {
		return
	}
	s.callers.mu.Lock()
	inflight := map[string]int{"key": 0, "team": 0, "organization": 0}
	for _, e := range s.callers.entries {
		inflight[e.subject] += e.inflight
	}
	admitted, refused := s.callers.admitted, s.callers.refused
	s.callers.mu.Unlock()
	_, _ = fmt.Fprintln(w, "# HELP gateway_caller_concurrency_in_flight Slots held under key, team and organization max_concurrent caps in this process; a request counted by several holds one of each.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_caller_concurrency_in_flight gauge")
	for _, subject := range []string{"key", "team", "organization"} {
		_, _ = fmt.Fprintf(w, "gateway_caller_concurrency_in_flight{subject=%q} %d\n", subject, inflight[subject])
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_caller_concurrency_admission_total Admission decisions for requests that met a key, team or organization max_concurrent cap in this process.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_caller_concurrency_admission_total counter")
	_, _ = fmt.Fprintf(w, "gateway_caller_concurrency_admission_total{result=\"admitted\"} %d\n", admitted)
	_, _ = fmt.Fprintf(w, "gateway_caller_concurrency_admission_total{result=\"refused\"} %d\n", refused)
}
