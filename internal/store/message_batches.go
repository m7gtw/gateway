package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Message batches (message_batches) are batches of engine
// whose endpoint is /v1/messages. They share the tables of the OpenAI-style
// batches; these reads keep each API to its own kind.

// MessageBatchEndpoint is the endpoint that marks a message batch.
const MessageBatchEndpoint = "/v1/messages"

// MessageBatchResultRetention is how long results stay readable after
// creation, as the Anthropic API documents (29 days).
const MessageBatchResultRetention = 29 * 24 * time.Hour

// ErrBatchNotEnded refuses to delete a batch that can still run.
var ErrBatchNotEnded = errors.New("batch has not ended")

// ListTeamBatches lists one team's batches of one kind, newest first:
// messages true lists message batches only, false every other batch. With
// afterID it continues after that batch (older ones); with beforeID it lists
// the ones newer than it. It returns one row more than limit when there are
// more, so the caller can say has_more.
func (s *Store) ListTeamBatches(ctx context.Context, team string, messages bool, beforeID, afterID string, limit int) ([]Batch, error) {
	if limit <= 0 || limit > 1000 {
		limit = 20
	}
	order := "DESC"
	cursor := ""
	args := []any{team, MessageBatchEndpoint, messages, limit + 1}
	switch {
	case afterID != "":
		cursor = ` AND (created_at,id) < (SELECT created_at,id FROM gateway_batches WHERE id=$5 AND team_id=$1)`
		args = append(args, afterID)
	case beforeID != "":
		cursor = ` AND (created_at,id) > (SELECT created_at,id FROM gateway_batches WHERE id=$5 AND team_id=$1)`
		args = append(args, beforeID)
		order = "ASC"
	}
	rows, err := s.pool.Query(ctx, `SELECT `+batchColumns+` FROM gateway_batches WHERE team_id=$1 AND ((endpoint=$2)=$3)`+cursor+` ORDER BY created_at `+order+`,id `+order+` LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Batch{}
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if order == "ASC" {
		// Newest first, whatever the direction of the cursor; the extra
		// row is the oldest-side neighbor only for afterID, so keep the
		// limit from the cursor side.
		more := len(out) > limit
		if more {
			out = out[:limit]
		}
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
		if more {
			out = append(out, Batch{})
		}
	}
	return out, nil
}

// MessageBatchResultsPage reads up to limit results after a line, in line
// order, so the results endpoint streams a large batch without holding it.
func (s *Store) MessageBatchResultsPage(ctx context.Context, id string, afterLine, limit int) ([]BatchItem, error) {
	rows, err := s.pool.Query(ctx, `SELECT batch_id,line,custom_id,status,status_code,response,COALESCE(request_id,''),COALESCE(error,'') FROM gateway_batch_items WHERE batch_id=$1 AND line>$2 ORDER BY line LIMIT $3`, id, afterLine, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BatchItem{}
	for rows.Next() {
		var it BatchItem
		var resp []byte
		if err := rows.Scan(&it.BatchID, &it.Line, &it.CustomID, &it.Status, &it.Code, &resp, &it.Request, &it.Error); err != nil {
			return nil, err
		}
		it.Response = resp
		out = append(out, it)
	}
	return out, rows.Err()
}

// DeleteMessageBatch removes an ended message batch of a team with its
// requests and results, and deletes its input file. A batch that can still
// run is refused with ErrBatchNotEnded.
func (s *Store) DeleteMessageBatch(ctx context.Context, id, team string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status, input string
	err = tx.QueryRow(ctx, `SELECT status,input_file_id FROM gateway_batches WHERE id=$1 AND team_id=$2 AND endpoint=$3 FOR UPDATE`, id, team, MessageBatchEndpoint).Scan(&status, &input)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	}
	if err != nil {
		return err
	}
	switch status {
	case "completed", "failed", "cancelled", "expired":
	default:
		return ErrBatchNotEnded
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_batches WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_files SET deleted_at=COALESCE(deleted_at,now()),content=''::bytea WHERE id=$1 AND team_id=$2`, input, team); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PurgeMessageBatchResults clears the requests and results of message
// batches older than their result retention; the batch row stays readable.
func (s *Store) PurgeMessageBatchResults(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_batch_items i SET body='{}'::jsonb,response=NULL FROM gateway_batches b WHERE b.id=i.batch_id AND b.endpoint=$1 AND b.created_at<now()-make_interval(secs=>$2) AND b.status IN('completed','failed','cancelled','expired') AND (i.response IS NOT NULL OR i.body<>'{}'::jsonb)`, MessageBatchEndpoint, MessageBatchResultRetention.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
