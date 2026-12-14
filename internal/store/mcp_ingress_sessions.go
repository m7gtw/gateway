package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MCP ingress sessions (mcp_ingress). A session is created by
// initialize and owned by the key that created it: every later request must
// present the same key, so a leaked Mcp-Session-Id is useless to anyone
// else. Only the SHA-256 of the session token is stored; the public ID names
// the session in the trail and in administration. Sessions are shared by
// replicas through PostgreSQL.

// MCPSessionMaxLifetime is the absolute lifetime of a session, however
// active: a long-lived client initializes again.
const MCPSessionMaxLifetime = 24 * time.Hour

// ErrMCPSessionLimit is an initialize beyond the key's open-session bound.
var ErrMCPSessionLimit = errors.New("the key has too many open MCP sessions")

// MCPIngressSession is one owned session.
type MCPIngressSession struct {
	ID                string     `json:"id"`
	KeyID             string     `json:"key_id"`
	TeamID            string     `json:"team_id"`
	UserID            string     `json:"user_id,omitempty"`
	ServerID          string     `json:"server_id,omitempty"`
	ProtocolVersion   string     `json:"protocol_version"`
	ClientName        string     `json:"client_name,omitempty"`
	ClientVersion     string     `json:"client_version,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	LastSeenAt        time.Time  `json:"last_seen_at"`
	ExpiresAt         time.Time  `json:"expires_at"`
	TerminatedAt      *time.Time `json:"terminated_at,omitempty"`
	TerminatedBy      string     `json:"terminated_by,omitempty"`
	TerminationReason string     `json:"termination_reason,omitempty"`
	RequestID         string     `json:"request_id,omitempty"`
	// Apps is whether the client declared the MCP Apps extension when it
	// initialized. It decides only whether app-only tools are listed to
	// it and callable by it, and is not part of the session's public view.
	Apps bool `json:"-"`
}

// v152: ingress sessions.
func migrateMCPIngressSessions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=152)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_mcp_ingress_sessions(
 id TEXT PRIMARY KEY CHECK(id ~ '^mcs_[0-9a-f]{24}$'),
 token_sha256 TEXT NOT NULL UNIQUE CHECK(token_sha256 ~ '^[0-9a-f]{64}$'),
 key_id TEXT NOT NULL CHECK(char_length(key_id) BETWEEN 1 AND 128),
 team_id TEXT NOT NULL CHECK(char_length(team_id)<=128),
 user_id TEXT NOT NULL DEFAULT '' CHECK(char_length(user_id)<=128),
 server_id TEXT NOT NULL DEFAULT '' CHECK(char_length(server_id)<=128),
 protocol_version TEXT NOT NULL CHECK(protocol_version ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'),
 client_name TEXT NOT NULL DEFAULT '' CHECK(char_length(client_name)<=64),
 client_version TEXT NOT NULL DEFAULT '' CHECK(char_length(client_version)<=64),
 request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(request_id)<=128),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 last_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 expires_at TIMESTAMPTZ NOT NULL,
 terminated_at TIMESTAMPTZ,
 terminated_by TEXT NOT NULL DEFAULT '' CHECK(char_length(terminated_by)<=160),
 termination_reason TEXT NOT NULL DEFAULT '' CHECK(termination_reason IN('','client','expired','administrator','owner','team_administrator')),
 CHECK((terminated_at IS NULL)=(termination_reason='')));
CREATE INDEX gateway_mcp_ingress_sessions_key_idx ON gateway_mcp_ingress_sessions(key_id) WHERE terminated_at IS NULL;
CREATE INDEX gateway_mcp_ingress_sessions_team_idx ON gateway_mcp_ingress_sessions(team_id,created_at DESC);
CREATE INDEX gateway_mcp_ingress_sessions_created_idx ON gateway_mcp_ingress_sessions(created_at DESC,id DESC);
INSERT INTO gateway_schema_migrations(version) VALUES(152)`)
	return err
}

// MCPSessionTokenHash is the stored form of a session token.
func MCPSessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

const mcpSessionColumns = `id,key_id,team_id,user_id,server_id,protocol_version,client_name,client_version,created_at,last_seen_at,expires_at,terminated_at,terminated_by,termination_reason,request_id,apps`

func scanMCPSession(row pgx.Row) (MCPIngressSession, error) {
	var m MCPIngressSession
	err := row.Scan(&m.ID, &m.KeyID, &m.TeamID, &m.UserID, &m.ServerID, &m.ProtocolVersion, &m.ClientName, &m.ClientVersion, &m.CreatedAt, &m.LastSeenAt, &m.ExpiresAt, &m.TerminatedAt, &m.TerminatedBy, &m.TerminationReason, &m.RequestID, &m.Apps)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrIdentityNotFound
	}
	return m, err
}

// CreateMCPIngressSession opens a session and returns it with its token,
// which is never stored. Open sessions per key are bounded under a per-key
// transaction lock, so concurrent initializes cannot pass the bound.
func (s *Store) CreateMCPIngressSession(ctx context.Context, m MCPIngressSession, ttl time.Duration, maxPerKey int) (MCPIngressSession, string, error) {
	token, err := randomHex(32)
	if err != nil {
		return m, "", err
	}
	idHex, err := randomHex(12)
	if err != nil {
		return m, "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mcp_ingress_session'),hashtext($1))`, m.KeyID); err != nil {
		return m, "", err
	}
	var open int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_mcp_ingress_sessions WHERE key_id=$1 AND terminated_at IS NULL AND expires_at>clock_timestamp()`, m.KeyID).Scan(&open); err != nil {
		return m, "", err
	}
	if open >= maxPerKey {
		return m, "", ErrMCPSessionLimit
	}
	out, err := scanMCPSession(tx.QueryRow(ctx, `INSERT INTO gateway_mcp_ingress_sessions(id,token_sha256,key_id,team_id,user_id,server_id,protocol_version,client_name,client_version,request_id,expires_at,apps)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()+make_interval(secs=>$11),$12) RETURNING `+mcpSessionColumns,
		"mcs_"+idHex, MCPSessionTokenHash(token), m.KeyID, m.TeamID, m.UserID, m.ServerID, m.ProtocolVersion, m.ClientName, m.ClientVersion, m.RequestID, ttl.Seconds(), m.Apps))
	if err != nil {
		return m, "", err
	}
	return out, token, tx.Commit(ctx)
}

// UseMCPIngressSession returns the live session of token for keyID on
// serverID and slides its expiry. A session of another key, another server,
// terminated or expired reads as not found: the client must initialize again.
func (s *Store) UseMCPIngressSession(ctx context.Context, token, keyID, serverID string, ttl time.Duration) (MCPIngressSession, error) {
	// Sliding idle expiry, capped at MCPSessionMaxLifetime from creation.
	return scanMCPSession(s.pool.QueryRow(ctx, `UPDATE gateway_mcp_ingress_sessions SET last_seen_at=clock_timestamp(),expires_at=LEAST(clock_timestamp()+make_interval(secs=>$4),created_at+make_interval(secs=>`+strconv.Itoa(int(MCPSessionMaxLifetime.Seconds()))+`))
WHERE token_sha256=$1 AND key_id=$2 AND server_id=$3 AND terminated_at IS NULL AND expires_at>clock_timestamp() RETURNING `+mcpSessionColumns, MCPSessionTokenHash(token), keyID, serverID, ttl.Seconds()))
}

// TerminateMCPIngressSessionByToken ends the caller's own session (DELETE).
func (s *Store) TerminateMCPIngressSessionByToken(ctx context.Context, token, keyID, serverID string) (MCPIngressSession, error) {
	return scanMCPSession(s.pool.QueryRow(ctx, `UPDATE gateway_mcp_ingress_sessions SET terminated_at=clock_timestamp(),terminated_by='key:'||key_id,termination_reason='client'
WHERE token_sha256=$1 AND key_id=$2 AND server_id=$3 AND terminated_at IS NULL AND expires_at>clock_timestamp() RETURNING `+mcpSessionColumns, MCPSessionTokenHash(token), keyID, serverID))
}

// TerminateMCPIngressSession ends a session by its public ID. teamIDs, when
// non-nil, limits it to sessions of those teams; reason is administrator or
// owner.
func (s *Store) TerminateMCPIngressSession(ctx context.Context, id string, teamIDs []string, actor, reason string) (MCPIngressSession, error) {
	return scanMCPSession(s.pool.QueryRow(ctx, `UPDATE gateway_mcp_ingress_sessions SET terminated_at=clock_timestamp(),terminated_by=$2,termination_reason=$3
WHERE id=$1 AND terminated_at IS NULL AND ($4::text[] IS NULL OR team_id=ANY($4)) RETURNING `+mcpSessionColumns, id, actor, reason, teamIDs))
}

// MCPSessionFilter narrows a session listing.
type MCPSessionFilter struct {
	KeyID, TeamID, ServerID string
	// TeamIDs, when non-nil, restricts rows before paging.
	TeamIDs []string
	Open    bool
	Limit   int
	Cursor  string
}

// ListMCPIngressSessions pages sessions newest first; an expired open
// session is reported terminated with reason expired.
func (s *Store) ListMCPIngressSessions(ctx context.Context, f MCPSessionFilter) ([]MCPIngressSession, string, error) {
	where := []string{"true"}
	args := []any{}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.KeyID != "" {
		add("key_id=?", f.KeyID)
	}
	if f.TeamID != "" {
		add("team_id=?", f.TeamID)
	}
	if f.ServerID != "" {
		add("server_id=?", f.ServerID)
	}
	if f.TeamIDs != nil {
		add("team_id=ANY(?)", f.TeamIDs)
	}
	if f.Open {
		where = append(where, "terminated_at IS NULL AND expires_at>clock_timestamp()")
	}
	if f.Cursor != "" {
		ts, id, ok := strings.Cut(f.Cursor, ".")
		micros, err := strconv.ParseInt(ts, 10, 64)
		if !ok || err != nil || len(id) != 28 || !strings.HasPrefix(id, "mcs_") {
			return nil, "", ErrInvalidCursor
		}
		args = append(args, time.UnixMicro(micros), id)
		where = append(where, "(created_at,id)<($"+strconv.Itoa(len(args)-1)+",$"+strconv.Itoa(len(args))+")")
	}
	limit := f.Limit
	if limit < 1 || limit > 200 {
		limit = 50
	}
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+mcpSessionColumns+`,terminated_at IS NULL AND expires_at<=clock_timestamp() FROM gateway_mcp_ingress_sessions WHERE `+strings.Join(where, " AND ")+` ORDER BY created_at DESC,id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []MCPIngressSession{}
	for rows.Next() {
		var m MCPIngressSession
		var expired bool
		if err := rows.Scan(&m.ID, &m.KeyID, &m.TeamID, &m.UserID, &m.ServerID, &m.ProtocolVersion, &m.ClientName, &m.ClientVersion, &m.CreatedAt, &m.LastSeenAt, &m.ExpiresAt, &m.TerminatedAt, &m.TerminatedBy, &m.TerminationReason, &m.RequestID, &m.Apps, &expired); err != nil {
			return nil, "", err
		}
		if expired {
			at := m.ExpiresAt
			m.TerminatedAt, m.TerminationReason = &at, "expired"
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[limit-1]
		next = strconv.FormatInt(last.CreatedAt.UnixMicro(), 10) + "." + last.ID
	}
	return out, next, nil
}

// PruneMCPIngressSessions deletes at most batch sessions that ended (or
// expired) before retention.
func (s *Store) PruneMCPIngressSessions(ctx context.Context, retention time.Duration, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_mcp_ingress_sessions WHERE id IN (SELECT id FROM gateway_mcp_ingress_sessions WHERE COALESCE(terminated_at,expires_at) < clock_timestamp()-make_interval(secs=>$1) ORDER BY created_at LIMIT $2)`, retention.Seconds(), batch)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
