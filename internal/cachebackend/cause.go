package cachebackend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
)

// unavailable is ErrUnavailable with a cause an operator can act on. The
// third-party error itself is never passed on: a client library's message
// can name the endpoint, echo a server reply or carry a URL with its
// password. Only a fixed class is added, so callers still match
// ErrUnavailable with errors.Is and nothing secret reaches a log.
func unavailable(stage string, err error) error {
	return fmt.Errorf("%w: %s: %s", ErrUnavailable, stage, causeClass(err))
}

func causeClass(err error) string {
	var (
		netErr     net.Error
		dnsErr     *net.DNSError
		sysErr     *os.SyscallError
		opErr      *net.OpError
		recordErr  tls.RecordHeaderError
		alertErr   tls.AlertError
		verifyErr  *tls.CertificateVerificationError
		authority  x509.UnknownAuthorityError
		hostname   x509.HostnameError
		invalidErr x509.CertificateInvalidError
	)
	switch {
	case err == nil:
		return "unknown cause"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &dnsErr):
		return "name resolution failed"
	case errors.As(err, &recordErr), errors.As(err, &alertErr), errors.As(err, &verifyErr), errors.As(err, &authority), errors.As(err, &hostname), errors.As(err, &invalidErr):
		return "TLS handshake failed"
	case errors.As(err, &sysErr):
		// "connect: connection refused", "read: connection reset by peer":
		// the system call and errno, never the address.
		return sysErr.Error()
	case errors.As(err, &opErr):
		return opErr.Op + " failed"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed"
	case errors.Is(err, errReplyRejected):
		return "reply outside the frame bounds"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	// The Redis pool reports a failed dial as a plain string error; only
	// a fixed class is kept, never the message.
	case strings.Contains(err.Error(), "connection refused"):
		return "connect: connection refused"
	default:
		return fmt.Sprintf("%T", err)
	}
}
