package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"hash/fnv"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// v295: the runtime override of the OTLP ingest policy, and the
// state of the evaluation result retention (evaluation_result_retention):
// when it last ran, up to which time and what it removed.
func migrateOTLPIngest(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=295)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_otlp_ingest_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL);
CREATE TABLE gateway_result_retention(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 last_run_at TIMESTAMPTZ,
 last_cutoff TIMESTAMPTZ,
 deleted_results BIGINT NOT NULL DEFAULT 0 CHECK(deleted_results>=0),
 deleted_runs BIGINT NOT NULL DEFAULT 0 CHECK(deleted_runs>=0),
 kept_annotated BIGINT NOT NULL DEFAULT 0 CHECK(kept_annotated>=0),
 total_results BIGINT NOT NULL DEFAULT 0 CHECK(total_results>=0),
 total_runs BIGINT NOT NULL DEFAULT 0 CHECK(total_runs>=0));
INSERT INTO gateway_result_retention(id) VALUES(1);
INSERT INTO gateway_schema_migrations(version) VALUES(295)`)
	return err
}

// v296: a content record may have the app_spans purpose, the
// message content of an ingested application span. The constraint is
// replaced NOT VALID, so no existing row is scanned under the lock.
func migrateAppSpanContent(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=296)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_content_captures DROP CONSTRAINT IF EXISTS gateway_content_captures_views_check;
ALTER TABLE gateway_content_captures ADD CONSTRAINT gateway_content_captures_views_check CHECK(request_view IN('','none','received','sent','both') AND purposes <@ ARRAY['audit','evaluation','app_spans'] AND sent_bytes>=0) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(296)`)
	return err
}

// v297: the retained copy of annotated traces is keyed by team
// too. Application spans carry the trace and span IDs the application
// chose, so two teams may hold the same pair; with the old key one team's
// retained span blocked the other's. The table is bounded by
// spans.retained_max_traces, so the new key is built in the migration.
func migrateRetainedSpansTeamKey(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=297)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_spans_retained DROP CONSTRAINT IF EXISTS gateway_spans_retained_pkey;
ALTER TABLE gateway_spans_retained ADD PRIMARY KEY(team_id,trace_id,span_id,started_at);
INSERT INTO gateway_schema_migrations(version) VALUES(297)`)
	return err
}

// otlpIngestOverride reads the runtime policy, nil while the YAML is in
// force.
func otlpIngestOverride(ctx context.Context, tx pgx.Tx) (*config.OTLPIngestPolicy, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_otlp_ingest_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.OTLPIngestPolicy
	if json.Unmarshal(raw, &value) != nil || value.Validate() != nil {
		return nil, errors.New("invalid persisted otlp ingest override")
	}
	return &value, nil
}

// ErrOTLPIngestPolicyNotFound: a revert with no stored override.
var ErrOTLPIngestPolicyNotFound = errors.New("otlp ingest override not found")

// SetOTLPIngestPolicy stores (value) or removes (nil) the runtime override
// under the global configuration CAS lock, with the actor's audit row.
func (s *Store) SetOTLPIngestPolicy(ctx context.Context, value *config.OTLPIngestPolicy, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := value.Validate(); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "otlp_ingest.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_otlp_ingest_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrOTLPIngestPolicyNotFound
		}
	} else {
		action = "otlp_ingest.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_otlp_ingest_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'otlp_ingest',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// ResultRetentionRun is one pass of the evaluation result retention.
type ResultRetentionRun struct {
	Skipped        string     `json:"skipped,omitempty"`
	Cutoff         *time.Time `json:"cutoff,omitempty"`
	DeletedResults int64      `json:"deleted_results"`
	DeletedRuns    int64      `json:"deleted_runs"`
}

// ResultRetentionState is what the retention status reads.
type ResultRetentionState struct {
	LastRunAt      *time.Time `json:"last_run_at"`
	LastCutoff     *time.Time `json:"last_cutoff"`
	DeletedResults int64      `json:"deleted_results_total"`
	DeletedRuns    int64      `json:"deleted_runs_total"`
}

// resultKept is the rule of what the retention never removes: a human
// annotation (source annotation, or human once the results backfill
// rewrote it), a result of a trace that has a human annotation, a review
// queue item or a dataset item (the traces the span store keeps in
// gateway_spans_retained), and a result of a run item (removed with its run).
const resultKept = `(s.source IN('annotation','human') OR s.target_type='run_item' OR (s.trace_id IS NOT NULL AND EXISTS(SELECT 1 FROM gateway_spans_retained r WHERE r.trace_id=s.trace_id AND r.team_id=s.team_id))
 OR EXISTS(SELECT 1 FROM gateway_eval_scores a WHERE a.team_id=s.team_id AND a.source IN('annotation','human') AND ((s.trace_id IS NOT NULL AND a.trace_id=s.trace_id) OR (a.target_type=s.target_type AND a.target_id=s.target_id))))`

// resultKeptRun is resultKept for the results of a run: its run item
// results go with the run, unless they are kept for another reason.
const resultKeptRun = `(s.source IN('annotation','human') OR (s.trace_id IS NOT NULL AND EXISTS(SELECT 1 FROM gateway_spans_retained r WHERE r.trace_id=s.trace_id AND r.team_id=s.team_id))
 OR EXISTS(SELECT 1 FROM gateway_eval_scores a WHERE a.team_id=s.team_id AND a.source IN('annotation','human') AND a.id<>s.id AND ((s.trace_id IS NOT NULL AND a.trace_id=s.trace_id) OR (a.target_type=s.target_type AND a.target_id=s.target_id))))`

// RunResultRetention removes, in one bounded batch, the evaluation results
// and the dataset runs (with their items and item results) created before
// the metadata retention window (retainDays; 0 keeps everything). The
// datasets themselves, human annotations and the results of annotated or
// retained traces are kept: a dataset is curated ground truth, and an
// annotation is a person's work, not telemetry. It honors an active legal
// hold, like the metadata retention, and audits each pass that removed
// something.
func (s *Store) RunResultRetention(ctx context.Context, retainDays, batch int, requestID string) (ResultRetentionRun, error) {
	out := ResultRetentionRun{}
	if retainDays <= 0 {
		out.Skipped = "preserve"
		return out, nil
	}
	if batch <= 0 || batch > 10000 {
		batch = 1000
	}
	ctx, cancel := callerBound(ctx)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err = setLocalStepBounds(ctx, tx, backgroundLockWait); err != nil {
		return out, err
	}
	gate, err := legalHoldGate(ctx, tx)
	if err != nil {
		return out, err
	}
	if gate != "" {
		out.Skipped = gate
		return out, tx.Commit(ctx)
	}
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	cutoff := now.Add(-time.Duration(retainDays) * 24 * time.Hour)
	out.Cutoff = &cutoff
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_eval_scores WHERE id IN (SELECT s.id FROM gateway_eval_scores s WHERE s.created_at<$1 AND NOT `+resultKept+` ORDER BY s.created_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, cutoff, batch)
	if err != nil {
		return out, err
	}
	out.DeletedResults = tag.RowsAffected()
	// A run older than the window goes with its items and their results;
	// a run still running is never removed.
	var runs []string
	// A run that holds a kept result (an annotation, a result of an
	// annotated or retained trace) stays, and is not picked again.
	rows, err := tx.Query(ctx, `SELECT r.id FROM gateway_eval_runs r WHERE r.created_at<$1 AND r.status IN ('completed','failed','canceled')
 AND NOT EXISTS(SELECT 1 FROM gateway_eval_scores s WHERE s.run_id=r.id AND `+resultKeptRun+`) ORDER BY r.created_at LIMIT $2 FOR UPDATE OF r SKIP LOCKED`, cutoff, max(1, batch/10))
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
		runs = append(runs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(runs) > 0 {
		tag, err = tx.Exec(ctx, `DELETE FROM gateway_eval_scores s WHERE s.run_id=ANY($1::text[]) AND NOT `+resultKeptRun, runs)
		if err != nil {
			return out, err
		}
		out.DeletedResults += tag.RowsAffected()
		tag, err = tx.Exec(ctx, `DELETE FROM gateway_eval_runs r WHERE r.id=ANY($1::text[]) AND NOT EXISTS(SELECT 1 FROM gateway_eval_scores a WHERE a.run_id=r.id)`, runs)
		if err != nil {
			return out, err
		}
		out.DeletedRuns = tag.RowsAffected()
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_result_retention SET last_run_at=clock_timestamp(),last_cutoff=$1,deleted_results=$2,deleted_runs=$3,total_results=total_results+$2,total_runs=total_runs+$3 WHERE id=1`, cutoff, out.DeletedResults, out.DeletedRuns); err != nil {
		return out, err
	}
	if out.DeletedResults > 0 || out.DeletedRuns > 0 {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES('eval.result_retention.purge','evaluation_results',$1,$2)`, auditActor(ctx), requestID); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}

// ResultRetentionStatus reads the retention's last pass and totals.
func (s *Store) ResultRetentionStatus(ctx context.Context) (ResultRetentionState, error) {
	var st ResultRetentionState
	err := s.pool.QueryRow(ctx, `SELECT last_run_at,last_cutoff,total_results,total_runs FROM gateway_result_retention WHERE id=1`).Scan(&st.LastRunAt, &st.LastCutoff, &st.DeletedResults, &st.DeletedRuns)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	return st, err
}

// KeptResults lists what the retention keeps in the analytics store: the
// traces a human annotation or a retained copy names, and the targets
// ("<type>:<id>") a human annotation names. full is true when either list
// reached its bound of 10,000: the caller must then purge nothing.
func (s *Store) KeptResults(ctx context.Context) (traces, targets []string, full bool, err error) {
	read := func(q string) ([]string, error) {
		rows, err := s.pool.Query(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	if traces, err = read(`SELECT DISTINCT trace_id FROM (SELECT trace_id FROM gateway_eval_scores WHERE source IN('annotation','human') AND trace_id IS NOT NULL UNION ALL SELECT trace_id FROM gateway_spans_retained) t LIMIT 10001`); err != nil {
		return nil, nil, false, err
	}
	if targets, err = read(`SELECT DISTINCT target_type||':'||target_id FROM gateway_eval_scores WHERE source IN('annotation','human') LIMIT 10001`); err != nil {
		return nil, nil, false, err
	}
	return traces, targets, len(traces) > 10000 || len(targets) > 10000, nil
}

// WithSpanIngestLock runs fn while holding a transaction-scoped advisory
// lock for each (team, trace) of an OTLP upload, so two
// uploads of the same spans arriving together are serialized: the second
// reads what the first stored and writes nothing twice. The locks are taken
// in a fixed order (no deadlock between uploads sharing traces) on a
// connection of the main pool and released when fn returns; the spans are
// written by fn on the span engine's own path (either engine).
func (s *Store) WithSpanIngestLock(ctx context.Context, team string, traces []string, fn func() error) error {
	pairs := make([][2]string, len(traces))
	for i, t := range traces {
		pairs[i] = [2]string{team, t}
	}
	// Each upload holds one main-pool connection for its locks and needs
	// another for its reads: at most a third of the pool's connections hold
	// locks, so uploads arriving together never take every connection
	// from the rest of the gateway; the others wait their turn.
	s.ingestSlotsOnce.Do(func() {
		s.ingestSlots = make(chan struct{}, max(1, int(s.pool.Config().MaxConns)/3))
	})
	select {
	case s.ingestSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.ingestSlots }()
	return s.WithTraceLocks(ctx, pairs, fn)
}

// traceLockWait is how long a span batch or an upload waits for a trace's
// ingest lock. It is deliberately short and fixed, below the callers' own
// bounds: the span writer writes the batch without the lock rather than
// stall behind an upload, and an upload answers 503 and is retried.
const traceLockWait = 5 * time.Second

// WithTraceLocks runs fn holding the ingest lock of each (team, trace):
// an upload of application spans and a gateway batch with requests under
// spans stored apart take them, so either one sees what the
// other committed. Taken in key order on a main-pool connection, never on
// the span writer's pool: a writer waiting here holds no connection an
// upload needs to finish.
func (s *Store) WithTraceLocks(ctx context.Context, pairs [][2]string, fn func() error) error {
	keys := make([]int64, 0, len(pairs))
	for _, p := range pairs {
		h := fnv.New64a()
		_, _ = h.Write([]byte("otlp-ingest\x00" + p[0] + "\x00" + p[1]))
		keys = append(keys, int64(h.Sum64())) // #nosec G115 -- a hash reinterpreted as an advisory lock key: every bit pattern is a valid key
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	// A lock waited on longer than traceLockWait fails (IsTraceLockTimeout):
	// an upload answers 503 and retries, the span writer writes on.
	if err = setLocalStepBounds(ctx, tx, traceLockWait); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(k) FROM unnest($1::bigint[]) AS k ORDER BY k`, keys); err != nil {
		return err
	}
	if err = fn(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// IsTraceLockTimeout reports a trace lock that waited past its timeout.
func IsTraceLockTimeout(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "55P03"
}
