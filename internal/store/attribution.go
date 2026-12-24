package store

import (
	"context"
	"errors"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Attribution requirements: what every inference request of a key
// must declare. Keys and console teams each keep their own; the data plane
// reads both with the key and enforces their union. One migration adds both,
// with the same bounds config.ValidateAttributionRequirement applies.
func migrateAttributionRequirements(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys
 ADD COLUMN require_end_user BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN required_tags TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(required_tags) <= 8),
 ADD COLUMN require_version BIGINT NOT NULL DEFAULT 0 CHECK (require_version >= 0);
ALTER TABLE gateway_teams
 ADD COLUMN require_end_user BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN required_tags TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(required_tags) <= 8);
INSERT INTO gateway_schema_migrations(version) VALUES(113)`)
	return e
}

func requirementFromColumns(endUser bool, tags []string) config.AttributionRequirement {
	return config.AttributionRequirement{EndUser: endUser, Tags: append([]string{}, tags...)}
}

// requirementSelect reads the key's and its team's requirement in the same
// statement that authenticates the key (aliases k and t), so the team's
// requirement binds keys issued before it was set.
const requirementSelect = `k.require_end_user,k.required_tags,t.require_end_user,t.required_tags`

type requirementColumns struct {
	keyEndUser, teamEndUser bool
	keyTags, teamTags       []string
}

func (c *requirementColumns) targets() []any {
	return []any{&c.keyEndUser, &c.keyTags, &c.teamEndUser, &c.teamTags}
}

func (c *requirementColumns) apply(k *config.Key) {
	k.Require = requirementFromColumns(c.keyEndUser, c.keyTags)
	k.TeamRequire = requirementFromColumns(c.teamEndUser, c.teamTags)
}

func requiredTagsColumn(a config.AttributionRequirement) []string {
	return append([]string{}, a.Tags...)
}

// TeamRequire is the stored requirement of a team, for YAML keys, which are
// not read from storage; an unknown or deleted team requires nothing here.
func (s *Store) TeamRequire(ctx context.Context, teamID string) (config.AttributionRequirement, error) {
	var endUser bool
	var tags []string
	err := s.pool.QueryRow(ctx, `SELECT require_end_user,required_tags FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL`, teamID).Scan(&endUser, &tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return config.AttributionRequirement{}, nil
	}
	if err != nil {
		return config.AttributionRequirement{}, err
	}
	return requirementFromColumns(endUser, tags), nil
}

// SetManagedKeyRequire replaces a managed key's own requirement when
// version is its current require_version. A team administrator may change
// only keys of the teams they administer (the same check as revocation);
// another key reads as not found.
func (s *Store) SetManagedKeyRequire(ctx context.Context, keyID string, require config.AttributionRequirement, version int64, requestID, scopedUserID string) (ManagedKey, error) {
	var k ManagedKey
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return k, err
	}
	defer tx.Rollback(ctx)
	if scopedUserID != "" {
		if err := authorizeScopedKeyTarget(ctx, tx, scopedUserID, keyID, ""); err != nil {
			return k, err
		}
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT require_version FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, keyID).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	} else if err != nil {
		return k, err
	}
	if current != version {
		return k, ErrConflict
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET require_end_user=$2,required_tags=$3,require_version=require_version+1,updated_at=CASE WHEN (require_end_user,required_tags) IS DISTINCT FROM ($2,$3) THEN clock_timestamp() ELSE updated_at END WHERE id=$1 RETURNING `+managedKeyColumns, keyID, require.EndUser, requiredTagsColumn(require)), false)
	if err != nil {
		return k, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.require',$1,$2,$3)`, keyID, auditActor(ctx), requestID); err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}

// SetTeamRequire replaces a console team's requirement when version is the
// team's current version, and advances it. YAML teams take theirs from
// team_requirements in the configuration.
func (s *Store) SetTeamRequire(ctx context.Context, teamID string, require config.AttributionRequirement, version int64, requestID string) (Team, error) {
	var t Team
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `SELECT id,source,version FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, teamID).Scan(&t.ID, &t.Source, &t.Version); errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	} else if err != nil {
		return t, err
	}
	if t.Source != "console" {
		return t, ErrIdentityDeclared
	}
	if t.Version != version {
		return t, ErrConflict
	}
	var endUser bool
	var tags []string
	if err = tx.QueryRow(ctx, `UPDATE gateway_teams SET require_end_user=$2,required_tags=$3,version=version+1 WHERE id=$1 RETURNING name,version,created_at,organization_id,require_end_user,required_tags`, teamID, require.EndUser, requiredTagsColumn(require)).Scan(&t.Name, &t.Version, &t.CreatedAt, &t.OrganizationID, &endUser, &tags); err != nil {
		return t, err
	}
	t.Require = requirementFromColumns(endUser, tags)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team.require',$1,$2,$3)`, teamID, auditActor(ctx), requestID); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}
