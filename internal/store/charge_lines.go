package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/usagerepo"

	"github.com/jackc/pgx/v5"
)

// ChargeLine is one provider send of a request.
type ChargeLine = usagerepo.ChargeLine

// Line outcomes and constructors (usagerepo).
const (
	LineAnswered         = usagerepo.LineAnswered
	LineProviderError    = usagerepo.LineProviderError
	LineTransportFailure = usagerepo.LineTransportFailure
	LineUnmeasured       = usagerepo.LineUnmeasured
)

var (
	EarlierLine     = usagerepo.EarlierLine
	ComposeAttempts = usagerepo.ComposeAttempts
)

// Charge lines (attempt_charge_lines): one immutable line per
// provider send of a request, under the request's usage event. The request
// valuation is the sum of its lines: known when every line is known,
// partial when an earlier send cannot be valued, unknown when the answering
// send cannot. Lines add to spend; they never count as client requests.

func migrateChargeLines(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=167)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_usage_charge_lines(
 usage_id BIGINT NOT NULL REFERENCES gateway_usage_events(id) ON DELETE CASCADE,
 attempt SMALLINT NOT NULL CHECK(attempt BETWEEN 1 AND 100),
 provider TEXT NOT NULL CHECK(char_length(provider) BETWEEN 1 AND 256),
 model TEXT NOT NULL CHECK(char_length(model) BETWEEN 1 AND 256),
 outcome TEXT NOT NULL CHECK(outcome IN('answered','provider_error','transport_failure','unmeasured_answer')),
 status INT CHECK(status IS NULL OR status BETWEEN 100 AND 599),
 final BOOLEAN NOT NULL,
 state TEXT NOT NULL CHECK(state IN('known','unknown')),
 reason TEXT NOT NULL CHECK(char_length(reason) BETWEEN 1 AND 64),
 amount_usd NUMERIC CHECK(amount_usd IS NULL OR amount_usd>=0),
 input_tokens BIGINT CHECK(input_tokens IS NULL OR input_tokens>=0),
 output_tokens BIGINT CHECK(output_tokens IS NULL OR output_tokens>=0),
 rate_snapshot_id TEXT REFERENCES gateway_usage_rate_snapshots(id),
 PRIMARY KEY(usage_id,attempt),
 CHECK((state='known')=(amount_usd IS NOT NULL)));
INSERT INTO gateway_schema_migrations(version) VALUES(167)`)
	return err
}

// insertChargeLinesTx writes the lines of a usage event inside its
// recording transaction.
func insertChargeLinesTx(ctx context.Context, tx pgx.Tx, usageID int64, v *UsageValuation) error {
	if v == nil || len(v.Lines) == 0 {
		return nil
	}
	if len(v.Lines) > 100 {
		return ErrConflict
	}
	for _, l := range v.Lines {
		var rateID *string
		if l.Rate != nil {
			body, err := json.Marshal(l.Rate)
			if err != nil {
				return err
			}
			if len(body) > 32768 {
				return ErrConflict
			}
			hash := sha256.Sum256(body)
			value := hex.EncodeToString(hash[:])
			rateID = &value
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_usage_rate_snapshots(id,body) VALUES($1,$2) ON CONFLICT(id) DO NOTHING`, value, body); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_usage_charge_lines(usage_id,attempt,provider,model,outcome,status,final,state,reason,amount_usd,input_tokens,output_tokens,rate_snapshot_id,basis) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::numeric,$11,$12,$13,$14)`, usageID, l.Attempt, l.Provider, l.Model, l.Outcome, l.Status, l.Final, l.State, l.Reason, l.AmountUSD, l.InputTokens, l.OutputTokens, rateID, l.Basis); err != nil {
			return err
		}
	}
	return nil
}

// valuationChargeLines attaches the charge lines of a page of valuation
// rows, read in the page's own transaction. Only the page's events are
// read, after the authorized filter chose them.
func valuationChargeLines(ctx context.Context, tx pgx.Tx, items []ValuationRow) error {
	ids := make([]string, 0, len(items))
	at := map[string]int{}
	for i, item := range items {
		if item.EventID != "" {
			ids = append(ids, item.EventID)
			at[item.EventID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT e.internal_event_id,l.attempt,l.provider,l.model,l.outcome,l.status,l.final,l.state,l.reason,l.amount_usd::text,l.input_tokens,l.output_tokens,p.body,l.basis FROM gateway_usage_charge_lines l JOIN gateway_usage_events e ON e.id=l.usage_id LEFT JOIN gateway_usage_rate_snapshots p ON p.id=l.rate_snapshot_id WHERE e.internal_event_id=ANY($1) ORDER BY e.internal_event_id,l.attempt`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var l ChargeLine
		var raw []byte
		if err = rows.Scan(&id, &l.Attempt, &l.Provider, &l.Model, &l.Outcome, &l.Status, &l.Final, &l.State, &l.Reason, &l.AmountUSD, &l.InputTokens, &l.OutputTokens, &raw, &l.Basis); err != nil {
			return err
		}
		if len(raw) > 0 {
			if err = json.Unmarshal(raw, &l.Rate); err != nil {
				return err
			}
		}
		i := at[id]
		items[i].Lines = append(items[i].Lines, l)
	}
	return rows.Err()
}
