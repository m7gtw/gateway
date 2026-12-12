package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AutoRouteSample is one captured request an auto alias routed: the
// record's description, without its envelope, and what the request log
// kept of the decision.
type AutoRouteSample struct {
	Capture ContentCapture
	// Choice is the tier or route the router recorded and Reason why.
	Choice, Reason string
	// InputTokens and OutputTokens are nil when the request log has none.
	InputTokens, OutputTokens *int64
}

// AutoRouteTuningSample lists the newest captured requests of a time range
// that alias routed and that were answered, within the reader's teams, at
// most f.Limit, and whether the range held more. A capture counts only with
// its request log row: the row says what the router chose and what the
// tokens were. aliases are the router and the aliases it routes to, the
// only values a capture of it can name as its model.
//
// It returns no content: the envelopes are read afterwards, one at a time
// (AutoRouteTuningEnvelope), so the audit row of the read is committed
// here, before any of them leaves storage, and no transaction stays open
// while they are decrypted. The row says which teams, which alias, the
// widest copy the reader may be handed (view) and how many records.
func (s *Store) AutoRouteTuningSample(ctx context.Context, f ContentCaptureFilter, alias string, aliases []string, from, to time.Time, view, requestID string) ([]AutoRouteSample, bool, error) {
	if f.Limit < 1 {
		return []AutoRouteSample{}, false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	// The lateral row is the request's own: same team, same request ID,
	// close in time, as the organization rule of contentScope reads it.
	rows, err := tx.Query(ctx, `SELECT `+contentColumns+`,u.choice,u.reason,u.tokens_in,u.tokens_out FROM gateway_content_captures
JOIN LATERAL (SELECT COALESCE(ue.auto_route_choice,'') AS choice,COALESCE(ue.auto_route_reason,'') AS reason,ue.input_tokens AS tokens_in,ue.output_tokens AS tokens_out
 FROM gateway_usage_events ue WHERE ue.request_id=gateway_content_captures.request_id AND ue.team=gateway_content_captures.team_id AND ue.auto_route=$6 AND ue.status BETWEEN 200 AND 299
 AND ue.occurred_at BETWEEN gateway_content_captures.occurred_at-`+requestRowWindow+` AND gateway_content_captures.occurred_at+`+requestRowWindow+`
 ORDER BY abs(extract(epoch FROM ue.occurred_at-gateway_content_captures.occurred_at)),ue.id LIMIT 1) u ON true
WHERE `+contentScope+` AND gateway_content_captures.occurred_at >= $3 AND gateway_content_captures.occurred_at < $4 AND captured IN ('request','both') AND model = ANY($7::text[])
ORDER BY gateway_content_captures.occurred_at DESC,gateway_content_captures.id DESC LIMIT $5`, f.All, teamsArg(f.Teams), from, to, f.Limit+1, alias, aliases)
	if err != nil {
		return nil, false, err
	}
	out := []AutoRouteSample{}
	for rows.Next() {
		var sample AutoRouteSample
		c := &sample.Capture
		if err := rows.Scan(&c.ID, &c.RequestID, &c.TeamID, &c.KeyID, &c.Model, &c.Operation, &c.Status, &c.Captured, &c.Stream, &c.RequestBytes, &c.ResponseBytes, &c.RequestTruncated, &c.ResponseTruncated, &c.OutputBlocked, &c.KeyRef, &c.OccurredAt, &c.CreatedAt, &c.ExpiresAt, &c.RequestView, &c.Purposes, &c.SentBytes, &c.SentTruncated, &c.EvaluationExpiresAt, &c.MediaCount, &c.MediaBytes, &c.ReasoningBytes, &c.ReasoningTruncated,
			&sample.Choice, &sample.Reason, &sample.InputTokens, &sample.OutputTokens); err != nil {
			rows.Close()
			return nil, false, err
		}
		out = append(out, sample)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	// One row past the limit only says the range held more: it is neither
	// returned nor counted as read.
	truncated := len(out) > f.Limit
	if truncated {
		out = out[:f.Limit]
	}
	if len(out) == 0 {
		return out, false, nil
	}
	scope := "teams:all"
	if !f.All {
		scope = "teams:" + strings.Join(f.Teams, ",")
		if len(scope) > 400 {
			scope = fmt.Sprintf("teams:%d", len(f.Teams))
		}
	}
	if err = contentAudit(ctx, tx, "content_capture.route_tuning", scope+" alias:"+alias+" view:"+view, requestID, int64(len(out))); err != nil {
		return nil, false, err
	}
	return out, truncated, tx.Commit(ctx)
}

// AutoRouteTuningEnvelope reads the envelope of one record of a sample
// AutoRouteTuningSample listed and audited, again within the reader's
// teams. A record that expired or was deleted since is not found.
func (s *Store) AutoRouteTuningEnvelope(ctx context.Context, f ContentCaptureFilter, id string) (wrappedKey, ciphertext []byte, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT wrapped_key,ciphertext FROM gateway_content_captures WHERE `+contentScope+` AND id=$3`, f.All, teamsArg(f.Teams), id).Scan(&wrappedKey, &ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, nil
	}
	return wrappedKey, ciphertext, err == nil, err
}

// AuditTuningDisclosures records the prompts a tuning run hands its reader
// verbatim, as suggested examples: one content_capture.read row per record,
// in one transaction, written before the answer leaves. views names, by
// record ID, the copy that was read.
func (s *Store) AuditTuningDisclosures(ctx context.Context, records []ContentCapture, views map[string]string, requestID string) error {
	if len(records) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, c := range records {
		if err := contentAudit(ctx, tx, "content_capture.read", "capture:"+c.ID+" request:"+c.RequestID+" team:"+c.TeamID+" view:"+views[c.ID]+" via:route_tuning", requestID, 0); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
