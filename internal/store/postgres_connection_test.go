package store

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/pem"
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
	"github.com/m7gtw/gateway/internal/config"
)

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
