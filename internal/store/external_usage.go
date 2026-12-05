package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
)

// External usage connectors: the latest report of each record,
// keyed by its identity, plus the run history. A later report of the same
// record replaces its measures (a correction, counted as such); a record
// the provider no longer reports for a synchronized day is withdrawn (its
// measures become zero, its history stays in the run counts). Reporting
// only: nothing here admits or refuses a request.

// migrateExternalUsage is part of migration 148.
func migrateExternalUsage(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_external_usage(
 connector_id TEXT NOT NULL,
 source TEXT NOT NULL CHECK(source IN ('anthropic_claude_code','openai_usage_completions')),
 account_id TEXT NOT NULL,
 record_key TEXT NOT NULL CHECK(record_key ~ '^[0-9a-f]{64}$'),
 day TIMESTAMPTZ NOT NULL,
 actor_kind TEXT NOT NULL,
 actor TEXT NOT NULL CHECK(char_length(actor)<=256),
 tool TEXT NOT NULL CHECK(char_length(tool)<=256),
 model TEXT NOT NULL CHECK(char_length(model)<=256),
 requests BIGINT NOT NULL CHECK(requests>=0),
 sessions BIGINT NOT NULL CHECK(sessions>=0),
 input_tokens BIGINT NOT NULL CHECK(input_tokens>=0),
 output_tokens BIGINT NOT NULL CHECK(output_tokens>=0),
 cache_read_tokens BIGINT NOT NULL CHECK(cache_read_tokens>=0),
 cache_write_tokens BIGINT NOT NULL CHECK(cache_write_tokens>=0),
 estimated_units BIGINT,
 withdrawn BOOLEAN NOT NULL DEFAULT false,
 run_id TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(source,account_id,record_key));
CREATE INDEX IF NOT EXISTS gateway_external_usage_day_idx ON gateway_external_usage(day);
CREATE TABLE IF NOT EXISTS gateway_external_usage_runs(
 id TEXT PRIMARY KEY CHECK(id ~ '^eur_[0-9a-f]{24}$'),
 connector_id TEXT NOT NULL,
 source TEXT NOT NULL,
 account_id TEXT NOT NULL,
 period_start TIMESTAMPTZ NOT NULL,
 period_end TIMESTAMPTZ NOT NULL CHECK(period_end>period_start),
 final_through TIMESTAMPTZ NOT NULL,
 pages INTEGER NOT NULL,
 records INTEGER NOT NULL,
 new_records INTEGER NOT NULL,
 corrected_records INTEGER NOT NULL,
 withdrawn_records INTEGER NOT NULL,
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX IF NOT EXISTS gateway_external_usage_runs_idx ON gateway_external_usage_runs(connector_id,created_at DESC)`)
	return err
}

type ExternalUsageSync struct {
	Connector    config.UsageConnector
	PeriodStart  time.Time
	PeriodEnd    time.Time
	FinalThrough time.Time
	// FetchedAt is the database time the fetch began: a run of an
	// overlapping period committed after it makes this snapshot stale.
	FetchedAt time.Time
	Pages     int
	Records   []config.ExternalUsageRecord
}

type ExternalUsageRun struct {
	ID               string    `json:"id"`
	ConnectorID      string    `json:"connector_id"`
	Source           string    `json:"source"`
	PeriodStart      time.Time `json:"period_start"`
	PeriodEnd        time.Time `json:"period_end"`
	FinalThrough     time.Time `json:"final_through"`
	Pages            int       `json:"pages"`
	Records          int       `json:"records"`
	NewRecords       int       `json:"new_records"`
	CorrectedRecords int       `json:"corrected_records"`
	WithdrawnRecords int       `json:"withdrawn_records"`
	CreatedAt        time.Time `json:"created_at"`
}

func sameUsage(a, b config.ExternalUsageRecord) bool {
	if (a.EstimatedUnits == nil) != (b.EstimatedUnits == nil) || a.EstimatedUnits != nil && *a.EstimatedUnits != *b.EstimatedUnits {
		return false
	}
	return a.Requests == b.Requests && a.Sessions == b.Sessions && a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens && a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite
}

func (s *Store) SyncExternalUsage(ctx context.Context, in ExternalUsageSync, requestID string) (ExternalUsageRun, error) {
	var id [12]byte
	_, _ = rand.Read(id[:])
	c := in.Connector
	run := ExternalUsageRun{ID: "eur_" + hex.EncodeToString(id[:]), ConnectorID: c.ID, Source: c.Source, PeriodStart: in.PeriodStart.UTC(), PeriodEnd: in.PeriodEnd.UTC(), FinalThrough: in.FinalThrough.UTC(), Pages: in.Pages, Records: len(in.Records)}
	for _, r := range in.Records {
		if r.Day.Before(in.PeriodStart) || !r.Day.Before(in.PeriodEnd) || len(r.Key) != 64 {
			return run, ErrQuotaFinanceInvalid
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return run, err
	}
	defer tx.Rollback(ctx)
	// One synchronization of a source and account at a time.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1,hashtext($2))`, attributionLockSpace+1, c.Source+"/"+c.AccountID); err != nil {
		return run, err
	}
	if !in.FetchedAt.IsZero() {
		var newer bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_external_usage_runs WHERE source=$1 AND account_id=$2 AND period_start<$4 AND period_end>$3 AND created_at>$5)`, c.Source, c.AccountID, in.PeriodStart, in.PeriodEnd, in.FetchedAt).Scan(&newer); err != nil {
			return run, err
		}
		if newer {
			return run, ErrConflict
		}
	}
	previous := map[string]config.ExternalUsageRecord{}
	withdrawnBefore := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT record_key,requests,sessions,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,estimated_units,withdrawn FROM gateway_external_usage WHERE source=$1 AND account_id=$2 AND day>=$3 AND day<$4`, c.Source, c.AccountID, in.PeriodStart, in.PeriodEnd)
	if err != nil {
		return run, err
	}
	for rows.Next() {
		var r config.ExternalUsageRecord
		var withdrawn bool
		if err = rows.Scan(&r.Key, &r.Requests, &r.Sessions, &r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheWrite, &r.EstimatedUnits, &withdrawn); err != nil {
			rows.Close()
			return run, err
		}
		previous[r.Key], withdrawnBefore[r.Key] = r, withdrawn
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return run, err
	}
	seen := map[string]bool{}
	for _, r := range in.Records {
		seen[r.Key] = true
		old, had := previous[r.Key]
		switch {
		case !had:
			run.NewRecords++
		case sameUsage(old, r) && !withdrawnBefore[r.Key]:
			continue
		default:
			run.CorrectedRecords++
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_external_usage(connector_id,source,account_id,record_key,day,actor_kind,actor,tool,model,requests,sessions,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,estimated_units,run_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17) ON CONFLICT(source,account_id,record_key) DO UPDATE SET requests=EXCLUDED.requests,sessions=EXCLUDED.sessions,input_tokens=EXCLUDED.input_tokens,output_tokens=EXCLUDED.output_tokens,cache_read_tokens=EXCLUDED.cache_read_tokens,cache_write_tokens=EXCLUDED.cache_write_tokens,estimated_units=EXCLUDED.estimated_units,withdrawn=false,run_id=EXCLUDED.run_id,updated_at=clock_timestamp()`, c.ID, c.Source, c.AccountID, r.Key, r.Day, r.ActorKind, r.Actor, r.Tool, r.Model, r.Requests, r.Sessions, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite, r.EstimatedUnits, run.ID); err != nil {
			return run, err
		}
	}
	for key := range previous {
		if seen[key] || withdrawnBefore[key] {
			continue
		}
		run.WithdrawnRecords++
		if _, err = tx.Exec(ctx, `UPDATE gateway_external_usage SET requests=0,sessions=0,input_tokens=0,output_tokens=0,cache_read_tokens=0,cache_write_tokens=0,estimated_units=NULL,withdrawn=true,run_id=$4,updated_at=clock_timestamp() WHERE source=$1 AND account_id=$2 AND record_key=$3`, c.Source, c.AccountID, key, run.ID); err != nil {
			return run, err
		}
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_external_usage_runs(id,connector_id,source,account_id,period_start,period_end,final_through,pages,records,new_records,corrected_records,withdrawn_records,actor,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING created_at`, run.ID, c.ID, c.Source, c.AccountID, run.PeriodStart, run.PeriodEnd, run.FinalThrough, run.Pages, run.Records, run.NewRecords, run.CorrectedRecords, run.WithdrawnRecords, auditActor(ctx), requestID).Scan(&run.CreatedAt); err != nil {
		return run, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('external_usage.sync',$1,$2,$3,0)`, c.ID, auditActor(ctx), requestID); err != nil {
		return run, err
	}
	return run, tx.Commit(ctx)
}

func (s *Store) ExternalUsageRuns(ctx context.Context, connectorID string, limit int) ([]ExternalUsageRun, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,connector_id,source,period_start,period_end,final_through,pages,records,new_records,corrected_records,withdrawn_records,created_at FROM gateway_external_usage_runs WHERE connector_id=$1 ORDER BY created_at DESC LIMIT $2`, connectorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExternalUsageRun{}
	for rows.Next() {
		var r ExternalUsageRun
		if err = rows.Scan(&r.ID, &r.ConnectorID, &r.Source, &r.PeriodStart, &r.PeriodEnd, &r.FinalThrough, &r.Pages, &r.Records, &r.NewRecords, &r.CorrectedRecords, &r.WithdrawnRecords, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExternalUsageDay is one day, connector, tool and model of the report.
type ExternalUsageDay struct {
	Day          time.Time `json:"day"`
	ConnectorID  string    `json:"connector_id"`
	Source       string    `json:"source"`
	Tool         string    `json:"tool"`
	Model        string    `json:"model"`
	Actors       int64     `json:"actors"`
	Requests     int64     `json:"requests"`
	Sessions     int64     `json:"sessions"`
	InputTokens  int64     `json:"input_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	CacheRead    int64     `json:"cache_read_tokens"`
	CacheWrite   int64     `json:"cache_write_tokens"`
	// ProviderEstimatedUSD is the source's own estimate; nil when none of
	// the records carry one.
	ProviderEstimatedUSD *string `json:"provider_estimated_usd"`
	// State: synced or provisional (the day may still change). Days no run
	// covered have no row; coverage counts them per connector.
	State string `json:"state"`
	// GatewayRequests are this gateway's requests to the connector's
	// provider that day: the two can describe the same traffic when the
	// tool was pointed at the gateway, so they are never added together.
	GatewayRequests int64 `json:"gateway_requests_same_provider"`
	PossibleOverlap bool  `json:"possible_overlap"`
}

// ExternalUsageCoverage counts, per connector, the days of the window a
// run covered: a day with no usage row is then either covered with no
// usage or not synchronized, never ambiguous.
type ExternalUsageCoverage struct {
	ConnectorID string `json:"connector_id"`
	DaysCovered int    `json:"days_covered"`
	DaysFinal   int    `json:"days_final"`
	NotSynced   int    `json:"days_not_synced"`
}

type ExternalUsageReportResult struct {
	Days      []ExternalUsageDay      `json:"days"`
	Coverage  []ExternalUsageCoverage `json:"coverage"`
	Truncated bool                    `json:"truncated"`
}

const maxExternalUsageRows = 5000

// ExternalUsageReport aggregates [from, to) by day, connector, tool and
// model; providers maps a connector to its overlap provider.
func (s *Store) ExternalUsageReport(ctx context.Context, from, to time.Time, providers map[string]string, connectors []string) (ExternalUsageReportResult, error) {
	out := ExternalUsageReportResult{Days: []ExternalUsageDay{}, Coverage: []ExternalUsageCoverage{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT u.day,u.connector_id,u.source,u.tool,u.model,count(DISTINCT u.actor) FILTER (WHERE NOT u.withdrawn),sum(u.requests),sum(u.sessions),sum(u.input_tokens),sum(u.output_tokens),sum(u.cache_read_tokens),sum(u.cache_write_tokens),(sum(u.estimated_units) FILTER (WHERE u.estimated_units IS NOT NULL))::text,EXISTS(SELECT 1 FROM gateway_external_usage_runs r WHERE r.connector_id=u.connector_id AND r.period_start<=u.day AND r.period_end>u.day AND r.final_through>=u.day+interval '24 hours') FROM gateway_external_usage u WHERE u.day>=$1 AND u.day<$2 GROUP BY 1,2,3,4,5 ORDER BY 1,2,4,5 LIMIT $3`, from, to, maxExternalUsageRows+1)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d ExternalUsageDay
		var estimate *string
		var final bool
		if err = rows.Scan(&d.Day, &d.ConnectorID, &d.Source, &d.Tool, &d.Model, &d.Actors, &d.Requests, &d.Sessions, &d.InputTokens, &d.OutputTokens, &d.CacheRead, &d.CacheWrite, &estimate, &final); err != nil {
			rows.Close()
			return out, err
		}
		if len(out.Days) == maxExternalUsageRows {
			out.Truncated = true
			break
		}
		d.Day = d.Day.UTC()
		if estimate != nil {
			v := financeDecimal(*estimate)
			d.ProviderEstimatedUSD = &v
		}
		d.State = "provisional"
		if final {
			d.State = "synced"
		}
		out.Days = append(out.Days, d)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	// Gateway traffic per provider and day, read once.
	gateway := map[string]int64{}
	rows, err = tx.Query(ctx, `SELECT provider,date_trunc('day',occurred_at AT TIME ZONE 'UTC'),count(*) FROM gateway_usage_events WHERE occurred_at>=$1 AND occurred_at<$2 AND provider IS NOT NULL AND provider<>'' GROUP BY 1,2`, from, to)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var p string
		var d time.Time
		var n int64
		if err = rows.Scan(&p, &d, &n); err != nil {
			rows.Close()
			return out, err
		}
		gateway[p+"\x00"+time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Format(time.RFC3339)] = n
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	for i := range out.Days {
		if p := providers[out.Days[i].ConnectorID]; p != "" {
			out.Days[i].GatewayRequests = gateway[p+"\x00"+out.Days[i].Day.Format(time.RFC3339)]
			out.Days[i].PossibleOverlap = out.Days[i].GatewayRequests > 0
		}
	}
	for _, id := range connectors {
		c := ExternalUsageCoverage{ConnectorID: id}
		for d := from; d.Before(to); d = d.Add(24 * time.Hour) {
			var covered, final bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_external_usage_runs WHERE connector_id=$1 AND period_start<=$2 AND period_end>=$3),EXISTS(SELECT 1 FROM gateway_external_usage_runs WHERE connector_id=$1 AND period_start<=$2 AND period_end>=$3 AND final_through>=$3)`, id, d, d.Add(24*time.Hour)).Scan(&covered, &final); err != nil {
				return out, err
			}
			switch {
			case final:
				c.DaysCovered++
				c.DaysFinal++
			case covered:
				c.DaysCovered++
			default:
				c.NotSynced++
			}
		}
		out.Coverage = append(out.Coverage, c)
	}
	return out, tx.Commit(ctx)
}
