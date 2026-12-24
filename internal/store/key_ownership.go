package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

const keyOwnershipColumns = `own.organization_id,own.organization_name,own.team_name,own.project_ref,own.project_name,own.owner_name,own.created_by_name`

func keyOwnershipTargets(k *ManagedKey) []any {
	return []any{&k.OrganizationID, &k.OrganizationName, &k.TeamName, &k.ProjectID, &k.ProjectName, &k.OwnerName, &k.CreatedByName}
}

func checkKeyProject(ctx context.Context, tx rowQuerier, team, project string) error {
	if project == "" {
		return nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM gateway_projects
		WHERE id=$1 AND team_id=$2 AND NOT disabled FOR SHARE`, project, team).Scan(&id)
	if err == pgx.ErrNoRows {
		return ErrQuotaGovernanceInvalid
	}
	return err
}

type EditKeyOwnershipInput struct {
	ProjectID    *string           `json:"project_id"`
	Reason       *string           `json:"reason"`
	Owner        *config.KeyOwner  `json:"owner"`
	OwnerPresent bool              `json:"-"`
	Tags         map[string]string `json:"tags"`
	UpdatedAt    *time.Time        `json:"updated_at"`
}

func (s *Store) EditKeyOwnership(ctx context.Context, keyID string, in EditKeyOwnershipInput, requestID string) (ManagedKey, error) {
	var k ManagedKey
	if (in.Reason != nil && !config.ValidKeyReason(*in.Reason)) || config.ValidateKeyTags(in.Tags) != nil {
		return k, ErrKeyPolicy
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return k, err
	}
	defer tx.Rollback(ctx)
	if err = keySecurityAdmin(ctx, tx); err != nil {
		return k, err
	}
	if err = keySecurityControl(ctx, tx); err != nil {
		return k, err
	}
	var team, organization string
	err = tx.QueryRow(ctx, `SELECT k.team_id,t.organization_id FROM gateway_managed_keys k
		JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND t.deleted_at IS NULL
		AND ($2='' OR t.organization_id=$2) FOR UPDATE OF t`, keyID, organizationScope(ctx)).Scan(&team, &organization)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	}
	if err != nil {
		return k, err
	}
	current, err := scanManagedKey(tx.QueryRow(ctx, `SELECT `+managedKeyColumns+` FROM gateway_managed_keys
		WHERE id=$1 AND team_id=$2 AND deleted_at IS NULL FOR UPDATE`, keyID, team), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrIdentityNotFound
	}
	if err != nil {
		return k, err
	}
	if (current.UpdatedAt == nil) != (in.UpdatedAt == nil) ||
		(current.UpdatedAt != nil && !current.UpdatedAt.Equal(*in.UpdatedAt)) {
		return k, ErrConflict
	}
	project, reason := current.ProjectID, current.Reason
	if in.ProjectID != nil {
		project = *in.ProjectID
	}
	if in.Reason != nil {
		reason = *in.Reason
	}
	if !in.OwnerPresent {
		in.Owner = current.Owner
	}
	if current.ProjectID != project {
		if err = checkKeyProject(ctx, tx, team, project); err != nil {
			return k, err
		}
	}
	ownerChanged := (current.Owner == nil) != (in.Owner == nil) ||
		(current.Owner != nil && in.Owner != nil && *current.Owner != *in.Owner)
	if ownerChanged {
		if err = keySecurityAction(ctx, tx, team, "identity_ownership"); err != nil {
			return k, err
		}
		if err = validateOwnerTx(ctx, tx, team, in.Owner); err != nil {
			return k, err
		}
	}
	if in.Tags == nil {
		in.Tags = current.Tags
	} else if !maps.Equal(in.Tags, current.Tags) {
		if err = keySecurityAction(ctx, tx, team, "key_metadata_tags"); err != nil {
			return k, err
		}
	}
	if err = enforceKeyPolicy(ctx, in.Owner, in.Tags, false, false); err != nil {
		return k, err
	}
	kind, owner := "", ""
	if in.Owner != nil {
		kind, owner = in.Owner.Kind, in.Owner.ID
	}
	if current.ProjectID == project && reason == current.Reason && maps.Equal(in.Tags, current.Tags) && !ownerChanged {
		current.OrganizationID, current.ProjectID = organization, project
		return current, tx.Commit(ctx)
	}
	k, err = scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys
		SET project_id=NULLIF($2,''),reason=$3,owner_kind=NULLIF($4,''),owner_id=NULLIF($5,''),tags=$6,
		owner_version=owner_version+CASE WHEN (owner_kind,owner_id) IS DISTINCT FROM (NULLIF($4,''),NULLIF($5,'')) THEN 1 ELSE 0 END,
		tags_version=tags_version+CASE WHEN tags IS DISTINCT FROM $6 THEN 1 ELSE 0 END,updated_at=clock_timestamp()
		WHERE id=$1 AND team_id=$7 RETURNING `+managedKeyColumns, keyID, project, reason, kind, owner, in.Tags, team), false)
	if err != nil {
		return k, err
	}
	k.OrganizationID, k.ProjectID = organization, project
	_, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,organization_id)
		VALUES('key.ownership',$1,$2,$3,NULLIF($4,''))`, keyID, auditActor(ctx), requestID, organization)
	if err != nil {
		return k, err
	}
	return k, tx.Commit(ctx)
}

func (s *Store) verifyDeclaredKeyProjects(ctx context.Context, q rowQuerier, keys []config.Key) error {
	for _, key := range keys {
		if key.ProjectID == "" {
			continue
		}
		var id string
		err := q.QueryRow(ctx, `SELECT id FROM gateway_projects WHERE team_id=$1 AND id=$2`,
			key.Team, key.ProjectID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("declared key %q needs project %q in team %q", key.ID, key.ProjectID, key.Team)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// DeclaredKeyOwnership resolves YAML key references within the same live team
// and organization boundary as the managed key inventory.
func (s *Store) DeclaredKeyOwnership(ctx context.Context, keys []ManagedKey, teams []string) ([]ManagedKey, error) {
	if len(keys) == 0 {
		return keys, nil
	}
	type reference struct {
		ID, Team, Project, Kind, Owner string
	}
	refs := make([]reference, 0, len(keys))
	byID := make(map[string]ManagedKey, len(keys))
	for _, k := range keys {
		ref := reference{ID: k.ID, Team: k.Team, Project: k.ProjectID}
		if k.Owner != nil {
			ref.Kind, ref.Owner = k.Owner.Kind, k.Owner.ID
		}
		refs = append(refs, ref)
		byID[k.ID] = k
	}
	rows, err := s.pool.Query(ctx, `SELECT d."ID",coalesce(t.organization_id,''),coalesce(o.name,''),
		coalesce(t.name,''),coalesce(p.name,''),coalesce(u.name,w.name,'')
		FROM jsonb_to_recordset($1::jsonb) AS d("ID" text,"Team" text,"Project" text,"Kind" text,"Owner" text)
		LEFT JOIN gateway_teams t ON t.id=d."Team" AND t.deleted_at IS NULL
		LEFT JOIN gateway_organizations o ON o.id=t.organization_id
		LEFT JOIN gateway_projects p ON p.team_id=t.id AND p.id=d."Project"
		LEFT JOIN gateway_console_users u ON d."Kind"='user' AND u.id=d."Owner"
			AND (u.organization_id IS NULL OR u.organization_id=t.organization_id)
		LEFT JOIN gateway_workloads w ON d."Kind"='workload' AND w.id=d."Owner" AND w.team_id=t.id
		WHERE ($2::text[] IS NULL OR t.id=ANY($2)) AND ($3='' OR t.organization_id=$3)
		AND (t.id IS NOT NULL OR d."Team"='')
		ORDER BY d."ID"`, refs, teams, organizationScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ManagedKey, 0, len(keys))
	for rows.Next() {
		var id, org, orgName, teamName, projectName, ownerName string
		if err = rows.Scan(&id, &org, &orgName, &teamName, &projectName, &ownerName); err != nil {
			return nil, err
		}
		k := byID[id]
		k.OrganizationID, k.OrganizationName, k.TeamName = org, orgName, teamName
		k.ProjectName, k.OwnerName, k.CreatedByName = projectName, ownerName, "YAML"
		items = append(items, k)
	}
	return items, rows.Err()
}
