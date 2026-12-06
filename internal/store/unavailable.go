package store

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/neterr"
)

// Unavailable reports whether err means the database did not answer, rather
// than answering something (no such row, a revoked session, a conflict): a
// step bound or a caller that gave up, a refused, reset or lost connection,
// a statement the server cancelled (statement_timeout) or a lock it did not
// grant in time (lock_timeout), a server out of connections or memory,
// starting or shutting down. A caller that turns a lookup's failure into an
// authorization verdict answers 503 for these and keeps 401 or 403 for an
// answer: a session is never refused because the database was slow.
func Unavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, ErrDurableUsageUnavailable) {
		return true
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case len(pg.Code) < 2:
			return false
		case pg.Code[:2] == "08", pg.Code[:2] == "53", pg.Code[:2] == "57":
			// Connection exception, insufficient resources, operator
			// intervention (57014 is a cancelled statement).
			return true
		default:
			// 55P03: lock_not_available.
			return pg.Code == "55P03"
		}
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) || pgconn.Timeout(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	for _, code := range []syscall.Errno{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ETIMEDOUT, syscall.ENETUNREACH, syscall.EHOSTUNREACH, syscall.EPIPE} {
		if neterr.Is(err, code) {
			return true
		}
	}
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}
