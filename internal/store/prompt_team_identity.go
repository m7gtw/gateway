package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// migratePromptTeamIdentity (421) makes a prompt's identity its owner team
// and its ID. The ID was the primary key of gateway_prompt_states across
// the whole gateway, and a client chooses it, so a team of one
// organization could not create a prompt whose ID a team of another
// organization already held, and the refusal told it that the ID existed
// elsewhere. Revisions and labels inherited the same gateway-wide key.
//
// Revisions gain the team column, filled from their prompt; the states key
// becomes (team, id), the revisions key (team, prompt_id, revision) with
// its foreign key to (team, id), the two revision pointers of a state
// reference (team, prompt_id, revision), and a label is unique per (team,
// prompt, label). Every pair of rows the old keys let in differs under the
// new ones too, so existing rows satisfy them. The index on (team, id) is
// the new primary key and goes. Every statement can run a second time: the
// column is added and filled only where missing, and each constraint is
// dropped by name before it is added.
//
// migration-guard:data-rewrite the revisions filled are bounded by the registry, at most config.MaxPromptEntries (1000) prompts of config.MaxPromptRevisions (100) revisions each, and a second run updates no row
// migration-guard:table-scan SET NOT NULL and the new foreign keys read the prompt states and revisions, at most 1000 and 100000 rows by the same bounds
// migration-guard:index-lock the new primary keys are built over the same bounded tables and over labels, at most 20 per prompt (config.MaxPromptLabels)
func migratePromptTeamIdentity(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=421)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_prompt_revisions ADD COLUMN IF NOT EXISTS team TEXT;
UPDATE gateway_prompt_revisions v SET team=s.team FROM gateway_prompt_states s WHERE v.team IS NULL AND s.id=v.prompt_id;
ALTER TABLE gateway_prompt_revisions ALTER COLUMN team SET NOT NULL;
ALTER TABLE gateway_prompt_states DROP CONSTRAINT IF EXISTS gateway_prompt_current_revision_fk, DROP CONSTRAINT IF EXISTS gateway_prompt_published_revision_fk;
ALTER TABLE gateway_prompt_revisions DROP CONSTRAINT IF EXISTS gateway_prompt_revisions_prompt_id_fkey, DROP CONSTRAINT IF EXISTS gateway_prompt_revisions_prompt_fk, DROP CONSTRAINT IF EXISTS gateway_prompt_revisions_pkey;
ALTER TABLE gateway_prompt_states DROP CONSTRAINT IF EXISTS gateway_prompt_states_pkey;
DROP INDEX IF EXISTS gateway_prompt_team_idx;
ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_states_pkey PRIMARY KEY(team,id);
ALTER TABLE gateway_prompt_revisions ADD CONSTRAINT gateway_prompt_revisions_pkey PRIMARY KEY(team,prompt_id,revision),
 ADD CONSTRAINT gateway_prompt_revisions_prompt_fk FOREIGN KEY(team,prompt_id) REFERENCES gateway_prompt_states(team,id);
ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_current_revision_fk FOREIGN KEY(team,id,current_revision) REFERENCES gateway_prompt_revisions(team,prompt_id,revision) DEFERRABLE INITIALLY DEFERRED,
 ADD CONSTRAINT gateway_prompt_published_revision_fk FOREIGN KEY(team,id,published_revision) REFERENCES gateway_prompt_revisions(team,prompt_id,revision) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE gateway_prompt_labels DROP CONSTRAINT IF EXISTS gateway_prompt_labels_pkey;
ALTER TABLE gateway_prompt_labels ADD CONSTRAINT gateway_prompt_labels_pkey PRIMARY KEY(team_id,prompt_id,label);
INSERT INTO gateway_schema_migrations(version) VALUES(421)`)
	return e
}
