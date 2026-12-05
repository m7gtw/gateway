package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"time"

	"github.com/jackc/pgx/v5"
)

// Provider cost-report connectors. A synchronization imports
// what changed since the connector last read the same rows: a new row is a
// charge, a revised amount is an adjustment of the difference and a row
// the provider no longer reports is an adjustment back to zero. The
// connector's line ledger and the billing import commit in one
// transaction, so a row is never counted twice and a correction never
// rewrites an earlier immutable import.

// v148: connector line ledger and synchronization runs and
// optimization baselines.
func migrateBillingConnectors(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=148)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_billing_connector_lines(
 connector_id TEXT NOT NULL CHECK(connector_id ~ '^[a-z][a-z0-9_-]{1,31}$'),
 source TEXT NOT NULL CHECK(source IN ('anthropic_cost_connector','openai_cost_connector')),
 account_id TEXT NOT NULL CHECK(char_length(account_id) BETWEEN 1 AND 128),
 line_key TEXT NOT NULL CHECK(line_key ~ '^[0-9a-f]{64}$'),
 provider_id TEXT NOT NULL,
 bucket_start TIMESTAMPTZ NOT NULL,
 bucket_end TIMESTAMPTZ NOT NULL CHECK(bucket_end>bucket_start),
 model TEXT NOT NULL CHECK(char_length(model) BETWEEN 1 AND 256),
 description TEXT NOT NULL CHECK(char_length(description)<=256),
 amount_units BIGINT NOT NULL,
 import_id TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(source,account_id,line_key));
CREATE INDEX gateway_billing_connector_lines_bucket_idx ON gateway_billing_connector_lines(provider_id,bucket_start);
CREATE TABLE gateway_billing_connector_runs(
 id TEXT PRIMARY KEY CHECK(id ~ '^bcr_[0-9a-f]{24}$'),
 connector_id TEXT NOT NULL,
 source TEXT NOT NULL,
 account_id TEXT NOT NULL,
 provider_id TEXT NOT NULL,
 period_start TIMESTAMPTZ NOT NULL,
 period_end TIMESTAMPTZ NOT NULL CHECK(period_end>period_start),
 final_through TIMESTAMPTZ NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('imported','no_change')),
 import_id TEXT,
 pages INTEGER NOT NULL CHECK(pages BETWEEN 1 AND 32),
 rows INTEGER NOT NULL CHECK(rows>=0),
 new_lines INTEGER NOT NULL,
 corrected_lines INTEGER NOT NULL,
 withdrawn_lines INTEGER NOT NULL,
 source_sha256 TEXT NOT NULL CHECK(source_sha256 ~ '^[0-9a-f]{64}$'),
 actor TEXT NOT NULL,
 request_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 CHECK((state='imported')=(import_id IS NOT NULL)));
CREATE INDEX gateway_billing_connector_runs_idx ON gateway_billing_connector_runs(connector_id,created_at DESC);
CREATE INDEX gateway_billing_connector_runs_provider_idx ON gateway_billing_connector_runs(provider_id,period_start)`)
	if err != nil {
		return err
	}
	// Optimization baselines share this migration.
	if err = migrateOptimizationBaselines(ctx, tx); err != nil {
		return err
	}
	// External usage connectors share it too.
	if err = migrateExternalUsage(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(148)`)
	return err
}

// ConnectorSync is one complete fetch of a connector's period.
type ConnectorSync struct {
	Connector   config.BillingConnector
	Connection  string
	PeriodStart time.Time
	PeriodEnd   time.Time
	// FinalThrough: buckets ending at or before it are final; a period
	// ending later keeps the import's coverage partial.
	FinalThrough time.Time
	Pages        int
	SourceSHA256 string
	Rows         []config.ConnectorCostRow
}

type ConnectorRun struct {
	ID             string    `json:"id"`
	ConnectorID    string    `json:"connector_id"`
	Source         string    `json:"source"`
	AccountID      string    `json:"account_id"`
	ProviderID     string    `json:"provider_id"`
	PeriodStart    time.Time `json:"period_start"`
	PeriodEnd      time.Time `json:"period_end"`
	FinalThrough   time.Time `json:"final_through"`
	State          string    `json:"state"`
	ImportID       *string   `json:"import_id,omitempty"`
	Pages          int       `json:"pages"`
	Rows           int       `json:"rows"`
	NewLines       int       `json:"new_lines"`
	CorrectedLines int       `json:"corrected_lines"`
	WithdrawnLines int       `json:"withdrawn_lines"`
	SourceSHA256   string    `json:"source_sha256"`
	Actor          string    `json:"actor"`
	RequestID      string    `json:"request_id"`
	CreatedAt      time.Time `json:"created_at"`
}

var ErrConnectorTooManyLines = errors.New("connector synchronization changes more than 1000 lines; sync a shorter period")

func connectorRunID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "bcr_" + hex.EncodeToString(b[:])
}

// SyncBillingConnector applies one complete fetch. expected is the finance
// version the caller read; a concurrent import or reconciliation changes
// it and the call answers ErrConflict.
func (s *Store) SyncBillingConnector(ctx context.Context, in ConnectorSync, expected int64, requestID string) (ConnectorRun, error) {
	c := in.Connector
	source := c.ImportSource()
	run := ConnectorRun{ID: connectorRunID(), ConnectorID: c.ID, Source: source, AccountID: c.AccountID, ProviderID: c.ProviderID, PeriodStart: in.PeriodStart.UTC(), PeriodEnd: in.PeriodEnd.UTC(), FinalThrough: in.FinalThrough.UTC(), Pages: in.Pages, Rows: len(in.Rows), SourceSHA256: in.SourceSHA256, Actor: auditActor(ctx), RequestID: requestID}
	if source == "" || !in.PeriodEnd.After(in.PeriodStart) || in.Pages < 1 || in.Pages > config.MaxBillingConnectorPages {
		return run, ErrQuotaFinanceInvalid
	}
	for _, r := range in.Rows {
		if r.BucketStart.Before(in.PeriodStart) || r.BucketEnd.After(in.PeriodEnd) || !r.BucketEnd.After(r.BucketStart) || len(r.Key) != 64 {
			return run, ErrQuotaFinanceInvalid
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return run, err
	}
	defer tx.Rollback(ctx)
	if err = durableCommitPolicy(ctx, tx); err != nil {
		return run, err
	}
	if err = quotaAdminTx(ctx, tx); err != nil {
		return run, err
	}
	version, err := financeVersionTx(ctx, tx)
	if err != nil {
		return run, err
	}
	if version != expected {
		return run, ErrConflict
	}
	// A manual paste of the same report for this account would count the
	// same charges twice.
	var manual bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_billing_imports WHERE source=$1 AND account_id=$2 AND period_start<$4 AND period_end>$3)`, config.BillingManualSibling(source), c.AccountID, in.PeriodStart, in.PeriodEnd).Scan(&manual); err != nil {
		return run, err
	}
	if manual {
		return run, fmt.Errorf("%w: a manual import of the same report overlaps this period", ErrConflict)
	}
	// The ledger of this source and account belongs to one provider; a
	// connector re-pointed to another provider would split its history.
	var otherProvider bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_billing_connector_lines WHERE source=$1 AND account_id=$2 AND provider_id<>$3)`, source, c.AccountID, c.ProviderID).Scan(&otherProvider); err != nil {
		return run, err
	}
	if otherProvider {
		return run, fmt.Errorf("%w: this source and account were imported for another provider_id", ErrConflict)
	}
	type prior struct {
		units              int64
		model, description string
	}
	previous := map[string]prior{}
	rows, err := tx.Query(ctx, `SELECT line_key,amount_units,model,description FROM gateway_billing_connector_lines WHERE source=$1 AND account_id=$2 AND bucket_start>=$3 AND bucket_end<=$4 FOR UPDATE`, source, c.AccountID, in.PeriodStart, in.PeriodEnd)
	if err != nil {
		return run, err
	}
	for rows.Next() {
		var key string
		var p prior
		if err = rows.Scan(&key, &p.units, &p.model, &p.description); err != nil {
			rows.Close()
			return run, err
		}
		previous[key] = p
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return run, err
	}
	importID := "bc_" + run.ID[4:]
	// The import's source digest binds the fetched pages to this run: a
	// provider that reverts a revision returns earlier pages, and the
	// difference is still a distinct import (the run keeps the pages' own
	// digest).
	runDigest := sha256.Sum256([]byte("connector-run\x00" + run.ID + "\x00" + in.SourceSHA256))
	v := config.QuotaBillingImport{ID: importID, Source: source, SourceURL: config.BillingConnectorDocURL(source), SourceSHA256: hex.EncodeToString(runDigest[:]), AccountID: c.AccountID, PeriodStart: run.PeriodStart, PeriodEnd: run.PeriodEnd, Currency: "USD", Coverage: "complete_export"}
	if in.PeriodEnd.After(in.FinalThrough) {
		v.Coverage = "partial"
	}
	lineID := func(key string) string { return "l" + key[:40] + "." + run.ID[4:16] }
	var upserts []config.ConnectorCostRow
	seen := map[string]bool{}
	for _, r := range in.Rows {
		if seen[r.Key] {
			return run, ErrQuotaFinanceInvalid
		}
		seen[r.Key] = true
		old, had := previous[r.Key]
		switch {
		case !had:
			run.NewLines++
		case old.units == r.AmountUnits:
			continue
		default:
			run.CorrectedLines++
		}
		upserts = append(upserts, r)
		delta := r.AmountUnits - old.units
		if delta == 0 {
			// A new zero row is recorded so a later revision is a
			// correction, but it adds no import line.
			continue
		}
		kind := "charge"
		switch {
		case had:
			kind = "adjustment"
		case delta < 0:
			// A new negative row is a provider credit.
			kind = "credit"
		}
		v.Lines = append(v.Lines, config.QuotaBillingLine{ID: lineID(r.Key), ProviderID: c.ProviderID, Connection: in.Connection, UpstreamModel: r.Model, Kind: kind, AmountUSD: config.SignedQuotaUSD(delta), Description: truncate(r.Description, 256)})
	}
	var withdrawn []string
	for key, old := range previous {
		if seen[key] || old.units == 0 {
			continue
		}
		withdrawn = append(withdrawn, key)
		run.WithdrawnLines++
		v.Lines = append(v.Lines, config.QuotaBillingLine{ID: lineID(key), ProviderID: c.ProviderID, Connection: in.Connection, UpstreamModel: old.model, Kind: "adjustment", AmountUSD: config.SignedQuotaUSD(-old.units), Description: "withdrawn by provider"})
	}
	if len(v.Lines) > config.MaxBillingConnectorRows {
		return run, ErrConnectorTooManyLines
	}
	run.State = "no_change"
	if len(v.Lines) > 0 {
		if err = config.ValidateBillingImport(v); err != nil {
			return run, fmt.Errorf("%w: %s", ErrQuotaFinanceInvalid, err)
		}
		result, err := importQuotaBillingTx(ctx, tx, v, version, requestID)
		if err != nil {
			return run, err
		}
		version = result.Version
		run.State, run.ImportID = "imported", &importID
	}
	for _, r := range upserts {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_billing_connector_lines(connector_id,source,account_id,line_key,provider_id,bucket_start,bucket_end,model,description,amount_units,import_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT(source,account_id,line_key) DO UPDATE SET amount_units=EXCLUDED.amount_units,import_id=EXCLUDED.import_id,updated_at=clock_timestamp()`, c.ID, source, c.AccountID, r.Key, c.ProviderID, r.BucketStart, r.BucketEnd, r.Model, truncate(r.Description, 256), r.AmountUnits, importID); err != nil {
			return run, err
		}
	}
	for _, key := range withdrawn {
		if _, err = tx.Exec(ctx, `UPDATE gateway_billing_connector_lines SET amount_units=0,import_id=$4,updated_at=clock_timestamp() WHERE source=$1 AND account_id=$2 AND line_key=$3`, source, c.AccountID, key, importID); err != nil {
			return run, err
		}
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_billing_connector_runs(id,connector_id,source,account_id,provider_id,period_start,period_end,final_through,state,import_id,pages,rows,new_lines,corrected_lines,withdrawn_lines,source_sha256,actor,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18) RETURNING created_at`, run.ID, c.ID, source, c.AccountID, c.ProviderID, run.PeriodStart, run.PeriodEnd, run.FinalThrough, run.State, run.ImportID, run.Pages, run.Rows, run.NewLines, run.CorrectedLines, run.WithdrawnLines, run.SourceSHA256, run.Actor, requestID).Scan(&run.CreatedAt); err != nil {
		return run, err
	}
	if run.State == "no_change" {
		if err = financeAuditTx(ctx, tx, "quota.billing.connector_sync", c.ID, requestID, version); err != nil {
			return run, err
		}
	}
	return run, tx.Commit(ctx)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ConnectorRuns lists a connector's runs, newest first.
func (s *Store) ConnectorRuns(ctx context.Context, connectorID string, limit int) ([]ConnectorRun, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `SELECT id,connector_id,source,account_id,provider_id,period_start,period_end,final_through,state,import_id,pages,rows,new_lines,corrected_lines,withdrawn_lines,source_sha256,actor,request_id,created_at FROM gateway_billing_connector_runs WHERE connector_id=$1 ORDER BY created_at DESC,id LIMIT $2`, connectorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectorRun{}
	for rows.Next() {
		var r ConnectorRun
		if err = rows.Scan(&r.ID, &r.ConnectorID, &r.Source, &r.AccountID, &r.ProviderID, &r.PeriodStart, &r.PeriodEnd, &r.FinalThrough, &r.State, &r.ImportID, &r.Pages, &r.Rows, &r.NewLines, &r.CorrectedLines, &r.WithdrawnLines, &r.SourceSHA256, &r.Actor, &r.RequestID, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ConnectorPagesSHA256 fingerprints the fetched pages in order.
func ConnectorPagesSHA256(pages [][]byte) string {
	h := sha256.New()
	for _, p := range pages {
		fmt.Fprintf(h, "%d:", len(p))
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
