package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Secret managers. With the boot flag secret_manager, a
// credential whose environment variable and <NAME>_FILE are both empty is
// read by name from HashiCorp Vault (KV v2), CyberArk Conjur, AWS Secrets
// Manager, Google Secret Manager or Azure Key Vault. Values stay in memory only, are refreshed in the
// background after refresh_seconds, and the last good value survives a
// manager outage. A name never fetched successfully resolves to "", which
// every caller already treats as a missing credential (fail closed).

type SecretManagerConfig struct {
	metadata          domainOrigins
	Kind              string   `yaml:"kind"`
	Address           string   `yaml:"address"`
	RefreshSeconds    int      `yaml:"refresh_seconds"`
	CAFile            string   `yaml:"ca_file"`
	AllowInsecureHTTP bool     `yaml:"allow_insecure_http"`
	Names             []string `yaml:"names"`
	PathPrefix        string   `yaml:"path_prefix"`
	// Paths places a name at its own "path#field", for stores that
	// keep several values in one secret. The path is taken as written, without
	// path_prefix; the field defaults to field. Its names are allowed even
	// when names lists others.
	Paths map[string]string `yaml:"paths"`
	// HashiCorp Vault
	Mount        string `yaml:"mount"`
	Namespace    string `yaml:"namespace"`
	Field        string `yaml:"field"`
	Auth         string `yaml:"auth"`
	TokenEnv     string `yaml:"token_env"`
	AppRoleMount string `yaml:"approle_mount"`
	RoleIDEnv    string `yaml:"role_id_env"`
	SecretIDEnv  string `yaml:"secret_id_env"`
	// CyberArk Conjur
	Account   string `yaml:"account"`
	Login     string `yaml:"login"`
	APIKeyEnv string `yaml:"api_key_env"`
	// Cloud stores; Field also picks a key from a JSON secret.
	Region     string `yaml:"region"`
	Profile    string `yaml:"profile"`
	Project    string `yaml:"project"`
	Credential string `yaml:"credential"`
}

var (
	gcpSecretIDRE   = lazyregexp.New(`^[A-Za-z0-9_-]{1,255}$`)
	azureSecretRE   = lazyregexp.New(`^[0-9A-Za-z-]{1,127}$`)
	awsSecretIDRE   = lazyregexp.New(`^[A-Za-z0-9/_+=.@:-]{1,1000}$`)
	secretNameRE    = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	secretSegmentRE = lazyregexp.New(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
)

// plainPath accepts slash-separated segments that cannot walk the store.
func plainPath(p string) bool {
	if !secretSegmentRE.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.Trim(seg, ".") == "" {
			return false
		}
	}
	return true
}

// validExplicitPath checks a secret_manager.paths location in the store's own
// naming rules: slash paths for Vault, Conjur and AWS, a bare secret ID for
// Google and a secret name for Azure.
func (s SecretManagerConfig) validExplicitPath(path string) bool {
	switch s.Kind {
	case "gcp_secret_manager":
		return gcpSecretIDRE.MatchString(path)
	case "azure_key_vault":
		return azureSecretRE.MatchString(path)
	case "aws_secrets_manager":
		// A name ([A-Za-z0-9/_+=.@-]) or a full ARN, for a secret in another account.
		return awsSecretIDRE.MatchString(path) && !strings.Contains(path, "..")
	default:
		return plainPath(path)
	}
}

// ExplicitPath is the location secret_manager.paths gives a name, if any:
// the path as written and its field (the configured field when none is given).
func (s SecretManagerConfig) ExplicitPath(name string) (path, field string, ok bool) {
	location, ok := s.Paths[name]
	if !ok {
		return "", "", false
	}
	path, field, hasField := strings.Cut(location, "#")
	if !hasField {
		field = s.Field
	}
	return path, field, true
}

const (
	secretFetchTimeout = 3 * time.Second
	secretRetryAfter   = 5 * time.Second
)

// ErrSecretNotFound is a name the manager does not hold.
var ErrSecretNotFound = errors.New("secret not found in the secret manager")

func (s SecretManagerConfig) validate() error {
	if s.Kind != "hashicorp_vault" && s.Kind != "cyberark_conjur" && !cloudKind(s.Kind) {
		return errors.New("secret_manager.kind must be hashicorp_vault, cyberark_conjur, aws_secrets_manager, gcp_secret_manager or azure_key_vault")
	}
	if s.Profile != "" && !awsProfile.MatchString(s.Profile) {
		return errors.New("secret_manager.profile must be a plain AWS profile name")
	}
	// AWS and Google derive their endpoint; an address overrides it (a VPC
	// endpoint, or a local stand-in for tests).
	if s.Address != "" || !(s.Kind == "aws_secrets_manager" || s.Kind == "gcp_secret_manager") {
		u, err := url.Parse(s.Address)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("secret_manager.address must be a bare https origin")
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && s.AllowInsecureHTTP && loopbackHost(u.Hostname())) {
			return errors.New("secret_manager.address must use https (http only on loopback with allow_insecure_http)")
		}
	}
	if err := s.validateCloud(); err != nil {
		return err
	}
	if !validApplicationInteger(secretRefreshPolicy, applicationInteger(secretRefreshPolicy, int64(s.RefreshSeconds))) {
		return errors.New("secret_manager.refresh_seconds must be 10 to 86400")
	}
	if s.PathPrefix != "" && !plainPath(s.PathPrefix) {
		return errors.New("secret_manager.path_prefix must be slash-separated letters, digits, dot, dash or underscore")
	}
	for _, n := range s.Names {
		if !secretNameRE.MatchString(n) {
			return errors.New("secret_manager.names must contain valid environment variable names")
		}
	}
	if s.Field != "" && !secretNameRE.MatchString(s.Field) {
		return errors.New("secret_manager.field must be a plain field name")
	}
	for name, location := range s.Paths {
		if !secretNameRE.MatchString(name) {
			return fmt.Errorf("secret_manager.paths: %q is not a valid environment variable name", name)
		}
		path, field, hasField := strings.Cut(location, "#")
		if !s.validExplicitPath(path) {
			return fmt.Errorf("secret_manager.paths.%s: %q is not a valid secret path for %s", name, path, s.Kind)
		}
		if hasField && !secretNameRE.MatchString(field) {
			return fmt.Errorf("secret_manager.paths.%s: the field after # must be a plain field name, like field", name)
		}
		if hasField && s.Kind == "cyberark_conjur" {
			return fmt.Errorf("secret_manager.paths.%s: a Conjur variable holds one value, so it takes no #field", name)
		}
	}
	switch s.Kind {
	case "hashicorp_vault":
		if s.Mount != "" && !plainPath(s.Mount) || s.Namespace != "" && !plainPath(s.Namespace) || s.AppRoleMount != "" && !plainPath(s.AppRoleMount) {
			return errors.New("secret_manager mount, namespace and approle_mount must be plain path segments")
		}
		switch s.Auth {
		case "token":
			if s.TokenEnv == "" {
				return errors.New("secret_manager.token_env is required with auth token")
			}
		case "approle":
			if s.RoleIDEnv == "" || s.SecretIDEnv == "" {
				return errors.New("secret_manager.role_id_env and secret_id_env are required with auth approle")
			}
		default:
			return errors.New("secret_manager.auth must be token or approle")
		}
	case "cyberark_conjur":
		if s.Account == "" || s.Login == "" || s.APIKeyEnv == "" || strings.ContainsAny(s.Account, "/?#") {
			return errors.New("secret_manager.account, login and api_key_env are required for cyberark_conjur")
		}
	}
	return nil
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// LocalSecret reads a credential without the manager, for the manager's own
// login material (a manager cannot hold the key that opens it).
func LocalSecret(name string) string {
	if v := os.Getenv(name); v != "" || !secretFiles.Load() {
		return v
	}
	if path := os.Getenv(name + "_FILE"); path != "" {
		if v, err := readSecretFile(path); err == nil {
			return v
		}
	}
	return ""
}

// SecretSource reads one name from a secret store. The clients (Vault,
// Conjur and the cloud stores) are Enterprise code in ee/secretmanager and
// register themselves here; the manager below owns the cache, the refresh
// and the allow list. Fetch reports a failure with ErrSecretNotFound,
// ErrSecretDenied, ErrSecretUnavailable or ErrSecretCredential (wrapped or
// not) so the status can name its class.
type SecretSource interface {
	Fetch(ctx context.Context, name string) (string, error)
}

// SecretSourceFactory builds the source of one kind from a validated
// secret_manager block and the manager's HTTP client (ca_file, timeout, no
// redirects, no proxy).
type SecretSourceFactory func(cfg SecretManagerConfig, client *http.Client) (SecretSource, error)

var (
	secretSourcesMu sync.RWMutex
	secretSources   = map[string]SecretSourceFactory{}
)

// RegisterSecretSource makes a secret_manager kind available in this build.
// A later registration of the same kind replaces the earlier one.
func RegisterSecretSource(kind string, factory SecretSourceFactory) {
	secretSourcesMu.Lock()
	defer secretSourcesMu.Unlock()
	secretSources[kind] = factory
}

func secretSourceFactory(kind string) SecretSourceFactory {
	secretSourcesMu.RLock()
	defer secretSourcesMu.RUnlock()
	return secretSources[kind]
}

// ConfigureSecretManager installs (or, with on false, removes) the process
// secret manager, as Validate does at boot from features.secret_manager and
// the secret_manager block. An unchanged block keeps the running manager.
func ConfigureSecretManager(on bool, cfg SecretManagerConfig) error {
	return configureSecretManager(on, cfg)
}

type managedSecret struct {
	value     string
	ok        bool
	fetchedAt time.Time
	failedAt  time.Time
	errClass  string
}

type secretManager struct {
	cfg     SecretManagerConfig
	src     SecretSource
	ttl     time.Duration
	allowed map[string]bool
	mu      sync.Mutex
	entries map[string]*managedSecret
	busy    map[string]chan struct{}
}

var activeSecretManager atomic.Pointer[secretManager]

// configureSecretManager keeps the running manager (and its cache) when the
// configuration is unchanged, since Validate runs on every reload.
func configureSecretManager(on bool, cfg SecretManagerConfig) error {
	if !on {
		activeSecretManager.Store(nil)
		return nil
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	if cur := activeSecretManager.Load(); cur != nil && fmt.Sprint(cur.cfg) == fmt.Sprint(cfg) {
		return nil
	}
	// The store clients are Enterprise code; a build without them (Community)
	// refuses the block at startup instead of resolving every name to "".
	factory := secretSourceFactory(cfg.Kind)
	if factory == nil {
		return fmt.Errorf("secret_manager kind %s is not available in this build", cfg.Kind)
	}
	client, err := secretHTTPClient(cfg)
	if err != nil {
		return err
	}
	m := &secretManager{cfg: cfg, ttl: time.Duration(applicationInteger(secretRefreshPolicy, int64(cfg.RefreshSeconds))) * time.Second, entries: map[string]*managedSecret{}, busy: map[string]chan struct{}{}}
	if len(cfg.Names) > 0 {
		m.allowed = map[string]bool{}
		for _, n := range cfg.Names {
			m.allowed[n] = true
		}
		for n := range cfg.Paths {
			m.allowed[n] = true
		}
	}
	m.src, err = factory(cfg, client)
	if err != nil {
		return err
	}
	activeSecretManager.Store(m)
	return nil
}

func secretHTTPClient(cfg SecretManagerConfig) (*http.Client, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, errors.New("secret_manager.ca_file is unreadable")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("secret_manager.ca_file has no PEM certificate")
		}
		tlsCfg.RootCAs = pool
	}
	return &http.Client{
		Timeout:       secretFetchTimeout,
		Transport:     &http.Transport{Proxy: nil, TLSClientConfig: tlsCfg, MaxIdleConnsPerHost: 4, IdleConnTimeout: time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// get serves a cached value; a stale one is refreshed in the background and
// served meanwhile, a missing one is fetched once with a short timeout.
func (m *secretManager) get(name string) string {
	if !secretNameRE.MatchString(name) || m.allowed != nil && !m.allowed[name] {
		return ""
	}
	now := time.Now()
	m.mu.Lock()
	e := m.entries[name]
	if e != nil && e.ok && now.Sub(e.fetchedAt) < m.ttl {
		m.mu.Unlock()
		return e.value
	}
	if e != nil {
		// Only the first lookup of a name waits; after that a request path
		// never blocks on the manager. A failure is retried in the background,
		// a missing name only after the refresh interval.
		retry := secretRetryAfter
		if e.errClass == "not_found" {
			retry = m.ttl
		}
		if e.ok || now.Sub(e.failedAt) >= retry {
			m.refreshLocked(name)
		}
		value := ""
		if e.ok {
			value = e.value
		}
		m.mu.Unlock()
		return value
	}
	done := m.refreshLocked(name)
	m.mu.Unlock()
	<-done
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entries[name]; e != nil && e.ok {
		return e.value
	}
	return ""
}

// refreshLocked starts one fetch per name; callers hold m.mu.
func (m *secretManager) refreshLocked(name string) chan struct{} {
	if ch, ok := m.busy[name]; ok {
		return ch
	}
	ch := make(chan struct{})
	m.busy[name] = ch
	go func() {
		defer close(ch)
		ctx, cancel := context.WithTimeout(context.Background(), secretFetchTimeout)
		defer cancel()
		value, err := m.src.Fetch(ctx, name)
		m.mu.Lock()
		delete(m.busy, name)
		e := m.entries[name]
		if e == nil {
			e = &managedSecret{}
			m.entries[name] = e
		}
		previous := e.errClass
		if err != nil {
			// The last good value survives an outage; the failure is reported.
			e.failedAt, e.errClass = time.Now(), secretErrorClass(err)
		} else {
			e.value, e.ok, e.fetchedAt, e.errClass = value, true, time.Now(), ""
		}
		class, serving := e.errClass, e.ok
		m.mu.Unlock()
		// One line per change of state, never per retry, and never the value.
		switch {
		case class != "" && previous == "":
			slog.Warn("secret_refresh_failed", "name", name, "kind", m.cfg.Kind, "error_class", class, "serving_last_good_value", serving)
		case class == "" && previous != "":
			slog.Info("secret_refresh_recovered", "name", name, "kind", m.cfg.Kind)
		}
	}()
	return ch
}

// SecretManagerDiagnosis names the secrets the manager failed to read, with
// the failure class, for a startup error that would otherwise only say a
// credential is missing. Empty without a manager or failures.
func SecretManagerDiagnosis() string {
	st := SecretManagerState()
	var failing []string
	for _, e := range st.Entries {
		if e.Error != "" && e.Location != "" {
			failing = append(failing, e.Name+" at "+e.Location+" ("+e.Error+")")
		} else if e.Error != "" {
			failing = append(failing, e.Name+" ("+e.Error+")")
		}
	}
	if len(failing) == 0 {
		return ""
	}
	return "secret manager " + st.Kind + " at " + st.Address + " could not provide " + strings.Join(failing, ", ")
}

func secretErrorClass(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, ErrSecretNotFound):
		return "not_found"
	case errors.Is(err, ErrSecretCredential):
		// Before the network checks: the cause it wraps may be one.
		return "credential_unavailable"
	case errors.Is(err, ErrSecretDenied):
		return "denied"
	case errors.Is(err, ErrSecretUnavailable):
		return "unavailable"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.As(err, &netErr):
		return "unreachable"
	}
	return "invalid_response"
}

// The failure classes a SecretSource reports besides ErrSecretNotFound.
// ErrSecretCredential is a failure to obtain the gateway's own cloud
// credential (metadata endpoint, token exchange, CLI session): transient,
// and not a refusal by the store.
var (
	ErrSecretDenied      = errors.New("the secret manager refused the gateway's credential")
	ErrSecretUnavailable = errors.New("the secret manager is unavailable or sealed")
	ErrSecretCredential  = errors.New("the gateway's cloud credential is unavailable")
)

// SecretManagerEntry is one name the gateway asked for; values never leave.
type SecretManagerEntry struct {
	Name string `json:"name"`
	// Location is the path#field secret_manager.paths gives the name.
	Location  string     `json:"location,omitempty"`
	Resolved  bool       `json:"resolved"`
	FetchedAt *time.Time `json:"fetched_at,omitempty"`
	FailedAt  *time.Time `json:"failed_at,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type SecretManagerStatus struct {
	Enabled        bool   `json:"enabled"`
	Kind           string `json:"kind,omitempty"`
	Address        string `json:"address,omitempty"`
	PathPrefix     string `json:"path_prefix,omitempty"`
	RefreshSeconds int    `json:"refresh_seconds,omitempty"`
	// The selectors under their YAML names. Only the keys the
	// selected kind reads are set, and never an environment variable name,
	// a token or a value: those, like ca_file, stay boot trust.
	Names        []string          `json:"names,omitempty"`
	Paths        map[string]string `json:"paths,omitempty"`
	Mount        string            `json:"mount,omitempty"`
	Namespace    string            `json:"namespace,omitempty"`
	Field        string            `json:"field,omitempty"`
	Auth         string            `json:"auth,omitempty"`
	AppRoleMount string            `json:"approle_mount,omitempty"`
	Account      string            `json:"account,omitempty"`
	Login        string            `json:"login,omitempty"`
	Region       string            `json:"region,omitempty"`
	Profile      string            `json:"profile,omitempty"`
	Project      string            `json:"project,omitempty"`
	// Credential is the cloud credential mode keyword (auto, env, cli, ...).
	Credential string               `json:"credential,omitempty"`
	Entries    []SecretManagerEntry `json:"entries"`
}

func SecretManagerState() SecretManagerStatus {
	m := activeSecretManager.Load()
	if m == nil {
		return SecretManagerStatus{Entries: []SecretManagerEntry{}}
	}
	st := SecretManagerStatus{Enabled: true, Kind: m.cfg.Kind, Address: m.cfg.Address, PathPrefix: m.cfg.PathPrefix, RefreshSeconds: int(m.ttl / time.Second), Entries: []SecretManagerEntry{}}
	// names as written (not the allowed set, which paths also widens), so the
	// echo is the YAML value and not a derived one.
	st.Names = append([]string(nil), m.cfg.Names...)
	sort.Strings(st.Names)
	if len(m.cfg.Paths) > 0 {
		st.Paths = map[string]string{}
		for name, location := range m.cfg.Paths {
			st.Paths[name] = location
		}
	}
	switch m.cfg.Kind {
	case "hashicorp_vault":
		st.Mount, st.Namespace, st.Field, st.Auth, st.AppRoleMount = m.cfg.Mount, m.cfg.Namespace, m.cfg.Field, m.cfg.Auth, m.cfg.AppRoleMount
	case "cyberark_conjur":
		st.Account, st.Login = m.cfg.Account, m.cfg.Login
	case "aws_secrets_manager":
		st.Field, st.Region, st.Profile, st.Credential = m.cfg.Field, m.cfg.Region, m.cfg.Profile, m.cfg.Credential
	case "gcp_secret_manager":
		st.Field, st.Project, st.Credential = m.cfg.Field, m.cfg.Project, m.cfg.Credential
	case "azure_key_vault":
		st.Field, st.Credential = m.cfg.Field, m.cfg.Credential
	}
	m.mu.Lock()
	for name, e := range m.entries {
		row := SecretManagerEntry{Name: name, Resolved: e.ok, Error: e.errClass}
		if path, field, ok := m.cfg.ExplicitPath(name); ok {
			// The field actually read, which the store's default fills in.
			if field == "" && m.cfg.Kind == "hashicorp_vault" {
				field = "key"
			}
			row.Location = path
			if field != "" {
				row.Location += "#" + field
			}
		}
		if !e.fetchedAt.IsZero() {
			t := e.fetchedAt
			row.FetchedAt = &t
		}
		if !e.failedAt.IsZero() && e.errClass != "" {
			t := e.failedAt
			row.FailedAt = &t
		}
		st.Entries = append(st.Entries, row)
	}
	m.mu.Unlock()
	sort.Slice(st.Entries, func(i, j int) bool { return st.Entries[i].Name < st.Entries[j].Name })
	return st
}

// RefreshSecretManager refetches every known name now and waits, so an
// operator who rotated a secret need not wait for refresh_seconds.
func RefreshSecretManager() SecretManagerStatus {
	if m := activeSecretManager.Load(); m != nil {
		m.mu.Lock()
		var waits []chan struct{}
		for name := range m.entries {
			waits = append(waits, m.refreshLocked(name))
		}
		m.mu.Unlock()
		for _, ch := range waits {
			<-ch
		}
	}
	return SecretManagerState()
}
