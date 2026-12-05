package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"io"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// ErrStreamClocksNotFound answers a revert when no override exists.
var ErrStreamClocksNotFound = controlrepo.ErrStreamClocksNotFound

func streamClocksOverride(ctx context.Context, tx pgx.Tx) (*config.StreamTimeouts, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT body FROM gateway_stream_clock_override WHERE id=1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var value config.StreamTimeouts
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&value) != nil || decoder.Decode(&extra) != io.EOF || config.ValidateStreamClockOverride(&value) != nil {
		return nil, errors.New("invalid persisted stream clock override")
	}
	return &value, nil
}

// SetStreamClocks writes (value set) or removes (nil) the stream clock
// override under the configuration version lock, with the committed audit
// trail. The gateway validates the complete candidate snapshot first.
func (s *Store) SetStreamClocks(ctx context.Context, value *config.StreamTimeouts, expected int64, requestID string) (int64, error) {
	if value != nil {
		if err := config.ValidateStreamClockOverride(value); err != nil {
			return 0, err
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	action := "stream_timeouts.revert"
	if value == nil {
		result, err := tx.Exec(ctx, `DELETE FROM gateway_stream_clock_override WHERE id=1`)
		if err != nil {
			return 0, err
		}
		if result.RowsAffected() == 0 {
			return version, ErrStreamClocksNotFound
		}
	} else {
		action = "stream_timeouts.set"
		raw, err := json.Marshal(value)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_stream_clock_override(id,body) VALUES(1,$1) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body`, raw); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,'stream_timeouts',$2,$3,$4)`, action, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
