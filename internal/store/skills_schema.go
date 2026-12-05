package store

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func migrateSkills(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=34)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	for _, q := range []string{
		`CREATE TABLE gateway_skill_states(id TEXT PRIMARY KEY,team TEXT NOT NULL REFERENCES gateway_teams(id),version BIGINT NOT NULL CHECK(version>0),current_revision INTEGER NOT NULL CHECK(current_revision BETWEEN 1 AND 100),published_revision INTEGER,revision_count INTEGER NOT NULL CHECK(revision_count BETWEEN 1 AND 100),source TEXT NOT NULL CHECK(source IN('yaml','console')),disabled BOOLEAN NOT NULL,deleted BOOLEAN NOT NULL DEFAULT false,base_fingerprint TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp())`,
		`CREATE TABLE gateway_skill_revisions(skill_id TEXT NOT NULL REFERENCES gateway_skill_states(id),revision INTEGER NOT NULL CHECK(revision BETWEEN 1 AND 100),name TEXT NOT NULL,description TEXT NOT NULL,content_hash TEXT NOT NULL CHECK(content_hash ~ '^[a-f0-9]{64}$'),files_sha256 TEXT NOT NULL CHECK(files_sha256 ~ '^[a-f0-9]{64}$'),source TEXT NOT NULL CHECK(source IN('yaml','console')),body TEXT NOT NULL CHECK(octet_length(body)<=524288 AND jsonb_typeof(body::jsonb)='object'),created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),actor TEXT NOT NULL,request_id TEXT NOT NULL,PRIMARY KEY(skill_id,revision))`,
		`CREATE TABLE gateway_skill_grants(skill_id TEXT NOT NULL,revision INTEGER NOT NULL,team_id TEXT NOT NULL REFERENCES gateway_teams(id),PRIMARY KEY(skill_id,revision,team_id),FOREIGN KEY(skill_id,revision) REFERENCES gateway_skill_revisions(skill_id,revision))`,
		`ALTER TABLE gateway_skill_states ADD CONSTRAINT gateway_skill_current_fk FOREIGN KEY(id,current_revision) REFERENCES gateway_skill_revisions(skill_id,revision) DEFERRABLE INITIALLY DEFERRED`,
		`ALTER TABLE gateway_skill_states ADD CONSTRAINT gateway_skill_published_fk FOREIGN KEY(id,published_revision) REFERENCES gateway_skill_revisions(skill_id,revision) DEFERRABLE INITIALLY DEFERRED`,
		`CREATE INDEX gateway_skill_grant_team_idx ON gateway_skill_grants(team_id,skill_id,revision)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(34)`,
	} {
		if _, e := tx.Exec(ctx, q); e != nil {
			return e
		}
	}
	return nil
}
