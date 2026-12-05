package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"sort"
	"strconv"
)

type QuotaChargeReconcileInput = quotarepo.QuotaChargeReconcileInput

// This is an explicit administrator attestation of imported per-request cost.
// It does not authenticate a provider signature and never proves zero work.
// Only positive, unambiguous server-native-ID matched charges can adjust USD;
// all token reservations remain held until separately proven token usage.
func (s *Store) ReconcileQuotaCharge(ctx context.Context, in QuotaChargeReconcileInput, request string) (map[string]any, error) {
	if !financeID(in.ID) || !financeID(in.ImportID) || in.LineID == "" || len(in.SourceSHA256) != 64 || in.Version < 0 || in.Confirmation != "ATTEST_PROVIDER_CHARGE_USD_ONLY" {
		return nil, ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if e = durableCommitPolicy(ctx, tx); e != nil {
		return nil, e
	}
	if e = quotaAdminTx(ctx, tx); e != nil {
		return nil, e
	}
	version, e := financeVersionTx(ctx, tx)
	if e != nil {
		return nil, e
	}
	var inference, kind, match, sourceHash string
	var amount int64
	e = tx.QueryRow(ctx, `SELECT l.inference_id,l.kind,l.match_state,l.amount_units,i.source_sha256 FROM gateway_quota_billing_lines l JOIN gateway_quota_billing_imports i ON i.id=l.import_id WHERE l.import_id=$1 AND l.id=$2`, in.ImportID, in.LineID).Scan(&inference, &kind, &match, &amount, &sourceHash)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, ErrQuotaFinanceProof
	}
	if e != nil {
		return nil, e
	}
	if inference != "" && kind == "charge" && match == "matched" && amount >= 0 && sourceHash == in.SourceSHA256 {
		// A charge that arrives for a reservation released by hand
		// goes back into the windows the release gave back.
		if out, handled, e := reapplyReleasedChargeTx(ctx, tx, in, inference, amount, version, request); handled {
			if e != nil {
				return nil, e
			}
			return out, tx.Commit(ctx)
		}
	}
	if inference == "" || kind != "charge" || match != "matched" || amount <= 0 || sourceHash != in.SourceSHA256 {
		return nil, ErrQuotaFinanceProof
	}
	out := map[string]any{"id": in.ID, "reservation_id": inference, "budget_basis": "operator_attested_provider_charge", "token_usage_proven": false, "state": "usd_reconciled_tokens_held", "amount_usd": financeDecimalInt(amount), "version": version}
	var prevID, prevImport, prevLine string
	var previous int64
	e = tx.QueryRow(ctx, `SELECT id,import_id,line_id,amount_units FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1`, inference).Scan(&prevID, &prevImport, &prevLine, &previous)
	if e == nil {
		if prevID != in.ID || prevImport != in.ImportID || prevLine != in.LineID || previous != amount {
			return nil, ErrConflict
		}
		out["idempotent"] = true
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return nil, e
	}
	if version != in.Version {
		return nil, ErrConflict
	}
	// An operation ID names one finance operation, of either kind.
	var taken bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_release_charges WHERE id=$1)`, in.ID).Scan(&taken); e != nil {
		return nil, e
	}
	if taken {
		return nil, ErrConflict
	}
	var chargeCount int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_billing_lines WHERE inference_id=$1 AND match_state='matched' AND kind='charge'`, inference).Scan(&chargeCount); e != nil {
		return nil, e
	}
	if chargeCount != 1 {
		return nil, ErrQuotaFinanceProof
	}
	var state string
	var raw []byte
	var budget bool
	e = tx.QueryRow(ctx, `SELECT state,charges,rate IS NOT NULL FROM gateway_quota_reservations WHERE id=$1 FOR UPDATE`, inference).Scan(&state, &raw, &budget)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, ErrQuotaFinanceProof
	}
	if e != nil {
		return nil, e
	}
	if state != "unknown" || !budget {
		return nil, ErrQuotaFinanceProof
	}
	var charges []quotaCharge
	if e = json.Unmarshal(raw, &charges); e != nil {
		return nil, e
	}
	sort.Slice(charges, func(i, j int) bool { return quotaCounterKey(charges[i]) < quotaCounterKey(charges[j]) })
	money := 0
	for _, c := range charges {
		if quotaTokenDimension(c.Dimension) {
			continue
		}
		money++
		tag, e := tx.Exec(ctx, `UPDATE gateway_quota_counters SET used=used-$1+$2 WHERE subject=$3 AND subject_id=$4 AND dimension=$5 AND window_start=$6 AND used >=$1 AND used-$1<=9223372036854775807-$2`, c.Reserved, amount, c.Subject, c.SubjectID, c.Dimension, c.Window)
		if e != nil {
			return nil, e
		}
		if tag.RowsAffected() != 1 {
			return nil, ErrConflict
		}
	}
	if money == 0 {
		return nil, ErrQuotaFinanceProof
	}
	evidence := map[string]any{"import_id": in.ImportID, "line_id": in.LineID, "source_sha256": sourceHash, "inference_id": inference, "amount_units": amount, "original_charges": charges, "attestation": "ATTEST_PROVIDER_CHARGE_USD_ONLY", "token_release": false}
	body, _ := json.Marshal(evidence)
	h := sha256.Sum256(body)
	fp := hex.EncodeToString(h[:])
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_charge_reconciliation(id,reservation_id,import_id,line_id,amount_units,evidence_fingerprint,body,actor,request_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, in.ID, inference, in.ImportID, in.LineID, amount, fp, body, auditActor(ctx), request); e != nil {
		return nil, e
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, version); e != nil {
		return nil, e
	}
	if e = financeAuditTx(ctx, tx, "quota.charge.reconcile", inference, request, version); e != nil {
		return nil, e
	}
	out["version"] = version
	out["evidence_fingerprint"] = fp
	return out, tx.Commit(ctx)
}
func financeDecimalInt(n int64) string { return financeDecimal(strconv.FormatInt(n, 10)) }
