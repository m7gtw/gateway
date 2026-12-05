package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Organization model aliases (organization_model_aliases): a client
// name owned by one organization for an existing canonical gateway model.
// Only keys of that organization's teams resolve it, before the
// gateway-wide aliases; it introduces no target, credential or access of
// its own. Its organization admin and the global administrator manage the
// console rows; aliases declared in YAML under organizations[].model_aliases
// are read-only rows, applied at boot.

// ErrOrganizationAliasLimit refuses a 201st alias in one organization.
var ErrOrganizationAliasLimit = errors.New("organization alias limit reached")

// MaxOrganizationModelAliases bounds the aliases of one organization, so the
// request path reads a small, fixed-size set with the model ceiling.
const MaxOrganizationModelAliases = 200

type OrganizationModelAlias struct {
	OrganizationID string    `json:"organization_id"`
	ID             string    `json:"id"`
	AliasOf        string    `json:"alias_of"`
	Disabled       bool      `json:"disabled"`
	Source         string    `json:"source"`
	Version        int64     `json:"version"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func migrateOrganizationModelAliases(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=178)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_organization_model_aliases (
 organization_id TEXT NOT NULL REFERENCES gateway_organizations(id),
 alias TEXT NOT NULL CHECK (char_length(alias) BETWEEN 1 AND 128),
 alias_of TEXT NOT NULL CHECK (char_length(alias_of) BETWEEN 1 AND 200),
 disabled BOOLEAN NOT NULL DEFAULT false,
 source TEXT NOT NULL DEFAULT 'console' CHECK (source IN ('console','yaml')),
 version BIGINT NOT NULL DEFAULT 1,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY (organization_id, alias));
INSERT INTO gateway_schema_migrations(version) VALUES(178)`)
	return e
}

const organizationAliasColumns = `organization_id,alias,alias_of,disabled,source,version,updated_at`

func scanOrganizationAliases(rows pgx.Rows) ([]OrganizationModelAlias, error) {
	defer rows.Close()
	out := []OrganizationModelAlias{}
	for rows.Next() {
		var a OrganizationModelAlias
		if err := rows.Scan(&a.OrganizationID, &a.ID, &a.AliasOf, &a.Disabled, &a.Source, &a.Version, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListOrganizationModelAliases lists one organization's aliases, or every
// active organization's with an empty org (the global administrator). An
// organization admin reads only its own.
func (s *Store) ListOrganizationModelAliases(ctx context.Context, org string) ([]OrganizationModelAlias, error) {
	if scope := organizationScope(ctx); scope != "" && org != scope {
		return nil, ErrOrganizationScope
	}
	rows, err := s.pool.Query(ctx, `SELECT `+organizationAliasColumns+` FROM gateway_organization_model_aliases a
 WHERE ($1='' OR a.organization_id=$1) AND EXISTS(SELECT 1 FROM gateway_organizations o WHERE o.id=a.organization_id AND o.deleted_at IS NULL)
 ORDER BY organization_id,alias`, org)
	if err != nil {
		return nil, err
	}
	return scanOrganizationAliases(rows)
}

// organizationAliasWriteTx opens an alias write: the actor (an organization
// admin of org, when scoped) and an active organization, locked.
func (s *Store) organizationAliasWriteTx(ctx context.Context, org string) (pgx.Tx, error) {
	if scope := organizationScope(ctx); scope != "" && org != scope {
		return nil, ErrOrganizationScope
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if scope := organizationScope(ctx); scope != "" {
		if err = organizationAdminActorTx(ctx, tx, scope); err != nil {
			tx.Rollback(ctx)
			return nil, err
		}
	}
	var active bool
	// FOR UPDATE serializes the writes of one organization, so the alias
	// limit cannot be overrun by concurrent creates.
	if err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_organizations WHERE id=$1 FOR UPDATE`, org).Scan(&active); errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		tx.Rollback(ctx)
		return nil, ErrIdentityNotFound
	} else if err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// PutOrganizationModelAlias creates (expected nil) or replaces (expected
// the stored version) a console alias of a.OrganizationID. The caller has
// validated the name and the target against the published configuration.
func (s *Store) PutOrganizationModelAlias(ctx context.Context, a OrganizationModelAlias, expected *int64, requestID string) (OrganizationModelAlias, error) {
	tx, err := s.organizationAliasWriteTx(ctx, a.OrganizationID)
	if err != nil {
		return a, err
	}
	defer tx.Rollback(ctx)
	var source string
	var version int64
	err = tx.QueryRow(ctx, `SELECT source,version FROM gateway_organization_model_aliases WHERE organization_id=$1 AND alias=$2 FOR UPDATE`, a.OrganizationID, a.ID).Scan(&source, &version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if expected != nil {
			return a, ErrConflict
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_organization_model_aliases WHERE organization_id=$1`, a.OrganizationID).Scan(&count); err != nil {
			return a, err
		}
		if count >= MaxOrganizationModelAliases {
			return a, ErrOrganizationAliasLimit
		}
		err = tx.QueryRow(ctx, `INSERT INTO gateway_organization_model_aliases(organization_id,alias,alias_of,disabled) VALUES($1,$2,$3,$4) RETURNING `+organizationAliasColumns, a.OrganizationID, a.ID, a.AliasOf, a.Disabled).Scan(&a.OrganizationID, &a.ID, &a.AliasOf, &a.Disabled, &a.Source, &a.Version, &a.UpdatedAt)
	case err != nil:
		return a, err
	case source == "yaml":
		return a, ErrIdentityDeclared
	case expected == nil || *expected != version:
		return a, ErrConflict
	default:
		err = tx.QueryRow(ctx, `UPDATE gateway_organization_model_aliases SET alias_of=$3,disabled=$4,version=version+1,updated_at=now() WHERE organization_id=$1 AND alias=$2 RETURNING `+organizationAliasColumns, a.OrganizationID, a.ID, a.AliasOf, a.Disabled).Scan(&a.OrganizationID, &a.ID, &a.AliasOf, &a.Disabled, &a.Source, &a.Version, &a.UpdatedAt)
	}
	if err != nil {
		return a, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id) VALUES('organization.model_alias.upsert',$1,$2,$3,$4,$5)`, a.OrganizationID+"/"+a.ID, auditActor(ctx), requestID, a.Version, a.OrganizationID); err != nil {
		return a, err
	}
	return a, tx.Commit(ctx)
}

// DeleteOrganizationModelAlias removes a console alias at its version.
func (s *Store) DeleteOrganizationModelAlias(ctx context.Context, org, alias string, expected int64, requestID string) error {
	tx, err := s.organizationAliasWriteTx(ctx, org)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var source string
	var version int64
	err = tx.QueryRow(ctx, `SELECT source,version FROM gateway_organization_model_aliases WHERE organization_id=$1 AND alias=$2 FOR UPDATE`, org, alias).Scan(&source, &version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrIdentityNotFound
	case err != nil:
		return err
	case source == "yaml":
		return ErrIdentityDeclared
	case version != expected:
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_organization_model_aliases WHERE organization_id=$1 AND alias=$2`, org, alias); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id) VALUES('organization.model_alias.delete',$1,$2,$3,$4,$5)`, org+"/"+alias, auditActor(ctx), requestID, version, org); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TeamOrganizationCeilingAliases is TeamOrganizationCeiling plus the enabled
// model aliases of that organization, from the same snapshot: the request
// path reads them on every request, so a write on any replica applies to
// the next request everywhere, with no cache to invalidate.
func (s *Store) TeamOrganizationCeilingAliases(ctx context.Context, teamID string) (string, []string, bool, []config.OrganizationModelAlias, error) {
	var knownTeam, activeOrganization, restricted bool
	var models []string
	var organization string
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT t.id IS NOT NULL,o.id IS NOT NULL,o.allowed_models IS NOT NULL,COALESCE(o.allowed_models,ARRAY[]::text[]),COALESCE(o.id,''),
 COALESCE((SELECT json_agg(json_build_object('id',a.alias,'alias_of',a.alias_of) ORDER BY a.alias) FROM gateway_organization_model_aliases a WHERE a.organization_id=o.id AND NOT a.disabled),'[]'::json)
 FROM (VALUES($1::text)) requested(id) LEFT JOIN gateway_teams t ON t.id=requested.id LEFT JOIN gateway_organizations o ON o.id=COALESCE(t.organization_id,'org_default') AND o.deleted_at IS NULL`, teamID).Scan(&knownTeam, &activeOrganization, &restricted, &models, &organization, &raw)
	if err != nil {
		return "", nil, false, nil, err
	}
	if !activeOrganization {
		if knownTeam {
			return "", nil, false, nil, ErrIdentityNotFound
		}
		return "", nil, false, nil, nil
	}
	var aliases []config.OrganizationModelAlias
	if err = json.Unmarshal(raw, &aliases); err != nil {
		return "", nil, false, nil, err
	}
	return organization, models, restricted, aliases, nil
}

// ensureDeclaredOrganizationAliases applies one YAML organization's
// model_aliases at boot: declared rows become read-only YAML rows (a console
// row of the same name is replaced) and YAML rows no longer declared go.
func ensureDeclaredOrganizationAliases(ctx context.Context, tx pgx.Tx, o config.Organization) error {
	names := []string{}
	for _, a := range o.ModelAliases {
		names = append(names, a.ID)
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_organization_model_aliases(organization_id,alias,alias_of,disabled,source) VALUES($1,$2,$3,$4,'yaml')
 ON CONFLICT(organization_id,alias) DO UPDATE SET alias_of=EXCLUDED.alias_of,disabled=EXCLUDED.disabled,source='yaml',version=gateway_organization_model_aliases.version+1,updated_at=now()
 WHERE gateway_organization_model_aliases.alias_of IS DISTINCT FROM EXCLUDED.alias_of OR gateway_organization_model_aliases.disabled IS DISTINCT FROM EXCLUDED.disabled OR gateway_organization_model_aliases.source<>'yaml'`, o.ID, a.ID, a.AliasOf, a.Disabled); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM gateway_organization_model_aliases WHERE organization_id=$1 AND source='yaml' AND NOT (alias=ANY($2))`, o.ID, names)
	return err
}
