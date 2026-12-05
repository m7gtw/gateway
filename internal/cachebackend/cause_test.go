package cachebackend

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The Redis pool's dial failure is a plain string; it gets the fixed class
// and none of the message, which can carry the address.
func TestCauseClassOfAPlainDialFailure(t *testing.T) {
	if got := causeClass(errors.New("redis: connection pool: failed to dial after 1 attempts: dial tcp 192.0.2.9:6379: connect: connection refused")); got != "connect: connection refused" {
		t.Fatalf("class %q", got)
	}
}

// A cache backend failure names its class (refused, timeout, key) so
// a failed boot says what to fix, and still never the endpoint or password.
func TestUnavailableNamesTheCauseWithoutEndpointOrSecret(t *testing.T) {
	t.Setenv("CAUSE_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("CAUSE_TEST_URL", "redis://:hunter2-secret@127.0.0.1:1/0")
	b, err := New(config.CacheBackendConfig{Backend: "redis", Namespace: "cause_test", KeyEnv: "CAUSE_TEST_KEY", URLEnv: "CAUSE_TEST_URL", AllowInsecure: true, Timeout: "1s", MaxEntries: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = b.Ping(ctx)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("not ErrUnavailable: %v", err)
	}
	message := err.Error()
	if !strings.Contains(message, "connection refused") || !strings.Contains(message, "redis operation") {
		t.Fatalf("cause missing: %q", message)
	}
	if strings.Contains(message, "127.0.0.1") || strings.Contains(message, "hunter2") || strings.Contains(message, ":1") {
		t.Fatalf("endpoint or secret leaked: %q", message)
	}

	t.Setenv("CAUSE_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 7)))
	if _, err := New(config.CacheBackendConfig{Backend: "redis", Namespace: "cause_test", KeyEnv: "CAUSE_TEST_KEY", URLEnv: "CAUSE_TEST_URL", AllowInsecure: true}); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "content key") {
		t.Fatalf("short key: %v", err)
	}
}

func TestCauseClassIsAFixedVocabulary(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "unknown cause"},
		{ctx.Err(), "cancelled"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("ERR invalid password for user at redis.internal:6379"), "*errors.errorString"},
	} {
		if got := causeClass(tc.err); got != tc.want {
			t.Fatalf("%v: %q", tc.err, got)
		}
	}
}
