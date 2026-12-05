package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

const (
	cacheURLLabel = "cache-backend:url"
	cacheKeyLabel = "cache-backend:key"
)

// decodeCacheBackend turns the persisted override into an effective
// connection. Ciphertexts are bound to their purpose label so a URL can never
// be decrypted as a content key or a provider credential.
func (s *Server) decodeCacheBackend(r *store.CacheBackendRecord) (config.CacheBackendConfig, error) {
	var m config.ManagedCacheBackend
	if err := json.Unmarshal(r.Body, &m); err != nil {
		return config.CacheBackendConfig{}, errors.New("persisted cache backend override is malformed")
	}
	if m.Backend == "" || m.Backend == "memory" {
		return m.Config(nil), nil
	}
	secrets := &config.ManagedCacheSecrets{}
	if len(r.KeyCiphertext) > 0 {
		encoded, err := decryptProviderSecret(s.base, cacheKeyLabel, r.KeyCiphertext)
		if err != nil {
			return config.CacheBackendConfig{}, errors.New("cache backend content key unavailable")
		}
		if secrets.ContentKey, err = base64.StdEncoding.DecodeString(encoded); err != nil {
			return config.CacheBackendConfig{}, errors.New("cache backend content key unavailable")
		}
	}
	if len(r.URLCiphertext) > 0 {
		value, err := decryptProviderSecret(s.base, cacheURLLabel, r.URLCiphertext)
		if err != nil {
			return config.CacheBackendConfig{}, errors.New("cache backend credential unavailable")
		}
		secrets.RedisURL = value
	}
	return m.Config(secrets), nil
}

type cacheBackendView struct {
	Backend           string   `json:"backend"`
	Namespace         string   `json:"namespace,omitempty"`
	Addresses         []string `json:"addresses,omitempty"`
	Timeout           string   `json:"timeout"`
	MaxEntries        int      `json:"max_entries"`
	MaxBytes          int      `json:"max_bytes"`
	MaxResponseBytes  int      `json:"max_response_bytes"`
	MaxConcurrency    int      `json:"max_concurrency"`
	AllowInsecure     bool     `json:"allow_insecure"`
	TLSEnabled        bool     `json:"tls_enabled"`
	TLSServerName     string   `json:"tls_server_name,omitempty"`
	TLSCAConfigured   bool     `json:"tls_ca_configured"`
	TLSCAPEM          string   `json:"tls_ca_pem,omitempty"`
	ClientCertificate bool     `json:"client_certificate_configured"`
	Endpoint          string   `json:"endpoint,omitempty"`
	URLConfigured     bool     `json:"url_configured"`
}

// redactedRedisEndpoint keeps scheme, host and port; never userinfo or path.
func redactedRedisEndpoint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func viewCacheBackend(b config.CacheBackendConfig) cacheBackendView {
	v := cacheBackendView{Backend: b.Kind(), Namespace: b.Namespace, Addresses: append([]string(nil), b.Addresses...), Timeout: b.Duration().String(), MaxEntries: b.EntryLimit(), MaxBytes: b.ByteLimit(), MaxResponseBytes: b.BodyLimit(), MaxConcurrency: b.ConcurrencyLimit(), AllowInsecure: b.AllowInsecure, TLSEnabled: b.TLS.Enabled, TLSServerName: b.TLS.ServerName, TLSCAConfigured: b.TLS.CAFile != "" || len(b.TLS.CAPEM) > 0, ClientCertificate: b.TLS.CertFile != ""}
	if b.Source == "console" {
		v.TLSCAPEM = string(b.TLS.CAPEM)
	}
	if b.Kind() == "redis" {
		url := b.RedisURL()
		v.URLConfigured = url != ""
		v.Endpoint = redactedRedisEndpoint(url)
	}
	return v
}

func (s *Server) cacheBackendEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["cache_backend_management"] {
		problem(w, 404, "feature_disabled", "Cache backend management is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (s *Server) writeCacheBackend(w http.ResponseWriter, c *config.Config, version int64) {
	source := c.CacheBackend.Source
	if source == "" {
		source = "yaml"
	}
	w.Header().Set("Cache-Control", "private, no-store")
	body := map[string]any{
		"version":   version,
		"source":    source,
		"effective": viewCacheBackend(c.CacheBackend),
		"base":      viewCacheBackend(s.base.CacheBackend),
		"process":   s.cacheApplySnapshot(),
		"note":      "Connection checks run on the replica that receives the change; every replica applies it on its next control sync and keeps the previous connection if its own check fails.",
	}
	if c.Features["boot_settings_view"] {
		body["settings"] = s.cacheSettingsSnapshot(c)
	}
	corekit.WriteJSON(w, 200, body)
}

func (s *Server) getCacheBackend(w http.ResponseWriter, r *http.Request) {
	if !s.cacheBackendEnabled(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	s.writeCacheBackend(w, c, version)
}

type cacheBackendBody struct {
	Version          *int64   `json:"version"`
	Backend          string   `json:"backend"`
	Namespace        string   `json:"namespace"`
	Addresses        []string `json:"addresses"`
	Timeout          string   `json:"timeout"`
	MaxEntries       int      `json:"max_entries"`
	MaxBytes         int      `json:"max_bytes"`
	MaxResponseBytes int      `json:"max_response_bytes"`
	MaxConcurrency   int      `json:"max_concurrency"`
	AllowInsecure    bool     `json:"allow_insecure"`
	TLSEnabled       bool     `json:"tls_enabled"`
	TLSServerName    string   `json:"tls_server_name"`
	TLSCAPEM         string   `json:"tls_ca_pem"`
	URL              string   `json:"url"`
	RotateContentKey bool     `json:"rotate_content_key"`
}

var cacheBackendFields = map[string]map[string]bool{"version": nil, "backend": nil, "namespace": nil, "addresses": nil, "timeout": nil, "max_entries": nil, "max_bytes": nil, "max_response_bytes": nil, "max_concurrency": nil, "allow_insecure": nil, "tls_enabled": nil, "tls_server_name": nil, "tls_ca_pem": nil, "url": nil, "rotate_content_key": nil}

// retiredCacheBackendFields are request fields renamed by function before
// 1.0. They are not aliases: a body with one is refused naming the new
// field, instead of the generic canonical-names refusal.
var retiredCacheBackendFields = []struct{ old, new string }{{"redis_url", "url"}}

// refuseRetiredCacheBackendFields reads the body once to look for a retired
// field and puts it back for decodeCanonical, which applies its own limits.
func refuseRetiredCacheBackendFields(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		for _, f := range retiredCacheBackendFields {
			if _, ok := fields[f.old]; ok {
				problem(w, 400, "invalid_request", "Field "+f.old+" was renamed to "+f.new)
				return false
			}
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

func (s *Server) cacheBackendProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
	case errors.Is(err, store.ErrCacheBackendNotFound):
		problem(w, 404, "override_not_found", "The cache backend already follows the YAML base")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Cache backend could not be saved", err)
	}
}

func (s *Server) putCacheBackend(w http.ResponseWriter, r *http.Request) {
	if !s.cacheBackendEnabled(w, r, true) {
		return
	}
	var body cacheBackendBody
	if !refuseRetiredCacheBackendFields(w, r) || !decodeCanonical(w, r, &body, cacheBackendFields) {
		return
	}
	if body.Version == nil || *body.Version < 0 || (body.Backend != "memory" && body.Backend != "redis" && body.Backend != "memcached") {
		problem(w, 400, "invalid_cache_backend", "Send version and backend memory, redis or memcached")
		return
	}
	if err := config.ValidateManagedCA(strings.TrimSpace(body.TLSCAPEM)); err != nil {
		problem(w, 400, "invalid_cache_backend", err.Error())
		return
	}
	if body.Backend != "redis" && body.URL != "" {
		problem(w, 400, "invalid_cache_backend", "url is accepted only for the redis backend")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	current, err := s.store.CacheBackendCurrent(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Cache backend unavailable", err)
		return
	}
	managed := config.ManagedCacheBackend{Backend: body.Backend, Namespace: body.Namespace, Addresses: body.Addresses, Timeout: body.Timeout, MaxEntries: body.MaxEntries, MaxBytes: body.MaxBytes, MaxResponseBytes: body.MaxResponseBytes, MaxConcurrency: body.MaxConcurrency, AllowInsecure: body.AllowInsecure, TLSEnabled: body.TLSEnabled, TLSServerName: body.TLSServerName, TLSCAPEM: strings.TrimSpace(body.TLSCAPEM)}
	record := &store.CacheBackendRecord{}
	var secrets *config.ManagedCacheSecrets
	if body.Backend != "memory" {
		secrets = &config.ManagedCacheSecrets{}
		var previous config.CacheBackendConfig
		if current != nil {
			if previous, err = s.decodeCacheBackend(current); err != nil {
				s.fail(w, r, 503, "credential_unavailable", "Stored cache credentials cannot be decrypted; send them again", err)
				return
			}
		}
		// Retyping is optional: an empty URL keeps the stored credential, and
		// the content key survives edits unless rotation is requested.
		secrets.RedisURL = body.URL
		if body.Backend == "redis" && secrets.RedisURL == "" && previous.Managed != nil && previous.Kind() == "redis" {
			secrets.RedisURL = previous.Managed.RedisURL
		}
		if previous.Managed != nil && len(previous.Managed.ContentKey) == 32 && !body.RotateContentKey {
			secrets.ContentKey = previous.Managed.ContentKey
		} else {
			secrets.ContentKey = make([]byte, 32)
			if _, err = rand.Read(secrets.ContentKey); err != nil {
				s.fail(w, r, 500, "internal_error", "Cannot generate cache key", err)
				return
			}
		}
	}
	candidate, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot prepare candidate", err)
		return
	}
	candidate.CacheBackend = managed.Config(secrets)
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_cache_backend", err.Error())
		return
	}
	// Prove the connection before persisting: a broken credential or
	// unreachable host is rejected here instead of reaching every replica.
	if candidate.CacheBackend.Kind() != "memory" {
		tested, err := s.buildCacheManager(ctx, candidate)
		if err != nil {
			problem(w, 422, "cache_backend_unreachable", "The cache service did not pass the connectivity, read, write and CAS check; nothing was saved")
			return
		}
		_ = tested.remote.Close()
	}
	if record.Body, err = json.Marshal(managed); err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot encode cache backend", err)
		return
	}
	if secrets != nil {
		if record.KeyCiphertext, err = encryptProviderSecret(s.base, cacheKeyLabel, base64.StdEncoding.EncodeToString(secrets.ContentKey)); err != nil {
			s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
			return
		}
		if secrets.RedisURL != "" {
			if record.URLCiphertext, err = encryptProviderSecret(s.base, cacheURLLabel, secrets.RedisURL); err != nil {
				s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
				return
			}
		}
	}
	if _, err = s.store.SetCacheBackend(ctx, record, *body.Version, requestIDOf(r)); err != nil {
		s.cacheBackendProblem(w, r, err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.log.ErrorContext(r.Context(), "cache_backend_refresh_failed", "error", err)
	}
	s.getCacheBackendAfterWrite(w)
}

func (s *Server) deleteCacheBackend(w http.ResponseWriter, r *http.Request) {
	if !s.cacheBackendEnabled(w, r, true) {
		return
	}
	var body struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &body, map[string]map[string]bool{"version": nil}) {
		return
	}
	if body.Version == nil || *body.Version < 0 {
		problem(w, 400, "invalid_cache_backend", "Send the current version")
		return
	}
	candidate, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot prepare candidate", err)
		return
	}
	candidate.CacheBackend = s.base.CacheBackend.Clone()
	if err = candidate.Validate(); err != nil {
		problem(w, 400, "invalid_cache_backend", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if _, err = s.store.SetCacheBackend(ctx, nil, *body.Version, requestIDOf(r)); err != nil {
		s.cacheBackendProblem(w, r, err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.log.ErrorContext(r.Context(), "cache_backend_refresh_failed", "error", err)
	}
	s.getCacheBackendAfterWrite(w)
}

func (s *Server) getCacheBackendAfterWrite(w http.ResponseWriter) {
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	s.writeCacheBackend(w, c, version)
}
