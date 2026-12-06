package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// MCP execution chain (mcp_execution_chain): the tamper-evidence
// design applied to the MCP execution trail, with its own chain because the
// trail has its own lifecycle and retention. A record is sealed once closed
// (it never changes after that):
//
//	row_hash   = SHA-256(domain || "mcp.execution.v1" || length-prefixed record fields)
//	chain_hash = SHA-256(domain || "mcp.chain.v1"     || previous chain_hash || seq || row_hash)
//
// The domain is the product's, or the earlier one below the chain's recorded
// cutover (chain_domain.go).
//
// The record holds no arguments, results or credentials (only sizes, the
// credential class and identifiers), and the chain adds only hashes. One
// sealer runs at a time (advisory lock 714662132 plus the head row). The
// retention prune, with the chain on, removes only a verified contiguous
// sealed prefix, records a checkpoint that becomes the anchor, and attests it
// with an mcp_execution_chain.checkpoint row in the identity audit, which the
// main audit chain seals: replacing the anchor also needs a rewrite of the
// main chain. As with the main chain, seals carry no secret key; a writer
// with database access who rebuilds the whole chain is caught only against
// values kept outside the database (each seal logs the head).

const mcpChainLockKey = 714662132

const mcpChainCheckpointAction = "mcp_execution_chain.checkpoint"

// v191: the chain columns and head.
func migrateMCPExecutionChain(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=191)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_mcp_executions ADD COLUMN chain_seq BIGINT, ADD COLUMN chain_hash BYTEA, ADD CONSTRAINT gateway_mcp_executions_chain_check CHECK((chain_seq IS NULL)=(chain_hash IS NULL) AND (chain_seq IS NULL OR (chain_seq>0 AND length(chain_hash)=32))) NOT VALID;
CREATE UNIQUE INDEX gateway_mcp_executions_chain_idx ON gateway_mcp_executions(chain_seq) WHERE chain_seq IS NOT NULL;
CREATE INDEX gateway_mcp_executions_unsealed_idx ON gateway_mcp_executions(ended_at,id) WHERE chain_seq IS NULL AND ended_at IS NOT NULL;
CREATE TABLE gateway_mcp_execution_chain(
 id SMALLINT PRIMARY KEY CHECK(id=1),
 seq BIGINT NOT NULL CHECK(seq>=0),
 chain_hash BYTEA NOT NULL CHECK(length(chain_hash)=32),
 anchor_seq BIGINT NOT NULL CHECK(anchor_seq>=0 AND anchor_seq<=seq),
 anchor_hash BYTEA NOT NULL CHECK(length(anchor_hash)=32),
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 sealed_at TIMESTAMPTZ);
CREATE TABLE gateway_mcp_execution_chain_checkpoints(
 id BIGSERIAL PRIMARY KEY,
 kind TEXT NOT NULL CHECK(kind IN('genesis','purge')),
 through_seq BIGINT NOT NULL CHECK(through_seq>=0),
 chain_hash BYTEA NOT NULL CHECK(length(chain_hash)=32),
 purged BIGINT NOT NULL DEFAULT 0 CHECK(purged>=0),
 request_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
INSERT INTO gateway_schema_migrations(version) VALUES(191)`)
	return err
}

const mcpChainColumns = `id,request_id,trace_id,surface,operation,server_id,server_kind,COALESCE(tool_name,''),COALESCE(schema_sha256,''),key_id,team_id,user_id,credential_source,session_id,subject_issuer,subject,COALESCE(idempotency_sha256,''),arguments_bytes,result_bytes,state,sent,http_status,COALESCE(error_code,''),tool_error,started_at,ended_at,protocol_version,upstream_protocol_version,chain_seq,chain_hash`

type mcpChainRow struct {
	fields    [28]any
	ID        string
	StartedAt time.Time
	Seq       *int64
	Hash      []byte
}

func scanMCPChainRow(rows pgx.Rows) (mcpChainRow, error) {
	var r mcpChainRow
	var (
		requestID, traceID, surface, operation, serverID, serverKind, tool, schema, keyID, teamID, userID, credential, session, issuer, subject, idem, state, errorCode, protocol, upstream string
		argsBytes                                                                                                                                                                           int
		resultBytes, status                                                                                                                                                                 *int
		sent                                                                                                                                                                                bool
		toolError                                                                                                                                                                           *bool
		ended                                                                                                                                                                               *time.Time
	)
	err := rows.Scan(&r.ID, &requestID, &traceID, &surface, &operation, &serverID, &serverKind, &tool, &schema, &keyID, &teamID, &userID, &credential, &session, &issuer, &subject, &idem, &argsBytes, &resultBytes, &state, &sent, &status, &errorCode, &toolError, &r.StartedAt, &ended, &protocol, &upstream, &r.Seq, &r.Hash)
	r.fields = [28]any{r.ID, requestID, traceID, surface, operation, serverID, serverKind, tool, schema, keyID, teamID, userID, credential, session, issuer, subject, idem, argsBytes, resultBytes, state, sent, status, errorCode, toolError, r.StartedAt, ended, protocol, upstream}
	return r, err
}

// mcpRowHash covers every stored field of the record, each length-prefixed;
// absent optional values hash differently from zero values.
func mcpRowHash(r mcpChainRow, domain string) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "mcp.execution.v1"))
	for _, f := range r.fields {
		switch v := f.(type) {
		case string:
			chainField(h, []byte(v))
		case int:
			chainField(h, chainInt(int64(v)))
		case *int:
			if v == nil {
				chainField(h, nil)
			} else {
				chainField(h, append([]byte{1}, chainInt(int64(*v))...))
			}
		case bool:
			if v {
				chainField(h, []byte{1})
			} else {
				chainField(h, []byte{0})
			}
		case *bool:
			switch {
			case v == nil:
				chainField(h, nil)
			case *v:
				chainField(h, []byte{1, 1})
			default:
				chainField(h, []byte{1, 0})
			}
		case time.Time:
			chainField(h, chainInt(v.UnixMicro()))
		case *time.Time:
			if v == nil {
				chainField(h, nil)
			} else {
				chainField(h, append([]byte{1}, chainInt(v.UnixMicro())...))
			}
		}
	}
	return h.Sum(nil)
}

func mcpChainLink(prev []byte, seq int64, rowHash []byte, domain string) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "mcp.chain.v1"))
	_, _ = h.Write(prev)
	_, _ = h.Write(chainInt(seq))
	_, _ = h.Write(rowHash)
	return h.Sum(nil)
}

func lockMCPChainHead(ctx context.Context, tx pgx.Tx) (auditChainHead, bool, error) {
	var h auditChainHead
	err := tx.QueryRow(ctx, `SELECT seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq,domain_version FROM gateway_mcp_execution_chain_head WHERE id=1 FOR UPDATE`).Scan(&h.Seq, &h.Hash, &h.AnchorSeq, &h.AnchorHash, &h.Cutover, &h.DomainVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	if err == nil {
		err = checkChainDomainVersion(h)
	}
	return h, err == nil, err
}

// SealMCPExecutionChain seals at most batch closed, unsealed records in
// (ended_at, id) order. The first call creates the genesis, so turning the
// flag on later seals the closed history first.
func (s *Store) SealMCPExecutionChain(ctx context.Context, batch int, requestID string) (AuditChainSeal, error) {
	out := AuditChainSeal{}
	if batch < 1 || batch > 5000 {
		return out, errors.New("MCP chain batch must be 1-5000")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// The database ends the batch with the caller's bound (the sealer's
	// background step); a sealer that cannot take its row locks at once
	// gives way and seals on its next tick.
	if err = setLocalStepBounds(ctx, tx, backgroundLockWait); err != nil {
		return out, err
	}
	var locked bool
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, mcpChainLockKey).Scan(&locked); err != nil {
		return out, err
	}
	if !locked {
		out.Skipped = "busy"
		return out, nil
	}
	head, ok, err := lockMCPChainHead(ctx, tx)
	if err != nil {
		return out, err
	}
	if !ok {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_execution_chain_head(id,seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq) VALUES(1,0,$1,0,$1,1)`, auditChainGenesis); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_execution_chain_checkpoints(kind,through_seq,chain_hash,request_id) VALUES('genesis',0,$1,$2)`, auditChainGenesis, requestID); err != nil {
			return out, err
		}
		first := int64(1)
		head = auditChainHead{Hash: auditChainGenesis, AnchorHash: auditChainGenesis, Cutover: &first}
		out.Started = true
	}
	rows, err := tx.Query(ctx, `SELECT `+mcpChainColumns+` FROM gateway_mcp_executions WHERE chain_seq IS NULL AND ended_at IS NOT NULL ORDER BY ended_at,id LIMIT $1 FOR UPDATE`, batch)
	if err != nil {
		return out, err
	}
	var pending []mcpChainRow
	for rows.Next() {
		r, e := scanMCPChainRow(rows)
		if e != nil {
			rows.Close()
			return out, e
		}
		pending = append(pending, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	// The cutover is recorded with the first entry this release seals, never
	// on a tick with nothing to seal.
	if len(pending) > 0 {
		if err = recordChainCutover(ctx, tx, "gateway_mcp_execution_chain_head", &head); err != nil {
			return out, err
		}
	}
	ids, seqs, hashes := []string{}, []int64{}, [][]byte{}
	prev, seq := head.Hash, head.Seq
	for _, r := range pending {
		seq++
		d := chainDomainFor(seq, head.Cutover)
		prev = mcpChainLink(prev, seq, mcpRowHash(r, d), d)
		ids, seqs, hashes = append(ids, r.ID), append(seqs, seq), append(hashes, prev)
	}
	if len(pending) > 0 {
		tag, e := tx.Exec(ctx, `UPDATE gateway_mcp_executions a SET chain_seq=v.seq,chain_hash=v.h FROM unnest($1::text[],$2::bigint[],$3::bytea[]) v(id,seq,h) WHERE a.id=v.id AND a.chain_seq IS NULL`, ids, seqs, hashes)
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != int64(len(ids)) {
			return out, errors.New("MCP execution records changed while sealing")
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_execution_chain_head SET seq=$1,chain_hash=$2,sealed_at=clock_timestamp() WHERE id=1`, seq, prev); err != nil {
			return out, err
		}
	}
	out.Sealed, out.HeadSeq, out.Head = len(pending), seq, hex.EncodeToString(prev)
	return out, tx.Commit(ctx)
}

// MCPChainReport is the MCP part of an audit verification.
type MCPChainReport struct {
	Status       string             `json:"status"`
	VerifiedRows int64              `json:"verified_rows"`
	HeadSeq      int64              `json:"head_seq"`
	HeadHash     string             `json:"head_hash"`
	AnchorSeq    int64              `json:"anchor_seq"`
	AnchorHash   string             `json:"anchor_hash"`
	Unsealed     int64              `json:"unsealed"`
	Open         int64              `json:"open"`
	Failure      *AuditChainFailure `json:"failure"`
	VerifiedAt   time.Time          `json:"verified_at"`
}

// VerifyMCPExecutionChain recomputes every seal after the anchor in one
// repeatable-read snapshot and reports the first failure: a missing or
// duplicate sequence (a deleted or re-inserted record), an altered record,
// a tail shorter than the head, an anchor that differs from the newest
// checkpoint or is not attested in the identity audit, or a sealed record
// at or below the anchor.
func (s *Store) VerifyMCPExecutionChain(ctx context.Context) (MCPChainReport, error) {
	out := MCPChainReport{Status: "not_started"}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err = relaxStatementTimeout(ctx, tx); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp(),(SELECT count(*) FROM gateway_mcp_executions WHERE chain_seq IS NULL AND ended_at IS NOT NULL),(SELECT count(*) FROM gateway_mcp_executions WHERE ended_at IS NULL)`).Scan(&out.VerifiedAt, &out.Unsealed, &out.Open); err != nil {
		return out, err
	}
	var head auditChainHead
	err = tx.QueryRow(ctx, `SELECT seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq,domain_version FROM gateway_mcp_execution_chain_head WHERE id=1`).Scan(&head.Seq, &head.Hash, &head.AnchorSeq, &head.AnchorHash, &head.Cutover, &head.DomainVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		var sealed bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_mcp_executions WHERE chain_seq IS NOT NULL)`).Scan(&sealed); err != nil {
			return out, err
		}
		if sealed {
			out.Status = "tampered"
			out.Failure = &AuditChainFailure{Kind: "head_missing", Detail: "sealed MCP records exist but the chain head is gone"}
		}
		return out, nil
	}
	if err == nil {
		err = checkChainDomainVersion(head)
	}
	if err != nil {
		return out, err
	}
	out.HeadSeq, out.HeadHash, out.AnchorSeq, out.AnchorHash = head.Seq, hex.EncodeToString(head.Hash), head.AnchorSeq, hex.EncodeToString(head.AnchorHash)
	out.Failure, err = verifyMCPChainAnchor(ctx, tx, head)
	if err != nil {
		return out, err
	}
	if out.Failure == nil {
		var below *int64
		if err = tx.QueryRow(ctx, `SELECT max(chain_seq) FROM gateway_mcp_executions WHERE chain_seq<=$1`, head.AnchorSeq).Scan(&below); err != nil {
			return out, err
		}
		if below != nil {
			out.Failure = &AuditChainFailure{Kind: "below_anchor", Seq: *below, Detail: "a sealed MCP record sits at or below the anchor, where every record was purged"}
		}
	}
	if out.Failure == nil {
		out.VerifiedRows, out.Failure, err = verifyMCPChainRows(ctx, tx, head)
		if err != nil {
			return out, err
		}
	}
	out.Status = "ok"
	if out.Failure != nil {
		out.Status = "tampered"
	}
	return out, nil
}

func verifyMCPChainAnchor(ctx context.Context, tx pgx.Tx, head auditChainHead) (*AuditChainFailure, error) {
	var through int64
	var hash []byte
	err := tx.QueryRow(ctx, `SELECT through_seq,chain_hash FROM gateway_mcp_execution_chain_checkpoints ORDER BY id DESC LIMIT 1`).Scan(&through, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err != nil || through != head.AnchorSeq || !bytes.Equal(hash, head.AnchorHash) {
		return &AuditChainFailure{Kind: "anchor_mismatch", Seq: head.AnchorSeq, Detail: "the MCP chain anchor differs from its newest checkpoint"}, nil
	}
	if head.AnchorSeq == 0 {
		return nil, nil
	}
	var attested string
	err = tx.QueryRow(ctx, `SELECT target_id FROM gateway_identity_audit WHERE action=$1 ORDER BY id DESC LIMIT 1`, mcpChainCheckpointAction).Scan(&attested)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// The attestation is an ordinary audit row: once the audit chain
		// purged history, it may be gone with it. That is retention, not
		// tampering; an attestation that is present must still match.
		var mainAnchor int64
		if e := tx.QueryRow(ctx, `SELECT COALESCE((SELECT anchor_seq FROM gateway_audit_chain_head WHERE id=1),0)`).Scan(&mainAnchor); e != nil {
			return nil, e
		}
		if mainAnchor > 0 {
			return nil, nil
		}
	}
	if attested != auditChainCheckpointTarget(head.AnchorSeq, head.AnchorHash) {
		return &AuditChainFailure{Kind: "anchor_unattested", Seq: head.AnchorSeq, Detail: "no identity audit row attests the current MCP chain anchor"}, nil
	}
	return nil, nil
}

func verifyMCPChainRows(ctx context.Context, tx pgx.Tx, head auditChainHead) (int64, *AuditChainFailure, error) {
	rows, err := tx.Query(ctx, `SELECT `+mcpChainColumns+` FROM gateway_mcp_executions WHERE chain_seq>$1 ORDER BY chain_seq`, head.AnchorSeq)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	prev, expected, verified := head.AnchorHash, head.AnchorSeq+1, int64(0)
	for rows.Next() {
		r, e := scanMCPChainRow(rows)
		if e != nil {
			return verified, nil, e
		}
		seq := *r.Seq
		switch {
		case seq < expected:
			return verified, &AuditChainFailure{Kind: "duplicate", Seq: seq, Source: "mcp", Detail: "two MCP records carry the same sequence number"}, nil
		case seq > expected:
			return verified, &AuditChainFailure{Kind: "missing", Seq: expected, Source: "mcp", Detail: "a sealed MCP record is missing from the chain"}, nil
		case seq > head.Seq:
			return verified, &AuditChainFailure{Kind: "beyond_head", Seq: seq, Source: "mcp", Detail: "a sealed MCP record is newer than the recorded head"}, nil
		}
		d := chainDomainFor(seq, head.Cutover)
		link := mcpChainLink(prev, seq, mcpRowHash(r, d), d)
		if !bytes.Equal(link, r.Hash) {
			return verified, &AuditChainFailure{Kind: "altered", Seq: seq, Source: "mcp", Detail: "the MCP record or its position no longer matches its seal: " + r.ID}, nil
		}
		prev, expected, verified = link, expected+1, verified+1
	}
	if err = rows.Err(); err != nil {
		return verified, nil, err
	}
	if expected-1 != head.Seq {
		return verified, &AuditChainFailure{Kind: "missing", Seq: expected, Source: "mcp", Detail: "sealed MCP records at the end of the chain are missing"}, nil
	}
	if !bytes.Equal(prev, head.Hash) {
		return verified, &AuditChainFailure{Kind: "head_mismatch", Seq: head.Seq, Source: "mcp", Detail: "the recorded MCP head differs from the recomputed chain"}, nil
	}
	return verified, nil, nil
}

// PruneMCPExecutionChain is the retention prune while the chain is on: it
// deletes at most batch sealed records of a verified contiguous prefix older
// than retention, moves the anchor with a checkpoint attested in the
// identity audit, and deletes open records that never closed and are older
// than retention. A prefix that does not verify is kept and
// ErrAuditChainBroken returned, so tampering is never purged away.
func (s *Store) PruneMCPExecutionChain(ctx context.Context, retention time.Duration, batch int, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, mcpChainLockKey); err != nil {
		return 0, err
	}
	var cutoff time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()-make_interval(secs=>$1)`, retention.Seconds()).Scan(&cutoff); err != nil {
		return 0, err
	}
	open, err := tx.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE id IN (SELECT id FROM gateway_mcp_executions WHERE ended_at IS NULL AND chain_seq IS NULL AND started_at<$1 ORDER BY started_at LIMIT $2)`, cutoff, batch)
	if err != nil {
		return 0, err
	}
	head, ok, err := lockMCPChainHead(ctx, tx)
	if err != nil {
		return 0, err
	}
	purged := int64(0)
	if ok {
		// A forged anchor is never purged from: the same anchor checks as
		// verification run first.
		failure, err := verifyMCPChainAnchor(ctx, tx, head)
		if err != nil {
			return 0, err
		}
		var below *int64
		if err = tx.QueryRow(ctx, `SELECT max(chain_seq) FROM gateway_mcp_executions WHERE chain_seq<=$1`, head.AnchorSeq).Scan(&below); err != nil {
			return 0, err
		}
		if failure != nil || below != nil {
			return 0, ErrAuditChainBroken
		}
		rows, err := tx.Query(ctx, `SELECT `+mcpChainColumns+` FROM gateway_mcp_executions WHERE chain_seq>$1 ORDER BY chain_seq LIMIT $2`, head.AnchorSeq, batch+1)
		if err != nil {
			return 0, err
		}
		prev, expected := head.AnchorHash, head.AnchorSeq+1
		var ids []string
		for rows.Next() {
			r, e := scanMCPChainRow(rows)
			if e != nil {
				rows.Close()
				return 0, e
			}
			// The first record that stays is verified too: one edited to
			// look young never stops the purge silently.
			d := chainDomainFor(*r.Seq, head.Cutover)
			link := mcpChainLink(prev, *r.Seq, mcpRowHash(r, d), d)
			if *r.Seq != expected || !bytes.Equal(link, r.Hash) {
				rows.Close()
				return 0, ErrAuditChainBroken
			}
			if !r.StartedAt.Before(cutoff) || len(ids) == batch {
				break
			}
			ids, prev, expected = append(ids, r.ID), link, expected+1
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return 0, err
		}
		if len(ids) > 0 {
			through := expected - 1
			tag, e := tx.Exec(ctx, `DELETE FROM gateway_mcp_executions WHERE id=ANY($1)`, ids)
			if e != nil {
				return 0, e
			}
			purged = tag.RowsAffected()
			if _, err = tx.Exec(ctx, `UPDATE gateway_mcp_execution_chain_head SET anchor_seq=$1,anchor_hash=$2 WHERE id=1`, through, prev); err != nil {
				return 0, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_mcp_execution_chain_checkpoints(kind,through_seq,chain_hash,purged,request_id) VALUES('purge',$1,$2,$3,$4)`, through, prev, purged, requestID); err != nil {
				return 0, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,'system:mcp-execution-retention',$3)`, mcpChainCheckpointAction, auditChainCheckpointTarget(through, prev), requestID); err != nil {
				return 0, err
			}
		}
	}
	return open.RowsAffected() + purged, tx.Commit(ctx)
}
