package store

import (
	"context"
	"github.com/jackc/pgx/v5"
	"strings"
)

// Base migrations1–17 retain the accepted SQL and per-version guards verbatim.

func migrateBase1(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=1)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		statements := strings.Split(`
CREATE TABLE IF NOT EXISTS gateway_usage_events (
 id BIGSERIAL PRIMARY KEY,
 occurred_at TIMESTAMPTZ NOT NULL,
 request_id TEXT NOT NULL,
 trace_id TEXT NOT NULL,
 principal TEXT NOT NULL,
 key_id TEXT NOT NULL,
 operation TEXT NOT NULL,
 model TEXT NOT NULL,
 provider TEXT NOT NULL,
 status INTEGER NOT NULL,
 duration_ms BIGINT NOT NULL,
 input_tokens BIGINT,
 output_tokens BIGINT
);
CREATE INDEX IF NOT EXISTS gateway_usage_time_idx ON gateway_usage_events (occurred_at DESC);
CREATE INDEX IF NOT EXISTS gateway_usage_principal_time_idx ON gateway_usage_events (principal, occurred_at DESC);
CREATE INDEX IF NOT EXISTS gateway_usage_model_time_idx ON gateway_usage_events (model, occurred_at DESC);
CREATE TABLE IF NOT EXISTS gateway_control_state (id SMALLINT PRIMARY KEY CHECK (id = 1), version BIGINT NOT NULL);
INSERT INTO gateway_control_state (id, version) VALUES (1, 0) ON CONFLICT (id) DO NOTHING;
CREATE TABLE IF NOT EXISTS gateway_model_overrides (id TEXT PRIMARY KEY, body JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now());`, ";")
		for _, statement := range statements {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations (version) VALUES (1)`); err != nil {
			return err
		}
	}

	return nil
}

func migrateBase2(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=2)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := tx.Exec(ctx, `CREATE INDEX IF NOT EXISTS gateway_usage_request_idx ON gateway_usage_events (request_id, occurred_at DESC)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations (version) VALUES (2)`); err != nil {
			return err
		}
	}

	return nil
}

func migrateBase3(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=3)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS team TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS gateway_usage_team_time_idx ON gateway_usage_events (team, occurred_at DESC)`,
			`CREATE INDEX IF NOT EXISTS gateway_usage_trace_idx ON gateway_usage_events (trace_id, occurred_at DESC)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (3)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase4(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=4)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_teams (id TEXT PRIMARY KEY, name TEXT NOT NULL, source TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`CREATE TABLE gateway_managed_keys (id TEXT PRIMARY KEY, alias TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('virtual','service_account')), principal TEXT NOT NULL, team_id TEXT NOT NULL REFERENCES gateway_teams(id), secret_sha256 BYTEA NOT NULL UNIQUE, allowed_models TEXT[] NOT NULL, scopes TEXT[] NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), expires_at TIMESTAMPTZ, revoked_at TIMESTAMPTZ)`,
			`CREATE INDEX gateway_managed_keys_team_idx ON gateway_managed_keys (team_id, created_at DESC)`,
			`CREATE TABLE gateway_identity_audit (id BIGSERIAL PRIMARY KEY, occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(), action TEXT NOT NULL, target_id TEXT NOT NULL, actor TEXT NOT NULL, request_id TEXT NOT NULL)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (4)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase5(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=5)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_teams ALTER COLUMN id SET DEFAULT ('team_' || replace(gen_random_uuid()::text, '-', ''))`,
			`ALTER TABLE gateway_teams ADD COLUMN deleted_at TIMESTAMPTZ`,
			`ALTER TABLE gateway_managed_keys ADD COLUMN deleted_at TIMESTAMPTZ`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (5)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase6(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=6)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_provider_overrides (id TEXT PRIMARY KEY, body JSONB NOT NULL, secret BYTEA, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`CREATE TABLE gateway_control_audit (id BIGSERIAL PRIMARY KEY, occurred_at TIMESTAMPTZ NOT NULL DEFAULT now(), action TEXT NOT NULL, target_id TEXT NOT NULL, actor TEXT NOT NULL, request_id TEXT NOT NULL, version BIGINT NOT NULL)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (6)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase7(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=7)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_mcp_overrides (id TEXT PRIMARY KEY, body JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (7)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase8(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=8)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_feature_overrides (id TEXT PRIMARY KEY, enabled BOOLEAN NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (8)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase9(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=9)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_rate_policy_overrides (id TEXT PRIMARY KEY, body JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`CREATE TABLE gateway_rpm_counters (policy_id TEXT NOT NULL, window_start TIMESTAMPTZ NOT NULL, used INTEGER NOT NULL, PRIMARY KEY (policy_id,window_start))`,
			`CREATE INDEX gateway_rpm_counters_window_idx ON gateway_rpm_counters (window_start)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (9)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase10(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=10)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_console_users (id TEXT PRIMARY KEY DEFAULT ('usr_' || replace(gen_random_uuid()::text, '-', '')), name TEXT NOT NULL, role TEXT NOT NULL CHECK (role IN ('admin','viewer')), token_sha256 BYTEA NOT NULL UNIQUE, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), disabled_at TIMESTAMPTZ)`,
			`CREATE INDEX gateway_console_users_active_idx ON gateway_console_users (created_at DESC) WHERE disabled_at IS NULL`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (10)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase11(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=11)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_console_users DROP CONSTRAINT gateway_console_users_role_check`,
			`ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_role_check CHECK (role IN ('admin','viewer','team_viewer'))`,
			`CREATE TABLE gateway_console_user_teams (user_id TEXT NOT NULL REFERENCES gateway_console_users(id), team_id TEXT NOT NULL REFERENCES gateway_teams(id), PRIMARY KEY (user_id,team_id))`,
			`CREATE INDEX gateway_console_user_teams_team_idx ON gateway_console_user_teams (team_id,user_id)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (11)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase12(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=12)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_console_users ADD COLUMN version BIGINT NOT NULL DEFAULT 0`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (12)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase13(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=13)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_teams ADD COLUMN version BIGINT NOT NULL DEFAULT 0`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (13)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase14(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=14)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_console_users DROP CONSTRAINT gateway_console_users_role_check`,
			`ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_role_check CHECK (role IN ('admin','viewer','team_viewer','team_admin'))`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (14)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase15(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=15)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE TABLE gateway_team_policy_overrides (team_id TEXT PRIMARY KEY REFERENCES gateway_teams(id), allowed_models TEXT[] NOT NULL, scopes TEXT[] NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT now())`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (15)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase16(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=16)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`CREATE INDEX gateway_identity_audit_time_idx ON gateway_identity_audit (occurred_at DESC,id DESC)`,
			`CREATE INDEX gateway_control_audit_time_idx ON gateway_control_audit (occurred_at DESC,id DESC)`,
			`CREATE INDEX gateway_identity_audit_request_idx ON gateway_identity_audit (request_id,occurred_at DESC)`,
			`CREATE INDEX gateway_control_audit_request_idx ON gateway_control_audit (request_id,occurred_at DESC)`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (16)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}

func migrateBase17(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_schema_migrations WHERE version=17)`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		for _, statement := range []string{
			`ALTER TABLE gateway_console_users DROP CONSTRAINT gateway_console_users_role_check`,
			`ALTER TABLE gateway_console_users ADD CONSTRAINT gateway_console_users_role_check CHECK (role IN ('admin','viewer','team_viewer','team_admin','operator','user'))`,
			`INSERT INTO gateway_schema_migrations (version) VALUES (17)`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
	}

	return nil
}
