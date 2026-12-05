package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrPromptProfileDisabled = errors.New("typed prompt profile is disabled")

// PromptProfileAccess comes from the immutable request configuration. Typed
// content and its plan right are selected under the same database snapshot.
type PromptProfileAccess struct {
	Published    bool
	JSONSchema   bool
	Entitlements *config.PlanEntitlementsConfig
}

func checkPromptProfileAccess(ctx context.Context, tx pgx.Tx, p config.PromptDefinition, access PromptProfileAccess) error {
	if p.SchemaProfile != config.PromptJSONSchemaProfile {
		return nil
	}
	if !access.JSONSchema {
		return ErrPromptProfileDisabled
	}
	if access.Entitlements == nil || !access.Entitlements.FeatureCeilings {
		return nil
	}
	rows, err := queryEntitlementRights(ctx, tx, []string{p.Team}, *access.Entitlements, []string{"prompt_json_schema"})
	if err != nil {
		return err
	}
	defer rows.Close()
	granted := false
	for rows.Next() {
		var owner, right string
		if err = rows.Scan(&owner, &right); err != nil {
			return err
		}
		granted = granted || owner == p.Team && right == "prompt_json_schema"
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !granted {
		return ErrPromptEntitlement
	}
	return nil
}

var ErrPromptNotFound = errors.New("prompt not found")
var ErrPromptCapacity = errors.New("prompt registry capacity reached")
var ErrPromptBaseChanged = errors.New("prompt base fingerprint changed")
var ErrPromptDisabled = errors.New("prompt is disabled or unpublished")
var ErrPromptVariables = errors.New("prompt variables violate the declared profile")

// ErrPromptAmbiguous: a call named a prompt by its ID alone, and more than
// one team the caller may act for holds a prompt of that ID.
var ErrPromptAmbiguous = errors.New("several teams hold a prompt of this ID")

// PromptRef names one prompt: a prompt ID is its owner team's own, so two
// teams may each hold a prompt of the same ID.
type PromptRef struct {
	Team string
	ID   string
}

type PromptState struct {
	ID                string     `json:"id"`
	Team              string     `json:"team"`
	Name              string     `json:"name"`
	Description       string     `json:"description"`
	Version           int64      `json:"version"`
	CurrentRevision   int        `json:"current_revision"`
	PublishedRevision *int       `json:"published_revision"`
	RevisionCount     int        `json:"revision_count"`
	Override          bool       `json:"override"`
	Disabled          bool       `json:"disabled"`
	Deleted           bool       `json:"deleted"`
	BaseFingerprint   string     `json:"base_fingerprint"`
	UpdatedAt         *time.Time `json:"updated_at,omitempty"`
	OwnerActive       bool       `json:"owner_active"`
}
type PromptRevision struct {
	Revision        int       `json:"revision"`
	ContentHash     string    `json:"content_hash"`
	BaseFingerprint string    `json:"base_fingerprint"`
	Source          string    `json:"source"`
	CreatedAt       time.Time `json:"created_at"`
	Actor           string    `json:"actor,omitempty"`
	RequestID       string    `json:"request_id,omitempty"`
}
type PromptVersion struct {
	PromptRevision
	Prompt config.PromptDefinition `json:"prompt"`
}

// The current YAML definition and fingerprint are supplied from the immutable
// request snapshot. Payload fingerprints must match before entering storage.
// Declared lists every prompt the YAML declares, for the capacity bound.
type PromptBase struct {
	ExpectedFingerprint *string
	Definition          *config.PromptDefinition
	Fingerprint         string
	Declared            []PromptRef
}

func migratePrompts(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=27)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`CREATE TABLE gateway_prompt_states (
 id TEXT PRIMARY KEY, team TEXT NOT NULL, name TEXT NOT NULL,description TEXT NOT NULL,
 version BIGINT NOT NULL CHECK(version>0),current_revision INTEGER NOT NULL CHECK(current_revision BETWEEN 1 AND 100),published_revision INTEGER,
 revision_count INTEGER NOT NULL CHECK(revision_count BETWEEN 1 AND 100),is_override BOOLEAN NOT NULL,disabled BOOLEAN NOT NULL,deleted BOOLEAN NOT NULL DEFAULT false,
 base_fingerprint TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
 )`,
		`CREATE TABLE gateway_prompt_revisions (
 prompt_id TEXT NOT NULL REFERENCES gateway_prompt_states(id),revision INTEGER NOT NULL CHECK(revision BETWEEN 1 AND 100),
 content_hash TEXT NOT NULL CHECK(content_hash ~ '^[a-f0-9]{64}$'),base_fingerprint TEXT NOT NULL,source TEXT NOT NULL CHECK(source IN ('yaml','console')),
 body TEXT NOT NULL CHECK(octet_length(body)<=262144 AND jsonb_typeof(body::jsonb)='object'),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),actor TEXT NOT NULL,request_id TEXT NOT NULL,
 PRIMARY KEY(prompt_id,revision)
 )`,
		`ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_current_revision_fk FOREIGN KEY(id,current_revision) REFERENCES gateway_prompt_revisions(prompt_id,revision) DEFERRABLE INITIALLY DEFERRED`,
		`ALTER TABLE gateway_prompt_states ADD CONSTRAINT gateway_prompt_published_revision_fk FOREIGN KEY(id,published_revision) REFERENCES gateway_prompt_revisions(prompt_id,revision) DEFERRABLE INITIALLY DEFERRED`,
		`CREATE INDEX gateway_prompt_team_idx ON gateway_prompt_states(team,id)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(27)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func lockPromptAdmin(ctx context.Context, tx pgx.Tx, write bool) error {
	actor := auditActor(ctx)
	if actor == "bootstrap_admin" {
		return nil
	}
	lock := " FOR SHARE"
	if write {
		lock = " FOR UPDATE"
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL`+lock, actor).Scan(&role); errors.Is(err, pgx.ErrNoRows) {
		return ErrTeamForbidden
	} else if err != nil {
		return err
	}
	if role != "admin" {
		return ErrTeamForbidden
	}
	return nil
}

func lockPromptOwner(ctx context.Context, tx pgx.Tx, team string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, team).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	return err
}

const promptStateColumns = `id,team,name,description,version,current_revision,published_revision,revision_count,is_override,disabled,deleted,base_fingerprint,updated_at,EXISTS(SELECT 1 FROM gateway_teams owner WHERE owner.id=gateway_prompt_states.team AND owner.deleted_at IS NULL)`

func scanPromptState(row pgx.Row) (PromptState, error) {
	var p PromptState
	err := row.Scan(&p.ID, &p.Team, &p.Name, &p.Description, &p.Version, &p.CurrentRevision, &p.PublishedRevision, &p.RevisionCount, &p.Override, &p.Disabled, &p.Deleted, &p.BaseFingerprint, &p.UpdatedAt, &p.OwnerActive)
	return p, err
}

func readPromptState(ctx context.Context, tx pgx.Tx, id, team string, lock bool) (PromptState, error) {
	clause := ""
	if lock {
		clause = " FOR UPDATE"
	}
	p, err := scanPromptState(tx.QueryRow(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states WHERE team=$1 AND id=$2`+clause, team, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrPromptNotFound
	}
	return p, err
}

type promptRowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// resolvePromptTeam names the team whose prompt a call means. A team the
// caller names is the answer. Without one, the candidates are the teams
// holding a stored prompt of the ID and the team of its YAML definition
// (declared, empty when the YAML declares none), limited to the teams the
// actor may act for: every team for a global administrator, its
// memberships for a team role, so the answer never tells a team role about
// another team's prompt. One candidate is the answer; none is
// ErrPromptNotFound; several are ErrPromptAmbiguous.
func resolvePromptTeam(ctx context.Context, q promptRowQuerier, id, team, declared string) (string, error) {
	if team != "" {
		return team, nil
	}
	rows, err := q.Query(ctx, `SELECT c.team FROM (SELECT team FROM gateway_prompt_states WHERE id=$1 UNION SELECT $2::text WHERE $2::text<>'') c
 WHERE $3='bootstrap_admin' OR EXISTS(SELECT 1 FROM gateway_console_users u WHERE u.id=$3 AND u.role='admin' AND u.disabled_at IS NULL)
 OR EXISTS(SELECT 1 FROM gateway_effective_user_teams m WHERE m.user_id=$3 AND m.team_id=c.team)
 ORDER BY c.team LIMIT 2`, id, declared, auditActor(ctx))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	teams := []string{}
	for rows.Next() {
		var t string
		if err = rows.Scan(&t); err != nil {
			return "", err
		}
		teams = append(teams, t)
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	switch len(teams) {
	case 0:
		return "", ErrPromptNotFound
	case 1:
		return teams[0], nil
	}
	return "", ErrPromptAmbiguous
}

// PromptOwnerTeam is the team whose prompt id names for the context's actor
// (resolvePromptTeam): team when given, else the only candidate among the
// stored prompts of the ID and its YAML definition's team (declared).
func (s *Store) PromptOwnerTeam(ctx context.Context, id, team, declared string) (string, error) {
	return resolvePromptTeam(ctx, s.pool, id, team, declared)
}

// CheckPromptProfileAccess applies typed profile ceilings to an immutable YAML
// definition, while revalidating the live owner and plan in one snapshot.
func (s *Store) CheckPromptProfileAccess(ctx context.Context, p config.PromptDefinition, access PromptProfileAccess) error {
	tx, err := beginScopedPromptRead(ctx, s.pool, access.Entitlements != nil)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptOwner(ctx, tx, p.Team); err != nil {
		return err
	}
	if err = checkPromptProfileAccess(ctx, tx, p, access); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
