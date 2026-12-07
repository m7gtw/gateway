package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// DefaultDatabaseURLEnv names the variable holding the PostgreSQL URL when
// storage.database_url_env is left out. PostgreSQL is mandatory.
const DefaultDatabaseURLEnv = "GATEWAY_DATABASE_URL"

type Storage struct {
	DatabaseURLEnv                   string          `yaml:"database_url_env"`
	ProviderEncryptionKeyEnv         string          `yaml:"provider_encryption_key_env"`
	ProviderEncryptionPreviousKeyEnv string          `yaml:"provider_encryption_previous_key_env"`
	Reencrypt                        ReencryptConfig `yaml:"reencrypt"`
	// ContentEncryptionKeyEnv names the 32-byte hex key that wraps the data
	// keys of captured prompts and responses. It is separate from the
	// provider key so the operator can rotate or destroy it on its own:
	// destroying it makes every capture unreadable without touching provider
	// secrets. The previous key is accepted for reads during a rotation.
	ContentEncryptionKeyEnv         string `yaml:"content_encryption_key_env"`
	ContentEncryptionPreviousKeyEnv string `yaml:"content_encryption_previous_key_env"`
	// Database is the main database: the block names the function, and
	// Engine names what serves it, so adding an engine changes a value, never
	// a key.
	Database DatabaseConfig `yaml:"database"`
}

// DatabaseConfig is boot infrastructure configuration. Only the three step
// bounds (admission_timeout, admin_timeout, background_timeout) also accept a
// console override, saved in the database and adopted at the next restart
// (AdoptStepBounds); everything else is read from the YAML at startup.
type DatabaseConfig struct {
	pool     poolBoot
	settings postgresBoot
	// console marks the step bounds a stored console override set at boot.
	console [stepBoundCount]bool
	// Engine selects the database engine; empty means postgres, the only one
	// today. Keys only one engine supports stay in this block and are refused
	// for an engine that does not list them (databaseEngineKeys).
	Engine            DatabaseEngine `yaml:"engine"`
	MaxConns          int32          `yaml:"max_connections"`
	MinConns          *int32         `yaml:"min_connections,omitempty"`
	MaxConnLifetime   string         `yaml:"max_connection_lifetime"`
	MaxConnIdleTime   string         `yaml:"max_connection_idle_time"`
	HealthCheckPeriod string         `yaml:"health_check_period"`
	ConnectTimeout    string         `yaml:"connect_timeout"`
	AcquireTimeout    string         `yaml:"acquire_timeout"`
	StartupTimeout    string         `yaml:"startup_timeout"`
	MigrationTimeout  string         `yaml:"migration_timeout"`
	// MigrationLockTimeout and MigrationLockAttempts bound the table-lock
	// wait of each schema step: an attempt waits at most the timeout
	// for a lock another session holds, is rolled back, and is tried again
	// up to the attempts, so a boot never queues the serving replicas' writes
	// behind an unbounded lock wait. migration_timeout still bounds the run.
	MigrationLockTimeout  string `yaml:"migration_lock_timeout"`
	MigrationLockAttempts int    `yaml:"migration_lock_attempts"`
	// AdmissionTimeout bounds each database step that admits one inference
	// request (managed key and JWT identity lookup, team and organization
	// ceilings, entitlements, rate limits, the customer the request names,
	// budget precheck and reservation, the durable receipt written before
	// the provider is called, realtime and video admission) and each write
	// that settles its quota. Administrative steps (the customer portal's,
	// and the management of organizations, their model aliases, teams,
	// console users and managed keys) take it when it is larger than their
	// own bound.
	// It stays fail-closed: a step that does not finish in time refuses the
	// request with 503 and the provider is not called. Raise it where the
	// database is far away (a replica region several round trips from the
	// primary), never to hide an overloaded pool.
	AdmissionTimeout string `yaml:"admission_timeout"`
	// AdminTimeout bounds each database step of a console or admin API
	// request: a step gets its own budget or this bound, whichever is
	// larger (storage.database.admin_timeout). Left out, it is 5 s or
	// admission_timeout when larger (AdminBound). A step that does not
	// finish in time answers 503, never 401 or 403.
	AdminTimeout string `yaml:"admin_timeout"`
	// BackgroundTimeout bounds each database step of a background job
	// (workers, sweeps, alert evaluation, retention, flushes) the same way.
	// Neither admission_timeout nor admin_timeout ever raises it: background
	// work gives way first when the database is slow, and the job yields and
	// tries again on its next tick.
	BackgroundTimeout string `yaml:"background_timeout"`
	// LockTimeout becomes the application pool's lock_timeout, like
	// statement_timeout: an empty value derives it as twice the largest
	// value a step bound may take (2 × 30 s), "0" disables it, and a
	// lock_timeout the connection URL already sets is kept. Migrations and
	// the boot's rename of retired flag ids never inherit it.
	LockTimeout string `yaml:"lock_timeout"`
	// AdmissionReservedConnections are pool connections only request
	// admission may take; console, background and every other step share
	// the rest, so they can never take the last connection inference needs.
	// nil derives it from max_connections (one fifth, at least one).
	AdmissionReservedConnections *int32 `yaml:"admission_reserved_connections,omitempty"`
	// AdminMaxConnections and BackgroundMaxConnections cap how many pool
	// connections console steps and background steps may hold at once,
	// inside the unreserved share. nil derives them from that share (half
	// for the console, a quarter for background work, at least one each).
	AdminMaxConnections      *int32 `yaml:"admin_max_connections,omitempty"`
	BackgroundMaxConnections *int32 `yaml:"background_max_connections,omitempty"`
	// StatementTimeout and IdleInTransactionTimeout become the session's
	// statement_timeout and idle_in_transaction_session_timeout, so neither a
	// runaway query nor a forgotten transaction holds a connection and its
	// locks without a deadline. "0" disables one; migrations lift the first.
	StatementTimeout         string      `yaml:"statement_timeout"`
	IdleInTransactionTimeout string      `yaml:"idle_in_transaction_timeout"`
	TLS                      DatabaseTLS `yaml:"tls"`
	// AutoMigrate lets the serving process apply pending migrations at boot
	// (nil means the default, true). With false it only verifies the schema
	// and refuses to start when it is behind, so an operator can run
	// `gateway migrate` as a separate, deliberate step (a deploy Job, a CI
	// stage) and keep schema changes out of an ordinary rollout.
	AutoMigrate *bool `yaml:"auto_migrate,omitempty"`
}

// Defaults of storage.database.migration_lock_timeout and
// migration_lock_attempts.
const (
	DefaultMigrationLockTimeout  = 2 * time.Second
	DefaultMigrationLockAttempts = 5
)

// AutoMigrateEnvironment overrides storage.database.auto_migrate for one
// process. A deployment tool that runs `gateway migrate` beforehand (the Helm
// migration Job) sets it to false without rewriting the operator's YAML.
const AutoMigrateEnvironment = "GATEWAY_DATABASE_AUTO_MIGRATE"

// RetiredAutoMigrateEnvironment is the retired name of AutoMigrateEnvironment.
// It is not an alias: a process that still sets it refuses to start
// and names the new variable, so a rollout never silently loses the override.
const RetiredAutoMigrateEnvironment = "GATEWAY_POSTGRES_AUTO_MIGRATE"

// AutoMigrateEnabled is the effective auto_migrate: true unless set to false.
func (p DatabaseConfig) AutoMigrateEnabled() bool { return p.AutoMigrate == nil || *p.AutoMigrate }

// CaptureAutoMigrate applies the environment override once at boot and
// records its provenance. Only the exact words true and false are accepted:
// a typo must not silently re-enable migrations in a serving process.
func (p DatabaseConfig) CaptureAutoMigrate(getenv func(string) string) (DatabaseConfig, error) {
	if getenv == nil {
		return p, nil
	}
	if getenv(RetiredAutoMigrateEnvironment) != "" {
		return DatabaseConfig{}, fmt.Errorf("%s was renamed to %s; set %s instead and remove the old variable", RetiredAutoMigrateEnvironment, AutoMigrateEnvironment, AutoMigrateEnvironment)
	}
	raw := getenv(AutoMigrateEnvironment)
	if raw == "" {
		return p, nil
	}
	if raw != "true" && raw != "false" {
		return DatabaseConfig{}, fmt.Errorf("%s must be true or false", AutoMigrateEnvironment)
	}
	enabled := raw == "true"
	p.AutoMigrate = &enabled
	p.settings.autoMigrateEnvironment = true
	return p, nil
}

// MigrationTimeoutEnvironment overrides storage.database.migration_timeout
// for one process. An image started with its built-in configuration, as on a
// hosted platform, has no other way to give a slow database more time for
// the first migration. The released parameter catalogs are frozen, so the
// definition's sources stay default and yaml; the settings row reports
// "environment" when this variable set the value, as auto_migrate's does.
const MigrationTimeoutEnvironment = "GATEWAY_DATABASE_MIGRATION_TIMEOUT"

// CaptureMigrationTimeout applies the environment override once at boot and
// records its provenance. The value has the bounds of the YAML field; an
// empty variable counts as not set.
func (p DatabaseConfig) CaptureMigrationTimeout(getenv func(string) string) (DatabaseConfig, error) {
	if getenv == nil {
		return p, nil
	}
	raw := getenv(MigrationTimeoutEnvironment)
	if raw == "" {
		return p, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || !validDurationApplied(postgresMigrationParameter, d) {
		return DatabaseConfig{}, fmt.Errorf("%s must be a duration from 1ms to 24h", MigrationTimeoutEnvironment)
	}
	p.MigrationTimeout = raw
	p.settings.migrationTimeoutEnvironment = true
	return p, nil
}

type DatabaseTLS struct {
	// dsn preserves legacy explicit DSN behavior; verify_full forbids downgrade.
	Mode              string `yaml:"mode"`
	RootCertFileEnv   string `yaml:"root_cert_file_env"`
	ClientCertFileEnv string `yaml:"client_cert_file_env"`
	ClientKeyFileEnv  string `yaml:"client_key_file_env"`
}

func (p DatabaseConfig) Normalized() DatabaseConfig {
	if p.Engine == "" {
		p.Engine = DatabaseEnginePostgres
	}
	if p.MaxConns == 0 {
		p.MaxConns = int32(integerParameters[postgresMaxConnectionsParameter].fallback) // #nosec G115 -- a small compiled default of the parameter registry
	}
	if p.MinConns == nil {
		n := int32(integerParameters[postgresMinConnectionsParameter].fallback) // #nosec G115 -- a small compiled default of the parameter registry
		p.MinConns = &n
	}
	defaults := []struct {
		value *string
		id    durationParameterID
	}{
		{&p.MaxConnLifetime, postgresLifetimeParameter}, {&p.MaxConnIdleTime, postgresIdleParameter}, {&p.HealthCheckPeriod, postgresHealthParameter},
		{&p.ConnectTimeout, postgresConnectParameter}, {&p.AcquireTimeout, postgresAcquireParameter}, {&p.StartupTimeout, postgresStartupParameter}, {&p.MigrationTimeout, postgresMigrationParameter},
		{&p.StatementTimeout, postgresStatementParameter}, {&p.IdleInTransactionTimeout, postgresIdleTransactionParameter},
		{&p.AdmissionTimeout, postgresAdmissionParameter}, {&p.AdminTimeout, postgresAdminParameter}, {&p.BackgroundTimeout, postgresBackgroundParameter},
	}
	for _, d := range defaults {
		if *d.value == "" {
			*d.value = durationDefaultText(d.id)
		}
	}
	if p.LockTimeout == "" {
		p.LockTimeout = httpDurationString(p.derivedLockTimeout())
	}
	if p.MigrationLockTimeout == "" {
		p.MigrationLockTimeout = DefaultMigrationLockTimeout.String()
	}
	if p.MigrationLockAttempts == 0 {
		p.MigrationLockAttempts = DefaultMigrationLockAttempts
	}
	if p.TLS.Mode == "" {
		p.TLS.Mode = schemaEnumDefault("storage.database.tls.mode")
	}
	return p
}

// AdmissionBound is the effective admission_timeout. A value Validate would
// refuse (a configuration built in code) falls back to the default, so a
// request bound is never zero or unbounded.
func (p DatabaseConfig) AdmissionBound() time.Duration {
	spec := durationParameters[postgresAdmissionParameter]
	if p.AdmissionTimeout == "" {
		return spec.fallback
	}
	d, err := time.ParseDuration(p.AdmissionTimeout)
	if err != nil || !validDurationApplied(postgresAdmissionParameter, d) {
		return spec.fallback
	}
	return d
}

// Duration is called only after Validate has accepted the bounded value.
func (p DatabaseConfig) Duration(value string) time.Duration {
	d, _ := time.ParseDuration(value)
	return d
}

var storageEnvName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func (s Storage) Validate() error {
	if e := s.Reencrypt.Validate(); e != nil {
		return e
	}
	for _, name := range []string{s.DatabaseURLEnv, s.ProviderEncryptionKeyEnv, s.ProviderEncryptionPreviousKeyEnv, s.Database.TLS.RootCertFileEnv, s.Database.TLS.ClientCertFileEnv, s.Database.TLS.ClientKeyFileEnv} {
		if name != "" && !storageEnvName.MatchString(name) {
			return errors.New("storage secret references must be environment variable names")
		}
	}
	if err := s.Database.Engine.Validate(); err != nil {
		return err
	}
	p := s.Database.Normalized()
	if !validIntegerApplied(postgresMaxConnectionsParameter, int(p.MaxConns)) || !validIntegerApplied(postgresMinConnectionsParameter, int(*p.MinConns)) || *p.MinConns > p.MaxConns {
		return errors.New("storage.database requires 1..1000 max_connections and 0..max min_connections")
	}
	for name, field := range map[string]struct {
		value string
		id    durationParameterID
	}{
		"max_connection_lifetime": {p.MaxConnLifetime, postgresLifetimeParameter}, "max_connection_idle_time": {p.MaxConnIdleTime, postgresIdleParameter}, "health_check_period": {p.HealthCheckPeriod, postgresHealthParameter},
		"connect_timeout": {p.ConnectTimeout, postgresConnectParameter}, "acquire_timeout": {p.AcquireTimeout, postgresAcquireParameter}, "startup_timeout": {p.StartupTimeout, postgresStartupParameter}, "migration_timeout": {p.MigrationTimeout, postgresMigrationParameter},
	} {
		d, err := time.ParseDuration(field.value)
		if err != nil || !validDurationApplied(field.id, d) {
			return fmt.Errorf("storage.database.%s must be a duration from 1ms to 24h", name)
		}
	}
	if err := validateStepBounds(p.AdmissionTimeout, p.AdminTimeout, p.BackgroundTimeout); err != nil {
		return err
	}
	if d, err := time.ParseDuration(p.LockTimeout); err != nil || !validDurationApplied(postgresLockParameter, d) {
		return errors.New("storage.database.lock_timeout must be 0 or a duration from 1ms to 24h")
	}
	if err := p.validateConnectionShares(); err != nil {
		return err
	}
	// Zero is a separate accepted value; positive durations still start at1ms.
	for name, field := range map[string]struct {
		value string
		id    durationParameterID
	}{"statement_timeout": {p.StatementTimeout, postgresStatementParameter}, "idle_in_transaction_timeout": {p.IdleInTransactionTimeout, postgresIdleTransactionParameter}} {
		d, err := time.ParseDuration(field.value)
		if err != nil || !validDurationApplied(field.id, d) {
			return fmt.Errorf("storage.database.%s must be 0 or a duration from 1ms to 24h", name)
		}
	}
	if d, err := time.ParseDuration(p.MigrationLockTimeout); err != nil || d < 10*time.Millisecond || d > time.Minute {
		return errors.New("storage.database.migration_lock_timeout must be a duration from 10ms to 1m")
	}
	if p.MigrationLockAttempts < 1 || p.MigrationLockAttempts > 100 {
		return errors.New("storage.database.migration_lock_attempts must be 1..100")
	}
	if !validSchemaEnum("storage.database.tls.mode", p.TLS.Mode) {
		return errors.New("storage.database.tls.mode must be dsn, verify_full or disable")
	}
	if (p.TLS.ClientCertFileEnv == "") != (p.TLS.ClientKeyFileEnv == "") {
		return errors.New("storage.database client certificate and key references must be paired")
	}
	if p.TLS.Mode != "verify_full" && (p.TLS.RootCertFileEnv != "" || p.TLS.ClientCertFileEnv != "") {
		return errors.New("storage certificate references require verify_full TLS")
	}
	return nil
}

// DatabaseRequired is the one error for a missing database URL, from
// configuration validation and from boot alike: it names the variable read.
func (s Storage) DatabaseRequired() error {
	name := s.DatabaseURLEnv
	if name == "" { // a configuration built in code, not decoded from YAML
		name = DefaultDatabaseURLEnv
	}
	return fmt.Errorf("PostgreSQL is required: set %s (storage.database_url_env), or %s_FILE with secret_files, to the database URL", name, name)
}
