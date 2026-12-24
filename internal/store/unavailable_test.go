package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestStorageBoundEndsAsUnavailablePostgres: an admission read that gets no
// answer within its bound (another session holds the keys table locked)
// ends at the bound with an error Unavailable reports, which the gateway
// answers with 503; it is never a "no such key" that would answer 401. Once
// the database answers again, an unknown key is an answer, not an outage.
func TestStorageBoundEndsAsUnavailablePostgres(t *testing.T) {
	t.Run("error classes", unavailableSeparatesNoAnswerFromAnAnswer)
	s, ctx := inventoryTestStore(t)
	locker, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background())
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_managed_keys IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	digest := make([]byte, 32)
	const bound = time.Second
	bounded, cancel := context.WithTimeout(ctx, bound)
	started := time.Now()
	key, err := s.LookupManagedKey(bounded, digest)
	elapsed := time.Since(started)
	cancel()
	if elapsed > bound+2*time.Second {
		t.Fatalf("the read outlived its %s bound by %s", bound, elapsed-bound)
	}
	if err == nil || key != nil || !Unavailable(err) {
		t.Fatalf("a read with no answer within its bound returned key=%v err=%v (Unavailable=%v): want an unavailable error", key, err, Unavailable(err))
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	key, err = s.LookupManagedKey(ctx, digest)
	if err != nil || key != nil || Unavailable(err) {
		t.Fatalf("an unknown key once the database answers: key=%v err=%v", key, err)
	}
}

// unavailableSeparatesNoAnswerFromAnAnswer: a database that did not
// answer (a bound, a lost connection, a cancelled statement, a lock not
// granted) is unavailable; a database that answered "no" (no row, a revoked
// session, a constraint) is not, so an authorization check keeps its 401.
func unavailableSeparatesNoAnswerFromAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"step bound", fmt.Errorf("read: %w", context.DeadlineExceeded), true},
		{"caller left", context.Canceled, true},
		{"statement_timeout", &pgconn.PgError{Code: "57014"}, true},
		{"lock_timeout", &pgconn.PgError{Code: "55P03"}, true},
		{"too many connections", &pgconn.PgError{Code: "53300"}, true},
		{"admin shutdown", &pgconn.PgError{Code: "57P01"}, true},
		{"connection failure", &pgconn.PgError{Code: "08006"}, true},
		{"refused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), true},
		{"reset", syscall.ECONNRESET, true},
		{"cut", io.ErrUnexpectedEOF, true},
		{"durable storage", ErrDurableUsageUnavailable, true},
		{"no row", pgx.ErrNoRows, false},
		{"not found", ErrIdentityNotFound, false},
		{"revoked", ErrOIDCSessionRevoked, false},
		{"unique violation", &pgconn.PgError{Code: "23505"}, false},
		{"syntax", &pgconn.PgError{Code: "42601"}, false},
		{"conflict", ErrConflict, false},
		{"other", errors.New("boom"), false},
	} {
		if got := Unavailable(tc.err); got != tc.want {
			t.Errorf("%s: Unavailable=%v, want %v", tc.name, got, tc.want)
		}
	}
}
