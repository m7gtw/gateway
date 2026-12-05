package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrPriceRevisionNotFound = controlrepo.ErrPriceRevisionNotFound

type PriceRevision = controlrepo.PriceRevision

type PriceBookRevision = controlrepo.PriceBookRevision

// Revisions are append-only through the application. This is not a financial
// ledger or storage-level tamper resistance; database owners can alter records.
func migratePriceBook(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=19)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`CREATE TABLE gateway_price_book_revisions (version BIGINT PRIMARY KEY, occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(), actor TEXT NOT NULL, request_id TEXT NOT NULL, is_override BOOLEAN NOT NULL, body JSONB NOT NULL CHECK(jsonb_typeof(body)='array'))`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(19)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func priceBookOverride(ctx context.Context, tx pgx.Tx) (*[]config.ManualPrice, error) {
	var override bool
	var body []byte
	err := tx.QueryRow(ctx, `SELECT is_override,body FROM gateway_price_book_revisions ORDER BY version DESC LIMIT 1`).Scan(&override, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !override {
		return nil, nil
	}
	var prices []config.ManualPrice
	if err = json.Unmarshal(body, &prices); err != nil {
		return nil, err
	}
	return &prices, nil
}

func (s *Store) SetPriceBook(ctx context.Context, prices []config.ManualPrice, override bool, expected int64, requestID string) (int64, error) {
	if prices == nil {
		prices = []config.ManualPrice{}
	}
	raw, err := json.Marshal(prices)
	if err != nil {
		return 0, err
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
		return 0, ErrConflict
	}
	version++
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_price_book_revisions(version,actor,request_id,is_override,body) VALUES($1,$2,$3,$4,$5)`, version, auditActor(ctx), requestID, override, raw); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	action := "price_book.replace"
	if !override {
		action = "price_book.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'price_book',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

func (s *Store) PriceBookHistory(ctx context.Context, before int64, limit int) ([]PriceRevision, error) {
	rows, err := s.pool.Query(ctx, `SELECT version,occurred_at,actor,request_id,CASE WHEN is_override THEN 'console' ELSE 'yaml' END,jsonb_array_length(body) FROM gateway_price_book_revisions WHERE ($1::bigint=0 OR version<$1) ORDER BY version DESC LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PriceRevision{}
	for rows.Next() {
		var row PriceRevision
		if err = rows.Scan(&row.Version, &row.At, &row.Actor, &row.RequestID, &row.Source, &row.Entries); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) PriceBookRevision(ctx context.Context, version int64) (PriceBookRevision, error) {
	var row PriceBookRevision
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT version,occurred_at,actor,request_id,CASE WHEN is_override THEN 'console' ELSE 'yaml' END,jsonb_array_length(body),body FROM gateway_price_book_revisions WHERE version=$1`, version).Scan(&row.Version, &row.At, &row.Actor, &row.RequestID, &row.Source, &row.Entries, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrPriceRevisionNotFound
	}
	if err != nil {
		return row, err
	}
	err = json.Unmarshal(raw, &row.Prices)
	return row, err
}
