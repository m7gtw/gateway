package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// CacheBackendConfig is immutable deployment trust, omitted from administrative JSON.
// Only environment references can contain credentials; remote values are encrypted.
type CacheBackendConfig struct {
	origins          cacheOrigins
	Backend          string         `yaml:"backend"`
	Namespace        string         `yaml:"namespace"`
	KeyEnv           string         `yaml:"key_env"`
	URLEnv           string         `yaml:"url_env"`
	Addresses        []string       `yaml:"addresses"`
	Timeout          string         `yaml:"timeout"`
	MaxEntries       int            `yaml:"max_entries"`
	MaxBytes         int            `yaml:"max_bytes"`
	MaxResponseBytes int            `yaml:"max_response_bytes"`
	MaxConcurrency   int            `yaml:"max_concurrency"`
	AllowInsecure    bool           `yaml:"allow_insecure"`
	TLS              CacheTLSConfig `yaml:"tls"`
	// Managed holds console-managed connection material decrypted by the
	// control plane. It is never read from YAML nor serialized; when present it
	// replaces the environment references above.
	Managed *ManagedCacheSecrets `yaml:"-" json:"-"`
	Source  string               `yaml:"-" json:"-"`
}

type ManagedCacheSecrets struct {
	RedisURL   string
	ContentKey []byte
}

// ContentKey returns the 32-byte cache content key from the managed secret or
// the declared environment reference.
func (b CacheBackendConfig) ContentKey() []byte {
	if b.Managed != nil {
		return b.Managed.ContentKey
	}
	key, err := base64.StdEncoding.DecodeString(Secret(b.KeyEnv))
	if err != nil {
		return nil
	}
	return key
}

func (b CacheBackendConfig) RedisURL() string {
	if b.Managed != nil {
		return b.Managed.RedisURL
	}
	return Secret(b.URLEnv)
}

// Clone copies slices and managed secrets so snapshots never alias each other.
func (b CacheBackendConfig) Clone() CacheBackendConfig {
	out := b
	out.Addresses = append([]string(nil), b.Addresses...)
	out.TLS.CAPEM = append([]byte(nil), b.TLS.CAPEM...)
	if b.Managed != nil {
		m := *b.Managed
		m.ContentKey = append([]byte(nil), b.Managed.ContentKey...)
		out.Managed = &m
	}
	return out
}

type CacheTLSConfig struct {
	Enabled    bool   `yaml:"enabled"`
	CAFile     string `yaml:"ca_file"`
	ServerName string `yaml:"server_name"`
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
	// CAPEM is a console-managed public CA bundle; YAML uses ca_file.
	CAPEM []byte `yaml:"-" json:"-"`
}

func (b CacheBackendConfig) Kind() string {
	return cacheEnum(cacheBackendPolicy, b.Backend)
}
func (b CacheBackendConfig) Duration() time.Duration {
	return cacheDuration(cacheTimeoutPolicy, b.Timeout)
}
func (b CacheBackendConfig) EntryLimit() int { return cacheInteger(cacheEntriesPolicy, b.MaxEntries) }
func (b CacheBackendConfig) ByteLimit() int  { return cacheInteger(cacheBytesPolicy, b.MaxBytes) }
func (b CacheBackendConfig) BodyLimit() int {
	return cacheInteger(cacheResponsePolicy, b.MaxResponseBytes)
}
func (b CacheBackendConfig) ConcurrencyLimit() int {
	return cacheInteger(cacheConcurrencyPolicy, b.MaxConcurrency)
}

func (b CacheBackendConfig) SlotLimit() int {
	slots := b.ByteLimit() / (b.BodyLimit() + cacheSlotOverhead)
	if b.EntryLimit() < slots {
		slots = b.EntryLimit()
	}
	return slots
}

var cacheNamespacePattern = lazyregexp.New(fmt.Sprintf(`^[a-zA-Z][a-zA-Z0-9_-]{0,%d}$`, cacheNamespaceMaxLength-1))
var cacheEnvPattern = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (c *Config) ValidateCacheBackend() error {
	b := c.CacheBackend
	if c.Features["distributed_exact_cache"] && !c.Features["exact_cache"] {
		return errors.New("distributed_exact_cache requires exact_cache")
	}
	if c.Features["distributed_semantic_cache"] && !c.Features["semantic_cache"] {
		return errors.New("distributed_semantic_cache requires semantic_cache")
	}
	if c.Features["exact_chat_cache"] && !c.Features["semantic_cache"] {
		return errors.New("exact_chat_cache requires semantic_cache")
	}
	if c.Features["cache_only_requests"] && !c.Features["semantic_cache"] {
		return errors.New("cache_only_requests requires semantic_cache")
	}
	if c.Features["cache_groups"] && !c.Features["semantic_cache"] {
		return errors.New("cache_groups requires semantic_cache")
	}
	if c.Features["cache_hit_savings"] && !c.Features["semantic_cache"] {
		return errors.New("cache_hit_savings requires semantic_cache")
	}
	if c.Features["chat_cache_cross_tenant"] && !c.Features["exact_chat_cache"] {
		return errors.New("chat_cache_cross_tenant requires exact_chat_cache")
	}
	// The shared chat cache needs server-side compare-and-swap scripts and
	// bounded range reads of values up to 1 MiB; only the Redis adapter
	// provides them.
	if c.Features["distributed_semantic_cache"] && b.Kind() != "redis" {
		return errors.New("distributed_semantic_cache requires a Redis cache backend")
	}
	if !validCacheEnum(cacheBackendPolicy, b.Kind()) {
		return errors.New("cache_backend.backend must be memory, redis or memcached")
	}
	if !validCacheDuration(cacheTimeoutPolicy, b.Duration()) {
		return errors.New("cache_backend.timeout must be 10ms..2s")
	}
	if !validCacheInteger(cacheEntriesPolicy, b.EntryLimit()) || !validCacheInteger(cacheBytesPolicy, b.ByteLimit()) || !validCacheInteger(cacheResponsePolicy, b.BodyLimit()) || !validCacheInteger(cacheConcurrencyPolicy, b.ConcurrencyLimit()) {
		return errors.New("cache_backend limits exceed the supported bounded profile")
	}
	if b.Kind() == "memory" {
		if b.Namespace != "" || b.KeyEnv != "" || b.URLEnv != "" || len(b.Addresses) > 0 || b.TLS.Enabled || b.TLS.CAFile != "" || len(b.TLS.CAPEM) > 0 || b.TLS.ServerName != "" || b.TLS.CertFile != "" || b.TLS.KeyFile != "" || b.AllowInsecure || b.Managed != nil {
			return errors.New("memory cache does not accept remote connection settings")
		}
		if c.Features["distributed_exact_cache"] {
			return errors.New("distributed_exact_cache requires a remote backend")
		}
		return nil
	}
	if b.SlotLimit() < 1 {
		return errors.New("remote cache byte budget cannot hold one bounded slot")
	}
	managed := b.Managed != nil
	if !cacheNamespacePattern.MatchString(b.Namespace) || (!managed && !cacheEnvPattern.MatchString(b.KeyEnv)) {
		return errors.New("remote cache requires a bounded namespace and key_env")
	}
	// A managed connection carries its own encrypted material; mixing it with
	// environment or file references would make the effective source ambiguous.
	if managed && (b.KeyEnv != "" || b.URLEnv != "" || b.TLS.CAFile != "" || b.TLS.CertFile != "" || b.TLS.KeyFile != "") {
		return errors.New("managed cache connection cannot reference environment variables or files")
	}
	if !managed && len(b.TLS.CAPEM) > 0 {
		return errors.New("declarative cache TLS uses ca_file")
	}
	if len(b.TLS.CAPEM) > cacheManagedCABytes {
		return errors.New("cache CA bundle exceeds 64 KiB")
	}
	if len(b.ContentKey()) != cacheContentKeyBytes {
		return errors.New("remote cache key_env must resolve to a base64 encoded 32-byte key")
	}
	if (b.TLS.CertFile == "") != (b.TLS.KeyFile == "") {
		return errors.New("cache TLS client certificate and key must be paired")
	}
	if b.Kind() == "redis" {
		if (!managed && !cacheEnvPattern.MatchString(b.URLEnv)) || len(b.Addresses) > 0 {
			return errors.New("redis cache requires url_env and no addresses")
		}
		u, err := url.Parse(b.RedisURL())
		if err != nil || u == nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" || u.Fragment != "" || u.RawQuery != "" {
			return errors.New("cache Redis URL must be redis:// or rediss:// with no query or fragment")
		}
		if _, _, err = net.SplitHostPort(u.Host); err != nil {
			return errors.New("cache Redis URL requires explicit host and port")
		}
		if u.Scheme != "rediss" && !b.TLS.Enabled && (b.TLS.CAFile != "" || len(b.TLS.CAPEM) > 0 || b.TLS.ServerName != "" || b.TLS.CertFile != "") {
			return errors.New("Redis TLS options require rediss or tls.enabled")
		}
		if u.Scheme != "rediss" && !b.TLS.Enabled && !b.AllowInsecure {
			return errors.New("remote cache requires TLS or explicit allow_insecure")
		}
	} else {
		if b.URLEnv != "" || len(b.Addresses) < 1 || len(b.Addresses) > cacheAddressLimit {
			return errors.New("memcached cache requires 1..8 addresses and no url_env")
		}
		for _, address := range b.Addresses {
			host, port, err := net.SplitHostPort(address)
			if err != nil || host == "" || port == "" {
				return errors.New("invalid Memcached host:port")
			}
		}
		if !b.TLS.Enabled && !b.AllowInsecure {
			return errors.New("remote cache requires TLS or explicit allow_insecure")
		}
	}
	if !b.TLS.Enabled && b.Kind() == "memcached" && (b.TLS.CAFile != "" || len(b.TLS.CAPEM) > 0 || b.TLS.ServerName != "" || b.TLS.CertFile != "") {
		return fmt.Errorf("memcached TLS options require tls.enabled")
	}
	return nil
}
