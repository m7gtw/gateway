package config

import (
	"errors"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"
)

// PostgresApplied contains safe startup policy/options, not endpoints, health,
// negotiated TLS or a live server session. Session selections may be unavailable.
type PostgresApplied struct {
	MaxConnectionLifetime, MaxConnectionIdleTime, HealthCheckPeriod  time.Duration
	ConnectTimeout, AcquireTimeout, StartupTimeout, MigrationTimeout time.Duration
	StatementTimeout, IdleInTransactionTimeout                       time.Duration
	// AdmissionTimeout is not a pool option: the gateway bounds each
	// request's database admission with it (storage.database.admission_timeout).
	AdmissionTimeout time.Duration
	// LockTimeout is the lock_timeout policy sent in the startup packet
	// (storage.database.lock_timeout, derived when left out), and
	// LockSession the selection the connection URL may override, like
	// SessionDefaults for the other two session timeouts.
	LockTimeout time.Duration
	LockSession PostgresSessionSelection
	TLSMode     string
	// AutoMigrate records whether the opened store was allowed to apply
	// migrations (true) or only verified that the schema was current.
	AutoMigrate     bool
	SessionDefaults [2]PostgresSessionSelection
	// Hosts is how many distinct endpoints the connection URL lists (1 for
	// one host; a primary and its failover replica make 2). It is a count,
	// never the hosts themselves, which belong to the secret URL.
	Hosts int
}

// An empty source means an opaque/unavailable selected startup value. It is
// never safe to echo an arbitrary DSN/runtime parameter through this structure.
type PostgresSessionSelection struct {
	Value  time.Duration
	Source string
}

type postgresBoot struct {
	originKnown, captured bool
	explicit              [12]bool
	// autoMigrateEnvironment: GATEWAY_DATABASE_AUTO_MIGRATE set auto_migrate.
	autoMigrateEnvironment bool
	// migrationTimeoutEnvironment: GATEWAY_DATABASE_MIGRATION_TIMEOUT set
	// migration_timeout.
	migrationTimeoutEnvironment bool
	// engineExplicit: storage.database.engine was written in the YAML.
	engineExplicit bool
	values         PostgresApplied
	// yamlStep keeps the step bounds the YAML wrote once a console override
	// replaced them at boot (yamlKept); lockDerived marks a lock_timeout
	// pinned at adoption that the YAML left out.
	yamlStep              [stepBoundCount]string
	yamlKept, lockDerived bool
}

// postgresAutoMigrateKey is the eleventh configured row, after the nine
// durations and the TLS policy; it is a boolean shown as "true" or "false".
const postgresAutoMigrateKey = "storage.database.auto_migrate"

// DatabaseAdmissionCatalogVersion is the first metadata version that knows
// storage.database.admission_timeout, the twelfth configured row. Responses
// negotiated below it keep their eleven rows, so a console or client built
// for them keeps reading them.
const DatabaseAdmissionCatalogVersion = 26

type PostgresSessionDefault struct {
	Value  *string `json:"value"`
	Source *string `json:"source"`
}
type PostgresSessionDefaults struct {
	StatementTimeout         PostgresSessionDefault `json:"statement_timeout"`
	IdleInTransactionTimeout PostgresSessionDefault `json:"idle_in_transaction_timeout"`
}
type PostgresBootSummary struct {
	Configured      []BootSetting           `json:"configured"`
	SessionDefaults PostgresSessionDefaults `json:"session_defaults"`
	RestartRequired bool                    `json:"restart_required"`
}

func markDatabaseOrigins(doc *yaml.Node, c *Config) error {
	var selected struct {
		Storage struct {
			Database DatabaseConfig `yaml:"database"`
		} `yaml:"storage"`
	}
	if err := doc.Decode(&selected); err != nil {
		return errors.New("database configuration provenance is unavailable")
	}
	if err := selected.Storage.Database.Engine.Validate(); err != nil {
		return err
	}
	if err := checkDatabaseEngineKeys(doc, databaseEngines); err != nil {
		return err
	}
	p := selected.Storage.Database
	values := [10]string{p.MaxConnLifetime, p.MaxConnIdleTime, p.HealthCheckPeriod, p.ConnectTimeout, p.AcquireTimeout, p.StartupTimeout, p.MigrationTimeout, p.StatementTimeout, p.IdleInTransactionTimeout, p.TLS.Mode}
	boot := postgresBoot{originKnown: true}
	for i, value := range values {
		boot.explicit[i] = value != ""
	}
	boot.explicit[10] = p.AutoMigrate != nil
	boot.explicit[11] = p.AdmissionTimeout != ""
	c.Storage.Database.settings = boot
	c.Storage.Database.settings.engineExplicit = p.Engine != ""
	return nil
}

func postgresAppliedPolicy(p DatabaseConfig) PostgresApplied {
	p = p.Normalized()
	return PostgresApplied{MaxConnectionLifetime: p.Duration(p.MaxConnLifetime), MaxConnectionIdleTime: p.Duration(p.MaxConnIdleTime), HealthCheckPeriod: p.Duration(p.HealthCheckPeriod), ConnectTimeout: p.Duration(p.ConnectTimeout), AcquireTimeout: p.Duration(p.AcquireTimeout), StartupTimeout: p.Duration(p.StartupTimeout), MigrationTimeout: p.Duration(p.MigrationTimeout), StatementTimeout: p.Duration(p.StatementTimeout), IdleInTransactionTimeout: p.Duration(p.IdleInTransactionTimeout), AdmissionTimeout: p.Duration(p.AdmissionTimeout), LockTimeout: p.Duration(p.LockTimeout), TLSMode: p.TLS.Mode, AutoMigrate: p.AutoMigrateEnabled()}
}

// CaptureSettings runs only after the real pool opened and migrations completed.
// Configured session values are fallback policy; selected startup parameters are
// a separate layer because connection configuration can override those defaults.
func (p DatabaseConfig) CaptureSettings(actual PostgresApplied) (DatabaseConfig, error) {
	if err := (Storage{Database: p}).Validate(); err != nil {
		return DatabaseConfig{}, errors.New("postgres startup policy is invalid")
	}
	policy := actual
	policy.SessionDefaults = [2]PostgresSessionSelection{}
	policy.LockSession = PostgresSessionSelection{}
	policy.Hosts = 0
	if actual.Hosts < 0 || actual.Hosts > 64 {
		return DatabaseConfig{}, errors.New("postgres startup endpoint metadata is invalid")
	}
	if policy != postgresAppliedPolicy(p) {
		return DatabaseConfig{}, errors.New("postgres startup settings differ from applied configuration")
	}
	selections := [3]PostgresSessionSelection{actual.SessionDefaults[0], actual.SessionDefaults[1], actual.LockSession}
	for i, selection := range selections {
		if selection.Source == "" {
			if selection.Value != 0 {
				return DatabaseConfig{}, errors.New("postgres startup parameter metadata is invalid")
			}
			continue
		}
		if selection.Source != "policy" && selection.Source != "connection" || selection.Value < 0 || selection.Value > 24*time.Hour || selection.Value%time.Millisecond != 0 {
			return DatabaseConfig{}, errors.New("postgres startup parameter metadata is invalid")
		}
		if selection.Source == "policy" {
			want := [3]time.Duration{actual.StatementTimeout, actual.IdleInTransactionTimeout, actual.LockTimeout}[i]
			if selection.Value != want.Truncate(time.Millisecond) {
				return DatabaseConfig{}, errors.New("postgres startup parameter differs from fallback policy")
			}
		}
	}
	p.settings.captured, p.settings.values = p.settings.originKnown, actual
	return p, nil
}

func (p DatabaseConfig) Settings() PostgresBootSummary {
	definitions := postgresParameterDefinitions()
	v := p.settings.values
	durations := [9]time.Duration{v.MaxConnectionLifetime, v.MaxConnectionIdleTime, v.HealthCheckPeriod, v.ConnectTimeout, v.AcquireTimeout, v.StartupTimeout, v.MigrationTimeout, v.StatementTimeout, v.IdleInTransactionTimeout}
	out := PostgresBootSummary{Configured: make([]BootSetting, 12), RestartRequired: true}
	for i := range out.Configured {
		key, fallback := "storage.database.tls.mode", schemaEnumDefault("storage.database.tls.mode")
		if i < len(definitions) {
			key, fallback = definitions[i].bootSpec()
		}
		if i == 10 {
			key, fallback = postgresAutoMigrateKey, "true"
		}
		if i == 11 {
			key, fallback = durationDefinition(postgresAdmissionParameter).bootSpec()
		}
		row := BootSetting{Key: key, Group: "database", Default: fallback, RestartRequired: true}
		if p.settings.captured {
			value := v.TLSMode
			if i < 9 {
				value = httpDurationString(durations[i])
			}
			if i == 10 {
				value = strconv.FormatBool(v.AutoMigrate)
			}
			if i == 11 {
				value = httpDurationString(v.AdmissionTimeout)
			}
			source := "default"
			if p.settings.explicit[i] {
				source = "yaml"
			}
			if i == 10 && p.settings.autoMigrateEnvironment || i == 6 && p.settings.migrationTimeoutEnvironment {
				source = "environment"
			}
			// A console override is a source these rows cannot name:
			// the row is unavailable (paired null) and the database
			// settings view, which names it, is authoritative.
			if i != 11 || !p.StepBoundsConsole() {
				row.Value, row.Source = &value, &source
			}
		}
		out.Configured[i] = row
	}
	if p.settings.captured {
		for i, target := range []*PostgresSessionDefault{&out.SessionDefaults.StatementTimeout, &out.SessionDefaults.IdleInTransactionTimeout} {
			selection := v.SessionDefaults[i]
			if selection.Source != "" {
				value, source := httpDurationString(selection.Value), selection.Source
				target.Value, target.Source = &value, &source
			}
		}
	}
	return out
}

// SettingsForCatalog is Settings for a negotiated metadata version: before
// V26 the view had exactly eleven rows, without admission_timeout.
func (p DatabaseConfig) SettingsForCatalog(version int) PostgresBootSummary {
	out := p.Settings()
	if version < DatabaseAdmissionCatalogVersion {
		out.Configured = out.Configured[:11:11]
	}
	return out
}

// ParameterDefinitionsV26 appends only storage.database.admission_timeout.
// Released V1-V25 projections are unchanged.
func ParameterDefinitionsV26() ParameterCatalogV2 {
	out := ParameterDefinitionsV25()
	out.Version = 26
	out.Parameters = append(out.Parameters, durationDefinition(postgresAdmissionParameter))
	return out
}

// FailoverTimeoutWarning describes a connection URL whose failover cannot
// fit one request's database bound: with several hosts, a new
// connection waits connect_timeout on a first host that does not answer
// before it tries the next, and a request acquiring a fresh connection waits
// at most RequestBound, the smaller of acquire_timeout and admission_timeout.
type FailoverTimeoutWarning struct {
	Hosts            int    `json:"hosts"`
	ConnectTimeout   string `json:"connect_timeout"`
	AcquireTimeout   string `json:"acquire_timeout"`
	AdmissionTimeout string `json:"admission_timeout"`
	RequestBound     string `json:"request_bound"`
}

// FailoverTimeoutRisk reports the captured startup facts that make requests
// fail after a failover until the pool refills in the background: several
// hosts and a connect_timeout not below the request bound. Before capture
// (Hosts is zero), or with one host, there is nothing to report. Unlike the
// provenance rows it needs no YAML origin: the facts are the opened pool's.
func (p DatabaseConfig) FailoverTimeoutRisk() (FailoverTimeoutWarning, bool) {
	v := p.settings.values
	if v.Hosts < 2 {
		return FailoverTimeoutWarning{}, false
	}
	bound := min(v.AcquireTimeout, v.AdmissionTimeout)
	if v.ConnectTimeout < bound {
		return FailoverTimeoutWarning{}, false
	}
	return FailoverTimeoutWarning{Hosts: v.Hosts, ConnectTimeout: httpDurationString(v.ConnectTimeout), AcquireTimeout: httpDurationString(v.AcquireTimeout), AdmissionTimeout: httpDurationString(v.AdmissionTimeout), RequestBound: httpDurationString(bound)}, true
}
