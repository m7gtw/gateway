package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"

	"github.com/jackc/pgx/v5"
)

// PanicState is the gateway-wide emergency stop, shared by every
// replica through the control version.
type PanicState = controlrepo.PanicState

// v63: one row; engaging never waits on a version check.
func migratePanic(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=63)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_panic(id SMALLINT PRIMARY KEY CHECK(id=1),engaged BOOLEAN NOT NULL,reason TEXT NOT NULL CHECK(char_length(reason)<=500),actor TEXT NOT NULL,at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
INSERT INTO gateway_panic(id,engaged,reason,actor) VALUES(1,false,'','');
INSERT INTO gateway_schema_migrations(version) VALUES(63)`)
	return e
}

func panicState(ctx context.Context, tx pgx.Tx) (PanicState, error) {
	var p PanicState
	err := tx.QueryRow(ctx, `SELECT engaged,reason,actor,at FROM gateway_panic WHERE id=1`).Scan(&p.Engaged, &p.Reason, &p.Actor, &p.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return PanicState{}, nil
	}
	return p, err
}

// ControlHead reads the control version and the emergency stop in one
// round trip, without the snapshot: the cross-replica sync applies the stop
// from it on every tick, and compares the version with the one it applies to
// skip reading a snapshot that did not change.
func (s *Store) ControlHead(ctx context.Context) (int64, PanicState, error) {
	var version int64
	var p PanicState
	err := s.pool.QueryRow(ctx, `SELECT c.version,coalesce(p.engaged,false),coalesce(p.reason,''),coalesce(p.actor,''),coalesce(p.at,'epoch'::timestamptz) FROM gateway_control_state c LEFT JOIN gateway_panic p ON p.id=1 WHERE c.id=1`).Scan(&version, &p.Engaged, &p.Reason, &p.Actor, &p.At)
	if err != nil {
		return 0, PanicState{}, err
	}
	if !p.Engaged && p.Reason == "" && p.Actor == "" && p.At.Unix() == 0 {
		// No row: as panicState reads it.
		p = PanicState{}
	}
	return version, p, nil
}

// SetPanic records the switch and bumps the control version, so every replica
// applies it on its next sync. It does not compare versions: an emergency
// stop must never lose to a concurrent edit.
func (s *Store) SetPanic(ctx context.Context, engaged bool, reason, actor, requestID string) (int64, PanicState, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, PanicState{}, err
	}
	defer tx.Rollback(ctx)
	var p PanicState
	if err = tx.QueryRow(ctx, `UPDATE gateway_panic SET engaged=$1,reason=$2,actor=$3,at=clock_timestamp() WHERE id=1 RETURNING engaged,reason,actor,at`, engaged, reason, actor).Scan(&p.Engaged, &p.Reason, &p.Actor, &p.At); err != nil {
		return 0, p, err
	}
	var version int64
	if err = tx.QueryRow(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1 RETURNING version`).Scan(&version); err != nil {
		return 0, p, err
	}
	action := "panic.release"
	if engaged {
		action = "panic.engage"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "gateway", actor, requestID, version); err != nil {
		return 0, p, err
	}
	return version, p, tx.Commit(ctx)
}
