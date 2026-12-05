package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

func migrateUsageTags(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=28)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, statement := range []string{
		`ALTER TABLE gateway_usage_events ADD COLUMN tags JSONB NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(tags)='object' AND octet_length(tags::text)<=4096)`,
		`ALTER TABLE gateway_durable_usage ADD COLUMN tags JSONB NOT NULL DEFAULT '{}'::jsonb CHECK(jsonb_typeof(tags)='object' AND octet_length(tags::text)<=4096)`,
		`CREATE INDEX gateway_usage_tags_idx ON gateway_usage_events USING gin(tags jsonb_path_ops)`,
		`CREATE INDEX gateway_durable_tags_idx ON gateway_durable_usage USING gin(tags jsonb_path_ops)`,
		`CREATE TABLE gateway_usage_tag_policy (id INTEGER PRIMARY KEY CHECK(id=1),version BIGINT NOT NULL,is_override BOOLEAN NOT NULL,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=32768))`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(28)`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
func usageTagPolicyOverride(ctx context.Context, tx pgx.Tx) (*config.UsageTagPolicy, error) {
	var override bool
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT is_override,body FROM gateway_usage_tag_policy WHERE id=1`).Scan(&override, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !override {
		return nil, nil
	}
	var policy config.UsageTagPolicy
	if err = json.Unmarshal(raw, &policy); err != nil {
		return nil, err
	}
	if err = config.ValidateUsageTagPolicy(policy); err != nil {
		return nil, err
	}
	return &policy, nil
}
func (s *Store) SetUsageTagPolicy(ctx context.Context, policy config.UsageTagPolicy, override bool, expected int64, requestID string) (int64, error) {
	if err := config.ValidateUsageTagPolicy(policy); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(config.CloneUsageTagPolicy(policy))
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// Revalidate named global administrators under lock, before the shared control
	// version lock. Client-supplied tags never influence this authorization.
	actor := auditActor(ctx)
	if actor != "bootstrap_admin" {
		var role string
		err = tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, actor).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && role != "admin" {
			return 0, ErrTeamForbidden
		}
		if err != nil {
			return 0, err
		}
	}
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return 0, ErrConflict
	}
	version++
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_tag_policy(id,version,is_override,body) VALUES(1,$1,$2,$3) ON CONFLICT(id) DO UPDATE SET version=EXCLUDED.version,is_override=EXCLUDED.is_override,body=EXCLUDED.body`, version, override, raw); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	action := "usage_tags.replace"
	if !override {
		action = "usage_tags.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'usage_tags',$2,$3,$4)`, action, actor, requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
func usageTagsJSON(tags map[string]string) (string, error) { return usagerepo.TagsJSON(tags) }
func usageTagsEqual(a, b map[string]string) bool           { return usagerepo.TagsEqual(a, b) }

// tagSourcesJSON is the stored provenance map, or SQL NULL when none was
// recorded (usage_tag_provenance).
func tagSourcesJSON(sources map[string]string) *string {
	if len(sources) == 0 {
		return nil
	}
	raw, err := json.Marshal(sources)
	if err != nil {
		return nil
	}
	text := string(raw)
	return &text
}

// migrateUsageTagSources adds the per-tag provenance of a usage
// event; nullable, filled only by new events with usage_tag_provenance on.
func migrateUsageTagSources(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=170)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN tag_sources JSONB CHECK(tag_sources IS NULL OR (jsonb_typeof(tag_sources)='object' AND octet_length(tag_sources::text)<=2048));
INSERT INTO gateway_schema_migrations(version) VALUES(170)`)
	return err
}
