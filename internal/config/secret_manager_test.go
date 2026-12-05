package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The store clients are Enterprise code (ee/secretmanager, tested there
// against stand-ins of each store). These tests are of the manager: the
// cache, the refresh, the allow list, the status and the failure classes,
// with a source that answers from a map.
type fakeSecretSource struct {
	mu      sync.Mutex
	values  map[string]string
	err     error
	fetches atomic.Int32
}

func (f *fakeSecretSource) Fetch(_ context.Context, name string) (string, error) {
	f.fetches.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	if v := f.values[name]; v != "" {
		return v, nil
	}
	return "", ErrSecretNotFound
}

func (f *fakeSecretSource) set(name, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.values[name] = value
}

func (f *fakeSecretSource) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// fakeSecretSources registers one fake source for every kind for the length
// of the test; a kind has no source in this package otherwise.
func fakeSecretSources(t *testing.T) *fakeSecretSource {
	t.Helper()
	src := &fakeSecretSource{values: map[string]string{}}
	kinds := []string{"hashicorp_vault", "cyberark_conjur", "aws_secrets_manager", "gcp_secret_manager", "azure_key_vault"}
	previous := map[string]SecretSourceFactory{}
	for _, kind := range kinds {
		previous[kind] = secretSourceFactory(kind)
		RegisterSecretSource(kind, func(SecretManagerConfig, *http.Client) (SecretSource, error) { return src, nil })
	}
	t.Cleanup(func() {
		secretSourcesMu.Lock()
		defer secretSourcesMu.Unlock()
		for _, kind := range kinds {
			if previous[kind] == nil {
				delete(secretSources, kind)
			} else {
				secretSources[kind] = previous[kind]
			}
		}
	})
	return src
}

func useSecretManager(t *testing.T, cfg SecretManagerConfig) {
	t.Helper()
	activeSecretManager.Store(nil)
	if err := configureSecretManager(true, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { activeSecretManager.Store(nil) })
}

// waitFor polls the background refresh without sleeping a fixed time.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not reached")
}

var testVault = SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "T", RefreshSeconds: 10}

// A kind without a registered source (the Community build) is refused at
// startup, by name, and installs no manager.
func TestSecretManagerKindNotAvailableInThisBuild(t *testing.T) {
	activeSecretManager.Store(nil)
	t.Cleanup(func() { activeSecretManager.Store(nil) })
	err := configureSecretManager(true, testVault)
	if err == nil || err.Error() != "secret_manager kind hashicorp_vault is not available in this build" || activeSecretManager.Load() != nil {
		t.Fatalf("unregistered kind: %v", err)
	}
	// An invalid block still reports its own cause first, and the flag off
	// asks for no source.
	if err := configureSecretManager(true, SecretManagerConfig{Kind: "aws"}); err == nil || strings.Contains(err.Error(), "not available") {
		t.Fatalf("invalid kind: %v", err)
	}
	if err := configureSecretManager(false, testVault); err != nil {
		t.Fatal(err)
	}
	// A factory that fails stops the startup with its own error.
	RegisterSecretSource("hashicorp_vault", func(SecretManagerConfig, *http.Client) (SecretSource, error) {
		return nil, errors.New("source refused the block")
	})
	t.Cleanup(func() { secretSourcesMu.Lock(); delete(secretSources, "hashicorp_vault"); secretSourcesMu.Unlock() })
	if err := configureSecretManager(true, testVault); err == nil || err.Error() != "source refused the block" || activeSecretManager.Load() != nil {
		t.Fatalf("failing factory: %v", err)
	}
	fakeSecretSources(t)
	if err := configureSecretManager(true, testVault); err != nil || !SecretManagerState().Enabled {
		t.Fatalf("registered kind: %v", err)
	}
}

func TestSecretManagerCachesServesStaleAndReportsMissing(t *testing.T) {
	src := fakeSecretSources(t)
	src.set("OPENAI_API_KEY", "sk-from-store-1")
	t.Setenv("OPENAI_API_KEY", "")
	useSecretManager(t, testVault)
	if got := Secret("OPENAI_API_KEY"); got != "sk-from-store-1" {
		t.Fatalf("first read %q", got)
	}
	if Secret("OPENAI_API_KEY") != "sk-from-store-1" || src.fetches.Load() != 1 {
		t.Fatal("cached value refetched", src.fetches.Load())
	}
	// The environment still wins over the manager.
	t.Setenv("OPENAI_API_KEY", "sk-env")
	if Secret("OPENAI_API_KEY") != "sk-env" {
		t.Fatal("env must win")
	}
	t.Setenv("OPENAI_API_KEY", "")
	// A stale value is served while the refresh runs, then replaced.
	m := activeSecretManager.Load()
	m.mu.Lock()
	m.entries["OPENAI_API_KEY"].fetchedAt = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	src.set("OPENAI_API_KEY", "sk-from-store-2")
	if got := Secret("OPENAI_API_KEY"); got != "sk-from-store-1" {
		t.Fatalf("stale read %q", got)
	}
	waitFor(t, func() bool { return Secret("OPENAI_API_KEY") == "sk-from-store-2" })
	// A refresh on demand refetches every known name once.
	before := src.fetches.Load()
	st := RefreshSecretManager()
	if src.fetches.Load() != before+1 || len(st.Entries) != 1 || !st.Entries[0].Resolved || Secret("OPENAI_API_KEY") != "sk-from-store-2" {
		t.Fatalf("refresh fetches=%d %+v", src.fetches.Load()-before, st)
	}
	// A name outside the store resolves to "" and is reported, never retried
	// on the request path.
	if Secret("MISSING_KEY") != "" {
		t.Fatal("missing name resolved")
	}
	before = src.fetches.Load()
	for range 5 {
		Secret("MISSING_KEY")
	}
	st = SecretManagerState()
	if src.fetches.Load() != before || st.Entries[0].Name != "MISSING_KEY" || st.Entries[0].Error != "not_found" || st.Entries[0].Resolved {
		t.Fatalf("missing name %+v fetches %d->%d", st.Entries, before, src.fetches.Load())
	}
	if strings.Contains(mustJSON(st), "sk-from-store") {
		t.Fatal("status leaked a value")
	}
}

// The last good value survives every failure of the source, and the status
// names the class of each.
func TestSecretManagerOutageKeepsLastValue(t *testing.T) {
	src := fakeSecretSources(t)
	src.set("ANTHROPIC_KEY_T", "sk-static")
	t.Setenv("ANTHROPIC_KEY_T", "")
	useSecretManager(t, testVault)
	if Secret("ANTHROPIC_KEY_T") != "sk-static" {
		t.Fatal("first read")
	}
	for _, c := range []struct {
		err   error
		class string
	}{
		{ErrSecretUnavailable, "unavailable"},
		{fmt.Errorf("login: %w", ErrSecretDenied), "denied"},
		{fmt.Errorf("%w: %w", ErrSecretCredential, context.DeadlineExceeded), "credential_unavailable"},
		{ErrSecretNotFound, "not_found"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("answer with wrong-token is not a secret"), "invalid_response"},
	} {
		src.fail(c.err)
		st := RefreshSecretManager()
		if Secret("ANTHROPIC_KEY_T") != "sk-static" || st.Entries[0].Error != c.class || !st.Entries[0].Resolved || st.Entries[0].FailedAt == nil {
			t.Fatalf("%s: outage dropped the value %+v", c.class, st.Entries)
		}
		// The status carries the class, never the source's own message.
		if strings.Contains(mustJSON(st), "wrong-token") || strings.Contains(mustJSON(st), "sk-static") {
			t.Fatalf("%s: status leaked %s", c.class, mustJSON(st))
		}
	}
	src.fail(nil)
	if st := RefreshSecretManager(); st.Entries[0].Error != "" || st.Entries[0].FailedAt != nil {
		t.Fatalf("recovery %+v", st.Entries)
	}
}

func TestSecretManagerAllowListAndUnchangedConfigKeepsCache(t *testing.T) {
	src := fakeSecretSources(t)
	src.set("GEMINI_API_KEY", "gemini-from-store")
	src.set("NOT_ALLOWED", "must-not-be-read")
	t.Setenv("GEMINI_API_KEY", "")
	useSecretManager(t, SecretManagerConfig{Kind: "cyberark_conjur", Address: "https://conjur.example", Account: "myorg", Login: "host/m7gtw", APIKeyEnv: "CONJUR_KEY_T", PathPrefix: "m7gtw/prod", Names: []string{"GEMINI_API_KEY", "OTHER"}})
	if got := Secret("GEMINI_API_KEY"); got != "gemini-from-store" {
		t.Fatalf("read %q", got)
	}
	if Secret("NOT_ALLOWED") != "" {
		t.Fatal("name outside the allowlist reached the manager")
	}
	if st := SecretManagerState(); len(st.Entries) != 1 || src.fetches.Load() != 1 {
		t.Fatalf("allowlist %+v", st.Entries)
	}
	if st := SecretManagerState(); st.Account != "myorg" || st.Login != "host/m7gtw" || st.Auth != "" || st.PathPrefix != "m7gtw/prod" {
		t.Fatalf("selectors %+v", st)
	}
	// Validate runs on every reload; an unchanged block keeps the cache.
	cfg := activeSecretManager.Load().cfg
	if err := configureSecretManager(true, cfg); err != nil || len(SecretManagerState().Entries) != 1 {
		t.Fatal("unchanged configuration dropped the cache")
	}
	cfg.RefreshSeconds = 60
	if err := configureSecretManager(true, cfg); err != nil || len(SecretManagerState().Entries) != 0 {
		t.Fatal("changed configuration kept the old manager")
	}
}

func TestSecretManagerConfigValidation(t *testing.T) {
	ok := SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.example:8200", Auth: "token", TokenEnv: "T"}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*SecretManagerConfig){
		func(c *SecretManagerConfig) { c.Kind = "aws" },
		func(c *SecretManagerConfig) { c.Address = "http://vault.example:8200" },
		func(c *SecretManagerConfig) { c.Address = "http://10.0.0.1:8200"; c.AllowInsecureHTTP = true },
		func(c *SecretManagerConfig) { c.Address = "https://user:pw@vault.example" },
		func(c *SecretManagerConfig) { c.Address = "https://vault.example/v1" },
		func(c *SecretManagerConfig) { c.PathPrefix = "../etc" },
		func(c *SecretManagerConfig) { c.Mount = "a b" },
		func(c *SecretManagerConfig) { c.Auth = "approle" },
		func(c *SecretManagerConfig) { c.TokenEnv = "" },
		func(c *SecretManagerConfig) { c.RefreshSeconds = 5 },
		func(c *SecretManagerConfig) { c.Names = []string{"bad-name"} },
		func(c *SecretManagerConfig) { c.Kind = "cyberark_conjur" },
	}
	for i, mutate := range bad {
		c := ok
		mutate(&c)
		if c.validate() == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
	local := ok
	local.Address, local.AllowInsecureHTTP = "http://127.0.0.1:8200", true
	if local.validate() != nil {
		t.Fatal("loopback http for a dev container")
	}
	// Path segments are validated, so a name cannot walk the store.
	src := fakeSecretSources(t)
	useSecretManager(t, ok)
	if Secret("../x") != "" || Secret("A/B") != "" {
		t.Fatal("unsafe name")
	}
	if len(SecretManagerState().Entries) != 0 || src.fetches.Load() != 0 {
		t.Fatal("unsafe name reached the manager")
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestApplicationSecretManagerPrivateNamesAndRefreshBounds(t *testing.T) {
	c := SecretManagerConfig{Kind: "hashicorp_vault", Address: "https://vault.invalid", Auth: "token", TokenEnv: "VAULT_TOKEN", Names: []string{"PRIVATE_CANARY-invalid"}}
	if e := c.validate(); e == nil || strings.Contains(e.Error(), "PRIVATE_CANARY") {
		t.Fatal("private invalid reference disclosed")
	}
	c.Names = []string{"VALID_NAME"}
	for _, n := range []int{0, 10, 86400} {
		c.RefreshSeconds = n
		if c.validate() != nil {
			t.Fatal("valid refresh")
		}
	}
	for _, n := range []int{-1, 9, 86401} {
		c.RefreshSeconds = n
		if c.validate() == nil {
			t.Fatal("invalid refresh")
		}
	}
}

// An outage is logged once when it starts and once when it ends, with
// the name and class only; the startup diagnosis names the manager and cause.
func TestSecretManagerOutageIsLoggedOnceAndDiagnosed(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	src := fakeSecretSources(t)
	src.set("DIAG_KEY", "sk-never-logged")
	t.Setenv("DIAG_KEY", "")
	useSecretManager(t, testVault)
	if Secret("DIAG_KEY") != "sk-never-logged" || SecretManagerDiagnosis() != "" {
		t.Fatal("healthy manager")
	}
	src.fail(fmt.Errorf("%w: static-token refused", ErrSecretUnavailable))
	RefreshSecretManager()
	RefreshSecretManager() // a second failure in a row logs nothing new
	if got := SecretManagerDiagnosis(); !strings.Contains(got, "hashicorp_vault") || !strings.Contains(got, "DIAG_KEY (unavailable)") {
		t.Fatal(got)
	}
	src.fail(nil)
	RefreshSecretManager()
	logs := buf.String()
	if strings.Count(logs, `"msg":"secret_refresh_failed"`) != 1 || strings.Count(logs, `"msg":"secret_refresh_recovered"`) != 1 {
		t.Fatal(logs)
	}
	if !strings.Contains(logs, `"error_class":"unavailable"`) || !strings.Contains(logs, `"serving_last_good_value":true`) || strings.Contains(logs, "sk-never-logged") || strings.Contains(logs, "static-token") {
		t.Fatal(logs)
	}
}
