package store

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPostgresConfigTLSNoDowngradeAndSocket(t *testing.T) {
	s := config.Storage{Database: config.DatabaseConfig{TLS: config.DatabaseTLS{Mode: "verify_full"}}}
	c, err := postgresPoolConfig("postgres://test:secret@db.example.test/db?sslmode=disable", s)
	if err != nil {
		t.Fatal(err)
	}
	if c.ConnConfig.TLSConfig == nil || c.ConnConfig.TLSConfig.InsecureSkipVerify || c.ConnConfig.TLSConfig.ServerName != "db.example.test" || c.ConnConfig.Fallbacks != nil {
		t.Fatal("TLS identity verification or downgrade prevention missing")
	}
	if _, err := postgresPoolConfig("host=/cloudsql/project:region:instance user=test dbname=db", s); err == nil {
		t.Fatal("TLS over Unix socket accepted")
	}
	s.Database.TLS.Mode = "disable"
	c, err = postgresPoolConfig("host=/cloudsql/project:region:instance user=test dbname=db", s)
	if err != nil || c.ConnConfig.Host != "/cloudsql/project:region:instance" || c.ConnConfig.TLSConfig != nil || c.ConnConfig.Fallbacks != nil {
		t.Fatal("proxy Unix socket profile rejected", err)
	}
	s.Database.TLS.Mode = "verify_full"
	if _, err := postgresPoolConfig("host=one,two user=test dbname=db", s); err == nil {
		t.Fatal("multiple endpoints silently truncated")
	}
}

func TestPostgresTLSActualHandshakeTrustAndName(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	certPath := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PG_CA_PATH", certPath)
	s := config.Storage{Database: config.DatabaseConfig{TLS: config.DatabaseTLS{Mode: "verify_full", RootCertFileEnv: "TEST_PG_CA_PATH"}}}
	c, err := postgresPoolConfig("postgres://test@127.0.0.1/db?sslmode=disable", s)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(), c.ConnConfig.TLSConfig)
	if err != nil {
		t.Fatal("trusted exact endpoint rejected", err)
	}
	conn.Close()
	c.ConnConfig.TLSConfig.ServerName = "attacker.invalid"
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(), c.ConnConfig.TLSConfig); err == nil {
		conn.Close()
		t.Fatal("wrong endpoint certificate accepted")
	}
	s.Database.TLS.RootCertFileEnv = ""
	c, err = postgresPoolConfig("postgres://test@127.0.0.1/db", s)
	if err != nil {
		t.Fatal(err)
	}
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(), c.ConnConfig.TLSConfig); err == nil {
		conn.Close()
		t.Fatal("untrusted certificate accepted")
	}
}

func TestPostgresStartupErrorsNeverExposeDSN(t *testing.T) {
	for _, dsn := range []string{"", "postgres://test:do-not-leak@[invalid/db", "postgres://test:do-not-leak@127.0.0.1:1/db?sslmode=disable"} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, err := OpenConfigured(ctx, dsn, config.Storage{})
		cancel()
		if err == nil || strings.Contains(err.Error(), "do-not-leak") || strings.Contains(err.Error(), "postgres://") {
			t.Fatal("unsafe or missing error", err)
		}
	}
	if _, err := postgresPoolConfig("postgres://test@db.example/db", config.Storage{Database: config.DatabaseConfig{TLS: config.DatabaseTLS{Mode: "verify_full", RootCertFileEnv: "MISSING_PG_CA"}}}); err == nil {
		t.Fatal("missing CA file secret accepted")
	}
}

func TestPostgresAcquireDeadlineEndsAtAcquisition(t *testing.T) {
	tracer := &acquireDeadlineTracer{timeout: 25 * time.Millisecond}
	ctx := tracer.TraceAcquireStart(context.Background(), nil, pgxpool.TraceAcquireStartData{})
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal(ctx.Err())
	}
	tracer.TraceAcquireEnd(ctx, nil, pgxpool.TraceAcquireEndData{})
}

func TestPostgresStartupDeadlineWithUnresponsiveEndpoint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			var b [1024]byte
			for {
				if _, err := conn.Read(b[:]); err != nil {
					return
				}
			}
		}
	}()
	start := time.Now()
	_, err = OpenConfigured(context.Background(), "postgres://test:never-log-me@"+listener.Addr().String()+"/db?sslmode=disable", config.Storage{Database: config.DatabaseConfig{ConnectTimeout: "100ms", StartupTimeout: "60ms", AcquireTimeout: "50ms"}})
	if err == nil || strings.Contains(err.Error(), "never-log-me") || time.Since(start) > time.Second {
		t.Fatal("startup timeout or secret boundary violated", err)
	}
	listener.Close()
	<-done
}

func TestPostgresConfiguredPoolReal(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	zero := int32(0)
	opts := config.Storage{Database: config.DatabaseConfig{MaxConns: 1, MinConns: &zero, AcquireTimeout: "40ms", StartupTimeout: "5s", MigrationTimeout: "20s", TLS: config.DatabaseTLS{Mode: "disable"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, dsn, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	maximum, minimum, known := s.PoolConnectionLimits()
	if !known || maximum != 1 || minimum != 0 || s.pool.Config().MaxConns != 1 || s.pool.Config().MinConns != 0 {
		t.Fatal("typed pool limits not applied")
	}
	held, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		held.Release()
		t.Fatal("exhausted pool did not fail closed", err)
	}
	if ctx.Err() != nil || s.pool.Stat().AcquiredConns() != 1 {
		held.Release()
		t.Fatal("queued acquire changed the parent deadline or held connection")
	}
	held.Release()
	// The acquisition deadline must not cancel a query after a slot is obtained.
	if _, err = s.pool.Exec(ctx, "SELECT pg_sleep(0.08)"); err != nil {
		t.Fatal("acquisition timeout leaked into active query", err)
	}
	var version int
	if err = s.pool.QueryRow(ctx, "SELECT max(version) FROM gateway_schema_migrations").Scan(&version); err != nil || version < 33 {
		t.Fatal("migration or query failed", version, err)
	}
	second, err := OpenConfigured(ctx, dsn, opts)
	if err != nil {
		t.Fatal("idempotent startup failed", err)
	}
	second.Close()
	// A concurrent migration owner must be bounded without aborting its lock.
	lockConn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lockConn.Close(ctx)
	if _, err = lockConn.Exec(ctx, "SELECT pg_advisory_lock(714662108)"); err != nil {
		t.Fatal(err)
	}
	defer lockConn.Exec(ctx, "SELECT pg_advisory_unlock(714662108)")
	opts.Database.MigrationTimeout = "60ms"
	if _, err = OpenConfigured(ctx, dsn, opts); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatal("migration lock was not bounded", err)
	}
}

func TestPostgresPoolTypedBoundsOverrideDSN(t *testing.T) {
	zero := int32(0)
	for _, tc := range []struct {
		storage  config.Storage
		max, min int32
	}{
		{config.Storage{}, 10, 1},
		{config.Storage{Database: config.DatabaseConfig{MaxConns: 0}}, 10, 1},
		{config.Storage{Database: config.DatabaseConfig{MaxConns: 2, MinConns: &zero}}, 2, 0},
	} {
		settings, err := postgresPoolConfig("postgres://synthetic:synthetic@127.0.0.1:1/unused?pool_max_conns=77&pool_min_conns=33&sslmode=disable", tc.storage)
		if err != nil || settings.MaxConns != tc.max || settings.MinConns != tc.min {
			t.Fatal("typed fixed pool bounds did not override DSN")
		}
	}
	if _, _, ok := (*Store)(nil).PoolConnectionLimits(); ok {
		t.Fatal("nil store invented pool settings")
	}
	if _, _, ok := (&Store{}).PoolConnectionLimits(); ok {
		t.Fatal("unopened store invented pool settings")
	}
}

// The endpoint terminates PostgreSQL SSLRequest/TLS and forwards the real
// startup/authentication/SQL protocol to the owned PostgreSQL fixture. This is
// a TLS proxy profile; native certification separately enables server TLS.
func TestPostgresTLSActualSQLAndNoPlaintextFallback(t *testing.T) {
	base, ctx := inventoryTestStore(t)
	backend := base.pool.Config().ConnConfig.Copy()
	certificates := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := certificates.Certificate()
	tlsConfig := certificates.TLS.Clone()
	certificates.Close()
	if certificate.VerifyHostname("127.0.0.1") != nil || certificate.VerifyHostname("localhost") == nil {
		t.Fatal("TLS trust/name counterexample premise changed")
	}
	ca := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PG_TLS_TEST_CA", ca)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	var plain, handshakes, forwarded atomic.Int64
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer connection.Close()
				_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
				var initial [8]byte
				if _, err := io.ReadFull(connection, initial[:]); err != nil {
					return
				}
				if binary.BigEndian.Uint32(initial[:4]) != 8 || binary.BigEndian.Uint32(initial[4:]) != 80877103 {
					plain.Add(1)
					return
				}
				if _, err := connection.Write([]byte{'S'}); err != nil {
					return
				}
				secured := tls.Server(connection, tlsConfig)
				handshakes.Add(1)
				if err := secured.HandshakeContext(ctx); err != nil {
					return
				}
				target, err := net.DialTimeout("tcp", net.JoinHostPort(backend.Host, strconv.Itoa(int(backend.Port))), time.Second)
				if err != nil {
					return
				}
				defer target.Close()
				forwarded.Add(1)
				copied := make(chan struct{})
				go func() { defer close(copied); _, _ = io.Copy(target, secured); target.Close() }()
				_, _ = io.Copy(secured, target)
				secured.Close()
				<-copied
			}()
		}
	}()
	defer func() { listener.Close(); <-stop; workers.Wait() }()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	dsn := func(host, mode string) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword(backend.User, backend.Password), Host: net.JoinHostPort(host, port), Path: "/" + backend.Database}
		q := u.Query()
		q.Set("sslmode", mode)
		q.Set("sslnegotiation", "postgres")
		for k, v := range backend.RuntimeParams {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	raw, err := pgx.ParseConfig(dsn("127.0.0.1", "prefer"))
	if err != nil {
		t.Fatal(err)
	}
	fallback := false
	for _, candidate := range raw.Fallbacks {
		fallback = fallback || candidate.TLSConfig == nil
	}
	if raw.TLSConfig == nil || !fallback {
		t.Fatal("sslmode=prefer no longer seeds an actual driver plaintext fallback")
	}
	options := config.Storage{Database: config.DatabaseConfig{MaxConns: 1, StartupTimeout: "2s", MigrationTimeout: "10s", TLS: config.DatabaseTLS{Mode: "verify_full", RootCertFileEnv: "PG_TLS_TEST_CA"}}}
	for _, mode := range []string{"disable", "prefer"} {
		s, err := OpenConfigured(ctx, dsn("127.0.0.1", mode), options)
		if err != nil {
			t.Fatalf("trusted SQL endpoint rejected (%s): %v", mode, err)
		}
		team, err := s.CreateTeam(ctx, "TLS "+mode, "pg-tls-positive")
		if err != nil {
			s.Close()
			t.Fatal(err)
		}
		teams, err := s.ListTeams(ctx)
		s.Close()
		found := false
		for _, v := range teams {
			found = found || v.ID == team.ID
		}
		if err != nil || !found {
			t.Fatalf("TLS SQL commit/readback: %v", err)
		}
	}
	if forwarded.Load() == 0 || handshakes.Load() == 0 || plain.Load() != 0 {
		t.Fatal("trusted SQL path was not exclusively encrypted")
	}
	for _, mode := range []string{"disable", "prefer"} {
		for _, wrong := range []string{"trust", "name"} {
			selected := options
			host := "127.0.0.1"
			if wrong == "trust" {
				selected.Database.TLS.RootCertFileEnv = ""
			} else {
				host = "localhost"
			}
			beforeForward, beforeHandshake := forwarded.Load(), handshakes.Load()
			s, err := OpenConfigured(ctx, dsn(host, mode), selected)
			if s != nil {
				s.Close()
			}
			if err == nil {
				t.Fatalf("invalid %s accepted with %s", wrong, mode)
			}
			if forwarded.Load() != beforeForward || handshakes.Load() <= beforeHandshake || plain.Load() != 0 {
				t.Fatalf("invalid %s reached SQL or attempted plaintext (%s)", wrong, mode)
			}
			if strings.Contains(err.Error(), backend.Password) || strings.Contains(err.Error(), "postgres://") || strings.Contains(err.Error(), ca) {
				t.Fatal("TLS failure exposed private connection material")
			}
		}
	}
	listener.Close()
	<-stop
	// A closed endpoint is a separate refusal: never call a TLS rejection proof
	// merely because no listener existed in the first place.
	s, err := OpenConfigured(ctx, dsn("127.0.0.1", "prefer"), options)
	if s != nil {
		s.Close()
	}
	if err == nil {
		t.Fatal("unavailable endpoint accepted")
	}
	// stop has already been observed; defer can safely receive the closed channel.
}
