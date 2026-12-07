package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrConsoleSetupDone: the first administrator was already created, by the
// setup token or any other way, so the setup token is spent.
var ErrConsoleSetupDone = errors.New("console setup is already complete")

// migrateConsoleSetup creates the one-row record of the setup token's single
// use. The row is the one-use state: it exists from the moment the first
// administrator is created through the console's first-visit screen, and
// nothing ever deletes it.
func migrateConsoleSetup(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=435)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS gateway_console_setup(id SMALLINT PRIMARY KEY CHECK(id=1),user_id TEXT NOT NULL,request_id TEXT NOT NULL DEFAULT '',completed_at TIMESTAMPTZ NOT NULL DEFAULT now()); INSERT INTO gateway_schema_migrations(version) VALUES(435)`)
	return err
}

// consoleSetupDone is the closed state: the setup row exists, or a named
// global administrator does (active or disabled: a gateway that ever had
// one is not waiting for its first).
const consoleSetupDone = `SELECT EXISTS(SELECT 1 FROM gateway_console_setup) OR EXISTS(SELECT 1 FROM gateway_console_users WHERE role='admin')`

// ErrLastAdministrator: the change would leave a gateway that has no shared
// admin token without any active global administrator.
var ErrLastAdministrator = errors.New("the last active administrator cannot be disabled or demoted")

type lastAdministratorGuardKey struct{}

// WithLastAdministratorGuard makes UpdateConsoleUser and DisableConsoleUser
// refuse to demote or disable the only active global administrator. The
// caller sets it when the configuration has no shared admin token, the
// credential that would otherwise let an operator back in.
func WithLastAdministratorGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, lastAdministratorGuardKey{}, true)
}

// guardLastAdministrator locks the active global administrators, in ID
// order and before the caller locks its own row, so two administrators
// who demote or disable each other at the same moment are serialized: the
// second finds itself alone and is refused.
func guardLastAdministrator(ctx context.Context, tx pgx.Tx, id string, staysAdministrator bool) error {
	if on, _ := ctx.Value(lastAdministratorGuardKey{}).(bool); !on || staysAdministrator {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT id FROM gateway_console_users WHERE role='admin' AND disabled_at IS NULL ORDER BY id FOR UPDATE`)
	if err != nil {
		return err
	}
	administrators, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(administrators) == 1 && administrators[0] == id {
		return ErrLastAdministrator
	}
	return nil
}

// ConsoleAdministrators reports whether the gateway ever had a named global
// administrator or a completed setup, and how many are active now.
func (s *Store) ConsoleAdministrators(ctx context.Context) (ever bool, active int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT (`+consoleSetupDone[len("SELECT "):]+`),(SELECT count(*) FROM gateway_console_users WHERE role='admin' AND disabled_at IS NULL)`).Scan(&ever, &active)
	return ever, active, err
}

// ConsoleSetupDone reports whether the setup token can no longer be used.
func (s *Store) ConsoleSetupDone(ctx context.Context) (bool, error) {
	var done bool
	err := s.pool.QueryRow(ctx, consoleSetupDone).Scan(&done)
	return done, err
}

// CompleteConsoleSetup creates the first administrator and spends the setup
// token, in one transaction. The setup row is taken first: its primary key
// makes every concurrent caller, on this replica or another, wait for the
// first one's commit and then find the row, so exactly one administrator is
// created and every other call gets ErrConsoleSetupDone. A repeat of the
// call that won (a retry after a lost answer) gets it too: the credential
// is disclosed once.
func (s *Store) CompleteConsoleSetup(ctx context.Context, name string, digest []byte, requestID string) (ConsoleUser, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ConsoleUser{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_console_setup(id,user_id,request_id) VALUES(1,'',$1) ON CONFLICT (id) DO NOTHING`, requestID)
	if err != nil {
		return ConsoleUser{}, err
	}
	if tag.RowsAffected() == 0 {
		return ConsoleUser{}, ErrConsoleSetupDone
	}
	var admins bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_console_users WHERE role='admin')`).Scan(&admins); err != nil {
		return ConsoleUser{}, err
	}
	if admins {
		// Refused without spending anything: the rollback drops the row.
		return ConsoleUser{}, ErrConsoleSetupDone
	}
	u, err := createConsoleUserTx(ctx, tx, name, "admin", nil, nil, digest, "setup_token", requestID)
	if err != nil {
		return u, err
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_console_setup SET user_id=$1 WHERE id=1`, u.ID); err != nil {
		return u, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('console_setup.complete',$1,'setup_token',$2)`, u.ID, requestID); err != nil {
		return u, err
	}
	return u, tx.Commit(ctx)
}
