package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateQuotaVideo(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=33)`).Scan(&exists); err != nil || exists {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE gateway_quota_video_jobs(id TEXT PRIMARY KEY CHECK(id ~ '^[a-f0-9]{32}$'),key_id TEXT NOT NULL,team_id TEXT NOT NULL,model TEXT NOT NULL,provider_id TEXT NOT NULL,upstream_model TEXT NOT NULL,connection TEXT NOT NULL CHECK(connection ~ '^[a-f0-9]{64}$'),reservation_id TEXT NOT NULL DEFAULT '',provider_job_id TEXT NOT NULL DEFAULT '',state TEXT NOT NULL CHECK(state IN('submitting','queued','running','succeeded','failed','cancelled','deleted','unknown')),seconds INTEGER NOT NULL CHECK(seconds BETWEEN 2 AND 10),variant TEXT NOT NULL,version BIGINT NOT NULL DEFAULT 1,request_id TEXT NOT NULL,trace_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),last_polled_at TIMESTAMPTZ,lease TEXT NOT NULL DEFAULT '',lease_until TIMESTAMPTZ,terminal_proof TEXT NOT NULL DEFAULT '',idempotency_hash TEXT NOT NULL,request_hash TEXT NOT NULL,UNIQUE(key_id,idempotency_hash))`,
		`CREATE INDEX gateway_quota_video_owner ON gateway_quota_video_jobs(key_id,team_id,created_at DESC,id)`,
		`CREATE UNIQUE INDEX gateway_quota_video_provider ON gateway_quota_video_jobs(connection,provider_job_id) WHERE provider_job_id<>''`,
		`INSERT INTO gateway_schema_migrations(version)VALUES(33)`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
