package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

func TestRetryableStartupClassification(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		{&pgconn.PgError{Code: "57P03"}, true},
		{&pgconn.PgError{Code: "28P01"}, false},
		{&pgconn.PgError{Code: "3D000"}, false},
		{context.DeadlineExceeded, true}, // one attempt's connect_timeout inside a live startup bound
		{context.Canceled, false},
	}
	for _, c := range cases {
		if got := retryableStartup(context.Background(), c.err); got != c.want {
			t.Fatalf("%v: %v", c.err, got)
		}
	}
}

// The boot's database steps after the schema step are retried within
// startup_timeout when the database was unreachable, restarting, cut the
// connection or was too slow or busy; a definite answer ends the boot at once.
func TestStartupRetryableClassification(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{fmt.Errorf("content key usage could not be checked: %w", context.DeadlineExceeded), true},
		{&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, true},
		{fmt.Errorf("query: %w", io.ErrUnexpectedEOF), true},
		{pgconn.ErrConnClosed, true},
		{&pgconn.PgError{Code: "57P01"}, true}, // terminating connection due to administrator command
		{&pgconn.PgError{Code: "57P03"}, true},
		{&pgconn.PgError{Code: "08006"}, true},
		{&pgconn.PgError{Code: "40P01"}, true},
		{&pgconn.PgError{Code: "55P03"}, true},
		{&pgconn.PgError{Code: "57014"}, true},
		{&pgconn.PgError{Code: "53300"}, true},
		{&pgconn.PgError{Code: "23505"}, false},
		{&pgconn.PgError{Code: "28P01"}, false},
		{&pgconn.PgError{Code: "42P01"}, false},
		{ErrPromptDelegationInvalid, false},
		{errors.New("YAML references 1 unknown console user(s); create them before declaring ownership"), false},
	}
	for _, c := range cases {
		if got := StartupRetryable(c.err); got != c.want {
			t.Fatalf("%v: %v", c.err, got)
		}
	}
}

// A gateway that starts with its database (a Kubernetes install) waits
// for it within startup_timeout instead of exiting at the first refusal.
func TestPostgresStartupWaitsForADatabaseThatComesUp(t *testing.T) {
	dsn := testservices.Database(t)
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Reserve a port, then leave it closed: connections are refused until the
	// proxy to the real database opens on it.
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	reserved.Close()
	proxy := make(chan net.Listener, 1)
	var wg sync.WaitGroup
	go func() {
		time.Sleep(700 * time.Millisecond)
		l, err := net.Listen("tcp", address)
		if err != nil {
			proxy <- nil
			return
		}
		proxy <- l
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target.Host)
			if err != nil {
				client.Close()
				continue
			}
			wg.Add(2)
			go func() { defer wg.Done(); _, _ = io.Copy(server, client); server.Close() }()
			go func() { defer wg.Done(); _, _ = io.Copy(client, server); client.Close() }()
		}
	}()
	late := *target
	late.Host = address
	zero := int32(0)
	opts := config.Storage{Database: config.DatabaseConfig{MaxConns: 2, MinConns: &zero, StartupTimeout: "5s", MigrationTimeout: "60s", TLS: config.DatabaseTLS{Mode: "disable"}}}
	start := time.Now()
	s, err := OpenConfigured(context.Background(), late.String(), opts)
	elapsed := time.Since(start)
	if l := <-proxy; l != nil {
		defer func() { l.Close(); wg.Wait() }()
	} else {
		t.Skip("could not reopen the reserved port")
	}
	if err != nil {
		t.Fatal("did not wait for the database:", err)
	}
	s.pool.Close()
	if elapsed < 600*time.Millisecond {
		t.Fatal("connected before the database existed", elapsed)
	}
}

// A database that answers with a definite error is not waited for: a wrong
// password fails at once, well inside startup_timeout.
func TestPostgresStartupFailsAtOnceOnAuthentication(t *testing.T) {
	dsn := testservices.Database(t)
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	target.User = url.UserPassword(target.User.Username(), "definitely-wrong-password")
	opts := config.Storage{Database: config.DatabaseConfig{StartupTimeout: "5s", TLS: config.DatabaseTLS{Mode: "disable"}}}
	start := time.Now()
	_, err = OpenConfigured(context.Background(), target.String(), opts)
	if err == nil || !strings.Contains(err.Error(), "28P01") {
		t.Fatal("wrong password not reported", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatal("waited on an authentication error", elapsed)
	}
}

// A closed endpoint is retried until startup_timeout, then fails.
func TestPostgresStartupGivesUpAtTheStartupTimeout(t *testing.T) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	reserved.Close()
	start := time.Now()
	_, err = OpenConfigured(context.Background(), "postgres://test:never-log-me@"+address+"/db?sslmode=disable",
		config.Storage{Database: config.DatabaseConfig{StartupTimeout: "400ms", ConnectTimeout: "100ms"}})
	elapsed := time.Since(start)
	if err == nil || strings.Contains(err.Error(), "never-log-me") {
		t.Fatal(err)
	}
	if elapsed < 300*time.Millisecond || elapsed > 2*time.Second {
		t.Fatal("did not retry within the startup bound", elapsed)
	}
}
