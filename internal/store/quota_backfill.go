package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m7gtw/gateway/internal/config"
)

// Budgets switched back on count the real spend of their windows
//. A gateway started with every quota flag off,
// after budgets were in use, opens a "quota off" period; the next start with
// budgets on closes it and charges every served request of that period that
// has no reservation, through the same reservation and settlement as a live
// request: the windows of the request's own instant, the approved rate,
// the measured tokens, never refused for a limit (the spend happened).
// Each charge is keyed on its charge line, so a restart, a second replica or
// a second pass never counts it twice.

func migrateQuotaOffPeriods(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_quota_off_periods(
 id BIGSERIAL PRIMARY KEY,
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 ended_at TIMESTAMPTZ,
 backfilled_at TIMESTAMPTZ,
 charged INT NOT NULL DEFAULT 0 CHECK(charged>=0),
 unpriced INT NOT NULL DEFAULT 0 CHECK(unpriced>=0));
CREATE UNIQUE INDEX IF NOT EXISTS gateway_quota_off_periods_open ON gateway_quota_off_periods((true)) WHERE ended_at IS NULL;
ALTER TABLE gateway_quota_reservations ADD COLUMN IF NOT EXISTS backfill BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(361)`)
	return err
}

// QuotaOffPeriod is one interval in which the gateway ran with budgets off.
type QuotaOffPeriod struct {
	ID         int64
	StartedAt  time.Time
	EndedAt    time.Time
	Backfilled bool
}

// OpenQuotaOffPeriod records that the gateway runs with every quota flag
// off. Only after budgets were used (a reservation exists), and only once:
// an open period stays open until budgets come back.
func (s *Store) OpenQuotaOffPeriod(ctx context.Context) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_off_periods(started_at)
 SELECT clock_timestamp() WHERE EXISTS(SELECT 1 FROM gateway_quota_reservations)
 ON CONFLICT ((true)) WHERE ended_at IS NULL DO NOTHING`)
	return err == nil && tag.RowsAffected() == 1, err
}

// CloseQuotaOffPeriods ends the open period, if any, and returns every
// period whose spend is not charged yet.
func (s *Store) CloseQuotaOffPeriods(ctx context.Context) ([]QuotaOffPeriod, error) {
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_quota_off_periods SET ended_at=clock_timestamp() WHERE ended_at IS NULL`); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,started_at,ended_at FROM gateway_quota_off_periods WHERE backfilled_at IS NULL AND ended_at IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QuotaOffPeriod{}
	for rows.Next() {
		var p QuotaOffPeriod
		if err := rows.Scan(&p.ID, &p.StartedAt, &p.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// QuotaBackfillLine is one billable attempt of a request served while
// budgets were off, with the identity a policy is matched against.
type QuotaBackfillLine struct {
	UsageID                                int64
	Attempt                                int
	At                                     time.Time
	RequestID, TraceID, KeyID, Team, Model string
	Provider, UpstreamModel, EndUser       string
	ProjectID, OwnerUserID                 string
	// Client is the recognized client the request log recorded.
	Client                                    string
	AttributionGroup, Organization            string
	CustomerOrg, CustomerTeam, CustomerMember string
	Input, Output                             int64
	Final                                     bool
	Tokens                                    *config.QuotaTokens
	// Covered says the request's valuation is covered by the person's own
	// plan: no dollar budget counts it, as at its live admission.
	Covered bool
}

// quotaBackfillID is the reservation ID of a line: stable, so a second pass
// finds the first one's charge.
func quotaBackfillID(usageID int64, attempt int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("quota-backfill:%d:%d", usageID, attempt)))
	return hex.EncodeToString(h[:16])
}

// BackfillQuotaPeriod charges the unreserved billable attempts of one off
// period. admission turns a line into the admission a live request of that
// line would have made (identity, flags, connection); a false ok leaves the
// line unpriced (its provider is no longer configured). It returns how many
// lines were charged and how many could not be priced, and marks the period
// done.
func (s *Store) BackfillQuotaPeriod(ctx context.Context, base config.QuotaConfig, p QuotaOffPeriod, admission func(QuotaBackfillLine) (QuotaAdmission, bool)) (charged, unpriced int, err error) {
	// Each billable attempt's charge line when attempt_charge_lines kept
	// them; otherwise the request's own provider and tokens (attempt 0),
	// whose upstream model the caller resolves from the alias.
	rows, err := s.pool.Query(ctx, `SELECT e.id,coalesce(l.attempt,0),e.occurred_at,e.request_id,e.trace_id,e.key_id,e.team,e.model,coalesce(l.provider,e.provider),coalesce(l.model,''),
 coalesce(l.input_tokens,e.input_tokens),coalesce(l.output_tokens,e.output_tokens),coalesce(l.final,true),
 coalesce(e.end_user,''),coalesce(e.client,''),coalesce(e.attribution_group,''),coalesce(e.organization_id,''),coalesce(e.project_id,''),CASE WHEN e.owner_kind='user' THEN coalesce(e.owner_id,'') ELSE '' END,coalesce(e.customer_org,''),coalesce(e.customer_team,''),coalesce(e.customer_member,''),
 e.measured_input_tokens,e.cache_read_tokens,e.cache_write_tokens,e.cache_write_1h_tokens,coalesce(e.service_tier,''),
 EXISTS(SELECT 1 FROM gateway_usage_valuations v WHERE v.usage_id=e.id AND v.state='covered')
FROM gateway_usage_events e LEFT JOIN gateway_usage_charge_lines l ON l.usage_id=e.id
WHERE e.occurred_at>=$1 AND e.occurred_at<=$2 AND e.key_id<>'' AND coalesce(l.provider,e.provider,'')<>''
 AND coalesce(l.input_tokens,e.input_tokens) IS NOT NULL AND coalesce(l.output_tokens,e.output_tokens) IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM gateway_quota_reservations q WHERE q.request_id=e.request_id AND q.trace_id=e.trace_id AND q.team_id=e.team AND NOT q.backfill)
ORDER BY e.id,2`, p.StartedAt, p.EndedAt)
	if err != nil {
		return 0, 0, err
	}
	lines := []QuotaBackfillLine{}
	for rows.Next() {
		var l QuotaBackfillLine
		var measured, read, write, write1h *int64
		var tier string
		if err := rows.Scan(&l.UsageID, &l.Attempt, &l.At, &l.RequestID, &l.TraceID, &l.KeyID, &l.Team, &l.Model, &l.Provider, &l.UpstreamModel, &l.Input, &l.Output, &l.Final,
			&l.EndUser, &l.Client, &l.AttributionGroup, &l.Organization, &l.ProjectID, &l.OwnerUserID, &l.CustomerOrg, &l.CustomerTeam, &l.CustomerMember, &measured, &read, &write, &write1h, &tier, &l.Covered); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if l.Final && measured != nil {
			// The final answer's split: cache reads and writes at their own
			// approved prices, as its live settlement would.
			t := config.QuotaTokens{Input: *measured, Output: l.Output, ServiceTier: tier}
			if read != nil {
				t.CacheRead = *read
			}
			if write != nil {
				t.CacheWrite = *write
			}
			if write1h != nil {
				t.CacheWrite1h = *write1h
			}
			l.Tokens = &t
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, l := range lines {
		id := quotaBackfillID(l.UsageID, l.Attempt)
		var state string
		switch e := s.pool.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state); {
		case e == nil && state != "reserved":
			continue // charged by an earlier pass
		case e != nil && !errors.Is(e, pgx.ErrNoRows):
			return charged, unpriced, e
		case errors.Is(e, pgx.ErrNoRows):
			a, ok := admission(l)
			if !ok {
				unpriced++
				continue
			}
			a.ID = id
			at := l.At
			r, e := s.reserveQuota(ctx, base, a, nil, &at)
			var pgErr *pgconn.PgError
			switch {
			case errors.As(e, &pgErr) && pgErr.Code == "23505":
				continue // another replica charged it first
			case errors.Is(e, ErrQuotaProfile) || errors.As(e, new(*QuotaProfileLimit)):
				unpriced++ // no approved rate, or a profile the budget cannot price
				continue
			case e != nil:
				return charged, unpriced, e
			case r == nil:
				continue // no policy matches this request
			}
		}
		if l.Tokens != nil {
			err = s.SettleQuotaTokens(ctx, id, l.Tokens, true, false)
		} else {
			in, out := l.Input, l.Output
			err = s.SettleQuota(ctx, id, &in, &out, true, false)
		}
		if err != nil {
			return charged, unpriced, err
		}
		charged++
	}
	_, err = s.pool.Exec(ctx, `UPDATE gateway_quota_off_periods SET backfilled_at=clock_timestamp(),charged=charged+$2,unpriced=unpriced+$3 WHERE id=$1`, p.ID, charged, unpriced)
	return charged, unpriced, err
}

// migrateQuotaResponseModels keeps the response models a target declares
// with the reservation, so a background response settled by a later
// pass proves its answer as the request did. NULL on older rows: none.
func migrateQuotaResponseModels(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_quota_reservations ADD COLUMN IF NOT EXISTS response_models TEXT[];
INSERT INTO gateway_schema_migrations(version) VALUES(370)`)
	return err
}
