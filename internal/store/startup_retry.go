package store

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
)

// StartupRetryable reports whether a boot step that failed with err may be
// tried again within storage.database.startup_timeout: the database was
// unreachable, restarting, cut the connection, or was too slow or busy for
// this attempt. A definite answer (a constraint, a refused declaration, a
// wrong password, a schema verdict) is not retried: waiting cannot change it,
// and the process exits at once with it as before.
func StartupRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "57P01", "57P02", "57P03": // administrator or crash shutdown, starting up
			return true
		case "40001", "40P01": // serialization failure, deadlock with another booting replica
			return true
		case "55P03", "57014": // lock not available, statement timeout: a slow or busy database
			return true
		case "53300": // too many connections
			return true
		}
		// Class 08: connection exception.
		return len(pgErr.Code) == 5 && pgErr.Code[:2] == "08"
	}
	var connect *pgconn.ConnectError
	var network net.Error
	return errors.As(err, &connect) || errors.As(err, &network) || errors.Is(err, pgconn.ErrConnClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}
