package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Request ceilings set from the console or the API
// (request_ceilings). A stored row replaces the YAML entry of the same
// subject; removing it returns the subject to its YAML entry, if any.

// migrateRequestCeilings is v330.
func migrateRequestCeilings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=330)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_request_ceilings(
 scope TEXT NOT NULL CHECK(scope IN('organization','team','key','end_user')),
 subject TEXT NOT NULL CHECK(char_length(subject) BETWEEN 1 AND 128),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=64),
 organization_id TEXT CHECK(organization_id IS NULL OR char_length(organization_id) BETWEEN 1 AND 64),
 max_output_tokens INT CHECK(max_output_tokens IS NULL OR max_output_tokens BETWEEN 1 AND 10000000),
 reasoning_effort TEXT CHECK(reasoning_effort IS NULL OR reasoning_effort IN('none','minimal','low','medium','high','xhigh','max')),
 default_model TEXT CHECK(default_model IS NULL OR char_length(default_model) BETWEEN 1 AND 256),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version>0),
 updated_by TEXT NOT NULL DEFAULT '',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(scope,subject,team_id),
 CHECK(max_output_tokens IS NOT NULL OR reasoning_effort IS NOT NULL OR default_model IS NOT NULL));
CREATE INDEX gateway_request_ceilings_organization_idx ON gateway_request_ceilings(organization_id) WHERE organization_id IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(330)`)
	return e
}

// RequestCeilingRow is one stored ceiling.
type RequestCeilingRow struct {
	Scope          string `json:"scope"`
	Subject        string `json:"subject"`
	TeamID         string `json:"team_id,omitempty"`
	OrganizationID string `json:"organization_id,omitempty"`
	Ceiling        config.RequestCeiling
	Version        int64     `json:"version"`
	UpdatedBy      string    `json:"updated_by,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MaxStoredRequestCeilings bounds the table, so the snapshot every replica
// keeps in memory stays bounded.
const MaxStoredRequestCeilings = 100000

// ErrRequestCeilingLimit: the table already holds MaxStoredRequestCeilings.
var ErrRequestCeilingLimit = errors.New("request ceiling limit reached")

func scanCeiling(row pgx.Row) (RequestCeilingRow, error) {
	var out RequestCeilingRow
	var org, effort, model *string
	var max *int
	if err := row.Scan(&out.Scope, &out.Subject, &out.TeamID, &org, &max, &effort, &model, &out.Version, &out.UpdatedBy, &out.UpdatedAt); err != nil {
		return out, err
	}
	if org != nil {
		out.OrganizationID = *org
	}
	if max != nil {
		out.Ceiling.MaxOutputTokens = *max
	}
	if effort != nil {
		out.Ceiling.ReasoningEffort = *effort
	}
	if model != nil {
		out.Ceiling.DefaultModel = *model
	}
	switch out.Scope {
	case config.CeilingOrganization:
		out.Ceiling.Organization = out.Subject
	case config.CeilingTeam:
		out.Ceiling.Team = out.Subject
	case config.CeilingKey:
		out.Ceiling.Key = out.Subject
	case config.CeilingEndUser:
		out.Ceiling.EndUser, out.Ceiling.Team = out.Subject, out.TeamID
	}
	return out, nil
}

const ceilingColumns = `scope,subject,team_id,organization_id,max_output_tokens,reasoning_effort,default_model,version,updated_by,updated_at`

// RequestCeilings reads every stored ceiling, for the request path's
// snapshot.
func (s *Store) RequestCeilings(ctx context.Context) ([]RequestCeilingRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+ceilingColumns+` FROM gateway_request_ceilings ORDER BY scope,subject,team_id LIMIT $1`, MaxStoredRequestCeilings)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RequestCeilingRow{}
	for rows.Next() {
		row, err := scanCeiling(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// RequestCeiling reads one stored ceiling; ErrIdentityNotFound when none.
func (s *Store) RequestCeiling(ctx context.Context, scope, subject, team string) (RequestCeilingRow, error) {
	row, err := scanCeiling(s.pool.QueryRow(ctx, `SELECT `+ceilingColumns+` FROM gateway_request_ceilings WHERE scope=$1 AND subject=$2 AND team_id=$3`, scope, subject, team))
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrIdentityNotFound
	}
	return row, err
}

func ceilingValue[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// SetRequestCeiling writes one subject's ceiling. expectedVersion is the
// stored version, or 0 for a subject without a stored row; anything else
// answers ErrConflict. The write is audited.
func (s *Store) SetRequestCeiling(ctx context.Context, scope, subject, team, organization string, c config.RequestCeiling, expectedVersion int64, actor, requestID string) (RequestCeilingRow, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RequestCeilingRow{}, err
	}
	defer tx.Rollback(ctx)
	var version int64
	err = tx.QueryRow(ctx, `SELECT version FROM gateway_request_ceilings WHERE scope=$1 AND subject=$2 AND team_id=$3 FOR UPDATE`, scope, subject, team).Scan(&version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		version = 0
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_request_ceilings`).Scan(&count); err != nil {
			return RequestCeilingRow{}, err
		}
		if count >= MaxStoredRequestCeilings {
			return RequestCeilingRow{}, ErrRequestCeilingLimit
		}
	case err != nil:
		return RequestCeilingRow{}, err
	}
	if version != expectedVersion {
		return RequestCeilingRow{}, ErrConflict
	}
	row, err := scanCeiling(tx.QueryRow(ctx, `INSERT INTO gateway_request_ceilings(scope,subject,team_id,organization_id,max_output_tokens,reasoning_effort,default_model,updated_by)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT(scope,subject,team_id) DO UPDATE SET organization_id=EXCLUDED.organization_id,max_output_tokens=EXCLUDED.max_output_tokens,reasoning_effort=EXCLUDED.reasoning_effort,default_model=EXCLUDED.default_model,updated_by=EXCLUDED.updated_by,updated_at=clock_timestamp(),version=gateway_request_ceilings.version+1
RETURNING `+ceilingColumns, scope, subject, team, ceilingValue(organization), ceilingValue(c.MaxOutputTokens), ceilingValue(c.ReasoningEffort), ceilingValue(c.DefaultModel), actor))
	if err != nil {
		return RequestCeilingRow{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('request_ceiling.upsert',$1,$2,$3)`, scope+":"+subject+ceilingTeamSuffix(team), actor, requestID); err != nil {
		return RequestCeilingRow{}, err
	}
	return row, tx.Commit(ctx)
}

// DeleteRequestCeiling removes one subject's stored ceiling at its current
// version; ErrIdentityNotFound when there is none.
func (s *Store) DeleteRequestCeiling(ctx context.Context, scope, subject, team string, expectedVersion int64, actor, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_request_ceilings WHERE scope=$1 AND subject=$2 AND team_id=$3 FOR UPDATE`, scope, subject, team).Scan(&version); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if version != expectedVersion {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_request_ceilings WHERE scope=$1 AND subject=$2 AND team_id=$3`, scope, subject, team); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('request_ceiling.delete',$1,$2,$3)`, scope+":"+subject+ceilingTeamSuffix(team), actor, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func ceilingTeamSuffix(team string) string {
	if team == "" {
		return ""
	}
	return "@" + team
}
