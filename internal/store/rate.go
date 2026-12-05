package store

import (
	"context"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrRatePolicyNotFound = controlrepo.ErrRatePolicyNotFound

type RateLimitExceeded = quotarepo.RateLimitExceeded
type RatePolicyCounter = quotarepo.RatePolicyCounter
type RatePolicyStatus = quotarepo.RatePolicyStatus

// CurrentRPM reads one database-clock window so replicas report the same
// counters. Rejected attempts do not consume a slot.
func (s *Store) CurrentRPM(ctx context.Context, policies []config.RatePolicy) (RatePolicyStatus, error) {
	status := RatePolicyStatus{Items: []RatePolicyCounter{}}
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return status, err
	}
	status.WindowStart = now.UTC().Truncate(time.Minute)
	status.ResetsAt = status.WindowStart.Add(time.Minute)
	ids := []string{}
	byFingerprint := map[string]int{}
	for _, policy := range policies {
		// Per-end-user policies have one counter per end user; an aggregate
		// remaining value would be misleading, so they are not listed here.
		if policy.Disabled || policy.Subject == "end_user" || policy.IsModelRatePolicy() || policy.RPM < 1 {
			continue
		}
		fingerprint := rateCounterID(policy)
		byFingerprint[fingerprint] = len(status.Items)
		ids = append(ids, fingerprint)
		status.Items = append(status.Items, RatePolicyCounter{ID: policy.ID, RPM: policy.RPM, Remaining: policy.RPM})
	}
	if len(ids) == 0 {
		return status, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT policy_id,used FROM gateway_rpm_counters WHERE window_start=$1 AND policy_id=ANY($2)`, status.WindowStart, ids)
	if err != nil {
		return status, err
	}
	defer rows.Close()
	for rows.Next() {
		var fingerprint string
		var used int
		if err := rows.Scan(&fingerprint, &used); err != nil {
			return status, err
		}
		index, ok := byFingerprint[fingerprint]
		if !ok {
			continue
		}
		status.Items[index].Used = used
		status.Items[index].Remaining = max(0, status.Items[index].RPM-used)
	}
	if err := rows.Err(); err != nil {
		return status, err
	}
	sort.Slice(status.Items, func(i, j int) bool { return status.Items[i].ID < status.Items[j].ID })
	return status, nil
}

func (s *Store) UpsertRatePolicy(ctx context.Context, policy config.RatePolicy, expectedVersion int64, requestID string) (int64, error) {
	body, err := json.Marshal(policy)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	previous, err := storedRatePolicy(ctx, tx, policy.ID)
	if err != nil {
		return version, err
	}
	if err := checkRatePolicyMutation(ctx, tx, previous, &policy); err != nil {
		return version, err
	}
	if err := checkScopedRateWrite(ctx, tx, previous, &policy); err != nil {
		return version, err
	}
	auditOrg, err := auditOrganization(ctx, tx, rateSubject(&policy), rateSubject(previous))
	if err != nil {
		return version, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_rate_policy_overrides (id,body) VALUES ($1,$2) ON CONFLICT (id) DO UPDATE SET body=EXCLUDED.body,updated_at=now()`, policy.ID, body); err != nil {
		return 0, err
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version,organization_id) VALUES ('rate_policy.upsert',$1,$2,$3,$4,$5)`, policy.ID, auditActor(ctx), requestID, version, auditOrg); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

func (s *Store) DeleteRatePolicyOverride(ctx context.Context, id string, expectedVersion int64, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	previous, err := storedRatePolicy(ctx, tx, id)
	if err != nil {
		return version, err
	}
	if previous == nil {
		return version, ErrRatePolicyNotFound
	}
	if err := checkRatePolicyMutation(ctx, tx, previous, nil); err != nil {
		return version, err
	}
	if err := checkScopedRateWrite(ctx, tx, previous, nil); err != nil {
		return version, err
	}
	auditOrg, err := auditOrganization(ctx, tx, rateSubject(previous))
	if err != nil {
		return version, err
	}
	result, err := tx.Exec(ctx, `DELETE FROM gateway_rate_policy_overrides WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	if result.RowsAffected() == 0 {
		return 0, ErrRatePolicyNotFound
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit (action,target_id,actor,request_id,version,organization_id) VALUES ('rate_policy.delete',$1,$2,$3,$4,$5)`, id, auditActor(ctx), requestID, version, auditOrg); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// AdmitRPM checks and increments every matching policy in one transaction.
// Stable lock ordering avoids deadlocks when key and team policies overlap.
func (s *Store) AdmitRPM(ctx context.Context, policies []config.RatePolicy) error {
	_, err := s.AdmitRPMObserved(ctx, policies)
	return err
}

// AdmitRPMObserved is AdmitRPM that also returns the observe-mode policies
// this request went past: an observed policy takes its slot like an
// enforced one, so its counter shows the traffic it would have refused
// (used beyond the limit), and never refuses.
func (s *Store) AdmitRPMObserved(ctx context.Context, policies []config.RatePolicy) ([]string, error) {
	if len(policies) == 0 {
		return nil, nil
	}
	var observed []string
	ordered := append([]config.RatePolicy(nil), policies...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	window := now.UTC().Truncate(time.Minute)
	for _, policy := range ordered {
		fingerprint := rateCounterID(policy)
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_rpm_counters (policy_id,window_start,used) VALUES ($1,$2,0) ON CONFLICT DO NOTHING`, fingerprint, window); err != nil {
			return nil, err
		}
		var used int
		if err := tx.QueryRow(ctx, `SELECT used FROM gateway_rpm_counters WHERE policy_id=$1 AND window_start=$2 FOR UPDATE`, fingerprint, window).Scan(&used); err != nil {
			return nil, err
		}
		if used >= policy.RPM {
			if policy.Observed() {
				observed = append(observed, policy.ID)
			} else {
				retry := int(window.Add(time.Minute).Sub(now).Seconds()) + 1
				if retry < 1 {
					retry = 1
				}
				return nil, &RateLimitExceeded{PolicyID: policy.ID, RetryAfter: retry, Limit: policy.RPM, Window: "1m", ResetsAt: window.Add(time.Minute), PerEndUser: policy.Subject == "end_user"}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE gateway_rpm_counters SET used=used+1 WHERE policy_id=$1 AND window_start=$2`, fingerprint, window); err != nil {
			return nil, err
		}
	}
	return observed, tx.Commit(ctx)
}

func rateCounterID(policy config.RatePolicy) string { return quotarepo.RateCounterID(policy) }
func (s *Store) PruneRPM(ctx context.Context) error {
	// The last 15 minutes stay too: an observed policy's status counts its
	// would-limit requests over them, across midnight as well.
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_rpm_counters WHERE window_start < least(date_trunc('day',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',clock_timestamp()-interval '15 minutes')`)
	return err
}

func (s *Store) RateSubjectExists(ctx context.Context, subject, id string) (bool, error) {
	var exists bool
	switch subject {
	case "key":
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))`, id).Scan(&exists)
		return exists, err
	case "team":
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&exists)
		return exists, err
	default:
		return false, nil
	}
}

func storedRatePolicy(ctx context.Context, tx pgx.Tx, id string) (*config.RatePolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_rate_policy_overrides WHERE id=$1`, id).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy config.RatePolicy
	if err = json.Unmarshal(raw, &policy); err != nil {
		return nil, err
	}
	return &policy, nil
}

// AdmitModelRates admits only the new profile. The earlier legacy RPM group
// remains independent; every matching new window succeeds or rolls back.
func (s *Store) AdmitModelRates(ctx context.Context, policies []config.RatePolicy) error {
	_, err := s.AdmitModelRatesObserved(ctx, policies)
	return err
}

// AdmitModelRatesObserved is AdmitModelRates that also returns the
// observe-mode policies this request went past (see AdmitRPMObserved).
func (s *Store) AdmitModelRatesObserved(ctx context.Context, policies []config.RatePolicy) ([]string, error) {
	if len(policies) == 0 {
		return nil, nil
	}
	var observed []string
	ordered := append([]config.RatePolicy(nil), policies...)
	seen := map[string]bool{}
	for _, p := range ordered {
		if !p.IsModelRatePolicy() || p.Disabled || p.RequestsPerWindow < 1 || p.RequestsPerWindow > config.MaxRateRequestsPerWindow || p.RateWindowDuration() == 0 || p.RPM != 0 || p.MaxConcurrent != 0 || seen[p.ID] {
			return nil, quotarepo.ErrRatePolicyInvalid
		}
		seen[p.ID] = true
	}
	sort.Slice(ordered, func(i, j int) bool { return rateCounterID(ordered[i]) < rateCounterID(ordered[j]) })
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	for _, policy := range ordered {
		duration := policy.RateWindowDuration()
		window := now.UTC().Truncate(duration)
		fingerprint := rateCounterID(policy)
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_rpm_counters(policy_id,window_start,used) VALUES($1,$2,0) ON CONFLICT DO NOTHING`, fingerprint, window); err != nil {
			return nil, err
		}
		var used int
		if err = tx.QueryRow(ctx, `SELECT used FROM gateway_rpm_counters WHERE policy_id=$1 AND window_start=$2 FOR UPDATE`, fingerprint, window).Scan(&used); err != nil {
			return nil, err
		}
		if used >= policy.RequestsPerWindow {
			if !policy.Observed() {
				return nil, &RateLimitExceeded{PolicyID: policy.ID, RetryAfter: max(1, int((window.Add(duration).Sub(now)+time.Second-1)/time.Second)), Limit: policy.RequestsPerWindow, Window: policy.EffectiveRateWindow(), ResetsAt: window.Add(duration)}
			}
			observed = append(observed, policy.ID)
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_rpm_counters SET used=used+1 WHERE policy_id=$1 AND window_start=$2`, fingerprint, window); err != nil {
			return nil, err
		}
	}
	return observed, tx.Commit(ctx)
}

// observeLookback is how far back the status counts an observed policy's
// would-limit requests.
const observeLookback = 15 * time.Minute

func (s *Store) CurrentRatePoliciesV2(ctx context.Context, policies []config.RatePolicy) (quotarepo.RatePolicyStatusV2, error) {
	out := quotarepo.RatePolicyStatusV2{SchemaVersion: 2, Items: []quotarepo.RatePolicyCounterV2{}}
	var observedIDs []string
	var observedLimits []int
	var observedSince []time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
		return out, err
	}
	ids := []string{}
	windows := []time.Time{}
	indices := map[string]int{}
	for _, p := range policies {
		if p.Disabled || p.Subject == "end_user" {
			continue
		}
		duration := time.Minute
		limit := p.RPM
		row := quotarepo.RatePolicyCounterV2{ID: p.ID, Subject: p.Subject, SubjectID: p.SubjectID, ModelID: p.ModelID, Window: "1m"}
		if p.IsModelRatePolicy() {
			duration = p.RateWindowDuration()
			limit = p.RequestsPerWindow
			row.Window = p.EffectiveRateWindow()
			row.RequestsPerWindow = &limit
		} else {
			row.RPM = &limit
		}
		if limit < 1 || duration <= 0 {
			continue
		}
		row.WindowStart = out.ObservedAt.UTC().Truncate(duration)
		row.ResetsAt = row.WindowStart.Add(duration)
		row.Remaining = limit
		fingerprint := rateCounterID(p)
		if p.Observed() {
			zero, zero15 := 0, 0
			row.Mode, row.WouldLimit, row.WouldLimit15m = config.RateModeObserve, &zero, &zero15
			observedIDs = append(observedIDs, fingerprint)
			observedLimits = append(observedLimits, limit)
			since := row.WindowStart
			if duration < observeLookback {
				since = row.WindowStart.Add(duration - observeLookback)
			}
			observedSince = append(observedSince, since)
		}
		indices[fingerprint] = len(out.Items)
		ids = append(ids, fingerprint)
		windows = append(windows, row.WindowStart)
		out.Items = append(out.Items, row)
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT c.policy_id,c.used FROM gateway_rpm_counters c JOIN unnest($1::text[],$2::timestamptz[]) AS wanted(policy_id,window_start) USING(policy_id,window_start)`, ids, windows)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var used int
		if err = rows.Scan(&id, &used); err != nil {
			return out, err
		}
		if i, ok := indices[id]; ok {
			out.Items[i].Used = used
			limit := out.Items[i].RPM
			if limit == nil {
				limit = out.Items[i].RequestsPerWindow
			}
			out.Items[i].Remaining = max(0, *limit-used)
			if out.Items[i].WouldLimit != nil {
				n := max(0, used-*limit)
				out.Items[i].WouldLimit = &n
			}
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	if len(observedIDs) > 0 {
		// The would-limit requests of an observed policy over its windows
		// that started in the last 15 minutes: what each counter took
		// beyond the limit.
		recent, err := s.pool.Query(ctx, `SELECT c.policy_id,coalesce(sum(greatest(c.used-w.lim,0)),0)::bigint FROM gateway_rpm_counters c JOIN unnest($1::text[],$2::int[],$3::timestamptz[]) AS w(policy_id,lim,since) ON c.policy_id=w.policy_id AND c.window_start>=w.since GROUP BY c.policy_id`, observedIDs, observedLimits, observedSince)
		if err != nil {
			return out, err
		}
		defer recent.Close()
		for recent.Next() {
			var id string
			var n int64
			if err = recent.Scan(&id, &n); err != nil {
				return out, err
			}
			if i, ok := indices[id]; ok && out.Items[i].WouldLimit15m != nil {
				v := int(min(n, 1<<31-1))
				out.Items[i].WouldLimit15m = &v
			}
		}
		if err = recent.Err(); err != nil {
			return out, err
		}
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].ID < out.Items[j].ID })
	return out, nil
}
