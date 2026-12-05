package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// A2A task and context ownership. The gateway calls an
// agent with one credential, so the agent cannot tell its callers apart:
// a task or context ID one team received would answer any team that
// sends it. Each ID the gateway sees in an agent's answer to a message is
// bound to the calling key's team (and so its organization) here, and a
// later call naming the ID is checked against it.

// A2ARef names a task ("task") or a context ("context") of one agent.
type A2ARef struct {
	Kind string
	ID   string
}

// A2ABindingRetentionDays bounds the table: a binding unused for this long
// is removed, and its ID then answers like an unknown one.
const A2ABindingRetentionDays = 90

func migrateA2ABindings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=200)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_a2a_bindings(
 agent_id TEXT NOT NULL CHECK(char_length(agent_id) BETWEEN 1 AND 128),
 kind TEXT NOT NULL CHECK(kind IN('task','context')),
 ref_id TEXT NOT NULL CHECK(char_length(ref_id) BETWEEN 1 AND 256),
 team_id TEXT NOT NULL,
 key_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(agent_id,kind,ref_id));
CREATE INDEX gateway_a2a_bindings_seen_idx ON gateway_a2a_bindings(last_seen_at);
INSERT INTO gateway_schema_migrations(version) VALUES(200)`)
	return e
}

// BindA2A binds refs to team. The first binding of an ID wins: an ID
// already bound to another team keeps its owner; one bound to this team is
// marked as used again, which keeps it from expiring.
func (s *Store) BindA2A(ctx context.Context, agent, team, keyID string, refs []A2ARef) error {
	if len(refs) == 0 {
		return nil
	}
	kinds, ids := make([]string, len(refs)), make([]string, len(refs))
	for i, r := range refs {
		kinds[i], ids[i] = r.Kind, r.ID
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_a2a_bindings(agent_id,kind,ref_id,team_id,key_id)
SELECT $1,k,i,$2,$3 FROM unnest($4::text[],$5::text[]) AS u(k,i)
ON CONFLICT(agent_id,kind,ref_id) DO UPDATE SET last_seen_at=clock_timestamp() WHERE gateway_a2a_bindings.team_id=EXCLUDED.team_id`, agent, team, keyID, kinds, ids)
	return err
}

// A2AOwners returns the owning team of each bound ref; an unbound ref is
// absent.
func (s *Store) A2AOwners(ctx context.Context, agent string, refs []A2ARef) (map[A2ARef]string, error) {
	out := map[A2ARef]string{}
	if len(refs) == 0 {
		return out, nil
	}
	kinds, ids := make([]string, len(refs)), make([]string, len(refs))
	for i, r := range refs {
		kinds[i], ids[i] = r.Kind, r.ID
	}
	rows, err := s.pool.Query(ctx, `SELECT b.kind,b.ref_id,b.team_id FROM gateway_a2a_bindings b JOIN unnest($2::text[],$3::text[]) AS u(k,i) ON b.kind=u.k AND b.ref_id=u.i WHERE b.agent_id=$1`, agent, kinds, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r A2ARef
		var team string
		if err := rows.Scan(&r.Kind, &r.ID, &team); err != nil {
			return nil, err
		}
		out[r] = team
	}
	return out, rows.Err()
}

// PurgeA2ABindings removes up to limit bindings unused for retention days.
func (s *Store) PurgeA2ABindings(ctx context.Context, limit, days int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_a2a_bindings WHERE ctid IN (SELECT ctid FROM gateway_a2a_bindings WHERE last_seen_at<clock_timestamp()-make_interval(days=>$2) LIMIT $1)`, limit, days)
	return tag.RowsAffected(), err
}
