package store

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/securefile"
)

// OpenConfigured uses the same PostgreSQL contract for local, managed and proxy
// endpoints. Startup and migration have separate bounds under the caller deadline.
// With storage.database.auto_migrate false it applies nothing: it verifies the
// schema and returns *SchemaBehindError when migrations are pending.
func OpenConfigured(ctx context.Context, databaseURL string, storage config.Storage) (*Store, error) {
	if storage.Database.AutoMigrateEnabled() {
		return openConfigured(ctx, databaseURL, storage, migrationsApply, nil, true)
	}
	return openConfigured(ctx, databaseURL, storage, migrationsVerify, nil, true)
}

// OpenMaintenance opens the store as OpenConfigured does, schema step
// included, but never runs the rename of retired flag ids: the
// maintenance commands (source-of-truth --plan, import-identities --dry-run,
// reencrypt, content-rewrap, native MFA reset) must not change control state
// they were not asked to, and they have no log to report it in. A database
// still holding an old id then fails their control refresh with the loader's
// message, which says to run `gateway migrate` or restart a replica.
func OpenMaintenance(ctx context.Context, databaseURL string, storage config.Storage) (*Store, error) {
	if storage.Database.AutoMigrateEnabled() {
		return openConfigured(ctx, databaseURL, storage, migrationsApply, nil, false)
	}
	return openConfigured(ctx, databaseURL, storage, migrationsVerify, nil, false)
}

// OpenVerifiedSchema opens the store without migrating, whatever
// auto_migrate says: a read-only tool (gateway audit-verify) refuses a schema
// behind this binary instead of changing it. It writes nothing, so it works
// on a read-only replica or a restored backup: the rename pass of the
// other entry points does not run here.
func OpenVerifiedSchema(ctx context.Context, databaseURL string, storage config.Storage) (*Store, error) {
	return openConfigured(ctx, databaseURL, storage, migrationsVerify, nil, false)
}

// MigrateConfigured applies the pending migrations whatever auto_migrate says:
// it is the deliberate `gateway migrate` step that auto_migrate false expects.
// progress, when not nil, hears each step as it commits, so a run that fails
// or is stopped later still reports what it applied.
func MigrateConfigured(ctx context.Context, databaseURL string, storage config.Storage, progress func(AppliedMigration)) (*Store, error) {
	return openConfigured(ctx, databaseURL, storage, migrationsApply, progress, true)
}

// CheckConfigured reports the schema against this binary and changes nothing:
// no migration lock, no history table, no step.
func CheckConfigured(ctx context.Context, databaseURL string, storage config.Storage) (SchemaStatus, error) {
	s, err := connectConfigured(ctx, databaseURL, storage)
	if err != nil {
		return SchemaStatus{}, err
	}
	defer s.Close()
	opts := storage.Database.Normalized()
	check, stop := context.WithTimeout(bootAcquisition(ctx), opts.Duration(opts.MigrationTimeout))
	defer stop()
	status, err := schemaStatus(check, s.pool)
	if err != nil {
		return SchemaStatus{}, safePostgresError("schema check", err)
	}
	return status, nil
}

// Migration modes of openConfigured, reported as Boot.Mode.
const (
	migrationsApply  = "apply"
	migrationsVerify = "verify"
)

func connectConfigured(ctx context.Context, databaseURL string, storage config.Storage) (*Store, error) {
	settings, err := postgresPoolConfig(databaseURL, storage)
	if err != nil {
		return nil, err
	}
	opts := storage.Database.Normalized()
	connectStarted := time.Now()
	startup, cancel := context.WithTimeout(ctx, opts.Duration(opts.StartupTimeout))
	pool, err := pgxpool.NewWithConfig(startup, settings)
	if err == nil {
		err = pingUntilReady(startup, pool)
	}
	cancel()
	if err != nil {
		if pool != nil {
			pool.Close()
		}
		return nil, safePostgresError("startup", err)
	}
	return &Store{pool: pool, boot: Boot{Connect: time.Since(connectStarted)}}, nil
}

// renameRetired runs the rename pass of retired flag ids after the
// schema step: the server and `gateway migrate` do; the read-only and
// maintenance tools (OpenVerifiedSchema, OpenMaintenance) never.
func openConfigured(ctx context.Context, databaseURL string, storage config.Storage, mode string, progress func(AppliedMigration), renameRetired bool) (*Store, error) {
	s, err := connectConfigured(ctx, databaseURL, storage)
	if err != nil {
		return nil, err
	}
	s.boot.Mode = mode
	s.progress = progress
	opts := storage.Database.Normalized()
	s.migrationLocks = MigrationLockPolicy{Wait: opts.Duration(opts.MigrationLockTimeout), Attempts: opts.MigrationLockAttempts}
	// Like the boot ping, the schema steps acquire their connections within
	// migration_timeout, not the per-request acquire_timeout: after a
	// failover a fresh connection first waits connect_timeout on the dead
	// host.
	migration, stop := context.WithTimeout(bootAcquisition(ctx), opts.Duration(opts.MigrationTimeout))
	stage := "migration"
	if mode == migrationsApply {
		err = s.migrate(migration)
	} else {
		stage = "schema check"
		err = s.verifySchema(migration)
	}
	if err == nil && renameRetired {
		// A late pre-rename write under a retired flag id is absorbed at
		// every boot of the server, in both migration modes, and by
		// `gateway migrate`: it is data, not schema.
		stage = "renamed feature ids"
		err = retryStartupStep(migration, func(ctx context.Context) (err error) {
			s.boot.RenamedFeatureIDs, err = s.renameRetiredFeatureIDs(ctx)
			return err
		})
	}
	stop()
	s.progress = nil
	if err != nil {
		s.pool.Close()
		return nil, safePostgresError(stage, err)
	}
	if tracer, ok := s.pool.Config().ConnConfig.Tracer.(*acquireDeadlineTracer); ok && tracer != nil {
		tracer.boot.migrated = true
	}
	return s, nil
}

// retryStartupStep runs a boot step of the store's own (the rename of
// retired flag ids) until it succeeds, fails with a definite answer or ctx
// (migration_timeout) ends: a step the database did not answer, or one
// that lost a lock wait to a replica booting beside it
// (StartupRetryable), is tried again with backoff from 100 ms doubling to
// 2 s, like the boot's steps after the schema (cmd/gateway bootBudget).
// The step must be idempotent.
func retryStartupStep(ctx context.Context, step func(context.Context) error) error {
	pause := 100 * time.Millisecond
	for {
		err := step(ctx)
		if err == nil || !StartupRetryable(err) || ctx.Err() != nil {
			return err
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
		pause = min(2*pause, 2*time.Second)
	}
}

// verifySchema is the boot of a process that must not migrate: an up-to-date
// schema starts normally, a schema behind this binary refuses with the
// versions and the command to run, and a newer one keeps its usual refusal.
func (s *Store) verifySchema(ctx context.Context) error {
	started := time.Now()
	status, err := schemaStatus(ctx, s.pool)
	if err != nil {
		return err
	}
	if !status.UpToDate() {
		return &SchemaBehindError{Current: status.Current, Required: status.Required, Pending: len(status.Pending)}
	}
	s.boot.SchemaFrom, s.boot.SchemaTo = status.Current, status.Current
	s.boot.Migrations = time.Since(started)
	return nil
}

type postgresBootFacts struct {
	migrated bool
	values   config.PostgresApplied
}

// PoolSettingsObservation exposes only immutable successful-startup facts and
// constructed client options. It does not query current sessions or TLS state.
func (s *Store) PoolSettingsObservation() (config.PostgresApplied, bool) {
	if s == nil || s.pool == nil {
		return config.PostgresApplied{}, false
	}
	opts := s.pool.Config()
	tracer, ok := opts.ConnConfig.Tracer.(*acquireDeadlineTracer)
	if !ok || tracer == nil || !tracer.boot.migrated {
		return config.PostgresApplied{}, false
	}
	v := tracer.boot.values
	if opts.MaxConnLifetime != v.MaxConnectionLifetime || opts.MaxConnIdleTime != v.MaxConnectionIdleTime || opts.HealthCheckPeriod != v.HealthCheckPeriod || opts.ConnConfig.ConnectTimeout != v.ConnectTimeout || tracer.timeout != v.AcquireTimeout {
		return config.PostgresApplied{}, false
	}
	return v, true
}

// PoolConnectionLimits exposes only the constructed client's configured pool
// bounds. It is not a live count, server limit or health check.
func (s *Store) PoolConnectionLimits() (maximum, minimum int32, ok bool) {
	if s == nil || s.pool == nil {
		return 0, 0, false
	}
	c := s.pool.Config()
	return c.MaxConns, c.MinConns, true
}

func postgresPoolConfig(databaseURL string, storage config.Storage) (*pgxpool.Config, error) {
	if err := storage.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("postgres database URL secret is empty")
	}
	settings, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("postgres database URL or referenced DSN file is invalid")
	}
	p := storage.Database.Normalized()
	hosts := failoverEndpoints(&settings.ConnConfig.Config, p)
	settings.MaxConns, settings.MinConns = p.MaxConns, *p.MinConns
	settings.MaxConnLifetime = p.Duration(p.MaxConnLifetime)
	settings.MaxConnIdleTime = p.Duration(p.MaxConnIdleTime)
	settings.MaxConnLifetimeJitter = settings.MaxConnLifetime / 10
	settings.HealthCheckPeriod = p.Duration(p.HealthCheckPeriod)
	settings.ConnConfig.ConnectTimeout = p.Duration(p.ConnectTimeout)
	settings.ConnConfig.DialFunc = (&net.Dialer{Timeout: p.Duration(p.ConnectTimeout), KeepAlive: 30 * time.Second}).DialContext
	tracer := &acquireDeadlineTracer{timeout: p.Duration(p.AcquireTimeout), shares: newPoolShares(storage.Database.ConnectionShares())}
	settings.ConnConfig.Tracer = tracer
	// Session-wide ceilings, sent in the startup packet so they hold on every
	// connection without a round trip. A value the DSN already sets is the
	// operator's explicit choice and is kept. They sit above every step
	// bound (lock_timeout is derived as twice the largest): the client's
	// deadline ends a step first, and these end what a vanished client left
	// running or waiting. Migrations lift them (relaxStatementTimeout).
	if settings.ConnConfig.RuntimeParams == nil {
		settings.ConnConfig.RuntimeParams = map[string]string{}
	}
	var selections [3]config.PostgresSessionSelection
	for i, parameter := range []struct{ name, value string }{{"statement_timeout", p.StatementTimeout}, {"idle_in_transaction_session_timeout", p.IdleInTransactionTimeout}, {"lock_timeout", p.LockTimeout}} {
		name, value := parameter.name, parameter.value
		source := "connection"
		if _, set := settings.ConnConfig.RuntimeParams[name]; !set {
			settings.ConnConfig.RuntimeParams[name] = strconv.FormatInt(p.Duration(value).Milliseconds(), 10)
			source = "policy"
		}
		selections[i] = safePostgresSessionSelection(settings.ConnConfig.RuntimeParams[name], source)
	}
	if p.TLS.Mode != "dsn" {
		for _, f := range settings.ConnConfig.Fallbacks {
			if f.Host != settings.ConnConfig.Host || f.Port != settings.ConnConfig.Port {
				return nil, errors.New("typed postgres TLS requires a single endpoint")
			}
		}
		settings.ConnConfig.Fallbacks = nil
		settings.ConnConfig.TLSConfig = nil
		if p.TLS.Mode == "verify_full" {
			if strings.HasPrefix(settings.ConnConfig.Host, "/") {
				return nil, errors.New("verify_full TLS requires a TCP hostname; a Unix socket must use proxy/local mode")
			}
			t := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: settings.ConnConfig.Host}
			if p.TLS.RootCertFileEnv != "" {
				pem, err := postgresSecretFile(p.TLS.RootCertFileEnv)
				if err != nil {
					return nil, err
				}
				t.RootCAs = x509.NewCertPool()
				if !t.RootCAs.AppendCertsFromPEM(pem) {
					return nil, errors.New("postgres CA certificate is invalid")
				}
			}
			if p.TLS.ClientCertFileEnv != "" {
				cert, err := postgresSecretFile(p.TLS.ClientCertFileEnv)
				if err != nil {
					return nil, err
				}
				key, err := postgresSecretFile(p.TLS.ClientKeyFileEnv)
				if err != nil {
					return nil, err
				}
				pair, err := tls.X509KeyPair(cert, key)
				if err != nil {
					return nil, errors.New("postgres client certificate or key is invalid")
				}
				t.Certificates = []tls.Certificate{pair}
			}
			settings.ConnConfig.TLSConfig = t
		}
	}
	tracer.boot.values = config.PostgresApplied{MaxConnectionLifetime: settings.MaxConnLifetime, MaxConnectionIdleTime: settings.MaxConnIdleTime, HealthCheckPeriod: settings.HealthCheckPeriod, ConnectTimeout: settings.ConnConfig.ConnectTimeout, AcquireTimeout: tracer.timeout, StartupTimeout: p.Duration(p.StartupTimeout), MigrationTimeout: p.Duration(p.MigrationTimeout), StatementTimeout: p.Duration(p.StatementTimeout), IdleInTransactionTimeout: p.Duration(p.IdleInTransactionTimeout), AdmissionTimeout: p.Duration(p.AdmissionTimeout), LockTimeout: p.Duration(p.LockTimeout), TLSMode: p.TLS.Mode, AutoMigrate: p.AutoMigrateEnabled(), SessionDefaults: [2]config.PostgresSessionSelection{selections[0], selections[1]}, LockSession: selections[2], Hosts: hosts}
	return settings, nil
}

// failoverEndpoints counts the distinct host:port pairs a dsn-mode URL lists
// (a primary and its failover replica, with target_session_attrs); the typed
// TLS modes accept one endpoint only. The count is boot metadata: the
// configuration compares it with connect_timeout and the request bound
// (DatabaseConfig.FailoverTimeoutRisk) and warns, never the hosts, which are
// part of the secret URL.
func failoverEndpoints(c *pgconn.Config, p config.DatabaseConfig) int {
	if p.TLS.Mode != "dsn" {
		return 1
	}
	endpoints := map[string]bool{net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))): true}
	for _, f := range c.Fallbacks {
		endpoints[net.JoinHostPort(f.Host, strconv.Itoa(int(f.Port)))] = true
	}
	return len(endpoints)
}

// PostgreSQL accepts richer duration syntax; it remains unchanged in the real
// startup packet. Only this narrow canonical millisecond subset is displayable.
func safePostgresSessionSelection(raw, source string) config.PostgresSessionSelection {
	if raw == "" || len(raw) > 8 || len(raw) > 1 && raw[0] == '0' {
		return config.PostgresSessionSelection{}
	}
	for _, c := range raw {
		if c < '0' || c > '9' {
			return config.PostgresSessionSelection{}
		}
	}
	ms, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || ms > 86400000 {
		return config.PostgresSessionSelection{}
	}
	return config.PostgresSessionSelection{Value: time.Duration(ms) * time.Millisecond, Source: source}
}

func postgresSecretFile(env string) ([]byte, error) {
	path := os.Getenv(env)
	if path == "" {
		return nil, errors.New("postgres certificate file secret is missing")
	}
	data, err := securefile.Read(path, 1<<20)
	if errors.Is(err, securefile.ErrUnsafe) {
		return nil, fmt.Errorf("postgres certificate file: %w", err)
	}
	if err != nil {
		return nil, errors.New("postgres certificate file must be readable, regular and at most 1 MiB")
	}
	return data, nil
}

// pingUntilReady retries the first connectivity check within the startup
// bound while PostgreSQL is not reachable yet or still starting, as when a
// gateway and its database start together (a Kubernetes install). A server
// that answers with any other error, such as a wrong password or a missing
// database, fails at once: waiting cannot fix it.
//
// The check is bounded by startup_timeout alone, never by the per-request
// acquire_timeout: with a multi-host URL after a failover, one connection
// attempt waits connect_timeout on the dead first host before it reaches the
// next one, and an acquisition bound shorter than that would end every
// attempt before the live host is tried.
func pingUntilReady(ctx context.Context, pool *pgxpool.Pool) error {
	wait := 100 * time.Millisecond
	boot := bootAcquisition(ctx)
	for {
		err := pool.Ping(boot)
		if err == nil || !retryableStartup(ctx, err) {
			return err
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
		wait = min(wait*2, time.Second)
	}
}

// retryableStartup decides whether another connectivity check may follow
// within ctx, the startup bound. A deadline that is not the startup bound's
// own is one attempt's connect_timeout (every host of the URL timed out this
// time), so it is retried like a refused connection.
func retryableStartup(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 57P03: the database system is starting up, or shutting down for a restart.
		return pgErr.Code == "57P03"
	}
	return true
}

func safePostgresError(stage string, err error) error {
	// A failed step keeps its version and the version reached; only its
	// cause goes through the sanitizing below.
	var step *MigrationStepError
	if errors.As(err, &step) {
		return &MigrationStepError{Version: step.Version, Reached: step.Reached, err: safePostgresError(stage, step.err)}
	}
	// Schema verdicts carry only version numbers and the remedy: pass them
	// through, instead of the connectivity hint below that would mislead.
	var behind *SchemaBehindError
	var ahead *SchemaAheadError
	var unsupported *unsupportedHistoryError
	if errors.Is(err, ErrMigrationLockTimeout) || errors.As(err, &behind) || errors.As(err, &ahead) || errors.As(err, &unsupported) {
		return fmt.Errorf("postgres %s: %w", stage, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("postgres %s: %w", stage, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("postgres %s: %w", stage, context.Canceled)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("postgres %s failed (SQLSTATE %s)", stage, pgErr.Code)
	}
	return fmt.Errorf("postgres %s failed; check connectivity, TLS and credentials", stage)
}

// bootAcquireKey marks the boot steps (connectivity check, schema check,
// migrations), whose acquisitions the caller already bounds by
// startup_timeout or migration_timeout.
type bootAcquireKey struct{}

func bootAcquisition(ctx context.Context) context.Context {
	return context.WithValue(ctx, bootAcquireKey{}, true)
}

type acquireDeadlineTracer struct {
	timeout time.Duration
	boot    postgresBootFacts
	// shares enforces the connection shares of the application pool; nil
	// on a side pool, which has its own connections.
	shares *poolShares
}

type acquisitionKey struct{}

// TraceAcquireStart bounds every acquisition but the boot's by
// acquire_timeout, and waits within that bound for the share the step's
// class may use (pool_shares.go): a step that cannot get a connection in
// time fails like one the pool could not serve, and the wait counts
// inside the step's own bound.
func (t *acquireDeadlineTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if ctx.Value(bootAcquireKey{}) != nil {
		return ctx
	}
	a := &acquisition{}
	ctx, a.cancel = context.WithTimeout(ctx, t.timeout)
	ctx = context.WithValue(ctx, acquisitionKey{}, a)
	// When the share does not come in time ctx has ended, and the pool
	// fails the acquisition with its error.
	t.shares.take(ctx, a)
	return ctx
}

// TraceAcquireEnd ends the acquisition bound and keeps what it took on the
// connection until TraceRelease; a failed acquisition gives it back now.
func (t *acquireDeadlineTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	a, ok := ctx.Value(acquisitionKey{}).(*acquisition)
	if !ok {
		return
	}
	a.cancel()
	if !a.shared && a.step == nil {
		return
	}
	if data.Err != nil || data.Conn == nil {
		t.shares.give(a)
		return
	}
	data.Conn.PgConn().CustomData()[connectionShareKey] = a
}
func (*acquireDeadlineTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (*acquireDeadlineTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// relaxStatementTimeout lifts the pool's database-side ceilings
// (statement_timeout, lock_timeout, idle_in_transaction_session_timeout) for
// the rest of a transaction whose caller owns a longer deadline: every
// migration transaction, rollup rebuilds and chain verification. The
// application pool's ceilings never reach a migration; a step sets its own
// lock_timeout after this call when it wants one. The caller's context
// still cancels the statement.
func relaxStatementTimeout(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET LOCAL statement_timeout=0; SET LOCAL lock_timeout=0; SET LOCAL idle_in_transaction_session_timeout=0`)
	return err
}
