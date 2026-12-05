package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// GuardrailEval is one measured run of a configured guardrail against the
// labeled datasets. Counts, not prompts, are kept.
type GuardrailEval struct {
	ID          int64     `json:"id"`
	GuardrailID string    `json:"guardrail_id"`
	Frameworks  []string  `json:"frameworks"`
	Cases       int       `json:"cases"`
	TP          int       `json:"true_positives"`
	FP          int       `json:"false_positives"`
	TN          int       `json:"true_negatives"`
	FN          int       `json:"false_negatives"`
	Errors      int       `json:"errors"`
	Precision   float64   `json:"precision"`
	Recall      float64   `json:"recall"`
	F1          float64   `json:"f1"`
	P50MS       float64   `json:"p50_ms"`
	P95MS       float64   `json:"p95_ms"`
	Actor       string    `json:"actor"`
	CreatedAt   time.Time `json:"created_at"`
}

// v74.
func migrateGuardrailEvals(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=74)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_guardrail_evals(id BIGSERIAL PRIMARY KEY,guardrail_id TEXT NOT NULL CHECK(char_length(guardrail_id) BETWEEN 1 AND 64),frameworks TEXT[] NOT NULL,cases INT NOT NULL CHECK(cases>0),tp INT NOT NULL CHECK(tp>=0),fp INT NOT NULL CHECK(fp>=0),tn INT NOT NULL CHECK(tn>=0),fn INT NOT NULL CHECK(fn>=0),errors INT NOT NULL CHECK(errors>=0),precision DOUBLE PRECISION NOT NULL,recall DOUBLE PRECISION NOT NULL,f1 DOUBLE PRECISION NOT NULL,p50_ms DOUBLE PRECISION NOT NULL,p95_ms DOUBLE PRECISION NOT NULL,actor TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE INDEX gateway_guardrail_evals_latest ON gateway_guardrail_evals(guardrail_id,id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(74)`)
	return e
}

// RecordGuardrailEval stores a run and keeps the latest 20 per guardrail.
func (s *Store) RecordGuardrailEval(ctx context.Context, e GuardrailEval) (GuardrailEval, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return e, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_guardrail_evals(guardrail_id,frameworks,cases,tp,fp,tn,fn,errors,precision,recall,f1,p50_ms,p95_ms,actor) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING id,created_at`,
		e.GuardrailID, e.Frameworks, e.Cases, e.TP, e.FP, e.TN, e.FN, e.Errors, e.Precision, e.Recall, e.F1, e.P50MS, e.P95MS, e.Actor).Scan(&e.ID, &e.CreatedAt); err != nil {
		return e, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_guardrail_evals WHERE guardrail_id=$1 AND id NOT IN (SELECT id FROM gateway_guardrail_evals WHERE guardrail_id=$1 ORDER BY id DESC LIMIT 20)`, e.GuardrailID); err != nil {
		return e, err
	}
	return e, tx.Commit(ctx)
}

// LatestGuardrailEvals returns the newest run of every guardrail.
func (s *Store) LatestGuardrailEvals(ctx context.Context) ([]GuardrailEval, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (guardrail_id) id,guardrail_id,frameworks,cases,tp,fp,tn,fn,errors,precision,recall,f1,p50_ms,p95_ms,actor,created_at FROM gateway_guardrail_evals ORDER BY guardrail_id,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GuardrailEval{}
	for rows.Next() {
		var e GuardrailEval
		if err := rows.Scan(&e.ID, &e.GuardrailID, &e.Frameworks, &e.Cases, &e.TP, &e.FP, &e.TN, &e.FN, &e.Errors, &e.Precision, &e.Recall, &e.F1, &e.P50MS, &e.P95MS, &e.Actor, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
