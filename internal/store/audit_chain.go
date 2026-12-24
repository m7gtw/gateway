package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Audit tamper evidence. Every committed row of the two audit tables is
// sealed into one hash chain:
//
//	row_hash   = SHA-256(domain || "audit.row.v1"   || length-prefixed canonical row)
//	chain_hash = SHA-256(domain || "audit.chain.v1" || previous chain_hash || seq || row_hash)
//
// The domain is the product's, or the earlier one below the chain's recorded
// cutover (chain_domain.go).
//
// The seal is written by one sealer at a time (advisory lock 714662131 plus
// the head row), after the writer committed, so the 96 writer transactions
// never wait on a global lock and the chain order is the seal order: no gap
// from a rolled-back writer, no duplicate under parallel writers. A row is
// covered once sealed; until then it is reported as unsealed, never as
// verified. The retention purge takes the same lock and removes only a
// verified, contiguous prefix of the chain, then records a checkpoint whose
// hash becomes the new anchor and appends it to the chain itself as a sealed
// audit_chain.checkpoint row, so verification after a purge starts from a
// value the remaining chain attests: moving the anchor or deleting history
// below it needs a rewrite of every later seal. The chain detects an edit,
// deletion or reordering made without rewriting every later seal and the
// head. Seals carry no secret key, so a writer with database access can
// compute valid seals: one that rebuilds the chain, or deletes history and
// appends a forged checkpoint row for a new anchor, is caught only against
// values kept outside the database (logged at every seal and checkpoint):
// VerifyAuditChain's Expect checks a kept (seq, hash) pair and ExpectAnchor
// requires the current anchor to be a kept checkpoint.

const auditChainLockKey = 714662131

var ErrAuditChainBroken = errors.New("audit chain verification failed")

func migrateAuditChain(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=144)`).Scan(&exists); e != nil || exists {
		return e
	}
	// Every existing row gets NULL in both columns, which satisfies the check;
	// NOT VALID skips a validation scan under the ACCESS EXCLUSIVE lock, and
	// the check still applies to every new or updated row.
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_identity_audit ADD COLUMN chain_seq BIGINT, ADD COLUMN chain_hash BYTEA, ADD CONSTRAINT gateway_identity_audit_chain_check CHECK((chain_seq IS NULL)=(chain_hash IS NULL) AND (chain_seq IS NULL OR (chain_seq>0 AND length(chain_hash)=32))) NOT VALID;
	ALTER TABLE gateway_control_audit ADD COLUMN chain_seq BIGINT, ADD COLUMN chain_hash BYTEA, ADD CONSTRAINT gateway_control_audit_chain_check CHECK((chain_seq IS NULL)=(chain_hash IS NULL) AND (chain_seq IS NULL OR (chain_seq>0 AND length(chain_hash)=32))) NOT VALID;
	CREATE UNIQUE INDEX gateway_identity_audit_chain_idx ON gateway_identity_audit(chain_seq) WHERE chain_seq IS NOT NULL;
	CREATE UNIQUE INDEX gateway_control_audit_chain_idx ON gateway_control_audit(chain_seq) WHERE chain_seq IS NOT NULL;
	CREATE INDEX gateway_identity_audit_unsealed_idx ON gateway_identity_audit(occurred_at,id) WHERE chain_seq IS NULL;
	CREATE INDEX gateway_control_audit_unsealed_idx ON gateway_control_audit(occurred_at,id) WHERE chain_seq IS NULL;
	CREATE TABLE gateway_audit_chain(
		id SMALLINT PRIMARY KEY CHECK(id=1),
		seq BIGINT NOT NULL CHECK(seq>=0),
		chain_hash BYTEA NOT NULL CHECK(length(chain_hash)=32),
		anchor_seq BIGINT NOT NULL CHECK(anchor_seq>=0 AND anchor_seq<=seq),
		anchor_hash BYTEA NOT NULL CHECK(length(anchor_hash)=32),
		started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
		sealed_at TIMESTAMPTZ,
		last_verified_at TIMESTAMPTZ,
		last_verify_status TEXT NOT NULL DEFAULT '' CHECK(last_verify_status IN('','ok','tampered')),
		last_verify_rows BIGINT NOT NULL DEFAULT 0,
		last_verify_failure JSONB CHECK(last_verify_failure IS NULL OR jsonb_typeof(last_verify_failure)='object'));
	CREATE TABLE gateway_audit_chain_checkpoints(
		id BIGSERIAL PRIMARY KEY,
		kind TEXT NOT NULL CHECK(kind IN('genesis','purge')),
		through_seq BIGINT NOT NULL CHECK(through_seq>=0),
		chain_hash BYTEA NOT NULL CHECK(length(chain_hash)=32),
		purged BIGINT NOT NULL DEFAULT 0 CHECK(purged>=0),
		request_id TEXT NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
	INSERT INTO gateway_schema_migrations(version) VALUES(144)`)
	return e
}

// auditChainRow is one audit row in its canonical form.
type auditChainRow struct {
	KeyOwnership []byte
	Source       string
	ID           int64
	OccurredAt   time.Time
	Action       string
	TargetID     string
	Actor        string
	RequestID    string
	Version      *int64
	Seq          *int64
	ChainHash    []byte
}

func chainField(h interface{ Write([]byte) (int, error) }, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	_, _ = h.Write(n[:])
	_, _ = h.Write(b)
}

func chainInt(v int64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(v)) // #nosec G115 -- the chain hashes the int64's two's-complement bytes
	return b[:]
}

// auditRowHash covers every stored field of the row, including its source
// table and id, with each field length-prefixed so no two rows collide by
// moving bytes between fields. Timestamps use the stored microseconds.
func auditRowHash(r auditChainRow, domain string) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "audit.row.v1"))
	chainField(h, []byte(r.Source))
	chainField(h, chainInt(r.ID))
	chainField(h, chainInt(r.OccurredAt.UnixMicro()))
	chainField(h, []byte(r.Action))
	chainField(h, []byte(r.TargetID))
	chainField(h, []byte(r.Actor))
	chainField(h, []byte(r.RequestID))
	if r.Version == nil {
		chainField(h, nil)
	} else {
		chainField(h, append([]byte{1}, chainInt(*r.Version)...))
	}
	if r.KeyOwnership != nil {
		chainField(h, r.KeyOwnership)
	}
	return h.Sum(nil)
}

func auditChainLink(prev []byte, seq int64, rowHash []byte, domain string) []byte {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "audit.chain.v1"))
	_, _ = h.Write(prev)
	_, _ = h.Write(chainInt(seq))
	_, _ = h.Write(rowHash)
	return h.Sum(nil)
}

var auditChainGenesis = make([]byte, 32)

const auditChainColumns = `source,id,occurred_at,action,target_id,actor,request_id,version,chain_seq,chain_hash,key_ownership`

const auditChainUnion = `(SELECT 'identity'::text AS source,id,occurred_at,action,target_id,actor,request_id,NULL::bigint AS version,chain_seq,chain_hash,key_ownership::text AS key_ownership FROM gateway_identity_audit WHERE %w)
	UNION ALL (SELECT 'control'::text,id,occurred_at,action,target_id,actor,request_id,version,chain_seq,chain_hash,NULL::text FROM gateway_control_audit WHERE %w)`

// auditChainQuery applies where and branch (an ORDER BY ... LIMIT over the
// columns both tables share) inside each table, so each scan uses its own
// index and reads at most the limit, then orders the union with tail.
func auditChainQuery(where, branch, tail string) string {
	// Only fixed predicates from this file reach here; never caller input.
	q := strings.Replace(auditChainUnion, "%w", where+" "+branch, 2)
	return `SELECT ` + auditChainColumns + ` FROM (` + q + `) rows ` + tail
}

func scanAuditChainRow(rows pgx.Rows) (auditChainRow, error) {
	var r auditChainRow
	err := rows.Scan(&r.Source, &r.ID, &r.OccurredAt, &r.Action, &r.TargetID, &r.Actor, &r.RequestID, &r.Version, &r.Seq, &r.ChainHash, &r.KeyOwnership)
	return r, err
}

type auditChainHead struct {
	Seq        int64
	Hash       []byte
	AnchorSeq  int64
	AnchorHash []byte
	// Cutover is the first sequence number sealed under the current domain;
	// nil while every entry so far is an earlier release's.
	Cutover *int64
	// DomainVersion is the newest domain scheme the chain was sealed under
	// (chain_domain.go).
	DomainVersion int16
}

func lockAuditChainHead(ctx context.Context, tx pgx.Tx) (auditChainHead, bool, error) {
	var h auditChainHead
	err := tx.QueryRow(ctx, `SELECT seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq,domain_version FROM gateway_audit_chain_head WHERE id=1 FOR UPDATE`).Scan(&h.Seq, &h.Hash, &h.AnchorSeq, &h.AnchorHash, &h.Cutover, &h.DomainVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false, nil
	}
	if err == nil {
		err = checkChainDomainVersion(h)
	}
	return h, err == nil, err
}

// AuditChainSeal is the outcome of one sealing batch.
type AuditChainSeal struct {
	Skipped string `json:"skipped,omitempty"`
	Started bool   `json:"started,omitempty"`
	Sealed  int    `json:"sealed"`
	HeadSeq int64  `json:"head_seq"`
	Head    string `json:"head_hash"`
}

// SealAuditChain seals at most batch committed, unsealed audit rows in
// (occurred_at, source, id) order. The first call creates the genesis
// checkpoint, so enabling the flag later seals the existing history first.
func (s *Store) SealAuditChain(ctx context.Context, batch int, requestID string) (AuditChainSeal, error) {
	out := AuditChainSeal{}
	if batch < 1 || batch > 5000 {
		return out, errors.New("audit chain batch must be 1-5000")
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
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, auditChainLockKey).Scan(&locked); err != nil {
		return out, err
	}
	if !locked {
		out.Skipped = "busy"
		return out, nil
	}
	head, ok, err := lockAuditChainHead(ctx, tx)
	if err != nil {
		return out, err
	}
	if !ok {
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_audit_chain_head(id,seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq) VALUES(1,0,$1,0,$1,1)`, auditChainGenesis); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_audit_chain_checkpoints(kind,through_seq,chain_hash,request_id) VALUES('genesis',0,$1,$2)`, auditChainGenesis, requestID); err != nil {
			return out, err
		}
		first := int64(1)
		head = auditChainHead{Hash: auditChainGenesis, AnchorHash: auditChainGenesis, Cutover: &first}
		out.Started = true
	}
	rows, err := tx.Query(ctx, auditChainQuery("chain_seq IS NULL", "ORDER BY occurred_at,id LIMIT $1", "ORDER BY occurred_at,source,id LIMIT $1"), batch)
	if err != nil {
		return out, err
	}
	var pending []auditChainRow
	for rows.Next() {
		r, e := scanAuditChainRow(rows)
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
		if err = recordChainCutover(ctx, tx, "gateway_audit_chain_head", &head); err != nil {
			return out, err
		}
	}
	ids := map[string][]int64{}
	seqs := map[string][]int64{}
	hashes := map[string][][]byte{}
	prev, seq := head.Hash, head.Seq
	for _, r := range pending {
		seq++
		d := chainDomainFor(seq, head.Cutover)
		prev = auditChainLink(prev, seq, auditRowHash(r, d), d)
		ids[r.Source] = append(ids[r.Source], r.ID)
		seqs[r.Source] = append(seqs[r.Source], seq)
		hashes[r.Source] = append(hashes[r.Source], prev)
	}
	for source, table := range map[string]string{"identity": "gateway_identity_audit", "control": "gateway_control_audit"} {
		if len(ids[source]) == 0 {
			continue
		}
		tag, e := tx.Exec(ctx, `UPDATE `+table+` a SET chain_seq=v.seq,chain_hash=v.h FROM unnest($1::bigint[],$2::bigint[],$3::bytea[]) v(id,seq,h) WHERE a.id=v.id AND a.chain_seq IS NULL`, ids[source], seqs[source], hashes[source])
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != int64(len(ids[source])) {
			// A row vanished or was sealed between the read and the update:
			// nothing is written, and the next tick reads again.
			return out, errors.New("audit rows changed while sealing")
		}
	}
	if len(pending) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET seq=$1,chain_hash=$2,sealed_at=clock_timestamp() WHERE id=1`, seq, prev); err != nil {
			return out, err
		}
	}
	out.Sealed, out.HeadSeq, out.Head = len(pending), seq, hex.EncodeToString(prev)
	return out, tx.Commit(ctx)
}

// AuditChainFailure is the first inconsistency found.
type AuditChainFailure struct {
	Kind   string `json:"kind"`
	Seq    int64  `json:"seq"`
	Source string `json:"source,omitempty"`
	RowID  int64  `json:"row_id,omitempty"`
	Detail string `json:"detail"`
}

// AuditChainReport is the result of one full verification.
type AuditChainReport struct {
	Status       string             `json:"status"`
	VerifiedRows int64              `json:"verified_rows"`
	HeadSeq      int64              `json:"head_seq"`
	HeadHash     string             `json:"head_hash"`
	AnchorSeq    int64              `json:"anchor_seq"`
	AnchorHash   string             `json:"anchor_hash"`
	Unsealed     int64              `json:"unsealed"`
	Failure      *AuditChainFailure `json:"failure"`
	VerifiedAt   time.Time          `json:"verified_at"`
	Expected     *AuditChainExpect  `json:"expected,omitempty"`
	// ExpectedAnchor: the anchor must equal this kept checkpoint pair.
	ExpectedAnchor *AuditChainExpect `json:"expected_anchor,omitempty"`
}

// AuditChainExpect is a (seq, hash) pair kept outside the database, such as
// the head of an audit_chain_sealed log line. Result is match, mismatch or
// purged (the position is below the anchor and can no longer be checked).
type AuditChainExpect struct {
	Seq    int64  `json:"seq"`
	Hash   string `json:"hash"`
	Result string `json:"result,omitempty"`
}

// AuditChainVerifyOptions: Record stores the result on the head and writes an
// audit_chain.verify row; Expect also checks one externally kept pair.
type AuditChainVerifyOptions struct {
	Record       bool
	RequestID    string
	Expect       *AuditChainExpect
	ExpectAnchor *AuditChainExpect
}

const auditChainCheckpointAction = "audit_chain.checkpoint"

func auditChainCheckpointTarget(seq int64, hash []byte) string {
	return strconv.FormatInt(seq, 10) + ":" + hex.EncodeToString(hash)
}

// VerifyAuditChain recomputes every seal after the anchor in one repeatable
// read snapshot. It reports the first failure: a missing or duplicate
// sequence number (deleted, re-inserted or renumbered row), an altered row or
// seal (edited content, swapped order), a tail shorter than the head, or an
// anchor that disagrees with the newest checkpoint or is not attested by the
// newest sealed checkpoint row, or a sealed row below the anchor. Only ctx
// bounds it: the pool's statement timeout is lifted for this snapshot.
func (s *Store) VerifyAuditChain(ctx context.Context, opts AuditChainVerifyOptions) (AuditChainReport, error) {
	out := AuditChainReport{Status: "not_started"}
	if opts.Expect != nil {
		e := *opts.Expect
		out.Expected = &e
	}
	if opts.ExpectAnchor != nil {
		e := *opts.ExpectAnchor
		out.ExpectedAnchor = &e
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if err = relaxStatementTimeout(ctx, tx); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&out.VerifiedAt); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_identity_audit WHERE chain_seq IS NULL)+(SELECT count(*) FROM gateway_control_audit WHERE chain_seq IS NULL)`).Scan(&out.Unsealed); err != nil {
		return out, err
	}
	var head auditChainHead
	err = tx.QueryRow(ctx, `SELECT seq,chain_hash,anchor_seq,anchor_hash,domain_cutover_seq,domain_version FROM gateway_audit_chain_head WHERE id=1`).Scan(&head.Seq, &head.Hash, &head.AnchorSeq, &head.AnchorHash, &head.Cutover, &head.DomainVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		var sealed bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_identity_audit WHERE chain_seq IS NOT NULL) OR EXISTS(SELECT 1 FROM gateway_control_audit WHERE chain_seq IS NOT NULL)`).Scan(&sealed); err != nil {
			return out, err
		}
		if sealed {
			out.Status = "tampered"
			out.Failure = &AuditChainFailure{Kind: "head_missing", Detail: "sealed audit rows exist but the chain head is gone"}
		}
		if err = tx.Rollback(ctx); err != nil || !opts.Record {
			return out, err
		}
		return out, s.recordAuditChainVerification(ctx, out, opts.RequestID)
	}
	if err == nil {
		err = checkChainDomainVersion(head)
	}
	if err != nil {
		return out, err
	}
	out.HeadSeq, out.HeadHash, out.AnchorSeq, out.AnchorHash = head.Seq, hex.EncodeToString(head.Hash), head.AnchorSeq, hex.EncodeToString(head.AnchorHash)
	out.Failure = verifyAuditChainAnchor(ctx, tx, head)
	if out.Failure == nil {
		out.Failure, err = verifyAuditChainBelowAnchor(ctx, tx, head)
		if err != nil {
			return out, err
		}
	}
	if out.Failure == nil {
		out.Failure = checkAuditChainExpectBounds(out.Expected, head)
	}
	if out.Failure == nil && out.ExpectedAnchor != nil {
		// A forged anchor is never among the logged checkpoints.
		if out.ExpectedAnchor.Seq == head.AnchorSeq && out.ExpectedAnchor.Hash == hex.EncodeToString(head.AnchorHash) {
			out.ExpectedAnchor.Result = "match"
		} else {
			out.ExpectedAnchor.Result = "mismatch"
			out.Failure = &AuditChainFailure{Kind: "anchor_unexpected", Seq: head.AnchorSeq, Detail: "the current anchor is not the externally kept checkpoint"}
		}
	}
	if out.Failure == nil {
		out.VerifiedRows, out.Failure, err = verifyAuditChainRows(ctx, tx, head, out.Expected)
		if err != nil {
			return out, err
		}
	}
	out.Status = "ok"
	if out.Failure != nil {
		out.Status = "tampered"
	}
	if err = tx.Rollback(ctx); err != nil {
		return out, err
	}
	if opts.Record {
		return out, s.recordAuditChainVerification(ctx, out, opts.RequestID)
	}
	return out, nil
}

// verifyAuditChainBelowAnchor: a purge deletes every sealed row up to the
// anchor, so a sealed row at or below it was inserted afterwards.
func verifyAuditChainBelowAnchor(ctx context.Context, tx pgx.Tx, head auditChainHead) (*AuditChainFailure, error) {
	var seq *int64
	err := tx.QueryRow(ctx, `SELECT max(chain_seq) FROM (SELECT max(chain_seq) AS chain_seq FROM gateway_identity_audit WHERE chain_seq<=$1 UNION ALL SELECT max(chain_seq) FROM gateway_control_audit WHERE chain_seq<=$1) b`, head.AnchorSeq).Scan(&seq)
	if err != nil || seq == nil {
		return nil, err
	}
	return &AuditChainFailure{Kind: "below_anchor", Seq: *seq, Detail: "a sealed row sits at or below the anchor, where every row was purged"}, nil
}

func checkAuditChainExpectBounds(e *AuditChainExpect, head auditChainHead) *AuditChainFailure {
	switch {
	case e == nil:
		return nil
	case e.Seq > head.Seq:
		e.Result = "mismatch"
		return &AuditChainFailure{Kind: "expected_beyond_head", Seq: e.Seq, Detail: "the externally kept position is newer than the recorded head: the chain was truncated or rewritten"}
	case e.Seq < head.AnchorSeq:
		e.Result = "purged"
	case e.Seq == head.AnchorSeq:
		if e.Hash == hex.EncodeToString(head.AnchorHash) {
			e.Result = "match"
			return nil
		}
		e.Result = "mismatch"
		return &AuditChainFailure{Kind: "expected_mismatch", Seq: e.Seq, Detail: "the externally kept hash differs from the anchor at that position"}
	}
	return nil
}

func verifyAuditChainAnchor(ctx context.Context, tx pgx.Tx, head auditChainHead) *AuditChainFailure {
	var through int64
	var hash []byte
	err := tx.QueryRow(ctx, `SELECT through_seq,chain_hash FROM gateway_audit_chain_checkpoints ORDER BY id DESC LIMIT 1`).Scan(&through, &hash)
	if err != nil || through != head.AnchorSeq || !bytes.Equal(hash, head.AnchorHash) {
		return &AuditChainFailure{Kind: "anchor_mismatch", Seq: head.AnchorSeq, Detail: "the chain anchor differs from the newest recorded checkpoint"}
	}
	return nil
}

func verifyAuditChainRows(ctx context.Context, tx pgx.Tx, head auditChainHead, expect *AuditChainExpect) (int64, *AuditChainFailure, error) {
	rows, err := tx.Query(ctx, auditChainQuery("chain_seq > $1", "ORDER BY chain_seq", "ORDER BY chain_seq,source"), head.AnchorSeq)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	prev, expected, verified := head.AnchorHash, head.AnchorSeq+1, int64(0)
	attested := ""
	for rows.Next() {
		r, e := scanAuditChainRow(rows)
		if e != nil {
			return verified, nil, e
		}
		seq := *r.Seq
		switch {
		case seq < expected:
			return verified, &AuditChainFailure{Kind: "duplicate", Seq: seq, Source: r.Source, RowID: r.ID, Detail: "two rows carry the same sequence number"}, nil
		case seq > expected:
			return verified, &AuditChainFailure{Kind: "missing", Seq: expected, Detail: "a sealed row is missing from the chain"}, nil
		case seq > head.Seq:
			return verified, &AuditChainFailure{Kind: "beyond_head", Seq: seq, Source: r.Source, RowID: r.ID, Detail: "a sealed row is newer than the recorded head"}, nil
		}
		d := chainDomainFor(seq, head.Cutover)
		link := auditChainLink(prev, seq, auditRowHash(r, d), d)
		if !bytes.Equal(link, r.ChainHash) {
			return verified, &AuditChainFailure{Kind: "altered", Seq: seq, Source: r.Source, RowID: r.ID, Detail: "the row content or its position no longer matches its seal"}, nil
		}
		if expect != nil && expect.Seq == seq {
			if hex.EncodeToString(link) != expect.Hash {
				expect.Result = "mismatch"
				return verified, &AuditChainFailure{Kind: "expected_mismatch", Seq: seq, Source: r.Source, RowID: r.ID, Detail: "the externally kept hash differs from the recomputed chain at that position"}, nil
			}
			expect.Result = "match"
		}
		if r.Source == "control" && r.Action == auditChainCheckpointAction {
			attested = r.TargetID
		}
		prev, expected, verified = link, expected+1, verified+1
	}
	if err = rows.Err(); err != nil {
		return verified, nil, err
	}
	if expected-1 != head.Seq {
		return verified, &AuditChainFailure{Kind: "missing", Seq: expected, Detail: "sealed rows at the end of the chain are missing"}, nil
	}
	if !bytes.Equal(prev, head.Hash) {
		return verified, &AuditChainFailure{Kind: "head_mismatch", Seq: head.Seq, Detail: "the recorded head differs from the recomputed chain"}, nil
	}
	// Each purge seals its checkpoint right after the anchor it sets, so the
	// newest sealed checkpoint row must name exactly the current anchor.
	if head.AnchorSeq > 0 && attested != auditChainCheckpointTarget(head.AnchorSeq, head.AnchorHash) {
		return verified, &AuditChainFailure{Kind: "anchor_unattested", Seq: head.AnchorSeq, Detail: "no sealed checkpoint row attests the current anchor"}, nil
	}
	return verified, nil, nil
}

func (s *Store) recordAuditChainVerification(ctx context.Context, r AuditChainReport, requestID string) error {
	if r.Status == "not_started" {
		return nil
	}
	// A failure that only compares caller-supplied values (a mistyped pair
	// included) is audited but never turns the stored indicator red.
	external := r.Failure != nil && (strings.HasPrefix(r.Failure.Kind, "expected_") || r.Failure.Kind == "anchor_unexpected")
	var failure any
	if r.Failure != nil {
		raw, err := json.Marshal(r.Failure)
		if err != nil {
			return err
		}
		failure = raw
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if external {
		if err = contentAudit(ctx, tx, "audit_chain.expect_mismatch", "audit_chain", requestID, r.HeadSeq); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET last_verified_at=$1,last_verify_status=$2,last_verify_rows=$3,last_verify_failure=$4 WHERE id=1 AND (last_verified_at IS NULL OR last_verified_at<=$1)`, r.VerifiedAt, r.Status, r.VerifiedRows, failure); err != nil {
		return err
	}
	action := "audit_chain.verify"
	if r.Status == "tampered" {
		action = "audit_chain.tampered"
	}
	if err = contentAudit(ctx, tx, action, "audit_chain", requestID, r.HeadSeq); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AuditChainCheckpoint is one recorded anchor.
type AuditChainCheckpoint struct {
	Kind       string    `json:"kind"`
	ThroughSeq int64     `json:"through_seq"`
	Hash       string    `json:"chain_hash"`
	Purged     int64     `json:"purged"`
	RequestID  string    `json:"request_id"`
	CreatedAt  time.Time `json:"created_at"`
	// HeadSeq/HeadHash: the head after the checkpoint row was sealed; set by
	// the purge for its log line, not stored.
	HeadSeq  int64  `json:"-"`
	HeadHash string `json:"-"`
}

// AuditChainStatus is the stored state shown by the console.
type AuditChainStatus struct {
	Started          bool                   `json:"started"`
	StartedAt        *time.Time             `json:"started_at"`
	HeadSeq          int64                  `json:"head_seq"`
	HeadHash         string                 `json:"head_hash"`
	SealedAt         *time.Time             `json:"sealed_at"`
	AnchorSeq        int64                  `json:"anchor_seq"`
	AnchorHash       string                 `json:"anchor_hash"`
	Unsealed         int64                  `json:"unsealed"`
	LastVerifiedAt   *time.Time             `json:"last_verified_at"`
	LastVerifyStatus string                 `json:"last_verify_status"`
	LastVerifyRows   int64                  `json:"last_verify_rows"`
	LastFailure      *AuditChainFailure     `json:"last_failure"`
	Checkpoints      []AuditChainCheckpoint `json:"checkpoints"`
}

func (s *Store) AuditChainStatus(ctx context.Context) (AuditChainStatus, error) {
	out := AuditChainStatus{Checkpoints: []AuditChainCheckpoint{}}
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_identity_audit WHERE chain_seq IS NULL)+(SELECT count(*) FROM gateway_control_audit WHERE chain_seq IS NULL)`).Scan(&out.Unsealed); err != nil {
		return out, err
	}
	var head, anchor, failure []byte
	err := s.pool.QueryRow(ctx, `SELECT started_at,seq,chain_hash,sealed_at,anchor_seq,anchor_hash,last_verified_at,last_verify_status,last_verify_rows,last_verify_failure FROM gateway_audit_chain_head WHERE id=1`).Scan(&out.StartedAt, &out.HeadSeq, &head, &out.SealedAt, &out.AnchorSeq, &anchor, &out.LastVerifiedAt, &out.LastVerifyStatus, &out.LastVerifyRows, &failure)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Started, out.HeadHash, out.AnchorHash = true, hex.EncodeToString(head), hex.EncodeToString(anchor)
	if failure != nil {
		out.LastFailure = &AuditChainFailure{}
		if err = json.Unmarshal(failure, out.LastFailure); err != nil {
			return out, err
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT kind,through_seq,chain_hash,purged,request_id,created_at FROM gateway_audit_chain_checkpoints ORDER BY id DESC LIMIT 20`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var c AuditChainCheckpoint
		var hash []byte
		if err = rows.Scan(&c.Kind, &c.ThroughSeq, &hash, &c.Purged, &c.RequestID, &c.CreatedAt); err != nil {
			return out, err
		}
		c.Hash = hex.EncodeToString(hash)
		out.Checkpoints = append(out.Checkpoints, c)
	}
	return out, rows.Err()
}

// purgeSealedAuditPrefix deletes, inside the retention batch, the longest
// verified prefix of the chain whose rows are all older than cutoff (at most
// limit rows) and records the purge checkpoint that becomes the new anchor.
// A prefix that does not verify is never deleted: it returns
// ErrAuditChainBroken so the evidence of tampering survives the purge.
// The caller holds the chain lock.
func purgeSealedAuditPrefix(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int, requestID string) (identity, control int64, through *time.Time, cp *AuditChainCheckpoint, err error) {
	head, ok, err := lockAuditChainHead(ctx, tx)
	if err != nil || !ok {
		return 0, 0, nil, nil, err
	}
	rows, err := tx.Query(ctx, auditChainQuery("chain_seq > $1", "ORDER BY chain_seq LIMIT $2", "ORDER BY chain_seq,source LIMIT $2"), head.AnchorSeq, limit)
	if err != nil {
		return 0, 0, nil, nil, err
	}
	prev, expected := head.AnchorHash, head.AnchorSeq+1
	ids := map[string][]int64{}
	var last *time.Time
	for rows.Next() {
		r, e := scanAuditChainRow(rows)
		if e != nil {
			rows.Close()
			return 0, 0, nil, nil, e
		}
		// The first row that stays is verified too: a row edited to look
		// young must not stop the purge silently.
		if *r.Seq != expected || *r.Seq > head.Seq {
			rows.Close()
			return 0, 0, nil, nil, ErrAuditChainBroken
		}
		d := chainDomainFor(*r.Seq, head.Cutover)
		link := auditChainLink(prev, *r.Seq, auditRowHash(r, d), d)
		if !bytes.Equal(link, r.ChainHash) {
			rows.Close()
			return 0, 0, nil, nil, ErrAuditChainBroken
		}
		if !r.OccurredAt.Before(cutoff) {
			break
		}
		prev, expected = link, expected+1
		ids[r.Source] = append(ids[r.Source], r.ID)
		if at := r.OccurredAt; last == nil || at.After(*last) {
			last = &at
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, 0, nil, nil, err
	}
	purged := expected - 1 - head.AnchorSeq
	if purged == 0 {
		return 0, 0, nil, nil, nil
	}
	for source, table := range map[string]string{"identity": "gateway_identity_audit", "control": "gateway_control_audit"} {
		if len(ids[source]) == 0 {
			continue
		}
		tag, e := tx.Exec(ctx, `DELETE FROM `+table+` WHERE id=ANY($1::bigint[]) AND chain_seq IS NOT NULL`, ids[source])
		if e != nil {
			return 0, 0, nil, nil, e
		}
		if tag.RowsAffected() != int64(len(ids[source])) {
			return 0, 0, nil, nil, errors.New("sealed audit rows changed while purging")
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET anchor_seq=$1,anchor_hash=$2 WHERE id=1`, expected-1, prev); err != nil {
		return 0, 0, nil, nil, err
	}
	c := AuditChainCheckpoint{Kind: "purge", ThroughSeq: expected - 1, Hash: hex.EncodeToString(prev), Purged: purged, RequestID: requestID}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_audit_chain_checkpoints(kind,through_seq,chain_hash,purged,request_id) VALUES('purge',$1,$2,$3,$4) RETURNING created_at`, c.ThroughSeq, prev, purged, requestID).Scan(&c.CreatedAt); err != nil {
		return 0, 0, nil, nil, err
	}
	// The checkpoint enters the chain at once, under the lock this batch
	// holds, as the next sealed position: the anchor is attested by a seal.
	row := auditChainRow{Source: "control", Action: auditChainCheckpointAction, TargetID: auditChainCheckpointTarget(c.ThroughSeq, prev), Actor: auditActor(ctx), RequestID: requestID}
	version := c.ThroughSeq
	row.Version = &version
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5) RETURNING id,occurred_at`, row.Action, row.TargetID, row.Actor, row.RequestID, version).Scan(&row.ID, &row.OccurredAt); err != nil {
		return 0, 0, nil, nil, err
	}
	if err = recordChainCutover(ctx, tx, "gateway_audit_chain_head", &head); err != nil {
		return 0, 0, nil, nil, err
	}
	seq := head.Seq + 1
	d := chainDomainFor(seq, head.Cutover)
	link := auditChainLink(head.Hash, seq, auditRowHash(row, d), d)
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_audit SET chain_seq=$2,chain_hash=$3 WHERE id=$1`, row.ID, seq, link); err != nil {
		return 0, 0, nil, nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_audit_chain_head SET seq=$1,chain_hash=$2,sealed_at=clock_timestamp() WHERE id=1`, seq, link); err != nil {
		return 0, 0, nil, nil, err
	}
	c.HeadSeq, c.HeadHash = seq, hex.EncodeToString(link)
	return int64(len(ids["identity"])), int64(len(ids["control"])), last, &c, nil
}
