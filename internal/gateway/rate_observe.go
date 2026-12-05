package gateway

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// Observe-only rate policies
// (features.rate_limit_observe_mode): a policy with mode observe takes its
// slot like an enforced one and never refuses. A request past its limit is
// admitted, and the gateway reports it: gateway_rate_limit_would_limit_total
// by policy, a rate_limit_would_limit log line, the request span's
// rate_limit_would_limit attribute, the policy status and, for subscribed
// channels, the rate_limit_would_limit alert event (one per policy every 15
// minutes).

// RateLimitWouldLimitEvent is the alert event of an observed policy that
// went past its limit.
const RateLimitWouldLimitEvent = config.RateLimitWouldLimitEvent

// rateObserveAlertBucket is the dedupe bucket of the alert event.
const rateObserveAlertBucket = 15 * time.Minute

var errRateObserveUnavailable = errors.New("observe-mode rate admission unavailable")

func anyObserved(policies []config.RatePolicy) bool {
	return slices.ContainsFunc(policies, config.RatePolicy.Observed)
}

// admitRPMObserving admits the legacy group, with the observe-mode report
// when a policy of the group observes.
func (s *Server) admitRPMObserving(ctx context.Context, policies []config.RatePolicy) ([]string, error) {
	repository := s.quotaRepository()
	if !anyObserved(policies) {
		return nil, repository.AdmitRPM(ctx, policies)
	}
	observing, ok := repository.(quotarepo.ObservingRateLimiter)
	if !ok {
		return nil, errRateObserveUnavailable
	}
	return observing.AdmitRPMObserved(ctx, policies)
}

// observeReports keeps, per observed policy, the last minute its
// would-limit line was logged and the last 15-minute bucket its alert event
// was offered, so a policy far below real traffic costs one log line a
// minute and one alert write a bucket per replica, not one per request.
// Keys are configured policy IDs, bounded by the configuration; a stale
// ID of a removed policy stays until the map reaches observeMarksMax and
// is cleared (every policy may then log and alert once more). The log
// line is written at the first would-limit request of a minute, with the
// count since the previous line; the metric is exact per request.
type observeReports struct {
	mu    sync.Mutex
	marks map[string]*observeMark
}

type observeMark struct {
	logMinute, alertBucket int64
	since                  uint64 // would-limit requests since the last line
}

// observeMarksMax bounds the remembered policies.
const observeMarksMax = 4096

// note says whether this would-limit request logs a line (with the count
// since the last one) and offers the alert event.
func (o *observeReports) note(id string, now time.Time) (logLine bool, count uint64, alert bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.marks == nil {
		o.marks = map[string]*observeMark{}
	}
	m := o.marks[id]
	if m == nil {
		if len(o.marks) >= observeMarksMax {
			clear(o.marks)
		}
		m = &observeMark{logMinute: -1, alertBucket: -1}
		o.marks[id] = m
	}
	m.since++
	minute, bucket := now.Unix()/60, now.Unix()/int64(rateObserveAlertBucket/time.Second)
	if minute != m.logMinute {
		logLine, count, m.logMinute, m.since = true, m.since, minute, 0
	}
	alert = bucket != m.alertBucket
	return logLine, count, alert
}

// offered marks the alert event of a policy offered for the bucket of now,
// once it was queued: a dropped or unsubscribed offer is tried again by
// the next would-limit request.
func (o *observeReports) offered(id string, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if m := o.marks[id]; m != nil {
		m.alertBucket = now.Unix() / int64(rateObserveAlertBucket/time.Second)
	}
}

// reportWouldLimit records what the observed policies would have refused:
// every request in the metric and on its span; a log line per policy and
// minute with the count since the last one, and the alert event once per
// policy and 15 minutes, per replica (the event store deduplicates across
// replicas).
func (s *Server) reportWouldLimit(ctx context.Context, c *config.Config, u *usageState, policies []config.RatePolicy, observed []string) {
	for _, id := range observed {
		var policy config.RatePolicy
		for _, p := range policies {
			if p.ID == id {
				policy = p
				break
			}
		}
		s.metrics.RateLimitWouldLimit(id)
		now := time.Now()
		logLine, count, alert := s.observed.note(id, now)
		if logLine {
			s.log.InfoContext(ctx, "rate_limit_would_limit", "policy_id", id, "subject", policy.Subject, "window", rateWindowLabel(policy), "would_limit", count)
		}
		if u != nil && !slices.Contains(u.rateWouldLimit, id) && len(u.rateWouldLimit) < 16 {
			u.rateWouldLimit = append(u.rateWouldLimit, id)
		}
		limit := policy.RPM
		if policy.IsModelRatePolicy() {
			limit = policy.RequestsPerWindow
		}
		subjectID := policy.SubjectID
		if policy.Subject == "end_user" {
			// The per-user copy carries the end user after a NUL: the alert
			// names the team's policy, never the end user.
			subjectID = c.TeamOfEndUserPolicy(subjectID)
		}
		if !alert {
			continue
		}
		if s.recordAlertEvent(c, RateLimitWouldLimitEvent, id, map[string]string{"subject": policy.Subject, "subject_id": subjectID, "model_id": policy.ModelID, "limit": strconv.Itoa(limit), "window": rateWindowLabel(policy)}, rateObserveAlertBucket) {
			s.observed.offered(id, now)
		}
	}
}

func rateWindowLabel(p config.RatePolicy) string {
	if p.IsModelRatePolicy() {
		return p.EffectiveRateWindow()
	}
	return "1m"
}
