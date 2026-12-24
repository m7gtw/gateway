package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

const maxRevalueCandidates = 500
const revalueBatchSize = 50
const valuationBackfillActor = "valuation_backfill"

// Share the revision guard between preview and the conditional update.
const revaluableRevision = `(v.revaluation IS NULL OR
(v.state='estimated' AND v.revaluation->>'revalued_by'='` + valuationBackfillActor + `'))`

var ErrRevalueScopeTooLarge = errors.New("too many revaluation candidates")

type RevaluationProof = usagerepo.RevaluationProof

type Revaluation struct {
	At                time.Time `json:"revalued_at"`
	By                string    `json:"revalued_by"`
	Source            string    `json:"source"`
	PriceBookVersion  int64     `json:"price_book_version,omitempty"`
	OriginalState     string    `json:"original_state"`
	OriginalReason    string    `json:"original_reason"`
	OriginalAmountUSD *string   `json:"original_amount_usd,omitempty"`
	OriginalBasis     []string  `json:"original_basis,omitempty"`
}

func migrateUsageRevaluation(ctx context.Context, tx pgx.Tx) error {
	// Nullable columns with no defaults keep existing events and their
	// fingerprints intact. The migration runner owns the DDL lock timeout.
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=458)`).Scan(&applied); err != nil || applied {
		return err
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_usage_valuations
ADD COLUMN revaluation_proof JSONB,
ADD COLUMN revaluation JSONB;
INSERT INTO gateway_schema_migrations(version) VALUES(458)`)
	return err
}

type RevalueScope struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Provider string    `json:"provider,omitempty"`
	Model    string    `json:"model,omitempty"`
	Team     string    `json:"team,omitempty"`
}

type RevalueAccess struct {
	Scoped                       bool
	UserID, Role, Organization   string
	MembershipRoles, CustomRoles bool
	Plan                         *config.PlanEntitlementsConfig `json:"-"`
}

type RevalueResult struct {
	Count       int     `json:"count"`
	TotalUSD    *string `json:"total_usd"`
	Added       int     `json:"added"`
	Changed     int     `json:"changed"`
	Skipped     int     `json:"skipped"`
	Fingerprint string  `json:"fingerprint"`
}

type RevalueCandidate struct {
	ID               int64
	Event            UsageEvent
	State, Reason    string
	priceBookVersion int64
	Proof            *RevaluationProof
}

type RevaluePriceRevision struct {
	Version int64
	Prices  []config.ManualPrice
}

type revalueChange struct {
	ID                 int64
	Team, Organization string
	State, Reason      string
	Value              UsageValuation
	Source             string
	PriceBookVersion   int64
}

type RevalueResolver func(RevalueCandidate, RevaluePriceRevision) (UsageValuation, string, int64)

// RevalueUsage selects candidates in one database snapshot. Apply keeps the
// authorized control state locked while it compares the signed plan and
// commits the estimates, copy notifications and audit record together.
func (s *Store) RevalueUsage(ctx context.Context, scope RevalueScope, access RevalueAccess, version int64, fingerprint, requestID string, sign func(string) string, resolve RevalueResolver) (RevalueResult, error) {
	var result RevalueResult
	apply := fingerprint != ""
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if apply {
		opts = pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}
	}
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	controlLock := ""
	if apply {
		// timeout-policy:fixed return a preview conflict promptly on contention rather than holding actor or control locks for the admin step's full budget
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
			return result, err
		}
		if err := lockRevalueActor(ctx, tx, access); err != nil {
			return result, err
		}
		controlLock = " FOR SHARE"
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`+controlLock).Scan(&current); err != nil {
		return result, err
	}
	if version != current {
		return result, ErrConflict
	}
	if access.Scoped {
		if scope.Team == "" {
			return result, ErrTeamForbidden
		}
		if apply {
			if err := lockRevalueTeam(ctx, tx, scope.Team, access); err != nil {
				return result, err
			}
		}
		if access.Plan != nil {
			for _, right := range []string{"usage_analytics", "usage_revaluation"} {
				allowed, err := entitledResourceTeams(ctx, tx, []string{scope.Team}, *access.Plan, right)
				if err != nil {
					return result, err
				}
				if len(allowed) != 1 {
					return result, ErrTeamForbidden
				}
			}
		}
	}

	candidates, err := revalueCandidates(ctx, tx, scope, access)
	if err != nil {
		return result, err
	}
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode([]any{"usage_revaluation:v1", scope, access, auditActor(ctx), version}); err != nil {
		return result, err
	}
	changes := make([]revalueChange, 0, len(candidates))
	total := new(big.Rat)
	var historical RevaluePriceRevision
	for _, c := range candidates {
		// Each revision is a full replacement. A revert marks a YAML
		// interval but cannot prove what the old YAML contained.
		var history RevaluePriceRevision
		if c.Proof != nil && c.priceBookVersion != 0 {
			if c.priceBookVersion != historical.Version {
				var body []byte
				if err := tx.QueryRow(ctx, `SELECT body FROM gateway_price_book_revisions WHERE version=$1`, c.priceBookVersion).Scan(&body); err != nil {
					return result, err
				}
				historical = RevaluePriceRevision{Version: c.priceBookVersion}
				if err := json.Unmarshal(body, &historical.Prices); err != nil {
					return result, err
				}
			}
			history = historical
		}
		value, source, priceBookVersion := resolve(c, history)
		if err := encoder.Encode([]any{c.ID, c.State, c.Reason, c.Event.Team, c.Event.Organization, c.Proof, value, source, priceBookVersion}); err != nil {
			return result, err
		}
		if value.AmountUSD == nil || value.Rate == nil || (c.State == "estimated" && value.State != "known") {
			result.Skipped++
			continue
		}
		amount, ok := new(big.Rat).SetString(*value.AmountUSD)
		if !ok || amount.Sign() < 0 {
			return result, errors.New("invalid resolved valuation amount")
		}
		total.Add(total, amount)
		changes = append(changes, revalueChange{ID: c.ID, Team: c.Event.Team, Organization: c.Event.Organization,
			State: c.State, Reason: c.Reason, Value: value, Source: source, PriceBookVersion: priceBookVersion})
	}
	result.Count = len(changes)
	if result.Count > 0 {
		amount := total.FloatString(24)
		result.TotalUSD = &amount
	}
	result.Fingerprint = sign(hex.EncodeToString(hash.Sum(nil)))
	if !apply {
		return result, tx.Commit(ctx)
	}
	if subtle.ConstantTimeCompare([]byte(fingerprint), []byte(result.Fingerprint)) != 1 {
		return RevalueResult{}, ErrConflict
	}
	if len(changes) == 0 {
		return result, tx.Commit(ctx)
	}
	if err := writeRevaluations(ctx, tx, changes, &result); err != nil {
		return RevalueResult{}, err
	}
	target, err := json.Marshal(struct {
		Scope   RevalueScope `json:"scope"`
		Added   int          `json:"added"`
		Changed int          `json:"changed"`
		Skipped int          `json:"skipped"`
	}{scope, result.Added, result.Changed, result.Skipped})
	if err != nil {
		return RevalueResult{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id,organization_id)
VALUES('valuation.revalue',$1,$2,$3,COALESCE((SELECT organization_id FROM gateway_teams WHERE id=$4),''))`, string(target), auditActor(ctx), requestID, scope.Team)
	if err != nil {
		return RevalueResult{}, err
	}
	return result, tx.Commit(ctx)
}

func lockRevalueActor(ctx context.Context, tx pgx.Tx, access RevalueAccess) error {
	// Fence the authorized session against a role or membership mutation
	// using the user lock that protects console authority changes.
	if access.UserID != "" {
		var role, org, custom string
		if err := tx.QueryRow(ctx, `SELECT `+presentedRole+`,COALESCE(u.organization_id,''),COALESCE(`+customRoleBindingSQL+`,'')
FROM gateway_console_users u`+customRoleUserJoins+` WHERE u.id=$1 AND u.disabled_at IS NULL FOR SHARE OF u`, access.UserID).Scan(&role, &org, &custom); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTeamForbidden
			}
			return err
		}
		if role != access.Role || (access.Organization != "" && access.Organization != org) || access.CustomRoles && custom != "" {
			return ErrTeamForbidden
		}
	}
	return nil
}

func lockRevalueTeam(ctx context.Context, tx pgx.Tx, team string, access RevalueAccess) error {
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_effective_user_teams m WHERE m.user_id=$1 AND m.team_id=t.id
AND (NOT $3 OR m.role='admin')) FROM gateway_teams t WHERE t.id=$2 AND t.deleted_at IS NULL
AND ($4='' OR t.organization_id=$4 AND EXISTS(SELECT 1 FROM gateway_organizations o WHERE o.id=$4 AND o.deleted_at IS NULL))
FOR SHARE OF t`, access.UserID, team, access.MembershipRoles, access.Organization).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !allowed {
		return ErrTeamForbidden
	}
	return err
}

func revalueCandidates(ctx context.Context, tx pgx.Tx, scope RevalueScope, access RevalueAccess) ([]RevalueCandidate, error) {
	rows, err := tx.Query(ctx, `SELECT e.id,e.occurred_at,e.team,coalesce(e.organization_id,''),e.operation,e.model,e.provider,e.status,
coalesce(v.state,'unvalued'),coalesce(v.reason,'valuation_not_recorded'),v.revaluation_proof,coalesce(e.quota_reservation_id,''),m.body,coalesce(m.fingerprint,''),
COALESCE((SELECT CASE WHEN b.is_override THEN b.version END FROM gateway_price_book_revisions b
WHERE b.occurred_at <= e.occurred_at ORDER BY b.version DESC LIMIT 1),0)
FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id
LEFT JOIN gateway_quota_measurements m ON m.id=e.quota_reservation_id AND e.attempts=1 AND v.revaluation_proof IS NULL
WHERE e.occurred_at >= $1 AND e.occurred_at < $2 AND ($3='' OR e.provider=$3) AND ($4='' OR e.model=$4)
AND ($5='' OR e.team=$5) AND (NOT $6 OR `+inOrganizationOf("e.organization_id", "$5")+`)
AND ($7='' OR e.organization_id=$7)
AND (v.usage_id IS NULL OR v.state='estimated' OR (v.state='unknown' AND v.amount_usd IS NULL AND v.reason IN ('rate_unavailable','response_model_mismatch')))
AND `+revaluableRevision+`
AND e.operation IN ('chat','responses','messages','embeddings')
AND NOT EXISTS (SELECT 1 FROM gateway_usage_charge_lines l WHERE l.usage_id=e.id)
AND e.status BETWEEN 200 AND 299 AND NULLIF(e.cache_kind,'') IS NULL AND NULLIF(e.error_code,'') IS NULL
AND NULLIF(e.guardrail_blocked,'') IS NULL AND COALESCE(e.attempts,1)=1
ORDER BY e.occurred_at,e.id LIMIT $8`, scope.From, scope.To, scope.Provider, scope.Model, scope.Team, access.Scoped, access.Organization, maxRevalueCandidates+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []RevalueCandidate
	for rows.Next() {
		var c RevalueCandidate
		var proof, measurement []byte
		var reservation, measurementFP string
		if err := rows.Scan(&c.ID, &c.Event.At, &c.Event.Team, &c.Event.Organization, &c.Event.Operation, &c.Event.Model,
			&c.Event.Provider, &c.Event.Status, &c.State, &c.Reason, &proof, &reservation, &measurement, &measurementFP, &c.priceBookVersion); err != nil {
			return nil, err
		}
		if len(proof) > 0 {
			if err := json.Unmarshal(proof, &c.Proof); err != nil {
				return nil, err
			}
		}
		if c.Proof == nil && len(measurement) != 0 {
			proof, ok, err := checkedChargeMeasurement(measurement, measurementFP, reservation)
			if err != nil {
				return nil, err
			}
			if ok && proof.ProviderID == c.Event.Provider && proof.Unit == "" && proof.ResponseModel != "" {
				tokens := proof.Tokens()
				// An old measurement cannot prove an explicit zero for a
				// category required on the wire by today's rate.
				c.Proof = &RevaluationProof{Model: proof.ResponseModel, Connection: proof.Connection, Tokens: tokens,
					CacheReadReported: tokens.CacheRead > 0, CacheWriteReported: tokens.CacheWrite > 0 || tokens.CacheWrite1h > 0}
			}
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(candidates) > maxRevalueCandidates {
		return nil, ErrRevalueScopeTooLarge
	}
	return candidates, nil
}

func writeRevaluations(ctx context.Context, tx pgx.Tx, changes []revalueChange, result *RevalueResult) error {
	var at time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return err
	}
	for start := 0; start < len(changes); start += revalueBatchSize {
		group := changes[start:min(start+revalueBatchSize, len(changes))]
		ids := make([]int64, 0, len(group))
		teams, organizations := make([]string, 0, len(group)), make([]string, 0, len(group))
		for _, change := range group {
			ids = append(ids, change.ID)
			teams = append(teams, change.Team)
			organizations = append(organizations, change.Organization)
		}
		// A removal or change of owner after the plan's snapshot must not
		// carry the valuation into a different scope. Lock in ID order.
		locked, err := tx.Exec(ctx, `SELECT e.id FROM gateway_usage_events e
JOIN unnest($1::bigint[],$2::text[],$3::text[]) AS p(id,team,organization_id)
ON e.id=p.id AND e.team=p.team AND coalesce(e.organization_id,'')=p.organization_id
ORDER BY e.id FOR SHARE OF e`, ids, teams, organizations)
		if err != nil {
			return err
		}
		if locked.RowsAffected() != int64(len(ids)) {
			return ErrConflict
		}
		batch := &pgx.Batch{}
		for _, change := range group {
			rate, err := json.Marshal(change.Value.Rate)
			if err != nil {
				return err
			}
			if len(rate) > 32768 {
				return errors.New("revaluation rate snapshot too large")
			}
			digest := sha256.Sum256(rate)
			rateID := hex.EncodeToString(digest[:])
			record := Revaluation{At: at, By: auditActor(ctx), Source: change.Source, PriceBookVersion: change.PriceBookVersion, OriginalState: change.State, OriginalReason: change.Reason}
			meta, err := json.Marshal(record)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO gateway_usage_rate_snapshots(id,body) VALUES($1,$2) ON CONFLICT(id) DO NOTHING`, rateID, rate)
			if change.State == "unvalued" {
				batch.Queue(`INSERT INTO gateway_usage_valuations(usage_id,rate_snapshot_id,state,reason,amount_usd,input_amount_usd,output_amount_usd,revaluation,basis)
VALUES($1,$2,$8,$3,$4::numeric,$5::numeric,$6::numeric,$7,$9) ON CONFLICT(usage_id) DO NOTHING`,
					change.ID, rateID, change.Value.Reason, change.Value.AmountUSD, change.Value.InputAmountUSD, change.Value.OutputAmountUSD, meta, change.Value.State, change.Value.Basis)
				result.Added++
			} else {
				batch.Queue(`UPDATE gateway_usage_valuations v SET rate_snapshot_id=$2,state=$9,reason=$3,amount_usd=$4::numeric,basis=$10,
input_amount_usd=$5::numeric,output_amount_usd=$6::numeric,
revaluation=$7::jsonb || jsonb_build_object('original_rate_snapshot_id',rate_snapshot_id,'original_amount_usd',amount_usd::text,'original_basis',basis)
WHERE usage_id=$1 AND state=$11 AND reason=$8 AND `+revaluableRevision,
					change.ID, rateID, change.Value.Reason, change.Value.AmountUSD, change.Value.InputAmountUSD, change.Value.OutputAmountUSD, meta, change.Reason, change.Value.State, change.Value.Basis, change.State)
				result.Changed++
			}
		}
		batch.Queue(`INSERT INTO gateway_analytics_copy_changes(event_id)
SELECT unnest($1::bigint[]) WHERE EXISTS(SELECT 1 FROM gateway_analytics_copy_state WHERE id=1 AND enabled)`, ids)
		br := tx.SendBatch(ctx, batch)
		for range ids {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return err
			}
			tag, err := br.Exec()
			if err != nil || tag.RowsAffected() != 1 {
				_ = br.Close()
				if err != nil {
					return err
				}
				return ErrConflict
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
	}
	return nil
}
