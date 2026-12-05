package store

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

// deadHost accepts TCP connections and never answers the PostgreSQL
// handshake, like the private address of a stopped primary: every attempt on
// it waits the whole connect_timeout. No public network is involved.
func deadHost(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		<-done
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	return l.Addr().String()
}

// failoverURL is the test database behind a dead first host, as a Cloud SQL
// primary and its promoted replica appear after a failover.
func failoverURL(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set GATEWAY_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = deadHost(t) + "," + u.Host
	q := u.Query()
	q.Set("target_session_attrs", "read-write")
	u.RawQuery = q.Encode()
	return u.String()
}

func failoverStorage(connect, acquire, startup string) config.Storage {
	zero := int32(0)
	return config.Storage{Database: config.DatabaseConfig{MaxConns: 4, MinConns: &zero, ConnectTimeout: connect, AcquireTimeout: acquire, StartupTimeout: startup, MigrationTimeout: "60s", TLS: config.DatabaseTLS{Mode: "dsn"}}}
}

// A new replica boots after a failover: the first host never answers, the
// second accepts, and the boot reaches it within startup_timeout.
// Before, the boot acquisition was bounded by acquire_timeout and gave up
// while the attempt still waited on the dead host.
func TestPostgresBootReachesTheNextHostAfterAFailover(t *testing.T) {
	dsn := failoverURL(t)
	start := time.Now()
	s, err := OpenConfigured(context.Background(), dsn, failoverStorage("300ms", "1s", "10s"))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal("boot did not reach the live host:", err)
	}
	defer s.Close()
	if elapsed < 300*time.Millisecond {
		t.Fatal("the dead first host was not tried", elapsed)
	}
	// During traffic a fresh connection is needed while one is held: it
	// also waits on the dead host first, and still fits acquire_timeout
	// because connect_timeout is below it.
	held, err := s.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	fresh := time.Now()
	second, err := s.pool.Acquire(context.Background())
	if err != nil {
		t.Fatal("a fresh connection after the failover did not fit acquire_timeout:", err)
	}
	second.Release()
	if d := time.Since(fresh); d < 300*time.Millisecond {
		t.Fatal("the fresh connection did not open a new session", d)
	}
}

// The boot check ignores the per-request acquisition bound even when it is
// shorter than one connection attempt: only startup_timeout ends it.
func TestPostgresBootPingIgnoresTheAcquireBound(t *testing.T) {
	dsn := failoverURL(t)
	settings, err := postgresPoolConfig(dsn, failoverStorage("300ms", "1s", "10s"))
	if err != nil {
		t.Fatal(err)
	}
	settings.ConnConfig.Tracer.(*acquireDeadlineTracer).timeout = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pingUntilReady(ctx, pool); err != nil {
		t.Fatal("boot check was cut by the acquisition bound:", err)
	}
	// A request acquisition keeps its own bound: shorter than one attempt,
	// it fails (the connection still opens in the background), which is why
	// such a configuration is reported at boot.
	held, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if _, err := pool.Acquire(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a request acquisition shorter than connect_timeout should fail", err)
	}
}

// A multi-host URL with connect_timeout at or above the request bound is
// accepted (an existing install keeps booting after an upgrade); the
// boot records only how many distinct endpoints it lists, which the
// configuration turns into a warning. One host, or the same host twice
// (sslmode=prefer), counts as one; the typed TLS modes always count one.
func TestPostgresMultiHostEndpointsAreCountedNotRefused(t *testing.T) {
	for dsn, want := range map[string]int{
		"postgres://u:never-log-me@primary.invalid:5432,replica.invalid:5432/db?target_session_attrs=read-write":      2,
		"host=primary.invalid,replica.invalid user=u password=never-log-me dbname=db target_session_attrs=read-write": 2,
		"postgres://u@primary.invalid:5432,primary.invalid:5433,replica.invalid:5432/db":                              3,
		"postgres://u@primary.invalid:5432/db?sslmode=disable":                                                        1,
		"postgres://u@primary.invalid:5432/db?sslmode=prefer":                                                         1,
	} {
		settings, err := postgresPoolConfig(dsn, failoverStorage("", "", ""))
		if err != nil {
			t.Fatal("a multi-host URL with the shipped timeouts was refused:", err)
		}
		if got := settings.ConnConfig.Tracer.(*acquireDeadlineTracer).boot.values.Hosts; got != want {
			t.Fatal("endpoint count", dsn, got)
		}
	}
	typed := failoverStorage("", "", "")
	typed.Database.TLS.Mode = "disable"
	if settings, err := postgresPoolConfig("postgres://u@primary.invalid:5432/db", typed); err != nil || settings.ConnConfig.Tracer.(*acquireDeadlineTracer).boot.values.Hosts != 1 {
		t.Fatal("typed TLS endpoint count", err)
	}
}

// End to end: a failover URL whose connect_timeout does not fit the request
// bound still boots within startup_timeout, and the captured configuration
// reports the warning with the host count and the durations only.
func TestPostgresFailoverTimeoutRiskIsCapturedAtBoot(t *testing.T) {
	dsn := failoverURL(t)
	storage := failoverStorage("600ms", "300ms", "10s")
	s, err := OpenConfigured(context.Background(), dsn, storage)
	if err != nil {
		t.Fatal("boot refused a risky but workable failover URL:", err)
	}
	defer s.Close()
	applied, ok := s.PoolSettingsObservation()
	if !ok || applied.Hosts != 2 {
		t.Fatal("boot facts lost the endpoint count", applied.Hosts)
	}
	captured, err := storage.Database.CaptureSettings(applied)
	if err != nil {
		t.Fatal(err)
	}
	w, risky := captured.FailoverTimeoutRisk()
	if !risky || w.Hosts != 2 || w.ConnectTimeout != "600ms" || w.RequestBound != "300ms" {
		t.Fatal("failover timeout risk not reported", w, risky)
	}
	if b, _ := json.Marshal(w); strings.Contains(string(b), "127.0.0.1") || strings.Contains(string(b), "postgres") {
		t.Fatal("the warning exposes the URL", string(b))
	}
}

// The tracer leaves the boot check's acquisition to the startup bound and
// still bounds every other acquisition.
func TestPostgresAcquireBoundSkipsOnlyTheBootCheck(t *testing.T) {
	tracer := &acquireDeadlineTracer{timeout: time.Hour}
	boot := tracer.TraceAcquireStart(context.WithValue(context.Background(), bootAcquireKey{}, true), nil, pgxpool.TraceAcquireStartData{})
	if _, bounded := boot.Deadline(); bounded {
		t.Fatal("the boot check got the per-request acquisition bound")
	}
	tracer.TraceAcquireEnd(boot, nil, pgxpool.TraceAcquireEndData{})
	request := tracer.TraceAcquireStart(context.Background(), nil, pgxpool.TraceAcquireStartData{})
	if _, bounded := request.Deadline(); !bounded {
		t.Fatal("a request acquisition lost its bound")
	}
	tracer.TraceAcquireEnd(request, nil, pgxpool.TraceAcquireEndData{})
}

// Startup retries an attempt that timed out on every host while its own
// bound lasts, and stops once that bound is spent.
func TestRetryableStartupDeadlineOwnership(t *testing.T) {
	if !retryableStartup(context.Background(), context.DeadlineExceeded) {
		t.Fatal("a connect_timeout inside a live startup bound must be retried")
	}
	expired, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if retryableStartup(expired, context.DeadlineExceeded) || retryableStartup(expired, &net.OpError{Op: "dial", Err: errors.New("refused")}) {
		t.Fatal("an expired startup bound must stop the retries")
	}
}
