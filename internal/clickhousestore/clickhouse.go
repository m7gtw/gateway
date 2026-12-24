// Package clickhousestore is the optional ClickHouse read store: the
// sink of the copy from PostgreSQL and the reads that may answer from it.
// PostgreSQL stays the source of truth; nothing here is ever written by the
// request path.
package clickhousestore

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Table is the copied table. A change of its layout takes a new name and a
// full copy, never an in-place migration of existing rows.
const Table = "gateway_usage_events_v1"

// Store is one replica's connection pool to ClickHouse.
type Store struct {
	conn     driver.Conn
	database string
	table    string
	settings config.AnalyticsStoreEffective
}

// Open builds the pool; connections are dialed on first use.
func Open(c config.AnalyticsStoreConfig) (*Store, error) {
	e := c.Effective()
	if !e.Configured {
		return nil, errors.New("clickhouse is not configured")
	}
	opts := &clickhouse.Options{
		Protocol:        clickhouse.Native,
		Addr:            e.Addresses,
		Auth:            clickhouse.Auth{Database: e.Database, Username: config.Secret(e.UsernameEnv), Password: config.Secret(e.PasswordEnv)},
		DialTimeout:     e.DialTimeout,
		ReadTimeout:     e.QueryTimeout,
		MaxOpenConns:    e.MaxOpenConnections,
		MaxIdleConns:    min(e.MaxOpenConnections, 5),
		ConnMaxLifetime: 0,
		Compression:     &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
		ClientInfo:      clickhouse.ClientInfo{Products: []struct{ Name, Version string }{{Name: "m7gtw", Version: "1"}}},
	}
	if opts.Auth.Username == "" {
		opts.Auth.Username = "default"
	}
	if e.TLSMode == "verify_full" {
		t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: e.ServerName}
		if e.RootCertFileEnv != "" {
			path := config.Secret(e.RootCertFileEnv)
			pem, err := os.ReadFile(path) // #nosec G304 -- CA bundle path from the operator's boot configuration
			if err != nil {
				return nil, fmt.Errorf("clickhouse root certificate: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("clickhouse root certificate file has no PEM certificate")
			}
			t.RootCAs = pool
		}
		opts.TLS = t
	}
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, err
	}
	return &Store{conn: conn, database: e.Database, table: Table, settings: e}, nil
}

// Close releases the pool.
func (s *Store) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

// Ping checks that one connection answers.
func (s *Store) Ping(ctx context.Context) error { return s.conn.Ping(ctx) }

func (s *Store) qualified() string { return "`" + s.database + "`.`" + s.table + "`" }

// EnsureSchema creates the copied table when it is missing. Partitions are
// months of occurred_at; the sort key leads with occurred_at for the time
// windows every read has. ReplacingMergeTree is a second line of defence
// against a duplicate a crashed pass could leave: the copy itself inserts
// only absent identifiers.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if err := s.createTable(ctx); err != nil {
		return err
	}
	// origin and its links on a table created by an older
	// release; its rows keep them empty: app, no sub-kind, no parent, no
	// batch, so every older row is a counted request. organization_id
	// is the organization the request ran in; a row
	// copied before the column keeps it empty until the one-time backfill
	// of migration 214 copies it again, and reads wait for that. The
	// prompt revision is empty (0) on a row copied before, and so
	// is the prompt label.
	return s.conn.Exec(ctx, `ALTER TABLE `+s.qualified()+` ADD COLUMN IF NOT EXISTS project_id LowCardinality(String), ADD COLUMN IF NOT EXISTS key_created_by LowCardinality(String), ADD COLUMN IF NOT EXISTS origin LowCardinality(String), ADD COLUMN IF NOT EXISTS stream_settle LowCardinality(String), ADD COLUMN IF NOT EXISTS helper_kind LowCardinality(String), ADD COLUMN IF NOT EXISTS parent_request_id String, ADD COLUMN IF NOT EXISTS batch_id String, ADD COLUMN IF NOT EXISTS organization_id LowCardinality(String), ADD COLUMN IF NOT EXISTS prompt_id LowCardinality(String), ADD COLUMN IF NOT EXISTS prompt_revision Int32, ADD COLUMN IF NOT EXISTS prompt_source LowCardinality(String), ADD COLUMN IF NOT EXISTS prompt_label LowCardinality(String)`)
}

// EnsureChargeColumns adds the money columns of each event
// (budget_charge_reports) to a table created by an older release; its rows
// keep them empty. Only the copy with the flag on asks for it.
func (s *Store) EnsureChargeColumns(ctx context.Context) error {
	return s.conn.Exec(ctx, `ALTER TABLE `+s.qualified()+` ADD COLUMN IF NOT EXISTS quota_reservation_id String, ADD COLUMN IF NOT EXISTS valuation_state LowCardinality(String), ADD COLUMN IF NOT EXISTS estimated_usd Nullable(String), ADD COLUMN IF NOT EXISTS budget_charge_state LowCardinality(String), ADD COLUMN IF NOT EXISTS budget_charge_units Nullable(Int64)`)
}

// copyColumns are the columns the copy writes, in its append order;
// chargeColumns follow them when the rows carry their money.
const copyColumns = `id,occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,owner_kind,owner_id,project_id,key_created_by,end_user,ttfb_ms,session_id,attempts,timeout_kind,requested_model,service_tier,error_code,guardrail_blocked,origin,helper_kind,parent_request_id,batch_id,organization_id,prompt_id,prompt_revision,prompt_source,prompt_label,stream_settle`
const chargeColumns = `,quota_reservation_id,valuation_state,estimated_usd,budget_charge_state,budget_charge_units`

func (s *Store) createTable(ctx context.Context) error {
	return s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+s.qualified()+` (
 id Int64,
 occurred_at DateTime64(6, 'UTC'),
 request_id String,
 trace_id String,
 principal LowCardinality(String),
 key_id LowCardinality(String),
 team LowCardinality(String),
 operation LowCardinality(String),
 model LowCardinality(String),
 provider LowCardinality(String),
 status Int32,
 duration_ms Int64,
 input_tokens Nullable(Int64),
 output_tokens Nullable(Int64),
 tags Map(LowCardinality(String), String),
 owner_kind LowCardinality(String),
 owner_id String,
 project_id LowCardinality(String),
 key_created_by LowCardinality(String),
 end_user String,
 ttfb_ms Nullable(Int64),
 session_id String,
 attempts Nullable(Int64),
 timeout_kind LowCardinality(String),
 requested_model LowCardinality(String),
 service_tier LowCardinality(String),
 error_code LowCardinality(String),
 guardrail_blocked String,
 origin LowCardinality(String),
 helper_kind LowCardinality(String),
 parent_request_id String,
 batch_id String,
 organization_id LowCardinality(String),
 prompt_id LowCardinality(String),
 prompt_revision Int32,
 prompt_source LowCardinality(String),
 prompt_label LowCardinality(String),
 stream_settle LowCardinality(String),
 quota_reservation_id String,
 valuation_state LowCardinality(String),
 estimated_usd Nullable(String),
 budget_charge_state LowCardinality(String),
 budget_charge_units Nullable(Int64),
 INDEX id_minmax id TYPE minmax GRANULARITY 1,
 INDEX request_bf request_id TYPE bloom_filter GRANULARITY 4,
 INDEX trace_bf trace_id TYPE bloom_filter GRANULARITY 4,
 INDEX session_bf session_id TYPE bloom_filter GRANULARITY 4
) ENGINE = ReplacingMergeTree PARTITION BY toYYYYMM(occurred_at) ORDER BY (occurred_at, id)`)
}

// Reset empties the copied table.
func (s *Store) Reset(ctx context.Context) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	return s.conn.Exec(ctx, `TRUNCATE TABLE `+s.qualified())
}

// Present reports which identifiers the table holds. The range lets the
// minmax index skip every other granule.
func (s *Store) Present(ctx context.Context, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	for chunk := range slices.Chunk(ids, idChunk) {
		lo, hi := chunk[0], chunk[0]
		for _, id := range chunk {
			lo, hi = min(lo, id), max(hi, id)
		}
		rows, err := s.conn.Query(ctx, `SELECT id FROM `+s.qualified()+` WHERE id BETWEEN ? AND ? AND has(?, id)`, lo, hi, chunk)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// idChunk keeps an identifier list well inside max_query_size (256 KiB).
const idChunk = 10000

// Insert writes rows in one block.
func (s *Store) Insert(ctx context.Context, rows []store.AnalyticsRow) error {
	if len(rows) == 0 {
		return nil
	}
	// Rows of one pass either all carry their money or none does.
	charged := rows[0].Charge != nil
	columns := copyColumns
	if charged {
		columns += chargeColumns
	}
	batch, err := s.conn.PrepareBatch(ctx, `INSERT INTO `+s.qualified()+` (`+columns+`)`)
	if err != nil {
		return err
	}
	defer batch.Abort()
	for _, r := range rows {
		e := r.UsageEvent
		var attempts *int64
		if e.Attempts != nil {
			n := int64(*e.Attempts)
			attempts = &n
		}
		tags := e.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		values := []any{r.ID, e.At.UTC(), e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, int32(e.Status) /* #nosec G115 -- HTTP status code */, e.DurationMS, e.InputTokens, e.OutputTokens, tags, e.OwnerKind, e.OwnerID, e.ProjectID, e.KeyCreatedBy, e.EndUser, e.TTFBMS, e.SessionID, attempts, e.TimeoutKind, e.RequestedModel, e.ServiceTier, e.ErrorCode, e.GuardrailBlocked, e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID, e.Organization, e.PromptID, int32(e.PromptRevision) /* #nosec G115 -- revision 1-100 */, e.PromptSource, e.PromptLabel, e.StreamSettle}
		if charged {
			// Without budget_charge_reports the money columns are not
			// written: they keep their defaults, or do not exist.
			charge := r.Charge
			if charge == nil {
				charge = &store.AnalyticsCharge{}
			}
			values = append(values, charge.QuotaReservationID, charge.ValuationState, charge.EstimatedUSD, charge.BudgetChargeState, charge.BudgetChargeUnits)
		}
		if err := batch.Append(values...); err != nil {
			return err
		}
	}
	return batch.Send()
}

// Delete removes rows by identifier and waits until the delete is visible,
// so a following insert of the current row is never hidden by it.
func (s *Store) Delete(ctx context.Context, ids []int64) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"lightweight_deletes_sync": 2}))
	for chunk := range slices.Chunk(ids, idChunk) {
		lo, hi := chunk[0], chunk[0]
		for _, id := range chunk {
			lo, hi = min(lo, id), max(hi, id)
		}
		// The range lets the minmax index skip the other granules.
		if err := s.conn.Exec(ctx, `DELETE FROM `+s.qualified()+` WHERE id BETWEEN ? AND ? AND has(?, id)`, lo, hi, chunk); err != nil {
			return err
		}
	}
	return nil
}

// Count is the number of copied rows (tests and status).
func (s *Store) Count(ctx context.Context) (int64, error) {
	var n uint64
	err := s.conn.QueryRow(ctx, `SELECT count() FROM `+s.qualified()).Scan(&n)
	return int64(n), err
}

// ErrorClass maps a failure to a stable, secret-free class for the status
// view and logs.
func ErrorClass(err error) string {
	var ex *clickhouse.Exception
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &ex):
		switch ex.Code {
		case 516, 192, 193, 194, 195:
			return "authentication_failed"
		case 81:
			return "unknown_database"
		case 60:
			return "unknown_table"
		case 497:
			// ACCESS_DENIED: the user lacks a grant the statement needs (for
			// example ALTER TTL when the span copy's retention changes).
			return "access_denied"
		}
		return "server_error"
	case strings.Contains(err.Error(), "tls") || strings.Contains(err.Error(), "x509"):
		return "tls_failed"
	}
	return "unreachable"
}
