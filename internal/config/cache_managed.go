package config

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
)

// ManagedCacheBackend is the non-secret, console-editable cache connection.
// Secrets (Redis URL with credentials and the content key) travel separately,
// encrypted at rest, and are never part of this JSON document.
type ManagedCacheBackend struct {
	Backend          string   `json:"backend"`
	Namespace        string   `json:"namespace,omitempty"`
	Addresses        []string `json:"addresses,omitempty"`
	Timeout          string   `json:"timeout,omitempty"`
	MaxEntries       int      `json:"max_entries,omitempty"`
	MaxBytes         int      `json:"max_bytes,omitempty"`
	MaxResponseBytes int      `json:"max_response_bytes,omitempty"`
	MaxConcurrency   int      `json:"max_concurrency,omitempty"`
	AllowInsecure    bool     `json:"allow_insecure,omitempty"`
	TLSEnabled       bool     `json:"tls_enabled,omitempty"`
	TLSServerName    string   `json:"tls_server_name,omitempty"`
	TLSCAPEM         string   `json:"tls_ca_pem,omitempty"`
}

// Config builds the effective connection. A memory backend never carries
// secrets; remote backends require them.
func (m ManagedCacheBackend) Config(secrets *ManagedCacheSecrets) CacheBackendConfig {
	b := CacheBackendConfig{Backend: m.Backend, Namespace: m.Namespace, Addresses: append([]string(nil), m.Addresses...), Timeout: m.Timeout, MaxEntries: m.MaxEntries, MaxBytes: m.MaxBytes, MaxResponseBytes: m.MaxResponseBytes, MaxConcurrency: m.MaxConcurrency, AllowInsecure: m.AllowInsecure, Source: "console"}
	b.TLS = CacheTLSConfig{Enabled: m.TLSEnabled, ServerName: m.TLSServerName}
	if m.TLSCAPEM != "" {
		b.TLS.CAPEM = []byte(m.TLSCAPEM)
	}
	if b.Kind() != "memory" && secrets != nil {
		s := *secrets
		s.ContentKey = append([]byte(nil), secrets.ContentKey...)
		b.Managed = &s
	}
	return b
}

// ValidateManagedCA accepts only PEM certificates so arbitrary text cannot be
// stored as a trust bundle.
func ValidateManagedCA(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > cacheManagedCABytes {
		return errors.New("CA bundle exceeds 64 KiB")
	}
	rest, found := []byte(raw), 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return errors.New("CA bundle may contain only certificates")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return errors.New("CA bundle contains an invalid certificate")
		}
		found++
	}
	if found == 0 || len(trimSpaceBytes(rest)) != 0 {
		return errors.New("CA bundle must be PEM certificates only")
	}
	return nil
}

func trimSpaceBytes(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\r' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	return b
}
