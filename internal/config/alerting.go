package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// AlertingConfig delivers durable gateway alerts to external channels. The
// network policy is boot-only; channels may be declared here or managed from
// the console, where their URLs are stored encrypted.
type AlertingConfig struct {
	AllowedPrivateCIDRs []string       `yaml:"allowed_private_cidrs" json:"allowed_private_cidrs,omitempty"`
	AllowLoopbackHTTP   bool           `yaml:"allow_loopback_http" json:"allow_loopback_http,omitempty"`
	Channels            []AlertChannel `yaml:"channels" json:"channels,omitempty"`
	// Operational tunes the operational alert events, recorded only
	// with features.operational_alerts.
	Operational OperationalAlerts `yaml:"operational" json:"operational"`
	// SigningOverlap is how long a rotated console webhook secret keeps
	// signing next to its replacement (features.alert_signing_rotation), so
	// a receiver can switch secrets without rejecting a delivery. Empty is
	// DefaultSigningOverlap.
	SigningOverlap string `yaml:"signing_overlap" json:"signing_overlap,omitempty"`
	// Rules are the alert rules declared in YAML and the scheduler tick
	// (features.alert_rules).
	Rules AlertRulesConfig `yaml:"alert_rules" json:"alert_rules"`
	// WebhookHeaderEnvs names the environment variables a webhook channel
	// managed from the console may send as a header value (value_env,
	// features.alert_webhook_headers). A channel declared in YAML may name
	// any variable: the operator writes both. Empty: console channels send
	// plain header values only.
	WebhookHeaderEnvs []string `yaml:"webhook_header_envs" json:"webhook_header_envs,omitempty"`
}

// AlertHeader is one header a webhook channel sends with every delivery
// (features.alert_webhook_headers): a plain value, or the name of the
// environment variable that holds a secret one. The variable's value is
// read at each send and never shown or stored.
type AlertHeader struct {
	Name     string `yaml:"name" json:"name"`
	Value    string `yaml:"value,omitempty" json:"value,omitempty"`
	ValueEnv string `yaml:"value_env,omitempty" json:"value_env,omitempty"`
}

// Bounds of a webhook channel's own headers.
const (
	MaxAlertHeaders         = 10
	MaxAlertHeaderNameBytes = 64
	MaxAlertHeaderValue     = 1024
	// MaxAlertHeaderEnvValue bounds the value read from an environment
	// variable at send time.
	MaxAlertHeaderEnvValue = 4096
)

// alertHeaderName is an HTTP field name (RFC 9110 token).
var alertHeaderName = lazyregexp.New("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")

// reservedAlertHeaders are what the gateway sends or HTTP owns: a channel
// cannot replace them.
var reservedAlertHeaders = []string{"content-type", "content-length", "content-encoding", "host", "user-agent", "idempotency-key", "traceparent", "tracestate", "baggage", "connection", "keep-alive", "transfer-encoding", "te", "trailer", "upgrade", "expect", "proxy-connection", "cookie"}

// secretAlertHeader is a name whose value is a credential: it takes
// value_env, never a plain value that the API would show.
func secretAlertHeader(lower string) bool {
	if lower == "authorization" || lower == "proxy-authorization" {
		return true
	}
	for _, word := range []string{"token", "secret", "key", "auth", "password", "signature", "session", "credential"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// ValidAlertHeaderValue is a header value that is safe on the wire:
// visible ASCII, spaces and tabs, no line break.
func ValidAlertHeaderValue(v string, limit int) bool {
	if v == "" || len(v) > limit || strings.TrimSpace(v) != v {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

func (ch AlertChannel) validateHeaders() error {
	if len(ch.Headers) == 0 {
		return nil
	}
	if ch.Kind != "webhook" {
		return fmt.Errorf("alert channel %s: headers apply only to generic webhooks", ch.ID)
	}
	if len(ch.Headers) > MaxAlertHeaders {
		return fmt.Errorf("alert channel %s: at most %d headers", ch.ID, MaxAlertHeaders)
	}
	seen := map[string]bool{}
	for _, h := range ch.Headers {
		lower := strings.ToLower(h.Name)
		if !alertHeaderName.MatchString(h.Name) {
			return fmt.Errorf("alert channel %s: header name %q is not an HTTP field name of 1 to %d characters", ch.ID, h.Name, MaxAlertHeaderNameBytes)
		}
		if seen[lower] {
			return fmt.Errorf("alert channel %s: header %s is repeated", ch.ID, h.Name)
		}
		seen[lower] = true
		if slices.Contains(reservedAlertHeaders, lower) || strings.HasPrefix(lower, "x-gateway-") {
			return fmt.Errorf("alert channel %s: header %s is set by the gateway or by HTTP and cannot be replaced", ch.ID, h.Name)
		}
		if (h.Value == "") == (h.ValueEnv == "") {
			return fmt.Errorf("alert channel %s: header %s takes either value or value_env", ch.ID, h.Name)
		}
		if h.ValueEnv != "" && !mcpEnvName.MatchString(h.ValueEnv) {
			return fmt.Errorf("alert channel %s: header %s has an invalid environment variable name", ch.ID, h.Name)
		}
		if h.Value != "" {
			if secretAlertHeader(lower) {
				return fmt.Errorf("alert channel %s: header %s carries a credential; name the environment variable that holds it with value_env", ch.ID, h.Name)
			}
			if !ValidAlertHeaderValue(h.Value, MaxAlertHeaderValue) {
				return fmt.Errorf("alert channel %s: header %s value must be 1 to %d visible ASCII characters without line breaks", ch.ID, h.Name, MaxAlertHeaderValue)
			}
		}
	}
	return nil
}

// HeaderEnvAllowed reports whether a console channel may read name.
func (a AlertingConfig) HeaderEnvAllowed(name string) bool {
	return slices.Contains(a.WebhookHeaderEnvs, name)
}

// Bounds of alerting.signing_overlap.
const (
	DefaultSigningOverlap = 24 * time.Hour
	MinSigningOverlap     = 5 * time.Minute
	MaxSigningOverlap     = 30 * 24 * time.Hour
)

// AppliedSigningOverlap returns the effective overlap of a rotated secret.
func (a AlertingConfig) AppliedSigningOverlap() time.Duration {
	return operationalDuration(a.SigningOverlap, DefaultSigningOverlap)
}

// OperationalAlerts holds the thresholds of the operational alert monitor.
// Empty or zero fields take the defaults below; each value is read
// at every evaluation, so a reload applies from the next one.
type OperationalAlerts struct {
	// Interval is how often the monitor evaluates, and the window over
	// which counter deltas (error ratio, latency, drops, usage failures)
	// are measured.
	Interval string `yaml:"interval" json:"interval,omitempty"`
	// Cooldown is the minimum time between two events of the same
	// condition and subject: a flapping condition yields at most one event
	// per cooldown, and its last reported state catches up afterwards.
	Cooldown string `yaml:"cooldown" json:"cooldown,omitempty"`
	// ProviderErrorRatio is the share of failed attempts of one provider in
	// an interval that fires provider_error_rate.
	ProviderErrorRatio float64 `yaml:"provider_error_ratio" json:"provider_error_ratio,omitempty"`
	// ProviderMinAttempts is the attempts one provider needs in an
	// interval before its error ratio or latency is judged at all.
	ProviderMinAttempts int `yaml:"provider_min_attempts" json:"provider_min_attempts,omitempty"`
	// ProviderSlowP95 is the p95 latency to response headers above which
	// a provider is slow.
	ProviderSlowP95 string `yaml:"provider_slow_p95" json:"provider_slow_p95,omitempty"`
}

// Defaults and bounds of the operational alert thresholds.
const (
	DefaultOperationalInterval      = time.Minute
	MinOperationalInterval          = 10 * time.Second
	MaxOperationalInterval          = 15 * time.Minute
	DefaultOperationalCooldown      = 15 * time.Minute
	MinOperationalCooldown          = time.Minute
	MaxOperationalCooldown          = 24 * time.Hour
	DefaultProviderErrorRatio       = 0.2
	DefaultProviderMinAttempts      = 20
	MaxProviderMinAttempts          = 100000
	DefaultProviderSlowP95          = 30 * time.Second
	MinProviderSlowP95              = time.Second
	MaxProviderSlowP95              = 2 * time.Minute // the last finite latency bucket
	operationalRatioFloor           = 0.01
	operationalDurationBoundsFormat = "alerting.operational.%s must be a duration from %s to %s"
)

// AppliedOperationalAlerts is OperationalAlerts with every default filled in.
type AppliedOperationalAlerts struct {
	Interval, Cooldown, ProviderSlowP95 time.Duration
	ProviderErrorRatio                  float64
	ProviderMinAttempts                 int
}

func operationalDuration(raw string, def time.Duration) time.Duration {
	if raw == "" {
		return def
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return def
}

// Applied returns the effective thresholds.
func (o OperationalAlerts) Applied() AppliedOperationalAlerts {
	a := AppliedOperationalAlerts{Interval: operationalDuration(o.Interval, DefaultOperationalInterval), Cooldown: operationalDuration(o.Cooldown, DefaultOperationalCooldown), ProviderSlowP95: operationalDuration(o.ProviderSlowP95, DefaultProviderSlowP95), ProviderErrorRatio: o.ProviderErrorRatio, ProviderMinAttempts: o.ProviderMinAttempts}
	if a.ProviderErrorRatio == 0 {
		a.ProviderErrorRatio = DefaultProviderErrorRatio
	}
	if a.ProviderMinAttempts == 0 {
		a.ProviderMinAttempts = DefaultProviderMinAttempts
	}
	return a
}

func (o OperationalAlerts) validate() error {
	for _, f := range []struct {
		name, raw string
		min, max  time.Duration
	}{{"interval", o.Interval, MinOperationalInterval, MaxOperationalInterval}, {"cooldown", o.Cooldown, MinOperationalCooldown, MaxOperationalCooldown}, {"provider_slow_p95", o.ProviderSlowP95, MinProviderSlowP95, MaxProviderSlowP95}} {
		if f.raw == "" {
			continue
		}
		if d, err := time.ParseDuration(f.raw); err != nil || d < f.min || d > f.max {
			return fmt.Errorf(operationalDurationBoundsFormat, f.name, f.min, f.max)
		}
	}
	if o.ProviderErrorRatio != 0 && (o.ProviderErrorRatio < operationalRatioFloor || o.ProviderErrorRatio > 1 || o.ProviderErrorRatio != o.ProviderErrorRatio) {
		return errors.New("alerting.operational.provider_error_ratio must be from 0.01 to 1")
	}
	if o.ProviderMinAttempts < 0 || o.ProviderMinAttempts > MaxProviderMinAttempts {
		return fmt.Errorf("alerting.operational.provider_min_attempts must be from 1 to %d", MaxProviderMinAttempts)
	}
	return nil
}

// OperationalAlertEvents are the AlertEvents of the operational monitor; each
// is recorded twice per incident at most, with detail state "firing" and
// then "resolved".
var OperationalAlertEvents = []string{"provider_circuit_open", "provider_error_rate", "provider_slow", "database_down", "usage_write_failures", "secret_manager_failures", "telemetry_export_drops"}

type AlertChannel struct {
	ID               string `yaml:"id" json:"id"`
	Name             string `yaml:"name" json:"name"`
	Kind             string `yaml:"kind" json:"kind"`
	URLEnv           string `yaml:"url_env" json:"url_env,omitempty"`
	SigningSecretEnv string `yaml:"signing_secret_env" json:"signing_secret_env,omitempty"`
	// PreviousSigningSecretEnv names the secret being retired during a
	// rotation of a YAML webhook: while it is set (and
	// features.alert_signing_rotation is on) each delivery carries a second
	// v1 signature with it. The operator removes it to end the overlap.
	PreviousSigningSecretEnv string             `yaml:"previous_signing_secret_env" json:"previous_signing_secret_env,omitempty"`
	Events                   []string           `yaml:"events" json:"events"`
	Disabled                 bool               `yaml:"disabled" json:"disabled"`
	Source                   string             `yaml:"-" json:"source,omitempty"`
	Digest                   *AlertDigestPolicy `yaml:"digest,omitempty" json:"digest,omitempty"`
	// RuleOrganizations and RuleTeams name who may attach this channel to
	// their own alert rules, next to gateway administrators: the
	// administrators of these organizations and teams. They need the
	// alert_rule event; an alert of a rule carries its team's or
	// organization's data to the channel.
	RuleOrganizations []string `yaml:"rule_organizations,omitempty" json:"rule_organizations,omitempty"`
	RuleTeams         []string `yaml:"rule_teams,omitempty" json:"rule_teams,omitempty"`
	// Headers are sent with every delivery of a webhook channel
	// (features.alert_webhook_headers); a secret one by value_env only.
	Headers []AlertHeader `yaml:"headers,omitempty" json:"headers,omitempty"`
}

// AlertEvents lists deliverable event types. Each maps to a durable source
// table; a channel only receives events created after it was first seen.
var AlertEvents = append([]string{"quota_budget_threshold", "quota_reservation_overrun", "guardrail_blocked", "mcp_health_failed", "mcp_tool_drift", "key_expiring", "key_expired", "key_created", "key_revoked", "key_deleted", "model_follow_changed", "customer_budget_crossed", "customer_override_requested", "customer_override_decided", "evaluator_health_changed", MonitorAlertEvent, MonitorRecoveredEvent, AlertRuleEvent, RateLimitWouldLimitEvent, PromptCreatedEvent, PromptPublishedEvent, PromptDeletedEvent, PromptLabelDeployedEvent, ExperimentFinishedEvent}, OperationalAlertEvents...)

var AlertChannelKinds = []string{"webhook", "slack", "teams", "email", "pagerduty"}

var alertChannelID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)

func ValidAlertChannelID(id string) bool { return alertChannelID.MatchString(id) }

func knownAlertEvent(e string) bool {
	for _, known := range AlertEvents {
		if e == known {
			return true
		}
	}
	return false
}

// ValidateShape checks a channel without its secret values.
func (ch AlertChannel) ValidateShape() error {
	if ch.Digest != nil {
		if err := ch.Digest.Validate(); err != nil {
			return err
		}
	}
	if !ValidAlertChannelID(ch.ID) {
		return fmt.Errorf("alert channel id %q is invalid", ch.ID)
	}
	if strings.TrimSpace(ch.Name) != ch.Name || utf8.RuneCountInString(ch.Name) < 1 || utf8.RuneCountInString(ch.Name) > 80 || strings.IndexFunc(ch.Name, unicode.IsControl) >= 0 {
		return fmt.Errorf("alert channel %s name must be 1-80 characters", ch.ID)
	}
	if !slices.Contains(AlertChannelKinds, ch.Kind) {
		return fmt.Errorf("alert channel %s kind must be webhook, slack, teams, email or pagerduty", ch.ID)
	}
	if len(ch.Events) == 0 || len(ch.Events) > len(AlertEvents) {
		return fmt.Errorf("alert channel %s needs at least one known event", ch.ID)
	}
	seen := map[string]bool{}
	for _, e := range ch.Events {
		if !knownAlertEvent(e) || seen[e] {
			return fmt.Errorf("alert channel %s has an unknown or repeated event %q", ch.ID, e)
		}
		seen[e] = true
	}
	if (len(ch.RuleOrganizations) > 0 || len(ch.RuleTeams) > 0) && !seen[AlertRuleEvent] {
		return fmt.Errorf("alert channel %s: rule_organizations and rule_teams need the %s event", ch.ID, AlertRuleEvent)
	}
	for _, list := range [][]string{ch.RuleOrganizations, ch.RuleTeams} {
		if len(list) > 64 {
			return fmt.Errorf("alert channel %s: at most 64 rule organizations and 64 rule teams", ch.ID)
		}
		owners := map[string]bool{}
		for _, id := range list {
			if !teamID.MatchString(id) || owners[id] {
				return fmt.Errorf("alert channel %s has an invalid or repeated rule owner %q", ch.ID, id)
			}
			owners[id] = true
		}
	}
	if ch.SigningSecretEnv != "" && ch.Kind != "webhook" {
		return fmt.Errorf("alert channel %s: signing secrets apply only to generic webhooks", ch.ID)
	}
	if ch.PreviousSigningSecretEnv != "" && (ch.SigningSecretEnv == "" || ch.PreviousSigningSecretEnv == ch.SigningSecretEnv) {
		return fmt.Errorf("alert channel %s: previous_signing_secret_env needs a different signing_secret_env", ch.ID)
	}
	for _, env := range []string{ch.URLEnv, ch.SigningSecretEnv, ch.PreviousSigningSecretEnv} {
		if env != "" && !mcpEnvName.MatchString(env) {
			return fmt.Errorf("alert channel %s has an invalid environment variable name", ch.ID)
		}
	}
	return ch.validateHeaders()
}

// ValidateAlertURL accepts https endpoints (plain http only for loopback when
// explicitly allowed). Queries are allowed because some providers sign them;
// the URL is a secret and is never echoed back.
func (a AlertingConfig) ValidateAlertURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\") {
		return errors.New("alert URL must be an absolute URL without credentials or fragment")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && !(u.Scheme == "http" && a.AllowLoopbackHTTP && loopback) {
		return errors.New("alert URL must use https")
	}
	return nil
}

func (c *Config) validateAlerting() error {
	a := c.Alerting
	for _, raw := range a.AllowedPrivateCIDRs {
		p, err := netip.ParsePrefix(raw)
		if err != nil || p != p.Masked() || !p.Addr().IsPrivate() {
			return fmt.Errorf("alerting allowed_private_cidrs entry %q must be a private canonical prefix", raw)
		}
	}
	if len(a.Channels) > 32 {
		return errors.New("alerting supports at most 32 channels")
	}
	ids := map[string]bool{}
	for _, ch := range a.Channels {
		if err := ch.ValidateShape(); err != nil {
			return err
		}
		if ids[ch.ID] {
			return fmt.Errorf("alert channel IDs must be unique: %s", ch.ID)
		}
		ids[ch.ID] = true
		if ch.Source != "console" && ch.URLEnv == "" {
			return fmt.Errorf("alert channel %s declared in YAML needs url_env", ch.ID)
		}
	}
	if a.SigningOverlap != "" {
		d, err := time.ParseDuration(a.SigningOverlap)
		if err != nil || d < MinSigningOverlap || d > MaxSigningOverlap {
			return fmt.Errorf("alerting.signing_overlap must be a duration from %s to %s", MinSigningOverlap, MaxSigningOverlap)
		}
	}
	if c.Features["alert_signing_rotation"] && !c.Features["alert_channels"] {
		return errors.New("alert_signing_rotation requires alert_channels")
	}
	if c.Features["alert_webhook_headers"] && !c.Features["alert_channels"] {
		return errors.New("alert_webhook_headers requires alert_channels")
	}
	if len(a.WebhookHeaderEnvs) > 64 {
		return errors.New("alerting.webhook_header_envs lists at most 64 variables")
	}
	for _, name := range a.WebhookHeaderEnvs {
		if !mcpEnvName.MatchString(name) {
			return fmt.Errorf("alerting.webhook_header_envs entry %q is not an environment variable name", name)
		}
	}
	if err := a.Operational.validate(); err != nil {
		return err
	}
	if err := c.validateAlertRules(); err != nil {
		return err
	}
	if c.Features["alert_digests"] && !c.Features["alert_channels"] {
		return errors.New("alert_digests requires alert_channels")
	}
	if c.Features["operational_alerts"] && !c.Features["alert_channels"] {
		return errors.New("operational_alerts requires alert_channels")
	}
	if c.Features["alert_channel_management"] && (!c.Features["alert_channels"] || !c.Features["ui"]) {
		return errors.New("alert_channel_management requires alert_channels and ui")
	}
	return nil
}

// ValidateChannelURL checks a destination for its kind. Email uses
// smtps://user:pass@host:465 (implicit TLS) or smtp://...:587 (STARTTLS is
// then mandatory), with from= and to= (comma separated, at most 10) queries.
func (a AlertingConfig) ValidateChannelURL(kind, raw string) error {
	if kind == "pagerduty" {
		if _, _, err := SplitPagerDutyURL(raw); err != nil {
			return err
		}
		return a.ValidateAlertURL(raw)
	}
	if kind != "email" {
		return a.ValidateAlertURL(raw)
	}
	_, err := ParseEmailDestination(raw)
	return err
}

type EmailDestination struct {
	Scheme, Host, Port, Username, Password, From string
	To                                           []string
}

func ParseEmailDestination(raw string) (EmailDestination, error) {
	bad := errors.New("email channel URL must be smtp(s)://[user:pass@]host:port?from=...&to=... with valid addresses")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "smtp" && u.Scheme != "smtps") || u.Hostname() == "" || u.Port() == "" || u.Fragment != "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\") {
		return EmailDestination{}, bad
	}
	d := EmailDestination{Scheme: u.Scheme, Host: u.Hostname(), Port: u.Port()}
	if u.User != nil {
		d.Username = u.User.Username()
		d.Password, _ = u.User.Password()
	}
	q := u.Query()
	from, err := mail.ParseAddress(q.Get("from"))
	if err != nil {
		return EmailDestination{}, bad
	}
	d.From = from.Address
	for _, to := range strings.Split(q.Get("to"), ",") {
		addr, err := mail.ParseAddress(strings.TrimSpace(to))
		if err != nil {
			return EmailDestination{}, bad
		}
		d.To = append(d.To, addr.Address)
	}
	if len(d.To) == 0 || len(d.To) > 10 {
		return EmailDestination{}, bad
	}
	return d, nil
}

var pagerDutyKey = lazyregexp.New(`^[A-Za-z0-9]{20,64}$`)

// SplitPagerDutyURL separates the Events API v2 endpoint from its routing key
// (https://events.pagerduty.com/v2/enqueue?routing_key=...). The key is a
// secret: it travels in the request body, never in the posted URL.
func SplitPagerDutyURL(raw string) (string, string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", errors.New("pagerduty channel URL must carry ?routing_key=")
	}
	key := u.Query().Get("routing_key")
	if !pagerDutyKey.MatchString(key) {
		return "", "", errors.New("pagerduty channel URL must carry ?routing_key= with an integration key")
	}
	u.RawQuery = ""
	return u.String(), key, nil
}
