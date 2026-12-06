package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrMCPOAuthFlow = errors.New("OAuth flow unknown, expired or already used")

// MCPUserToken is one user's encrypted grant for one MCP server.
// Ciphertexts are produced by the gateway with the control-plane key; the
// store never sees a token in clear.
type MCPUserToken struct {
	UserID    string     `json:"-"`
	ServerID  string     `json:"server_id"`
	Issuer    string     `json:"issuer"`
	AccessCT  []byte     `json:"-"`
	RefreshCT []byte     `json:"-"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Scope     string     `json:"scope,omitempty"`
	// Resource is the RFC 8707 resource the grant was obtained for;
	// empty for grants from before migration 154.
	Resource  string    `json:"-"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}

type MCPOAuthFlow struct {
	UserID, ServerID, Issuer string
	VerifierCT               []byte
}

// v54 keeps flows single-use in the database (replay fails on every replica),
// dynamic client registrations per server and issuer, and user grants.
func migrateMCPUserOAuth(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=54)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_mcp_oauth_flows(state_hash BYTEA PRIMARY KEY,user_id TEXT NOT NULL REFERENCES gateway_console_users(id),server_id TEXT NOT NULL,issuer TEXT NOT NULL,verifier_ct BYTEA NOT NULL,expires_at TIMESTAMPTZ NOT NULL,consumed_at TIMESTAMPTZ);
CREATE TABLE gateway_mcp_oauth_clients(server_id TEXT NOT NULL,issuer TEXT NOT NULL,client_id TEXT NOT NULL,secret_ct BYTEA,created_at TIMESTAMPTZ NOT NULL DEFAULT now(),PRIMARY KEY(server_id,issuer));
CREATE TABLE gateway_mcp_user_tokens(user_id TEXT NOT NULL REFERENCES gateway_console_users(id),server_id TEXT NOT NULL,issuer TEXT NOT NULL,access_ct BYTEA NOT NULL,refresh_ct BYTEA,expires_at TIMESTAMPTZ,scope TEXT NOT NULL DEFAULT '',status TEXT NOT NULL CHECK(status IN('active','needs_reauth')),updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),PRIMARY KEY(user_id,server_id));
INSERT INTO gateway_schema_migrations(version) VALUES(54)`)
	return e
}

func (s *Store) CreateMCPOAuthFlow(ctx context.Context, stateHash []byte, f MCPOAuthFlow, ttl time.Duration) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_mcp_oauth_flows WHERE expires_at<clock_timestamp()-interval '1 hour'`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_mcp_oauth_flows(state_hash,user_id,server_id,issuer,verifier_ct,expires_at) VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6))`, stateHash, f.UserID, f.ServerID, f.Issuer, f.VerifierCT, ttl.Seconds())
	return err
}

// ConsumeMCPOAuthFlow marks a flow used in the same statement that reads it,
// so a replayed callback finds nothing on any replica.
func (s *Store) ConsumeMCPOAuthFlow(ctx context.Context, stateHash []byte) (MCPOAuthFlow, error) {
	var f MCPOAuthFlow
	err := s.pool.QueryRow(ctx, `UPDATE gateway_mcp_oauth_flows SET consumed_at=clock_timestamp() WHERE state_hash=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp() RETURNING user_id,server_id,issuer,verifier_ct`, stateHash).Scan(&f.UserID, &f.ServerID, &f.Issuer, &f.VerifierCT)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrMCPOAuthFlow
	}
	return f, err
}

// MCPOAuthClientRecord is a recorded per-user OAuth client: its ID, its
// sealed secret (a registration may have one; a document client never
// does) and how it was obtained (MCPClientRegistered or
// MCPClientMetadataDocument).
type MCPOAuthClientRecord struct {
	ID       string
	SecretCT []byte
	Obtained string
}

func (s *Store) MCPOAuthClient(ctx context.Context, serverID, issuer string) (MCPOAuthClientRecord, error) {
	var c MCPOAuthClientRecord
	var obtained *string
	err := s.pool.QueryRow(ctx, `SELECT client_id,secret_ct,obtained FROM gateway_mcp_oauth_clients WHERE server_id=$1 AND issuer=$2`, serverID, issuer).Scan(&c.ID, &c.SecretCT, &obtained)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrIdentityNotFound
	}
	c.Obtained = mcpClientObtained(obtained)
	return c, err
}

// mcpClientObtained reads the obtained column. A row with none was written
// by a replica of the previous release during a rolling upgrade, which
// recorded registrations only.
func mcpClientObtained(v *string) string {
	if v == nil {
		return MCPClientRegistered
	}
	return *v
}

// RecordMCPOAuthClient records c as the server's client at issuer unless
// one is already recorded, and returns the recorded client: two
// connections that register at the same moment both end on the first one
// recorded, so neither exchanges its code with a client the other
// replaced. replace names a recorded client the caller found unusable
// (a stale metadata document client); only that exact row is overwritten.
func (s *Store) RecordMCPOAuthClient(ctx context.Context, serverID, issuer, replace string, c MCPOAuthClientRecord) (MCPOAuthClientRecord, error) {
	var out MCPOAuthClientRecord
	var obtained *string
	err := s.pool.QueryRow(ctx, `INSERT INTO gateway_mcp_oauth_clients(server_id,issuer,client_id,secret_ct,obtained) VALUES($1,$2,$3,$4,$6)
ON CONFLICT(server_id,issuer) DO UPDATE SET client_id=EXCLUDED.client_id,secret_ct=EXCLUDED.secret_ct,obtained=EXCLUDED.obtained,created_at=now()
WHERE $5<>'' AND gateway_mcp_oauth_clients.client_id=$5
RETURNING client_id,secret_ct,obtained`, serverID, issuer, c.ID, c.SecretCT, replace, c.Obtained).Scan(&out.ID, &out.SecretCT, &obtained)
	if !errors.Is(err, pgx.ErrNoRows) {
		out.Obtained = mcpClientObtained(obtained)
		return out, err
	}
	// Another connection recorded first. A new statement sees its commit
	// (the conflict waited for it); the insert's own snapshot may not.
	return s.MCPOAuthClient(ctx, serverID, issuer)
}

func (s *Store) SaveMCPUserToken(ctx context.Context, t MCPUserToken, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_user_tokens(user_id,server_id,issuer,access_ct,refresh_ct,expires_at,scope,resource,status,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'active',now())
		ON CONFLICT(user_id,server_id) DO UPDATE SET issuer=EXCLUDED.issuer,access_ct=EXCLUDED.access_ct,refresh_ct=EXCLUDED.refresh_ct,expires_at=EXCLUDED.expires_at,scope=EXCLUDED.scope,resource=EXCLUDED.resource,status='active',refresh_claim=NULL,refresh_claim_until=NULL,updated_at=now()`, t.UserID, t.ServerID, t.Issuer, t.AccessCT, t.RefreshCT, t.ExpiresAt, t.Scope, t.Resource); err != nil {
		return err
	}
	// A new connection is a new grant; consents built on the
	// previous one must be given again.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_oauth_reuse_consents WHERE user_id=$1 AND source_server_id=$2`, t.UserID, t.ServerID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('mcp_oauth.connect',$1,$2,$3)`, t.ServerID, t.UserID, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const mcpTokenColumns = `user_id,server_id,issuer,access_ct,refresh_ct,expires_at,scope,status,updated_at,resource`

func scanMCPToken(row pgx.Row) (MCPUserToken, error) {
	var t MCPUserToken
	err := row.Scan(&t.UserID, &t.ServerID, &t.Issuer, &t.AccessCT, &t.RefreshCT, &t.ExpiresAt, &t.Scope, &t.Status, &t.UpdatedAt, &t.Resource)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	}
	return t, err
}

func (s *Store) MCPUserToken(ctx context.Context, userID, serverID string) (MCPUserToken, error) {
	return scanMCPToken(s.pool.QueryRow(ctx, `SELECT `+mcpTokenColumns+` FROM gateway_mcp_user_tokens WHERE user_id=$1 AND server_id=$2`, userID, serverID))
}

func (s *Store) ListMCPUserTokens(ctx context.Context, userID string) ([]MCPUserToken, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+mcpTokenColumns+` FROM gateway_mcp_user_tokens WHERE user_id=$1 ORDER BY server_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPUserToken{}
	for rows.Next() {
		t, err := scanMCPToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

var (
	// ErrMCPGrantRevoked is what a refresh callback wraps when the
	// authorization server refused the grant itself (invalid_grant and the
	// like): only then is the connection marked needs_reauth.
	ErrMCPGrantRevoked = errors.New("MCP OAuth grant refused by the authorization server")
	// ErrMCPRefreshBusy means another caller, on this or another replica, holds
	// the refresh claim, or replaced the grant while this refresh ran. It is
	// retryable; the returned token is the latest stored one.
	ErrMCPRefreshBusy = errors.New("MCP OAuth refresh in progress elsewhere")
)

// mcpRefreshLease bounds how long a crashed or stuck refresher keeps the
// claim. It must outlive the refresh callback's own deadline, so a slow but
// live refresher never loses its claim to a second one.
const mcpRefreshLease = 60 * time.Second

// v90: the refresh claim replaces a row lock held across the OAuth call. A
// transaction with FOR UPDATE open during network I/O pinned one pool
// connection per refreshing grant; a slow authorization server could drain
// the pool for every other request.
func migrateMCPUserTokenRefreshClaim(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=90)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_mcp_user_tokens ADD COLUMN IF NOT EXISTS refresh_claim TEXT, ADD COLUMN IF NOT EXISTS refresh_claim_until TIMESTAMPTZ;
INSERT INTO gateway_schema_migrations(version) VALUES(90)`)
	return e
}

// RefreshMCPUserToken serializes refreshes of one grant across replicas
// without holding a transaction across the network call: a single UPDATE
// claims the row for a bounded lease, refresh runs with no connection held,
// and the result is written only while the claim is still ours. A caller
// that finds the claim taken gets ErrMCPRefreshBusy with the latest token at
// once, so it can keep using a not-yet-expired access token or retry.
//
// refresh decides what a failure means: an error wrapping
// ErrMCPGrantRevoked marks the connection needs_reauth; any other error
// (timeout, 5xx, network, discovery) leaves the stored grant untouched and
// is returned as is, so the next call can retry.
func (s *Store) RefreshMCPUserToken(ctx context.Context, userID, serverID string, still func(MCPUserToken) bool, refresh func(context.Context, MCPUserToken) (MCPUserToken, error)) (MCPUserToken, error) {
	budget := stepBudget(ctx)
	t, err := s.MCPUserToken(ctx, userID, serverID)
	if err != nil || !still(t) {
		return t, err
	}
	var raw [16]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return t, err
	}
	claim := hex.EncodeToString(raw[:])
	claimed, err := scanMCPToken(s.pool.QueryRow(ctx, `UPDATE gateway_mcp_user_tokens SET refresh_claim=$3,refresh_claim_until=clock_timestamp()+make_interval(secs=>$4)
		WHERE user_id=$1 AND server_id=$2 AND (refresh_claim_until IS NULL OR refresh_claim_until<clock_timestamp())
		RETURNING `+mcpTokenColumns, userID, serverID, claim, mcpRefreshLease.Seconds()))
	if errors.Is(err, ErrIdentityNotFound) {
		// Either the grant was deleted or someone else holds the claim.
		current, rerr := s.MCPUserToken(ctx, userID, serverID)
		if rerr != nil {
			return current, rerr
		}
		if !still(current) {
			return current, nil
		}
		return current, ErrMCPRefreshBusy
	}
	if err != nil {
		return t, err
	}
	// The release must happen even when the caller's context is gone, or the
	// grant stays claimed until the lease runs out; it gets the bound the
	// caller gave the whole refresh.
	release := func(query string, args ...any) (int64, error) {
		rctx, cancel := detachedStep(ctx, budget)
		defer cancel()
		tag, err := s.pool.Exec(rctx, query, append([]any{userID, serverID, claim}, args...)...)
		return tag.RowsAffected(), err
	}
	if !still(claimed) {
		// Refreshed by someone else between the read and the claim.
		_, err = release(`UPDATE gateway_mcp_user_tokens SET refresh_claim=NULL,refresh_claim_until=NULL WHERE user_id=$1 AND server_id=$2 AND refresh_claim=$3`)
		return claimed, err
	}
	next, rerr := refresh(ctx, claimed)
	if rerr != nil {
		if errors.Is(rerr, ErrMCPGrantRevoked) {
			n, err := release(`UPDATE gateway_mcp_user_tokens SET status='needs_reauth',refresh_claim=NULL,refresh_claim_until=NULL,updated_at=now() WHERE user_id=$1 AND server_id=$2 AND refresh_claim=$3`)
			if err != nil {
				return claimed, err
			}
			if n == 1 {
				claimed.Status = "needs_reauth"
			}
			return claimed, rerr
		}
		if _, err := release(`UPDATE gateway_mcp_user_tokens SET refresh_claim=NULL,refresh_claim_until=NULL WHERE user_id=$1 AND server_id=$2 AND refresh_claim=$3`); err != nil {
			return claimed, errors.Join(rerr, err)
		}
		return claimed, rerr
	}
	n, err := release(`UPDATE gateway_mcp_user_tokens SET access_ct=$4,refresh_ct=$5,expires_at=$6,scope=$7,resource=$8,status='active',refresh_claim=NULL,refresh_claim_until=NULL,updated_at=now() WHERE user_id=$1 AND server_id=$2 AND refresh_claim=$3`, next.AccessCT, next.RefreshCT, next.ExpiresAt, next.Scope, next.Resource)
	if err != nil {
		return claimed, err
	}
	if n == 0 {
		// The claim was lost: the user reconnected or disconnected, or the
		// lease ran out and another refresher took over. Their state wins.
		current, err := s.MCPUserToken(ctx, userID, serverID)
		if err != nil || !still(current) {
			return current, err
		}
		return current, ErrMCPRefreshBusy
	}
	next.UserID, next.ServerID, next.Issuer, next.Status = userID, serverID, claimed.Issuer, "active"
	return next, nil
}

func (s *Store) DeleteMCPUserToken(ctx context.Context, userID, serverID, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_user_tokens WHERE user_id=$1 AND server_id=$2`, userID, serverID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('mcp_oauth.disconnect',$1,$2,$3)`, serverID, userID, requestID); err != nil {
		return err
	}
	// Disconnecting a source revokes every reuse of its grant.
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_mcp_oauth_reuse_consents WHERE user_id=$1 AND source_server_id=$2`, userID, serverID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
