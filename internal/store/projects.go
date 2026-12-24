package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

type Project struct {
	config.Project
	OrganizationID string `json:"organization_id"`
	Source         string `json:"source"`
	Version        int64  `json:"version"`
}

func (s *Store) KeyProjects(ctx context.Context, teams []string) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT p.id,p.team_id,p.name,p.disabled,p.source,p.version,t.organization_id
		FROM gateway_projects p JOIN gateway_teams t ON t.id=p.team_id
		WHERE t.deleted_at IS NULL AND ($1::text[] IS NULL OR p.team_id=ANY($1))
		AND ($2='' OR t.organization_id=$2) ORDER BY p.name,p.team_id,p.id`, teams, organizationScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Project{}
	for rows.Next() {
		var p Project
		if err = rows.Scan(&p.ID, &p.TeamID, &p.Name, &p.Disabled, &p.Source, &p.Version, &p.OrganizationID); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func lockProjectCatalog(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`)
	return err
}

func projectCapacity(ctx context.Context, tx pgx.Tx) error {
	var count int
	// The gateway cap is checked under the catalog lock for both sources.
	err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_projects WHERE NOT disabled`).Scan(&count)
	if err == nil && count > config.MaxProjects {
		return ErrQuotaGovernanceInvalid
	}
	return err
}

func (s *Store) WriteProject(ctx context.Context, p Project, requestID string) (Project, error) {
	if !config.ValidProject(p.Project) || p.Version < 0 {
		return p, ErrQuotaGovernanceInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer tx.Rollback(ctx)
	if err = keySecurityAdmin(ctx, tx); err != nil {
		return p, err
	}
	if err = lockProjectCatalog(ctx, tx); err != nil {
		return p, err
	}
	err = tx.QueryRow(ctx, `SELECT organization_id FROM gateway_teams WHERE id=$1
		AND deleted_at IS NULL AND disabled_at IS NULL AND ($2='' OR organization_id=$2) FOR SHARE`,
		p.TeamID, organizationScope(ctx)).Scan(&p.OrganizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrIdentityNotFound
	}
	if err != nil {
		return p, err
	}

	var old Project
	err = tx.QueryRow(ctx, `SELECT name,disabled,source,version FROM gateway_projects
		WHERE team_id=$1 AND id=$2 FOR UPDATE`, p.TeamID, p.ID).Scan(&old.Name, &old.Disabled, &old.Source, &old.Version)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && p.Version == 0:
		err = tx.QueryRow(ctx, `INSERT INTO gateway_projects(team_id,id,name,disabled)
			VALUES($1,$2,$3,$4) RETURNING source,version`, p.TeamID, p.ID, p.Name, p.Disabled).Scan(&p.Source, &p.Version)
	case errors.Is(err, pgx.ErrNoRows):
		return p, ErrIdentityNotFound
	case err != nil:
		return p, err
	case old.Source != "console":
		return p, ErrIdentityDeclared
	case old.Version != p.Version:
		return p, ErrConflict
	case old.Name == p.Name && old.Disabled == p.Disabled:
		p.Source = old.Source
		return p, tx.Commit(ctx)
	default:
		err = tx.QueryRow(ctx, `UPDATE gateway_projects SET name=$3,disabled=$4,version=version+1
			WHERE team_id=$1 AND id=$2 RETURNING source,version`, p.TeamID, p.ID, p.Name, p.Disabled).Scan(&p.Source, &p.Version)
	}
	if err != nil {
		return p, err
	}
	if !p.Disabled && (old.Version == 0 || old.Disabled) {
		if err = projectCapacity(ctx, tx); err != nil {
			return p, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id)
		VALUES('project.write',$1,$2,$3,$4,$5)`, config.ProjectSubjectID(p.TeamID, p.ID), auditActor(ctx), requestID, p.Version, p.OrganizationID)
	if err != nil {
		return p, err
	}
	return p, tx.Commit(ctx)
}

func (s *Store) EnsureDeclaredProjects(ctx context.Context, projects []config.Project, keys []config.Key, policies []config.QuotaPolicy) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockProjectCatalog(ctx, tx); err != nil {
		return err
	}
	teams, ids := make([]string, 0, len(projects)), make([]string, 0, len(projects))
	for _, p := range projects {
		teams, ids = append(teams, p.TeamID), append(ids, p.ID)
		var active bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL)`, p.TeamID).Scan(&active); err != nil {
			return err
		}
		id := config.ProjectSubjectID(p.TeamID, p.ID)
		if !active {
			return fmt.Errorf("project %q requires an existing team", id)
		}
		var source string
		err = tx.QueryRow(ctx, `SELECT source FROM gateway_projects WHERE team_id=$1 AND id=$2 FOR UPDATE`, p.TeamID, p.ID).Scan(&source)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			_, err = tx.Exec(ctx, `INSERT INTO gateway_projects(team_id,id,name,disabled,source)
				VALUES($1,$2,$3,$4,'yaml')`, p.TeamID, p.ID, p.Name, p.Disabled)
		case err != nil:
			return err
		case source != "yaml":
			return fmt.Errorf("project %q already exists in the console", id)
		default:
			_, err = tx.Exec(ctx, `UPDATE gateway_projects SET name=$3,disabled=$4,version=version+1
				WHERE team_id=$1 AND id=$2 AND (name,disabled) IS DISTINCT FROM ($3,$4)`, p.TeamID, p.ID, p.Name, p.Disabled)
		}
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_projects p SET disabled=true,version=version+1
		WHERE p.source='yaml' AND NOT p.disabled AND NOT EXISTS (
			SELECT 1 FROM unnest($1::text[],$2::text[]) AS d(team_id,id)
			WHERE d.team_id=p.team_id AND d.id=p.id
		)`, teams, ids); err != nil {
		return err
	}
	if err = projectCapacity(ctx, tx); err != nil {
		return err
	}
	if err = s.verifyDeclaredKeyProjects(ctx, tx, keys); err != nil {
		return err
	}
	for _, policy := range config.ExpandQuotaSubjects(policies) {
		if policy.Disabled {
			continue
		}
		var exists bool
		switch policy.Subject {
		case "project":
			team, project, _ := config.SplitProject(policy.SubjectID)
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_projects p JOIN gateway_teams t ON t.id=p.team_id
				WHERE p.team_id=$1 AND p.id=$2 AND t.deleted_at IS NULL)`, team, project).Scan(&exists)
		case "organization":
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_organizations
				WHERE id=$1 AND deleted_at IS NULL)`, policy.SubjectID).Scan(&exists)
		default:
			continue
		}
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("quota policy %q needs an existing %s %q", policy.ID, policy.Subject, policy.SubjectID)
		}
	}
	return tx.Commit(ctx)
}
