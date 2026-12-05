package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"time"
)

type QuotaLedgerRetention = quotarepo.QuotaLedgerRetention
type financeArchiveCandidate = quotarepo.ArchiveCandidate

func financeRetentionCandidates(ctx context.Context, tx pgx.Tx, cutoff time.Time, limit int, lock bool) ([]financeArchiveCandidate, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	rows, e := tx.Query(ctx, `SELECT id,to_jsonb(r) FROM gateway_quota_reservations r WHERE state IN('settled','released') AND created_at<$1 AND settled_at<$1 ORDER BY created_at,id LIMIT $2`+suffix, cutoff, limit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	items := []financeArchiveCandidate{}
	for rows.Next() {
		var c financeArchiveCandidate
		if e = rows.Scan(&c.ID, &c.Body); e != nil {
			return nil, e
		}
		items = append(items, c)
	}
	return items, rows.Err()
}
func retentionFingerprint(v QuotaLedgerRetention, items []financeArchiveCandidate) string {
	return quotarepo.RetentionFingerprint(v, items)
}
func (s *Store) QuotaLedgerRetention(ctx context.Context, days, limit int) (QuotaLedgerRetention, error) {
	out := QuotaLedgerRetention{RetainDays: days, Limit: limit, Confirmation: "ARCHIVE_TERMINAL_LEDGER"}
	if days < 32 || days > 3650 || limit < 1 || limit > 1000 {
		return out, ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT version,transaction_timestamp() FROM gateway_quota_finance_state WHERE id=1`).Scan(&out.Version, &now); e != nil {
		return out, e
	}
	out.Cutoff = now.UTC().AddDate(0, 0, -days).Truncate(time.Second)
	items, e := financeRetentionCandidates(ctx, tx, out.Cutoff, limit, false)
	if e != nil {
		return out, e
	}
	out.Eligible = len(items)
	out.Fingerprint = retentionFingerprint(out, items)
	if e = tx.QueryRow(ctx, `SELECT count(*)FILTER(WHERE state='unknown'),count(*)FILTER(WHERE state='reserved'),(SELECT count(*) FROM gateway_quota_ledger_archive) FROM gateway_quota_reservations`).Scan(&out.UnknownPreserved, &out.ReservedPreserved, &out.ArchiveTotal); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (s *Store) ArchiveQuotaLedger(ctx context.Context, in QuotaLedgerRetention, confirmation, request string) (QuotaLedgerRetention, error) {
	out := in
	out.Archived = 0
	if in.RetainDays < 32 || in.RetainDays > 3650 || in.Limit < 1 || in.Limit > 1000 || confirmation != "ARCHIVE_TERMINAL_LEDGER" || len(in.Fingerprint) != 64 {
		return out, ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return out, e
	}
	if e = quotaAdminTx(ctx, tx); e != nil {
		return out, e
	}
	version, e := financeVersionTx(ctx, tx)
	if e != nil {
		return out, e
	}
	if version != in.Version {
		return out, ErrConflict
	}
	var allowed bool
	if e = tx.QueryRow(ctx, `SELECT $1::timestamptz<=clock_timestamp()-($2::int*interval '1 day') AND $1::timestamptz>clock_timestamp()-($2::int*interval '1 day')-interval '15 minutes'`, in.Cutoff, in.RetainDays).Scan(&allowed); e != nil {
		return out, e
	}
	if !allowed {
		return out, ErrConflict
	}
	items, e := financeRetentionCandidates(ctx, tx, in.Cutoff, in.Limit, true)
	if e != nil {
		return out, e
	}
	if retentionFingerprint(in, items) != in.Fingerprint {
		return out, ErrConflict
	}
	for _, c := range items {
		fp := sha256.Sum256(c.Body)
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_ledger_archive(id,body,fingerprint,actor,request_id)VALUES($1,$2,$3,$4,$5)`, c.ID, c.Body, hex.EncodeToString(fp[:]), auditActor(ctx), request); e != nil {
			return out, e
		}
		tag, e := tx.Exec(ctx, `DELETE FROM gateway_quota_reservations WHERE id=$1 AND state IN('settled','released')`, c.ID)
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != 1 {
			return out, ErrConflict
		}
		out.Archived++
	}
	out.Version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, out.Version); e != nil {
		return out, e
	}
	if e = financeAuditTx(ctx, tx, "quota.ledger.archive", "quota_ledger", request, out.Version); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (s *Store) QuotaLedgerArchive(ctx context.Context, limit, offset int) ([]map[string]any, error) {
	if limit < 1 || limit > 100 || offset < 0 || offset > 1000000 {
		return nil, ErrQuotaFinanceInvalid
	}
	rows, e := s.pool.Query(ctx, `SELECT id,body,fingerprint,archived_at FROM gateway_quota_ledger_archive ORDER BY archived_at DESC,id LIMIT $1 OFFSET $2`, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, fp string
		var body json.RawMessage
		var at time.Time
		if e = rows.Scan(&id, &body, &fp, &at); e != nil {
			return nil, e
		}
		out = append(out, map[string]any{"id": id, "ledger": body, "fingerprint": fp, "archived_at": at})
	}
	return out, rows.Err()
}
