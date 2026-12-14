package config

import (
	"bytes"
	"encoding/json"
	"errors"
)

// HTTPBootPolicy is the complete safe restart-only HTTP allowlist. No
// listener address, credentials, trust, storage or response write timeout is
// accepted. ListenBacklog 0 selects the default and is omitted on the wire:
// an override that leaves it alone keeps the three-field shape that stored
// bodies and replicas before this change read.
type HTTPBootPolicy struct {
	ReadTimeout       string `json:"read_timeout"`
	ReadHeaderTimeout string `json:"read_header_timeout"`
	IdleTimeout       string `json:"idle_timeout"`
	ListenBacklog     int    `json:"listen_backlog,omitempty"`
}
type HTTPBootSources struct {
	ReadTimeout       string `json:"read_timeout"`
	ReadHeaderTimeout string `json:"read_header_timeout"`
	IdleTimeout       string `json:"idle_timeout"`
	ListenBacklog     string `json:"listen_backlog"`
}

func (p *HTTPBootPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	required := 3
	if _, backlog := fields["listen_backlog"]; backlog {
		required++
	}
	if err != nil || len(fields) != required {
		return errors.New("server boot policy requires the three canonical durations and an optional listen_backlog")
	}
	var value HTTPBootPolicy
	for key, rawValue := range fields {
		if bytes.Equal(bytes.TrimSpace(rawValue), []byte("null")) {
			return errors.New("server boot policy fields cannot be null")
		}
		switch key {
		case "read_timeout":
			err = json.Unmarshal(rawValue, &value.ReadTimeout)
		case "read_header_timeout":
			err = json.Unmarshal(rawValue, &value.ReadHeaderTimeout)
		case "idle_timeout":
			err = json.Unmarshal(rawValue, &value.IdleTimeout)
		case "listen_backlog":
			if json.Unmarshal(rawValue, &value.ListenBacklog) != nil {
				return errors.New("server boot policy listen_backlog must be an integer")
			}
			continue
		default:
			return errors.New("unknown server boot policy field")
		}
		if err != nil {
			return errors.New("server boot policy fields must be duration strings")
		}
	}
	if err = value.Validate(); err != nil {
		return err
	}
	*p = value
	return nil
}
func (p HTTPBootPolicy) Validate() error {
	for i, raw := range []string{p.ReadTimeout, p.ReadHeaderTimeout, p.IdleTimeout} {
		if _, err := parseHTTPDuration(i, raw); err != nil {
			return err
		}
	}
	_, err := listenBacklog(p.ListenBacklog)
	return err
}

// Stored is the canonical persisted form. A console override never inherits
// YAML, so an explicit default backlog and zero select the same listener;
// storing zero keeps the three-field body that replicas before this change
// parse (their decoder refuses a fourth field, which fails their whole
// control snapshot and their boot). Only a non-default backlog is stored.
func (p HTTPBootPolicy) Stored() HTTPBootPolicy {
	if p.ListenBacklog == integerParameters[serverListenBacklogParameter].fallback {
		p.ListenBacklog = 0
	}
	return p
}
func CloneHTTPBootPolicy(p *HTTPBootPolicy) *HTTPBootPolicy {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ProspectiveServer changes only the finite raw allowlist for pure complete
// candidate validation. It is never published as the active HTTP capture.
func (p HTTPBootPolicy) ProspectiveServer(base ServerConfig) ServerConfig {
	base.ReadTimeout, base.ReadHeaderTimeout, base.IdleTimeout, base.ListenBacklog = p.ReadTimeout, p.ReadHeaderTimeout, p.IdleTimeout, p.ListenBacklog
	return base
}

// SelectHTTPBootPolicy uses immutable captured environment selection. It never
// reads ENV again, mutates raw YAML, or changes a running net/http.Server.
func (s ServerConfig) SelectHTTPBootPolicy(p *HTTPBootPolicy) (ServerConfig, error) {
	if !s.boot.captured {
		return ServerConfig{}, errors.New("owned HTTP boot capture unavailable")
	}
	if err := s.Validate(); err != nil {
		return ServerConfig{}, err
	}
	raw := []string{s.ReadTimeout, s.ReadHeaderTimeout, s.IdleTimeout}
	rawBacklog := s.ListenBacklog
	sources := [4]string{"default", "default", "default", s.backlogSource()}
	for i, v := range raw {
		if v != "" {
			sources[i] = "yaml"
		}
	}
	if p != nil {
		if err := p.Validate(); err != nil {
			return ServerConfig{}, err
		}
		raw = []string{p.ReadTimeout, p.ReadHeaderTimeout, p.IdleTimeout}
		rawBacklog = p.ListenBacklog
		sources = [4]string{"console", "console", "console", "console"}
	}
	var values HTTPServerLimits
	d0, _ := parseHTTPDuration(0, raw[0])
	d1, _ := parseHTTPDuration(1, raw[1])
	d2, _ := parseHTTPDuration(2, raw[2])
	backlog, _ := listenBacklog(rawBacklog)
	values = HTTPServerLimits{d0, d1, d2, backlog}
	if s.boot.sources[0] == "environment" {
		values.ReadTimeout = s.boot.limits.ReadTimeout
		sources[0] = "environment"
	}
	if s.boot.sources[2] == "environment" {
		values.IdleTimeout = s.boot.limits.IdleTimeout
		sources[2] = "environment"
	}
	s.boot = httpBoot{captured: true, limits: values, sources: sources}
	return s, nil
}

// HTTPBootState is the truthful dedicated projection, including console
// ownership which older versioned metadata catalogs cannot represent.
func (s ServerConfig) HTTPBootState() (*HTTPBootPolicy, *HTTPBootSources) {
	if !s.boot.captured {
		return nil, nil
	}
	values := HTTPBootPolicy{httpDurationString(s.boot.limits.ReadTimeout), httpDurationString(s.boot.limits.ReadHeaderTimeout), httpDurationString(s.boot.limits.IdleTimeout), s.boot.limits.ListenBacklog}
	sources := HTTPBootSources{s.boot.sources[0], s.boot.sources[1], s.boot.sources[2], s.boot.sources[3]}
	return &values, &sources
}
