package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Shared routing state (shared_routing_state). Each replica publishes
// one row with its passive latency observations and its in-flight count per
// destination, and the routing affinity pins it wrote; it reads the other
// replicas' rows and the pins written since its last cycle. The request path
// never reads these tables: a worker does, on an interval, and the gateway
// serves from the snapshot it built.

// Bounds of one sync cycle. A row or a batch beyond them is cut, never
// rejected: the state is a routing hint, never authorization.
const (
	MaxRoutingStateBytes    = 1 << 20
	MaxRoutingReplicas      = 256
	MaxRoutingPinsPerSync   = 5000
	RoutingPinOverlap       = 2 * time.Second
	routingReplicaRetention = time.Hour
)

var ErrRoutingStateTooLarge = errors.New("routing state exceeds its size bound")

func migrateRoutingState(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=182)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_routing_replicas(
 replica_id TEXT PRIMARY KEY CHECK(length(replica_id) BETWEEN 1 AND 64),
 state JSONB NOT NULL CHECK(jsonb_typeof(state)='object' AND octet_length(state::text)<=1048576),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_routing_replicas_idle ON gateway_routing_replicas(updated_at);
CREATE TABLE gateway_routing_affinity(
 id TEXT PRIMARY KEY CHECK(length(id)=64),
 alias TEXT NOT NULL CHECK(length(alias) BETWEEN 1 AND 512),
 target TEXT NOT NULL CHECK(length(target)=64),
 expires_at TIMESTAMPTZ NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE INDEX gateway_routing_affinity_changes ON gateway_routing_affinity(updated_at);
CREATE INDEX gateway_routing_affinity_expiry ON gateway_routing_affinity(expires_at);
INSERT INTO gateway_schema_migrations(version) VALUES(182)`)
	return e
}

// RoutingPin is one affinity pin. TTL is its remaining lifetime: written
// relative to the database clock, read back relative to it, so replica
// clocks never compare.
type RoutingPin struct {
	ID     string
	Alias  string
	Target string
	TTL    time.Duration
}

// RoutingStateSync is one replica's cycle: its state document, the pins it
// wrote since the last cycle, and the cursor of the pins it already read.
type RoutingStateSync struct {
	ReplicaID string
	State     json.RawMessage
	Pins      []RoutingPin
	PinsAfter time.Time
	// PinsExact continues a page cut at the bound: no overlap, so a burst
	// of changes inside the margin cannot be read again forever.
	PinsExact  bool
	ReplicaTTL time.Duration
	// Prune deletes expired pins and long-gone replica rows (bounded).
	Prune bool
}

// RoutingReplicaState is another replica's published document; Age is how
// long ago (database clock) it was written.
type RoutingReplicaState struct {
	ReplicaID string
	State     json.RawMessage
	Age       time.Duration
}

type RoutingStateView struct {
	Replicas []RoutingReplicaState
	Pins     []RoutingPin
	// PinsCursor is the newest pin change read; Full means the page was
	// cut at MaxRoutingPinsPerSync and the next cycle continues from it.
	PinsCursor time.Time
	Full       bool
}

// SyncRoutingState runs one cycle in one transaction.
func (s *Store) SyncRoutingState(ctx context.Context, in RoutingStateSync) (RoutingStateView, error) {
	out := RoutingStateView{PinsCursor: in.PinsAfter}
	if len(in.State) > MaxRoutingStateBytes {
		return out, ErrRoutingStateTooLarge
	}
	if len(in.Pins) > MaxRoutingPinsPerSync {
		in.Pins = in.Pins[:MaxRoutingPinsPerSync]
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_routing_replicas(replica_id,state,updated_at) VALUES($1,$2::jsonb,clock_timestamp()) ON CONFLICT(replica_id) DO UPDATE SET state=EXCLUDED.state,updated_at=clock_timestamp()`, in.ReplicaID, string(in.State)); err != nil {
		return out, err
	}
	if len(in.Pins) > 0 {
		ids, aliases, targets, ttls := make([]string, len(in.Pins)), make([]string, len(in.Pins)), make([]string, len(in.Pins)), make([]int64, len(in.Pins))
		for i, p := range in.Pins {
			ids[i], aliases[i], targets[i], ttls[i] = p.ID, p.Alias, p.Target, p.TTL.Milliseconds()
		}
		// The latest write wins; a pin a replica refreshes moves its
		// updated_at so the other replicas read the new expiry.
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_routing_affinity(id,alias,target,expires_at,updated_at)
SELECT DISTINCT ON(i) i,a,t,clock_timestamp()+make_interval(secs=>m/1000.0),clock_timestamp() FROM unnest($1::text[],$2::text[],$3::text[],$4::bigint[]) WITH ORDINALITY AS p(i,a,t,m,o) ORDER BY i,o DESC
ON CONFLICT(id) DO UPDATE SET alias=EXCLUDED.alias,target=EXCLUDED.target,expires_at=EXCLUDED.expires_at,updated_at=clock_timestamp()`, ids, aliases, targets, ttls); err != nil {
			return out, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT replica_id,state::text,(extract(epoch FROM clock_timestamp()-updated_at)*1000)::bigint FROM gateway_routing_replicas WHERE replica_id<>$1 AND updated_at>clock_timestamp()-make_interval(secs=>$2) ORDER BY updated_at DESC LIMIT $3`, in.ReplicaID, in.ReplicaTTL.Seconds(), MaxRoutingReplicas)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var r RoutingReplicaState
		var state string
		var age int64
		if err = rows.Scan(&r.ReplicaID, &state, &age); err != nil {
			rows.Close()
			return out, err
		}
		r.State, r.Age = json.RawMessage(state), time.Duration(max(age, 0))*time.Millisecond
		out.Replicas = append(out.Replicas, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	// A transaction that committed after a later one can carry an older
	// updated_at: the read overlaps the cursor by a margin, and the gateway
	// ignores a pin it already holds with the same expiry.
	after := in.PinsAfter
	if !after.IsZero() && !in.PinsExact {
		after = after.Add(-RoutingPinOverlap)
	}
	rows, err = tx.Query(ctx, `SELECT id,alias,target,(extract(epoch FROM expires_at-clock_timestamp())*1000)::bigint,updated_at FROM gateway_routing_affinity WHERE updated_at>$1 AND expires_at>clock_timestamp() AND id<>ALL($2::text[]) ORDER BY updated_at LIMIT $3`, after, idsOf(in.Pins), MaxRoutingPinsPerSync)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var p RoutingPin
		var ttl int64
		var updated time.Time
		if err = rows.Scan(&p.ID, &p.Alias, &p.Target, &ttl, &updated); err != nil {
			rows.Close()
			return out, err
		}
		p.TTL = time.Duration(ttl) * time.Millisecond
		out.Pins = append(out.Pins, p)
		if updated.After(out.PinsCursor) {
			out.PinsCursor = updated
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.Full = len(out.Pins) == MaxRoutingPinsPerSync
	if in.Prune {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_routing_affinity WHERE id IN(SELECT id FROM gateway_routing_affinity WHERE expires_at<clock_timestamp() ORDER BY expires_at LIMIT 10000)`); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_routing_replicas WHERE updated_at<clock_timestamp()-make_interval(secs=>$1)`, routingReplicaRetention.Seconds()); err != nil {
			return out, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return RoutingStateView{PinsCursor: in.PinsAfter}, err
	}
	return out, nil
}

func idsOf(pins []RoutingPin) []string {
	out := make([]string, len(pins))
	for i, p := range pins {
		out[i] = p.ID
	}
	return out
}

// DeleteRoutingReplica removes a replica's published state on shutdown, so
// its last in-flight counts stop tightening the others' ceilings at once.
func (s *Store) DeleteRoutingReplica(ctx context.Context, replicaID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM gateway_routing_replicas WHERE replica_id=$1`, replicaID)
	return err
}
