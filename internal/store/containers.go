package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Containers. The sandbox runs at the provider, whose account
// holds the containers of every team and lists them all. This table is the
// ownership record: it makes a provider container usable by one owner,
// pins the connection that holds it and keeps the last object the provider
// returned, so the list and the console never show a container the caller
// does not own.

type Container struct {
	ID         string          `json:"id"`
	Owner      string          `json:"owner"`
	TeamID     string          `json:"team_id,omitempty"`
	KeyID      string          `json:"key_id"`
	ProviderID string          `json:"provider_id"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	Source     string          `json:"source"`
	Snapshot   json.RawMessage `json:"-"`
	RequestID  string          `json:"request_id"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Deleted    bool            `json:"deleted"`
}

// ContainerQuery selects live containers of one owner, of the listed teams
// or (All) of everyone. After is a container ID: the page continues past it
// in the requested order, and an ID outside the scope yields an empty page,
// so a cursor cannot probe other owners.
type ContainerQuery struct {
	All   bool
	Owner string
	Teams []string
	After string
	Limit int
	Asc   bool
	Name  string
}

// v68: container ownership.
func migrateContainers(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=68)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_containers(id TEXT PRIMARY KEY,owner TEXT NOT NULL CHECK(owner LIKE 'team:%' OR owner LIKE 'key:%'),team_id TEXT,key_id TEXT NOT NULL,provider_id TEXT NOT NULL,name TEXT NOT NULL DEFAULT '',status TEXT NOT NULL,source TEXT NOT NULL CHECK(source IN('api','responses')),snapshot JSONB NOT NULL CHECK(jsonb_typeof(snapshot)='object'),request_id TEXT NOT NULL,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),deleted_at TIMESTAMPTZ);
CREATE INDEX gateway_containers_owner_idx ON gateway_containers(owner,created_at DESC,id DESC) WHERE deleted_at IS NULL;
CREATE INDEX gateway_containers_team_idx ON gateway_containers(team_id,created_at DESC,id DESC) WHERE deleted_at IS NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(68)`)
	return e
}

const containerColumns = `id,owner,COALESCE(team_id,''),key_id,provider_id,name,status,source,snapshot,request_id,created_at,updated_at,deleted_at IS NOT NULL`

func scanContainer(row pgx.Row) (Container, error) {
	var c Container
	var snapshot []byte
	err := row.Scan(&c.ID, &c.Owner, &c.TeamID, &c.KeyID, &c.ProviderID, &c.Name, &c.Status, &c.Source, &snapshot, &c.RequestID, &c.CreatedAt, &c.UpdatedAt, &c.Deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrIdentityNotFound
	}
	c.Snapshot = snapshot
	return c, err
}

// CreateContainer records a container the caller created through the API.
func (s *Store) CreateContainer(ctx context.Context, c Container) (Container, error) {
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_containers(id,owner,team_id,key_id,provider_id,name,status,source,snapshot,request_id) VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,'api',$8,$9) RETURNING created_at,updated_at`,
		c.ID, c.Owner, c.TeamID, c.KeyID, c.ProviderID, c.Name, c.Status, []byte(c.Snapshot), c.RequestID).Scan(&c.CreatedAt, &c.UpdatedAt)
	c.Source = "api"
	return c, duplicate(err)
}

// ClaimContainer records a container the provider created for a Responses
// call of the caller. An ID already recorded keeps its owner: claiming
// never moves a container to another owner. It reports whether the row is
// the caller's.
func (s *Store) ClaimContainer(ctx context.Context, c Container) (bool, error) {
	var owner string
	err := s.pool.QueryRow(ctx, `WITH claimed AS (INSERT INTO gateway_containers(id,owner,team_id,key_id,provider_id,name,status,source,snapshot,request_id) VALUES($1,$2,NULLIF($3,''),$4,$5,'','unknown','responses',jsonb_build_object('id',$1::text,'object','container'),$6) ON CONFLICT(id) DO NOTHING RETURNING owner)
SELECT owner FROM claimed UNION ALL SELECT owner FROM gateway_containers WHERE id=$1 LIMIT 1`, c.ID, c.Owner, c.TeamID, c.KeyID, c.ProviderID, c.RequestID).Scan(&owner)
	// A concurrent claim committed after this statement's snapshot is
	// invisible to it: the row exists, and it is not this caller's.
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return owner == c.Owner, err
}

// GetContainer reads a live container of an owner; an empty owner reads
// any (the console checks its scope itself).
func (s *Store) GetContainer(ctx context.Context, id, owner string) (Container, error) {
	return scanContainer(s.pool.QueryRow(ctx, `SELECT `+containerColumns+` FROM gateway_containers WHERE id=$1 AND deleted_at IS NULL AND ($2='' OR owner=$2)`, id, owner))
}

// ListContainers returns one page and whether more rows follow. The owner
// predicate is in the same query as the cursor and the limit, so a page is
// never filtered after it is cut.
func (s *Store) ListContainers(ctx context.Context, q ContainerQuery) ([]Container, bool, error) {
	if q.Limit <= 0 || q.Limit > 100 {
		q.Limit = 20
	}
	scope := `deleted_at IS NULL AND ($1 OR (owner=$2 AND $2<>'') OR team_id=ANY($3))`
	cursor, order := `<`, `DESC`
	if q.Asc {
		cursor, order = `>`, `ASC`
	}
	rows, err := s.pool.Query(ctx, `SELECT `+containerColumns+` FROM gateway_containers WHERE `+scope+`
AND ($5='' OR (created_at,id) `+cursor+` (SELECT created_at,id FROM gateway_containers WHERE id=$5 AND `+scope+`))
AND ($6='' OR name=$6)
ORDER BY created_at `+order+`,id `+order+` LIMIT $4`, q.All, q.Owner, teamsArg(q.Teams), q.Limit+1, q.After, q.Name)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []Container{}
	for rows.Next() {
		c, err := scanContainer(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > q.Limit
	if more {
		out = out[:q.Limit]
	}
	return out, more, nil
}

// RecordContainerSnapshot stores the latest object the provider returned.
func (s *Store) RecordContainerSnapshot(ctx context.Context, c Container) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_containers SET name=$2,status=$3,snapshot=$4,updated_at=now() WHERE id=$1`, c.ID, c.Name, c.Status, []byte(c.Snapshot))
	return err
}

// MarkContainerDeleted records that the container no longer exists at the
// provider; it leaves every list and every route.
func (s *Store) MarkContainerDeleted(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_containers SET status='deleted',deleted_at=now(),updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id)
	return err
}
