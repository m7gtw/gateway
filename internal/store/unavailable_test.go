package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestUnavailableSeparatesNoAnswerFromAnAnswer: a database that did not
// answer (a bound, a lost connection, a cancelled statement, a lock not
// granted) is unavailable; a database that answered "no" (no row, a revoked
// session, a constraint) is not, so an authorization check keeps its 401.
func TestUnavailableSeparatesNoAnswerFromAnAnswer(t *testing.T) {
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
