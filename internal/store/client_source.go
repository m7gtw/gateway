package store

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
)

// v130 keeps the verified client address of an inference request
// in its own table. Usage events, durable receipts, the ledger and their
// fingerprints never carry it, so deleting an address (retention or an
// erasure request) never touches financial evidence. One canonical address
// per request: forwarding chains are never stored.
func migrateClientSources(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=130)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_request_client_sources(
		request_id TEXT NOT NULL CHECK(length(request_id) BETWEEN 1 AND 128),
		trace_id TEXT NOT NULL CHECK(length(trace_id) <= 64),
		key_id TEXT NOT NULL CHECK(length(key_id) BETWEEN 1 AND 256),
		team TEXT NOT NULL DEFAULT '',
		client_ip INET NOT NULL CHECK(masklen(client_ip) = CASE WHEN family(client_ip)=4 THEN 32 ELSE 128 END),
		observed_at TIMESTAMPTZ NOT NULL,
		expires_at TIMESTAMPTZ NOT NULL,
		PRIMARY KEY(request_id, trace_id, key_id));
	CREATE INDEX gateway_request_client_sources_expiry_idx ON gateway_request_client_sources(expires_at);
	CREATE INDEX gateway_request_client_sources_ip_idx ON gateway_request_client_sources USING gist(client_ip inet_ops);
	INSERT INTO gateway_schema_migrations(version) VALUES(130)`)
	return e
}

// ClientSource is one persisted observation.
type ClientSource struct {
	RequestID  string
	TraceID    string
	KeyID      string
	Team       string
	ClientIP   netip.Addr
	ObservedAt time.Time
}

// RecordClientSource stores the first observation of a request; a duplicate
// (same request, trace and key) keeps the first. The expiry is computed from
// the database clock.
func (s *Store) RecordClientSource(ctx context.Context, c ClientSource, retentionDays int) error {
	if !c.ClientIP.IsValid() || c.RequestID == "" || c.KeyID == "" || retentionDays < 1 || retentionDays > 30 {
		return errors.New("client source requires an address, request, key and a 1-30 day retention")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_request_client_sources(request_id,trace_id,key_id,team,client_ip,observed_at,expires_at)
		VALUES($1,$2,$3,$4,$5::inet,$6,now()+make_interval(days=>$7)) ON CONFLICT DO NOTHING`,
		c.RequestID, c.TraceID, c.KeyID, c.Team, c.ClientIP.Unmap().String(), c.ObservedAt, retentionDays)
	return err
}

// ClientSourceKey joins a usage event to its observation.
type ClientSourceKey struct{ RequestID, TraceID, KeyID string }

// ClientSourcesFor returns the unexpired addresses of up to 10,000 events.
// Callers have already authorized the events themselves.
func (s *Store) ClientSourcesFor(ctx context.Context, keys []ClientSourceKey) (map[ClientSourceKey]string, error) {
	out := map[ClientSourceKey]string{}
	if len(keys) == 0 {
		return out, nil
	}
	if len(keys) > 10000 {
		return nil, errors.New("too many client source keys")
	}
	requests, traces, ids := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		requests[i], traces[i], ids[i] = k.RequestID, k.TraceID, k.KeyID
	}
	rows, err := s.pool.Query(ctx, `SELECT c.request_id,c.trace_id,c.key_id,host(c.client_ip)
		FROM gateway_request_client_sources c
		JOIN unnest($1::text[],$2::text[],$3::text[]) AS k(request_id,trace_id,key_id)
		  ON c.request_id=k.request_id AND c.trace_id=k.trace_id AND c.key_id=k.key_id
		WHERE c.expires_at > now()`, requests, traces, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k ClientSourceKey
		var ip string
		if err := rows.Scan(&k.RequestID, &k.TraceID, &k.KeyID, &ip); err != nil {
			return nil, err
		}
		out[k] = ip
	}
	return out, rows.Err()
}

// clientSourcePredicate restricts the request log to events whose unexpired
// observation lies in $n (an exact address or a CIDR). It runs inside the
// list query, before count and pagination.
func clientSourcePredicate(param string) string {
	return `(` + param + ` = '' OR EXISTS (SELECT 1 FROM gateway_request_client_sources c WHERE c.request_id=gateway_usage_events.request_id AND c.trace_id=gateway_usage_events.trace_id AND c.key_id=gateway_usage_events.key_id AND c.expires_at > now() AND c.client_ip <<= NULLIF(` + param + `,'')::inet))`
}

// ClientSourceErasure names what an erasure removes: one request ID, or every
// observation inside an address or CIDR.
type ClientSourceErasure struct {
	RequestID string
	Prefix    string
}

// EraseClientSources deletes observations and audits the count in the same
// transaction. Usage and financial records are untouched.
func (s *Store) EraseClientSources(ctx context.Context, e ClientSourceErasure, requestID string) (int64, error) {
	if (e.RequestID == "") == (e.Prefix == "") {
		return 0, errors.New("an erasure names a request ID or an address prefix")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_request_client_sources WHERE ($1<>'' AND request_id=$1) OR ($2<>'' AND client_ip <<= NULLIF($2,'')::inet)`, e.RequestID, e.Prefix)
	if err != nil {
		return 0, err
	}
	// The audit target never repeats the address: an erasure must not leave
	// the erased value behind in another table.
	target := "request:" + e.RequestID
	if e.Prefix != "" {
		target = "address_prefix"
	}
	if err = contentAudit(ctx, tx, "client_source.erase", target, requestID, tag.RowsAffected()); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

// PurgeExpiredClientSources deletes up to batch expired observations; every
// replica may run it, deletes are idempotent.
func (s *Store) PurgeExpiredClientSources(ctx context.Context, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_request_client_sources WHERE ctid IN (SELECT ctid FROM gateway_request_client_sources WHERE expires_at <= now() LIMIT $1)`, batch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
