package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// AlertEvent is a durable operational event (outside the quota ledger) that
// alert channels can subscribe to. Detail holds bounded metadata only.
type AlertEvent struct {
	ID        string          `json:"id"`
	Event     string          `json:"event"`
	Subject   string          `json:"subject"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

func migrateAlertEvents(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=45)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_alert_events(id TEXT PRIMARY KEY DEFAULT 'aevt_'||replace(gen_random_uuid()::text,'-',''),event TEXT NOT NULL CHECK(char_length(event) BETWEEN 1 AND 64),subject TEXT NOT NULL CHECK(char_length(subject) BETWEEN 1 AND 128),detail JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(detail)='object' AND octet_length(detail::text)<=2048),dedupe_key TEXT UNIQUE,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_alert_events_recent ON gateway_alert_events(event,created_at);
INSERT INTO gateway_schema_migrations(version) VALUES(45)`)
	return e
}

// RecordAlertEvent stores one event; a repeated dedupe key within its bucket
// is ignored so a burst becomes a single alert.
func (s *Store) RecordAlertEvent(ctx context.Context, event, subject string, detail map[string]string, dedupe string) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_alert_events(event,subject,detail,dedupe_key) VALUES($1,$2,$3,NULLIF($4,'')) ON CONFLICT(dedupe_key) DO NOTHING`, event, subject, raw, dedupe)
	return err
}

func (s *Store) AlertEventByID(ctx context.Context, id string) (AlertEvent, error) {
	var v AlertEvent
	err := s.pool.QueryRow(ctx, `SELECT id,event,subject,detail,created_at FROM gateway_alert_events WHERE id=$1`, id).Scan(&v.ID, &v.Event, &v.Subject, &v.Detail, &v.CreatedAt)
	return v, err
}
