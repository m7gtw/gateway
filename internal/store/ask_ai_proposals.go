package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Ask AI action proposals. The model can only propose a change; a
// proposal is a server-built request (method, path, body) that waits here
// until the same console user confirms it from the same session. The row is
// the single-use guard shared by every replica: the claim moves it out of
// pending exactly once, with the database clock deciding expiry, and the
// confirmation is audited in the same transaction.

// Errors a proposal decision can return. A proposal of another user or
// session is reported as not found, so its existence is not disclosed.
var (
	ErrAskProposalNotFound = errors.New("ask ai proposal not found")
	ErrAskProposalExpired  = errors.New("ask ai proposal expired")
	ErrAskProposalDecided  = errors.New("ask ai proposal already decided")
	ErrAskProposalLimit    = errors.New("too many pending ask ai proposals")
)

// AskProposal is one stored proposal.
type AskProposal struct {
	ID           string          `json:"id"`
	Actor        string          `json:"-"`
	Binding      string          `json:"-"`
	Action       string          `json:"action"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Body         json.RawMessage `json:"body,omitempty"`
	Card         json.RawMessage `json:"card"`
	State        string          `json:"state"`
	CreatedAt    time.Time       `json:"created_at"`
	ExpiresAt    time.Time       `json:"expires_at"`
	ResultStatus int             `json:"result_status,omitempty"`
	RequestID    string          `json:"-"`
	// Origin is who made the proposal: empty for the console assistant,
	// management_mcp for a management MCP tool. An origin's proposal is
	// created at most once while pending (a retried call gets the same
	// one back, Reused) and its creation is audited as
	// <origin>.<action>.propose. It is not stored: the session binding
	// tells the origins apart.
	Origin string `json:"-"`
	Reused bool   `json:"-"`
	// Apart is a binding whose proposals do not count in this one's pending
	// limit: the assistant's limit leaves out the user's management MCP
	// proposals, which count apart, under their own binding.
	Apart string `json:"-"`
}

// ProposalBinding is one session binding a decision may match, with the
// audit prefix of a decision on a proposal made under it.
type ProposalBinding struct {
	Value, Audit string
}

func migrateAskAIProposals(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_ask_ai_proposals(
 id TEXT PRIMARY KEY CHECK(id ~ '^askp_[0-9a-f]{32}$'),
 actor TEXT NOT NULL CHECK(length(actor) BETWEEN 1 AND 128),
 session_binding TEXT NOT NULL CHECK(session_binding ~ '^[0-9a-f]{64}$'),
 action TEXT NOT NULL CHECK(action IN('key_create','key_revoke','team_create','budget_set','team_member_add','team_member_remove')),
 method TEXT NOT NULL CHECK(method IN('POST','PUT')),
 path TEXT NOT NULL CHECK(path LIKE '/api/admin/%' AND length(path)<=256),
 body JSONB CHECK(body IS NULL OR (jsonb_typeof(body)='object' AND octet_length(body::text)<=16384)),
 card JSONB NOT NULL CHECK(jsonb_typeof(card)='object' AND octet_length(card::text)<=16384),
 state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN('pending','executing','executed','failed','cancelled')),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 expires_at TIMESTAMPTZ NOT NULL,
 decided_at TIMESTAMPTZ,
 result_status INT CHECK(result_status IS NULL OR result_status BETWEEN 100 AND 599),
 request_id TEXT NOT NULL CHECK(length(request_id)<=256),
 decision_request_id TEXT CHECK(decision_request_id IS NULL OR length(decision_request_id)<=256),
 CHECK(expires_at>created_at));
CREATE INDEX gateway_ask_ai_proposals_actor_idx ON gateway_ask_ai_proposals(actor,state,expires_at);
CREATE INDEX gateway_ask_ai_proposals_expiry_idx ON gateway_ask_ai_proposals(expires_at);
INSERT INTO gateway_schema_migrations(version) VALUES(129)`)
	return err
}

// askProposalRetention is how long decided and expired proposals stay for
// inspection before a later proposal removes them. The audit rows stay.
const askProposalRetention = "7 days"

// CreateAskProposal stores a pending proposal that expires ttl after the
// database clock's now. An actor may hold at most maxPending live ones.
func (s *Store) CreateAskProposal(ctx context.Context, p AskProposal, ttl time.Duration, maxPending int) (AskProposal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return p, err
	}
	defer tx.Rollback(ctx)
	// Bounded housekeeping: old rows go a hundred at a time, so the table
	// cannot grow without limit and no single insert pays for a backlog.
	if _, err := tx.Exec(ctx, `DELETE FROM gateway_ask_ai_proposals WHERE id IN (SELECT id FROM gateway_ask_ai_proposals WHERE expires_at < now() - $1::interval LIMIT 100)`, askProposalRetention); err != nil {
		return p, err
	}
	// Serialize one actor's inserts so the pending count is exact.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('gateway_ask_ai_proposals:'||$1, 0))`, p.Actor); err != nil {
		return p, err
	}
	// An origin's proposals count under its own binding; the assistant's
	// count across the actor's sessions, leaving the origins' apart, so
	// neither can fill the other's limit.
	var pending int
	count := `SELECT count(*) FROM gateway_ask_ai_proposals WHERE actor=$1 AND state='pending' AND expires_at>now() AND session_binding<>$2`
	other := p.Apart
	if p.Origin != "" {
		count, other = `SELECT count(*) FROM gateway_ask_ai_proposals WHERE actor=$1 AND state='pending' AND expires_at>now() AND session_binding=$2`, p.Binding
	}
	if err := tx.QueryRow(ctx, count, p.Actor, other).Scan(&pending); err != nil {
		return p, err
	}
	var body any
	if len(p.Body) > 0 {
		body = string(p.Body)
	}
	if p.Origin != "" {
		// The same change, proposed again while the first waits (a retried
		// call, a client that lost the answer), is that proposal: the
		// actor's inserts are serialized above, so the lookup is exact.
		var existing AskProposal
		err := tx.QueryRow(ctx, `SELECT id,state,created_at,expires_at FROM gateway_ask_ai_proposals WHERE actor=$1 AND session_binding=$2 AND action=$3 AND method=$4 AND path=$5 AND body IS NOT DISTINCT FROM $6::jsonb AND state='pending' AND expires_at>now() ORDER BY created_at LIMIT 1`,
			p.Actor, p.Binding, p.Action, p.Method, p.Path, body).Scan(&existing.ID, &existing.State, &existing.CreatedAt, &existing.ExpiresAt)
		if err == nil {
			p.ID, p.State, p.CreatedAt, p.ExpiresAt, p.Reused = existing.ID, existing.State, existing.CreatedAt, existing.ExpiresAt, true
			return p, tx.Commit(ctx)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return p, err
		}
	}
	if pending >= maxPending {
		return p, ErrAskProposalLimit
	}
	err = tx.QueryRow(ctx, `INSERT INTO gateway_ask_ai_proposals(id,actor,session_binding,action,method,path,body,card,expires_at,request_id)
 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8::jsonb,now()+$9*interval '1 second',$10) RETURNING state,created_at,expires_at`,
		p.ID, p.Actor, p.Binding, p.Action, p.Method, p.Path, body, string(p.Card), int64(ttl/time.Second), p.RequestID).Scan(&p.State, &p.CreatedAt, &p.ExpiresAt)
	if err != nil {
		return p, err
	}
	if p.Origin != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, p.Origin+"."+p.Action+".propose", p.ID, p.Actor, p.RequestID); err != nil {
			return p, err
		}
	}
	return p, tx.Commit(ctx)
}

// lockAskProposal reads a proposal for a decision by its owner, under one
// of the bindings the decision may match, and returns the audit prefix of
// that binding. Another actor's proposal, or one made under another
// binding, is not found; a decided one or one past its expiry on the
// database clock is refused.
func lockAskProposal(ctx context.Context, tx pgx.Tx, id, actor string, bindings []ProposalBinding) (AskProposal, string, error) {
	p := AskProposal{ID: id}
	var body []byte
	var expired bool
	err := tx.QueryRow(ctx, `SELECT actor,session_binding,action,method,path,body,card,state,created_at,expires_at,expires_at<=now() FROM gateway_ask_ai_proposals WHERE id=$1 FOR UPDATE`, id).
		Scan(&p.Actor, &p.Binding, &p.Action, &p.Method, &p.Path, &body, &p.Card, &p.State, &p.CreatedAt, &p.ExpiresAt, &expired)
	audit := ""
	for _, b := range bindings {
		if err == nil && b.Value == p.Binding && audit == "" {
			audit = b.Audit
		}
	}
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (p.Actor != actor || audit == "") {
		return AskProposal{}, "", ErrAskProposalNotFound
	}
	if err != nil {
		return AskProposal{}, "", err
	}
	p.Body = body
	if p.State != "pending" {
		return p, audit, ErrAskProposalDecided
	}
	if expired {
		return p, audit, ErrAskProposalExpired
	}
	return p, audit, nil
}

// ClaimAskProposal moves the owner's pending, unexpired proposal to
// executing and audits the confirmation, in one transaction. It succeeds
// at most once per proposal: a second confirmation, a replay or a
// concurrent click finds it decided.
func (s *Store) ClaimAskProposal(ctx context.Context, id, actor, requestID string, bindings []ProposalBinding) (AskProposal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AskProposal{}, err
	}
	defer tx.Rollback(ctx)
	p, audit, err := lockAskProposal(ctx, tx, id, actor, bindings)
	if err != nil {
		return p, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_ask_ai_proposals SET state='executing',decided_at=now(),decision_request_id=$2 WHERE id=$1`, id, requestID); err != nil {
		return p, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, audit+"."+p.Action+".confirm", id, actor, requestID); err != nil {
		return p, err
	}
	p.State = "executing"
	return p, tx.Commit(ctx)
}

// FinishAskProposal records the status the confirmed request answered.
// The proposal stays decided either way: a failed change is proposed again.
func (s *Store) FinishAskProposal(ctx context.Context, id string, status int) error {
	state := "failed"
	if status >= 200 && status < 300 {
		state = "executed"
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_ask_ai_proposals SET state=$2,result_status=$3 WHERE id=$1 AND state='executing'`, id, state, status)
	return err
}

// CancelAskProposal declines the owner's pending proposal and audits it.
func (s *Store) CancelAskProposal(ctx context.Context, id, actor, requestID string, bindings []ProposalBinding) (AskProposal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AskProposal{}, err
	}
	defer tx.Rollback(ctx)
	p, audit, err := lockAskProposal(ctx, tx, id, actor, bindings)
	// An expired proposal can still be dismissed: nothing runs either way.
	if err != nil && !errors.Is(err, ErrAskProposalExpired) {
		return p, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_ask_ai_proposals SET state='cancelled',decided_at=now(),decision_request_id=$2 WHERE id=$1`, id, requestID); err != nil {
		return p, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, audit+"."+p.Action+".cancel", id, actor, requestID); err != nil {
		return p, err
	}
	p.State = "cancelled"
	return p, tx.Commit(ctx)
}

// AskProposalState reads a proposal's state and recorded result for its
// owner, without locking (tests and the console's status refresh).
func (s *Store) AskProposalState(ctx context.Context, id, actor string) (string, int, error) {
	var state string
	var status *int
	err := s.pool.QueryRow(ctx, `SELECT state,result_status FROM gateway_ask_ai_proposals WHERE id=$1 AND actor=$2`, id, actor).Scan(&state, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrAskProposalNotFound
	}
	if status == nil {
		return state, 0, err
	}
	return state, *status, err
}

// ListAskProposals lists the actor's pending, unexpired proposals made
// under one binding, oldest first: what waits for that user's decision.
func (s *Store) ListAskProposals(ctx context.Context, actor, binding string, limit int) ([]AskProposal, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,action,method,path,body,card,state,created_at,expires_at FROM gateway_ask_ai_proposals WHERE actor=$1 AND session_binding=$2 AND state='pending' AND expires_at>now() ORDER BY created_at,id LIMIT $3`, actor, binding, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AskProposal{}
	for rows.Next() {
		var p AskProposal
		var body []byte
		if err := rows.Scan(&p.ID, &p.Action, &p.Method, &p.Path, &body, &p.Card, &p.State, &p.CreatedAt, &p.ExpiresAt); err != nil {
			return nil, err
		}
		p.Body = body
		out = append(out, p)
	}
	return out, rows.Err()
}
