package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

var ErrQuotaFinanceProof = quotarepo.ErrQuotaFinanceProof
var ErrQuotaFinanceInvalid = quotarepo.ErrQuotaFinanceInvalid

type QuotaFinanceImportResult = quotarepo.QuotaFinanceImportResult

func financeVersionTx(ctx context.Context, tx pgx.Tx) (int64, error) {
	var v int64
	e := tx.QueryRow(ctx, `SELECT version FROM gateway_quota_finance_state WHERE id=1 FOR UPDATE`).Scan(&v)
	return v, e
}
func financeAuditTx(ctx context.Context, tx pgx.Tx, action, id, request string, version int64) error {
	_, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,$2,$3,$4,$5)`, action, id, auditActor(ctx), request, version)
	return e
}

// Imported statements are operator-attested, not authenticated provider feeds.
// Neither matched costs nor aggregate zero lines release an execution reservation.
func (s *Store) ImportQuotaBilling(ctx context.Context, v config.QuotaBillingImport, expected int64, requestID string) (QuotaFinanceImportResult, error) {
	out := QuotaFinanceImportResult{ID: v.ID, Fingerprint: config.BillingImportFingerprint(v), Lines: len(v.Lines)}
	if e := config.ValidateBillingImport(v); e != nil {
		return out, fmt.Errorf("%w: %s", ErrQuotaFinanceInvalid, e)
	}
	if v.Source == "anthropic_cost_connector" || v.Source == "openai_cost_connector" {
		// Connector imports are written only by a connector run, which
		// keeps the line ledger that prevents double counting.
		return out, fmt.Errorf("%w: connector sources are imported by a connector synchronization", ErrQuotaFinanceInvalid)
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
	var fp string
	e = tx.QueryRow(ctx, `SELECT fingerprint FROM gateway_quota_billing_imports WHERE id=$1`, v.ID).Scan(&fp)
	if e == nil {
		out.Version = version
		if fp != out.Fingerprint {
			return out, ErrConflict
		}
		out.Idempotent = true
		if e = tx.QueryRow(ctx, `SELECT count(*)FILTER(WHERE match_state='matched'),count(*)FILTER(WHERE match_state='unmatched'),count(*)FILTER(WHERE match_state='aggregate') FROM gateway_quota_billing_lines WHERE import_id=$1`, v.ID).Scan(&out.Matched, &out.Unmatched, &out.Aggregate); e != nil {
			return out, e
		}
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	if version != expected {
		out.Version = version
		return out, ErrConflict
	}
	if out, e = importQuotaBillingTx(ctx, tx, v, version, requestID); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// importQuotaBillingTx inserts a new import inside the caller's
// transaction, which holds the finance-state lock at version.
func importQuotaBillingTx(ctx context.Context, tx pgx.Tx, v config.QuotaBillingImport, version int64, requestID string) (QuotaFinanceImportResult, error) {
	out := QuotaFinanceImportResult{ID: v.ID, Fingerprint: config.BillingImportFingerprint(v), Lines: len(v.Lines), Version: version}
	var e error
	var fp string
	if e = tx.QueryRow(ctx, `SELECT fingerprint FROM gateway_quota_billing_imports WHERE id=$1`, v.ID).Scan(&fp); e == nil {
		return out, ErrConflict
	} else if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	var duplicate bool
	if v.Source != "anthropic_cost_connector" && v.Source != "openai_cost_connector" {
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_billing_imports WHERE source=$1 AND account_id=$2 AND source_sha256=$3)`, v.Source, v.AccountID, v.SourceSHA256).Scan(&duplicate); e != nil {
			return out, e
		}
		if duplicate {
			return out, ErrConflict
		}
	}
	// Native cost reports describe aggregate intervals, not immutable individual
	// charge IDs. A revised export changes its content hash and row IDs; importing
	// both would double-count the same accounting period. Replacement requires a
	// future explicit versioned correction protocol. The finance-state lock above
	// serializes this check with imports from another replica.
	// A connector import overlaps its own earlier imports by design: its
	// line ledger imports only differences. It never overlaps the manual
	// paste of the same report for the same account, and vice versa.
	connector := v.Source == "anthropic_cost_connector" || v.Source == "openai_cost_connector"
	if v.Source != "provider_export" && !connector {
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_billing_imports WHERE source=$1 AND account_id=$2 AND period_start<$4 AND period_end>$3)`, v.Source, v.AccountID, v.PeriodStart, v.PeriodEnd).Scan(&duplicate); e != nil {
			return out, e
		}
		if duplicate {
			return out, ErrConflict
		}
	}
	if sibling := config.BillingManualSibling(v.Source); sibling != "" {
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_billing_imports WHERE source=$1 AND account_id=$2 AND period_start<$4 AND period_end>$3)`, sibling, v.AccountID, v.PeriodStart, v.PeriodEnd).Scan(&duplicate); e != nil {
			return out, e
		}
		if duplicate {
			return out, ErrConflict
		}
	}
	// External line identifiers are immutable within a provider account even when
	// a later export overlaps. Corrections require new adjustment/credit line IDs.
	ids := []string{}
	for _, l := range v.Lines {
		ids = append(ids, l.ID)
	}
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_quota_billing_lines l JOIN gateway_quota_billing_imports i ON i.id=l.import_id WHERE i.source=$1 AND i.account_id=$2 AND l.id=ANY($3))`, v.Source, v.AccountID, ids).Scan(&duplicate); e != nil {
		return out, e
	}
	if duplicate {
		return out, ErrConflict
	}
	body, _ := json.Marshal(v)
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_billing_imports(id,fingerprint,body,source,account_id,period_start,period_end,currency,coverage,source_sha256,actor,request_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, v.ID, out.Fingerprint, body, v.Source, v.AccountID, v.PeriodStart, v.PeriodEnd, v.Currency, v.Coverage, v.SourceSHA256, auditActor(ctx), requestID); e != nil {
		return out, e
	}
	for _, l := range v.Lines {
		state := "aggregate"
		var estimate *int64
		if l.InferenceID != "" {
			state = "unmatched"
			var provider, upstream string
			var createdAt interface{}
			var rateRaw []byte
			var actual *int64
			var atInPeriod bool
			e = tx.QueryRow(ctx, `SELECT provider_id,upstream_model,rate,CASE WHEN EXISTS(SELECT 1 FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1) THEN NULL ELSE actual_units END,created_at >=$2 AND created_at<$3,created_at FROM gateway_quota_reservations WHERE id=$1 UNION ALL SELECT body->>'provider_id',body->>'upstream_model',body->'rate',CASE WHEN EXISTS(SELECT 1 FROM gateway_quota_charge_reconciliation WHERE reservation_id=$1) THEN NULL ELSE (body->>'actual_units')::bigint END,(body->>'created_at')::timestamptz >=$2 AND (body->>'created_at')::timestamptz<$3,(body->>'created_at')::timestamptz FROM gateway_quota_ledger_archive WHERE id=$1 LIMIT 1`, l.InferenceID, v.PeriodStart, v.PeriodEnd).Scan(&provider, &upstream, &rateRaw, &actual, &atInPeriod, &createdAt)
			if e != nil && !errors.Is(e, pgx.ErrNoRows) {
				return out, e
			}
			if e == nil {
				var rate config.QuotaRate
				if json.Unmarshal(rateRaw, &rate) == nil && provider == l.ProviderID && rate.Connection == l.Connection && atInPeriod {
					// A server-observed native request ID is an additional proof of
					// request attribution. Without it the import is a declared
					// link only; it cannot be mistaken for verified attribution.
					var native string
					pe := tx.QueryRow(ctx, `SELECT provider_request_id FROM gateway_quota_provider_receipts WHERE inference_id=$1`, l.InferenceID).Scan(&native)
					if pe != nil && !errors.Is(pe, pgx.ErrNoRows) {
						return out, pe
					}
					if pe == nil && l.ProviderRequestID != "" && l.ProviderRequestID == native {
						// A measured estimate is distinct from any attested actual
						// charge. Recompute it from immutable proof + approved rate,
						// rather than relabelling a reconciled USD ledger value.
						var proofRaw []byte
						var proofFP string
						modelMatches := upstream == l.UpstreamModel
						var measuredEstimate *int64
						me := tx.QueryRow(ctx, `SELECT body,fingerprint FROM gateway_quota_measurements WHERE id=$1`, l.InferenceID).Scan(&proofRaw, &proofFP)
						if me != nil && !errors.Is(me, pgx.ErrNoRows) {
							return out, me
						}
						if me == nil {
							var proof QuotaMeasurement
							if json.Unmarshal(proofRaw, &proof) != nil {
								return out, ErrQuotaFinanceProof
							}
							canonical, _ := json.Marshal(proof)
							digest := sha256.Sum256(canonical)
							if proofFP != hex.EncodeToString(digest[:]) || proof.ID != l.InferenceID || proof.ProviderID != provider || proof.UpstreamModel != upstream || !financeMeasurementValid(proof, &rate) {
								return out, ErrQuotaFinanceProof
							}
							n, costErr := config.QuotaMeasuredCost(rate, proof.Tokens(), proof.Unit, proof.UnitCount)
							if costErr != nil {
								return out, ErrQuotaFinanceProof
							}
							measuredEstimate = &n
							// Preserve a provider's canonical billing model literally.
							// An allowlist alone does not prove that model executed;
							// only the actual validated response can add this match.
							if proof.ResponseModel != "" && proof.ResponseModel == l.UpstreamModel {
								modelMatches = true
							}
						}
						if modelMatches {
							state = "matched"
							estimate = actual
							if measuredEstimate != nil {
								estimate = measuredEstimate
							}
						}
					}
				}
			}
		}
		switch state {
		case "matched":
			out.Matched++
		case "unmatched":
			out.Unmatched++
		default:
			out.Aggregate++
		}
		units, _ := config.BillingUSDUnits(l.AmountUSD)
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_quota_billing_lines(import_id,id,provider_id,connection,upstream_model,inference_id,provider_request_id,kind,amount_units,match_state,estimated_units)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, v.ID, l.ID, l.ProviderID, l.Connection, l.UpstreamModel, l.InferenceID, l.ProviderRequestID, l.Kind, units, state, estimate); e != nil {
			return out, e
		}
	}
	out.Version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_quota_finance_state SET version=$1 WHERE id=1`, out.Version); e != nil {
		return out, e
	}
	if e = financeAuditTx(ctx, tx, "quota.billing.import", v.ID, requestID, out.Version); e != nil {
		return out, e
	}
	return out, nil
}

// Exact SQL aggregates cover all persisted imported lines, never a top-N sample.
// Pagination applies only to row display; estimates and provider charges remain separate.
func (s *Store) QuotaFinanceReport(ctx context.Context, importID string, limit, offset int) (map[string]any, error) {
	out := map[string]any{"currency": "USD", "trust": "operator_attested_export", "invoice_coverage": "not_verified", "limit": limit, "offset": offset, "imports_do_not_automatically_adjust_budget": true, "usd_adjustment_requires_attestation": true}
	if limit < 1 || limit > 100 || offset < 0 || offset > 1_000_000 {
		return nil, ErrQuotaFinanceInvalid
	}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_quota_finance_state WHERE id=1`).Scan(&version); e != nil {
		return nil, e
	}
	out["version"] = version
	var total, matched, unmatched, aggregate int64
	var charges, credits, taxes, adjustments, net, estimated string
	e = tx.QueryRow(ctx, `SELECT count(*),count(*)FILTER(WHERE match_state='matched'),count(*)FILTER(WHERE match_state='unmatched'),count(*)FILTER(WHERE match_state='aggregate'),coalesce(sum(amount_units)FILTER(WHERE kind='charge'),0)::text,coalesce(sum(amount_units)FILTER(WHERE kind='credit'),0)::text,coalesce(sum(amount_units)FILTER(WHERE kind='tax'),0)::text,coalesce(sum(amount_units)FILTER(WHERE kind='adjustment'),0)::text,coalesce(sum(amount_units),0)::text,(SELECT coalesce(sum(estimate),0)::text FROM (SELECT inference_id,max(estimated_units) AS estimate FROM gateway_quota_billing_lines WHERE ($1='' OR import_id=$1) AND kind='charge' AND match_state='matched' GROUP BY inference_id) linked) FROM gateway_quota_billing_lines WHERE ($1='' OR import_id=$1)`, importID).Scan(&total, &matched, &unmatched, &aggregate, &charges, &credits, &taxes, &adjustments, &net, &estimated)
	if e != nil {
		return nil, e
	}
	out["total_lines"] = total
	out["matched_lines"] = matched
	out["unmatched_lines"] = unmatched
	out["aggregate_lines"] = aggregate
	var estimatedLines, unestimatedLines int64
	if e = tx.QueryRow(ctx, `SELECT count(*)FILTER(WHERE estimated_units IS NOT NULL),count(*)FILTER(WHERE estimated_units IS NULL) FROM gateway_quota_billing_lines WHERE ($1='' OR import_id=$1) AND match_state='matched' AND kind='charge'`, importID).Scan(&estimatedLines, &unestimatedLines); e != nil {
		return nil, e
	}
	out["linked_estimate_lines"] = estimatedLines
	out["linked_unestimated_lines"] = unestimatedLines
	for k, v := range map[string]string{"charges_usd": charges, "credits_usd": credits, "taxes_usd": taxes, "adjustments_usd": adjustments, "net_usd": net, "linked_estimated_usd": estimated} {
		out[k] = financeDecimal(v)
	}
	rows, e := tx.Query(ctx, `SELECT id,source,account_id,period_start,period_end,coverage,source_sha256,fingerprint,created_at FROM gateway_quota_billing_imports WHERE ($1='' OR id=$1) ORDER BY created_at DESC,id LIMIT $2 OFFSET $3`, importID, limit, offset)
	if e != nil {
		return nil, e
	}
	imports := []map[string]any{}
	for rows.Next() {
		var id, source, account, coverage, sha, fp string
		var start, end, created interface{}
		if e = rows.Scan(&id, &source, &account, &start, &end, &coverage, &sha, &fp, &created); e != nil {
			rows.Close()
			return nil, e
		}
		imports = append(imports, map[string]any{"id": id, "source": source, "account_id": account, "period_start": start, "period_end": end, "coverage": coverage, "source_sha256": sha, "fingerprint": fp, "created_at": created})
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	out["imports"] = imports
	rows, e = tx.Query(ctx, `SELECT import_id,id,provider_id,connection,upstream_model,inference_id,kind,amount_units,match_state,estimated_units FROM gateway_quota_billing_lines WHERE ($1='' OR import_id=$1) ORDER BY import_id,id LIMIT $2 OFFSET $3`, importID, limit, offset)
	if e != nil {
		return nil, e
	}
	lines := []map[string]any{}
	for rows.Next() {
		var imp, id, provider, connection, model, inference, kind, match string
		var amount int64
		var estimate *int64
		if e = rows.Scan(&imp, &id, &provider, &connection, &model, &inference, &kind, &amount, &match, &estimate); e != nil {
			rows.Close()
			return nil, e
		}
		line := map[string]any{"import_id": imp, "id": id, "provider_id": provider, "connection": connection, "upstream_model": model, "inference_id": inference, "kind": kind, "amount_usd": config.SignedQuotaUSD(amount), "match_state": match}
		if estimate != nil {
			line["estimated_usd"] = config.QuotaUSD(*estimate)
		}
		lines = append(lines, line)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	var reconciled int64
	if e = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_quota_charge_reconciliation c WHERE ($1='' OR c.import_id=$1))+(SELECT count(*) FROM gateway_quota_release_charges rc WHERE ($1='' OR rc.import_id=$1))`, importID).Scan(&reconciled); e != nil {
		return nil, e
	}
	out["usd_reconciliations"] = reconciled
	var archived int64
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_quota_ledger_archive`).Scan(&archived); e != nil {
		return nil, e
	}
	out["archived_reservations"] = archived
	out["lines"] = lines
	out["has_more"] = int64(offset+len(lines)) < total
	return out, tx.Commit(ctx)
}
func financeDecimal(units string) string { return quotarepo.FinanceDecimal(units) }
