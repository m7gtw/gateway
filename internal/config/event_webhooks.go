package config

import (
	"errors"
	"slices"
)

const EventWebhooksFlag = "event_webhooks"
const MaxEventWebhookEndpoints = 32

var EventWebhookEvents = []string{
	"key.created",
	"key.revoked",
	"key.expired",
	"budget.threshold",
	"provider.unhealthy",
	"provider.recovered",
	"model.not_listed",
	"alert.fired",
}

type EventWebhookSettings struct {
	Endpoints []EventWebhookDeclaration `yaml:"endpoints" json:"endpoints,omitempty"`
}

type EventWebhookDeclaration struct {
	ID               string   `yaml:"id" json:"id"`
	Version          int64    `yaml:"version,omitempty" json:"version,omitempty"`
	Delete           bool     `yaml:"delete,omitempty" json:"delete,omitempty"`
	URL              string   `yaml:"url" json:"url"`
	Events           []string `yaml:"events" json:"events"`
	Enabled          *bool    `yaml:"enabled" json:"enabled,omitempty"`
	SigningSecretEnv string   `yaml:"signing_secret_env" json:"signing_secret_env"`
}

func (a AlertingConfig) ValidateEventWebhook(id, target string, events []string) error {
	if !ValidAlertChannelID(id) {
		return errors.New("endpoint ID must be 1–64 lowercase letters, digits, hyphens or underscores, starting with a letter")
	}
	if target != "" {
		if err := a.ValidateAlertURL(target); err != nil {
			return err
		}
	}
	if len(events) == 0 || len(events) > len(EventWebhookEvents) {
		return errors.New("select one or more supported events")
	}
	for i, event := range events {
		if !slices.Contains(EventWebhookEvents, event) || slices.Contains(events[:i], event) {
			return errors.New("events must be supported and unique")
		}
	}
	return nil
}

func (c *Config) validateEventWebhooks() error {
	if len(c.EventWebhooks.Endpoints) > MaxEventWebhookEndpoints {
		return errors.New("event webhooks support at most 32 endpoints")
	}
	for i, endpoint := range c.EventWebhooks.Endpoints {
		if endpoint.Version < 0 || (endpoint.Delete && endpoint.Version == 0) {
			return errors.New("YAML webhook version must be nonnegative and deletion requires the current version")
		}
		if endpoint.Delete {
			if !ValidAlertChannelID(endpoint.ID) || endpoint.URL != "" || endpoint.SigningSecretEnv != "" || endpoint.Enabled != nil || len(endpoint.Events) != 0 {
				return errors.New("YAML webhook deletion takes id, version and delete only")
			}
		} else {
			if endpoint.URL == "" || !mcpEnvName.MatchString(endpoint.SigningSecretEnv) {
				return errors.New("YAML webhook endpoints require url and signing_secret_env")
			}
			if err := c.Alerting.ValidateEventWebhook(endpoint.ID, endpoint.URL, endpoint.Events); err != nil {
				return err
			}
		}
		for _, previous := range c.EventWebhooks.Endpoints[:i] {
			if previous.ID == endpoint.ID {
				return errors.New("webhook endpoint IDs must be unique")
			}
		}
	}
	return nil
}

// Clone keeps boot declaration URLs and secret references out of JSON views.
func (s EventWebhookSettings) Clone() EventWebhookSettings {
	s.Endpoints = slices.Clone(s.Endpoints)
	for i := range s.Endpoints {
		endpoint := &s.Endpoints[i]
		endpoint.Events = slices.Clone(endpoint.Events)
		if endpoint.Enabled != nil {
			enabled := *endpoint.Enabled
			endpoint.Enabled = &enabled
		}
	}
	return s
}
