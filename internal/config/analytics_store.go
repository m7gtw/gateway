package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// AnalyticsStoreConfig is the optional analytics store, the YAML
// analytics_store block. The block names the function and Engine names what
// serves it, so a second engine adds a value, never a block. The
// database stays the source of truth: the analytics store only receives a
// copy of the usage events, and each purpose that reads it
// (analytics_store_usage, analytics_store_request_logs) is its own flag.
// Boot configuration: addresses, environment names and file paths never
// leave the process, and the API and console show only the allowlisted view
// of Settings.
type AnalyticsStoreConfig struct {
	// Engine is the analytics store engine; required once Addresses is set.
	Engine AnalyticsStoreEngine `yaml:"engine"`
	// Addresses holds one host:port of the native protocol (9000 plain,
	// 9440 TLS); a list so a replicated cluster can be added later. Empty
	// means the analytics store is not configured.
	Addresses []string `yaml:"addresses"`
	// Database holds the copied table; it must already exist.
	Database string `yaml:"database"`
	// UsernameEnv and PasswordEnv name the environment variables (or
	// <NAME>_FILE with secret_files) holding the credentials.
	UsernameEnv string            `yaml:"username_env"`
	PasswordEnv string            `yaml:"password_env"`
	TLS         AnalyticsStoreTLS `yaml:"tls"`
	// DialTimeout bounds one connection attempt; QueryTimeout bounds one
	// statement of the copy (reads keep their request deadline).
	DialTimeout  string `yaml:"dial_timeout"`
	QueryTimeout string `yaml:"query_timeout"`
	// MaxOpenConnections bounds the connections of one replica.
	MaxOpenConnections int                `yaml:"max_open_connections"`
	Copy               AnalyticsStoreCopy `yaml:"copy"`
	// SpansRetentionDays is how long the analytics store keeps the copied
	// spans (analytics_store_spans), as a table TTL: the copy may
	// outlive the database's spans.retention_days. Zero means 90 days.
	SpansRetentionDays int `yaml:"spans_retention_days"`
}

// AnalyticsStoreTLS selects transport security. verify_full (the default)
// verifies the server certificate against the system roots, or the CA file
// named by RootCertFileEnv; disable is plain TCP for a private network.
type AnalyticsStoreTLS struct {
	Mode            string `yaml:"mode"`
	RootCertFileEnv string `yaml:"root_cert_file_env"`
	ServerName      string `yaml:"server_name"`
}

// AnalyticsStoreCopy bounds the copy from the database (ClickHouse only today,
// see analyticsStoreEngines).
type AnalyticsStoreCopy struct {
	// BatchSize is the most events one pass copies.
	BatchSize int `yaml:"batch_size"`
	// Interval is the pause between passes once the copy has caught up.
	Interval string `yaml:"interval"`
	// GapGrace is the age past which an open gap (an identifier missing
	// between copied events whose transaction may still commit) is
	// reported as stuck; a gap closes only when no open transaction can
	// fill it.
	GapGrace string `yaml:"gap_grace"`
	// MaxLag is how far behind PostgreSQL the copy may be for reads to use
	// ClickHouse; past it, reads answer from PostgreSQL.
	MaxLag string `yaml:"max_lag"`
}

// AnalyticsStoreEffective is the configuration with its defaults applied.
type AnalyticsStoreEffective struct {
	Configured         bool
	Engine             AnalyticsStoreEngine
	Addresses          []string
	Database           string
	UsernameEnv        string
	PasswordEnv        string
	TLSMode            string
	RootCertFileEnv    string
	ServerName         string
	DialTimeout        time.Duration
	QueryTimeout       time.Duration
	MaxOpenConnections int
	BatchSize          int
	Interval           time.Duration
	GapGrace           time.Duration
	MaxLag             time.Duration
	SpansRetentionDays int
}

var clickHouseDatabase = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// Clone copies the address list so snapshots never share it.
func (c AnalyticsStoreConfig) Clone() AnalyticsStoreConfig {
	out := c
	out.Addresses = append([]string(nil), c.Addresses...)
	return out
}

// Configured reports whether an analytics store endpoint was given.
func (c AnalyticsStoreConfig) Configured() bool { return len(c.Addresses) > 0 }

// Effective applies the defaults; call it after Validate.
func (c AnalyticsStoreConfig) Effective() AnalyticsStoreEffective {
	e := AnalyticsStoreEffective{Configured: c.Configured(), Engine: c.Engine, Addresses: append([]string(nil), c.Addresses...), Database: c.Database, UsernameEnv: c.UsernameEnv, PasswordEnv: c.PasswordEnv, TLSMode: c.TLS.Mode, RootCertFileEnv: c.TLS.RootCertFileEnv, ServerName: c.TLS.ServerName, MaxOpenConnections: c.MaxOpenConnections, BatchSize: c.Copy.BatchSize}
	if e.Database == "" {
		e.Database = "gateway"
	}
	if e.TLSMode == "" {
		e.TLSMode = "verify_full"
	}
	if e.MaxOpenConnections == 0 {
		e.MaxOpenConnections = 8
	}
	if e.BatchSize == 0 {
		e.BatchSize = 5000
	}
	e.SpansRetentionDays = c.SpansRetentionDays
	if e.SpansRetentionDays == 0 {
		e.SpansRetentionDays = 90
	}
	parse := func(raw, fallback string) time.Duration {
		if raw == "" {
			raw = fallback
		}
		d, _ := time.ParseDuration(raw)
		return d
	}
	e.DialTimeout = parse(c.DialTimeout, "5s")
	e.QueryTimeout = parse(c.QueryTimeout, "30s")
	e.Interval = parse(c.Copy.Interval, "2s")
	e.GapGrace = parse(c.Copy.GapGrace, "10m")
	e.MaxLag = parse(c.Copy.MaxLag, "5m")
	return e
}

// Settings is the allowlisted view for the API and console: no address,
// host, environment name or file path.
func (c AnalyticsStoreConfig) Settings() map[string]any {
	e := c.Effective()
	return map[string]any{
		"configured": e.Configured, "engine": string(e.Engine), "database": e.Database, "tls_mode": e.TLSMode, "custom_ca_configured": e.RootCertFileEnv != "",
		"credentials_configured": e.UsernameEnv != "" || e.PasswordEnv != "",
		"dial_timeout":           e.DialTimeout.String(), "query_timeout": e.QueryTimeout.String(), "max_open_connections": e.MaxOpenConnections,
		"copy":                 map[string]any{"batch_size": e.BatchSize, "interval": e.Interval.String(), "gap_grace": e.GapGrace.String(), "max_lag": e.MaxLag.String()},
		"spans_retention_days": e.SpansRetentionDays,
		"restart_required":     true,
	}
}

// DeriveSpanEngine picks spans.engine when the YAML leaves it empty: the
// analytics store when its block is configured, so span
// rows leave the transactional database, else the database. A block that
// sets the copy-only analytics_store.spans_retention_days keeps the
// database engine and its copy, since that key says the operator wants a
// copy. An explicit spans.engine always wins.
func (c *Config) DeriveSpanEngine() {
	if c.Spans.Engine != "" {
		return
	}
	if c.AnalyticsStore.Configured() && c.AnalyticsStore.SpansRetentionDays == 0 {
		c.Spans.Engine, c.Spans.engineDerived = SpanEngineAnalyticsStore, true
	}
}

// ValidateAnalyticsStore checks the optional analytics_store block.
func (c *Config) ValidateAnalyticsStore() error {
	ch := c.AnalyticsStore
	if err := ch.Engine.Validate(); err != nil {
		return err
	}
	for key, name := range map[string]string{"username_env": ch.UsernameEnv, "password_env": ch.PasswordEnv} {
		if renamed, ok := retiredAnalyticsStoreVariables[name]; ok {
			return fmt.Errorf("analytics_store.%s names %s, which was renamed to %s: name %s here and set it in the environment (Compose, Helm and bootstrap-local-secrets.py provide only the new name)", key, name, renamed, renamed)
		}
	}
	if ch.Configured() && ch.Engine == "" {
		return fmt.Errorf("analytics_store.engine is required when analytics_store.addresses is set: the analytics store engines are %s", analyticsStoreEngineNames())
	}
	// One server: the copied table is a local MergeTree, so several
	// independent servers would each hold part of the copy.
	if len(ch.Addresses) > 1 {
		return errors.New("analytics_store.addresses allows one host:port (a replicated cluster is not supported yet)")
	}
	for _, a := range ch.Addresses {
		host, port, err := net.SplitHostPort(a)
		n, perr := strconv.Atoi(port)
		if err != nil || host == "" || perr != nil || n < 1 || n > 65535 || len(a) > 255 {
			return fmt.Errorf("analytics_store.addresses entries must be host:port")
		}
	}
	if ch.Database != "" && !clickHouseDatabase.MatchString(ch.Database) {
		return errors.New("analytics_store.database must be 1-63 letters, digits or underscores, not starting with a digit")
	}
	for _, name := range []string{ch.UsernameEnv, ch.PasswordEnv, ch.TLS.RootCertFileEnv} {
		if name != "" && !storageEnvName.MatchString(name) {
			return errors.New("analytics_store secret references must be environment variable names")
		}
	}
	switch ch.TLS.Mode {
	case "", "verify_full":
	case "disable":
		if ch.TLS.RootCertFileEnv != "" || ch.TLS.ServerName != "" {
			return errors.New("analytics_store.tls.root_cert_file_env and server_name require tls.mode verify_full")
		}
	default:
		return errors.New("analytics_store.tls.mode must be verify_full or disable")
	}
	if len(ch.TLS.ServerName) > 253 {
		return errors.New("analytics_store.tls.server_name is too long")
	}
	if ch.MaxOpenConnections != 0 && (ch.MaxOpenConnections < 1 || ch.MaxOpenConnections > 128) {
		return errors.New("analytics_store.max_open_connections must be 1-128")
	}
	if ch.SpansRetentionDays != 0 && (ch.SpansRetentionDays < 1 || ch.SpansRetentionDays > 3650) {
		return errors.New("analytics_store.spans_retention_days must be 1-3650")
	}
	// spans.engine analytics_store writes spans to this store and reads
	// them there: it needs the store, and the copy's retention does not
	// apply (the table follows spans.retention_days).
	if c.Spans.AnalyticsStoreEngine() {
		if !ch.Configured() {
			return errors.New("spans.engine analytics_store requires the analytics_store block (engine and addresses)")
		}
		if ch.SpansRetentionDays != 0 {
			return errors.New("analytics_store.spans_retention_days applies to the span copy; with spans.engine analytics_store the spans follow spans.retention_days")
		}
	}
	if ch.Copy.BatchSize != 0 && (ch.Copy.BatchSize < 100 || ch.Copy.BatchSize > 100000) {
		return errors.New("analytics_store.copy.batch_size must be 100-100000")
	}
	for _, d := range []struct {
		name, raw string
		lo, hi    time.Duration
	}{
		{"dial_timeout", ch.DialTimeout, 100 * time.Millisecond, time.Minute},
		{"query_timeout", ch.QueryTimeout, 100 * time.Millisecond, 5 * time.Minute},
		{"copy.interval", ch.Copy.Interval, 200 * time.Millisecond, 5 * time.Minute},
		{"copy.gap_grace", ch.Copy.GapGrace, time.Minute, 24 * time.Hour},
		{"copy.max_lag", ch.Copy.MaxLag, 10 * time.Second, 24 * time.Hour},
	} {
		if d.raw == "" {
			continue
		}
		v, err := time.ParseDuration(d.raw)
		if err != nil || v < d.lo || v > d.hi {
			return fmt.Errorf("analytics_store.%s must be a duration from %s to %s", d.name, d.lo, d.hi)
		}
	}
	return nil
}
