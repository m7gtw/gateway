package cachebackend

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/redis/go-redis/v9"
)

// Only a connection that was open and went stale is retried. A reply
// from Redis, a dial or TLS handshake failure, a timeout or a rejected frame
// is returned at once.
func TestStaleConnectionRetriesOnlyConnectionLossOfAnOpenConnection(t *testing.T) {
	read := func(err error) error {
		return &net.OpError{Op: "read", Net: "tcp", Err: &os.SyscallError{Syscall: "read", Err: err}}
	}
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"eof", io.EOF, true},
		{"wrapped eof", fmt.Errorf("reply: %w", io.ErrUnexpectedEOF), true},
		{"reset", read(syscall.ECONNRESET), true},
		{"broken pipe", &net.OpError{Op: "write", Net: "tcp", Err: &os.SyscallError{Syscall: "write", Err: syscall.EPIPE}}, true},
		{"closed", net.ErrClosed, true},
		{"none", nil, false},
		{"missing key", redis.Nil, false},
		{"dial", dialFailure{read(syscall.ECONNREFUSED)}, false},
		{"handshake cut", dialFailure{io.EOF}, false},
		{"timeout", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, false},
		{"deadline", context.DeadlineExceeded, false},
		{"frame", errReplyRejected, false},
	} {
		if got := staleConnection(tc.err); got != tc.retry {
			t.Errorf("%s: retry=%v, want %v", tc.name, got, tc.retry)
		}
	}
}

// The dial marker survives go-redis: a refused connection reaches the
// transport as a dialFailure, so it is never retried.
func TestRedisDialErrorReachesTheTransportMarked(t *testing.T) {
	t.Setenv("RETRY_TEST_URL", "redis://127.0.0.1:1/0")
	t.Setenv("RETRY_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	raw, err := newRedis(config.CacheBackendConfig{Backend: "redis", Namespace: "retry", URLEnv: "RETRY_TEST_URL", KeyEnv: "RETRY_TEST_KEY", Timeout: "200ms", AllowInsecure: true})
	if err != nil {
		t.Fatal(err)
	}
	defer raw.close()
	_, err = raw.get(context.Background(), "retry:key")
	var dial dialFailure
	if err == nil || !errors.As(err, &dial) || staleConnection(err) {
		t.Fatalf("refused dial: %v", err)
	}
}
