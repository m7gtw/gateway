package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func (s *Server) alertingReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if !c.Features["alert_channels"] || (write && !c.Features["alert_channel_management"]) {
		problem(w, 404, "feature_disabled", "Alert channels are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

type alertChannelView struct {
	config.AlertChannel
	Declared         bool   `json:"declared"`
	URLConfigured    bool   `json:"url_configured"`
	URLOrigin        string `json:"url_origin,omitempty"`
	SigningSecretSet bool   `json:"signing_secret_configured"`
	// PreviousSecretSet reports a rotation overlap: deliveries also
	// carry a signature with the retiring secret while the flag is on.
	PreviousSecretSet   bool                    `json:"previous_signing_secret_configured"`
	PreviousSecretUntil *time.Time              `json:"previous_signing_secret_until,omitempty"`
	Stats               store.AlertChannelStats `json:"stats"`
	// HeaderStatus says, for each header with value_env, whether its
	// variable holds a value the gateway can send; the value itself is
	// never shown.
	HeaderStatus []alertHeaderStatus `json:"header_status,omitempty"`
}

type alertHeaderStatus struct {
	Name string `json:"name"`
	// Set: the variable holds a value safe to send. Allowed is false for a
	// console channel whose variable alerting.webhook_header_envs no
	// longer lists: the delivery is then refused.
	Set     bool `json:"set"`
	Allowed bool `json:"allowed"`
}

func (s *Server) alertChannelView(ctx context.Context, ch config.AlertChannel, stats store.AlertChannelStats) alertChannelView {
	v := alertChannelView{AlertChannel: ch, Stats: stats}
	if v.Source == "" {
		v.Source = "yaml"
	}
	for _, base := range s.base.Alerting.Channels {
		v.Declared = v.Declared || base.ID == ch.ID
	}
	// Only the origin is shown: path and query of webhook URLs are secrets.
	if creds, err := s.alertSecrets(ctx, ch); err == nil {
		v.URLConfigured = true
		v.SigningSecretSet = creds.Secret != ""
		v.PreviousSecretSet, v.PreviousSecretUntil = creds.Previous != "", creds.PreviousUntil
		if u, err := url.Parse(creds.Target); err == nil {
			v.URLOrigin = u.Scheme + "://" + u.Host
		}
	}
	v.URLEnv, v.SigningSecretEnv, v.PreviousSigningSecretEnv = ch.URLEnv, ch.SigningSecretEnv, ch.PreviousSigningSecretEnv
	current := s.config.Load()
	for _, h := range ch.Headers {
		if h.ValueEnv == "" {
			continue
		}
		_, ok := alertHeaderEnvValue(current, ch, h)
		v.HeaderStatus = append(v.HeaderStatus, alertHeaderStatus{Name: h.Name, Set: ok, Allowed: ch.Source != "console" || current.Alerting.HeaderEnvAllowed(h.ValueEnv)})
	}
	return v
}

// alertHeaderEnvValue reads a header's secret value at send time: from
// the variable it names, which a console channel may read only when
// alerting.webhook_header_envs lists it; a value that is missing or not
// safe on the wire is not sent.
func alertHeaderEnvValue(c *config.Config, ch config.AlertChannel, h config.AlertHeader) (string, bool) {
	if ch.Source == "console" && !c.Alerting.HeaderEnvAllowed(h.ValueEnv) {
		return "", false
	}
	value := config.Secret(h.ValueEnv)
	return value, config.ValidAlertHeaderValue(value, config.MaxAlertHeaderEnvValue)
}

func (s *Server) listAlertChannels(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	stats, err := s.store.AlertChannelStats(ctx)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Alert delivery state unavailable", err)
		return
	}
	items := make([]alertChannelView, 0, len(c.Alerting.Channels))
	for _, ch := range c.Alerting.Channels {
		items = append(items, s.alertChannelView(ctx, ch, stats[ch.ID]))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "data": items, "events": config.AlertEvents, "kinds": config.AlertChannelKinds, "max_attempts": store.MaxAlertAttempts, "alerting": map[string]any{"signing_overlap": c.Alerting.AppliedSigningOverlap().String(), "operational": operationalAlertsView(c), "webhook_header_envs": append([]string{}, c.Alerting.WebhookHeaderEnvs...), "webhook_headers": map[string]any{"enabled": c.Features["alert_webhook_headers"], "max": config.MaxAlertHeaders, "gateway_headers": alertGatewayHeaders}}})
}

// alertGatewayHeaders are the headers every webhook delivery carries,
// which a channel's own headers cannot replace (shown read-only).
var alertGatewayHeaders = []string{"Content-Type", "User-Agent", "Idempotency-Key", "X-Gateway-Event", "X-Gateway-Signature", "traceparent"}

var alertChannelFields = map[string]map[string]bool{"version": nil, "url": nil, "signing_secret": nil, "clear_signing_secret": nil, "rotate_signing_secret": nil, "end_signing_overlap": nil, "channel": {"id": true, "name": true, "kind": true, "events": true, "disabled": true, "digest": true, "rule_organizations": true, "rule_teams": true, "headers": true}}

func (s *Server) upsertAlertChannel(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, true) {
		return
	}
	var input struct {
		Version            *int64              `json:"version"`
		Channel            config.AlertChannel `json:"channel"`
		URL                string              `json:"url"`
		SigningSecret      string              `json:"signing_secret"`
		ClearSigningSecret bool                `json:"clear_signing_secret"`
		// RotateSigningSecret keeps the stored secret signing next to the new
		// one for alerting.signing_overlap (alert_signing_rotation).
		RotateSigningSecret bool `json:"rotate_signing_secret"`
		// EndSigningOverlap stops signing with a previous secret now; it is
		// allowed with the flag off, so an overlap can always be cut short.
		EndSigningOverlap bool `json:"end_signing_overlap"`
	}
	raw, ok := readAdminJSONObject(w, r, 16<<10)
	if !ok {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if !decodeCanonical(w, r, &input, alertChannelFields) {
		return
	}
	id := r.PathValue("id")
	input.Channel.Name = strings.TrimSpace(input.Channel.Name)
	if input.Version == nil || input.Channel.ID != id {
		problem(w, 400, "invalid_alert_channel", "Version and matching channel ID are required")
		return
	}
	for _, base := range s.base.Alerting.Channels {
		if base.ID == id {
			problem(w, 409, "yaml_owned", "YAML alert channels are changed by the operator")
			return
		}
	}
	input.Channel.Source = "console"
	input.Channel.URLEnv, input.Channel.SigningSecretEnv = "", ""
	if err := input.Channel.ValidateShape(); err != nil {
		problem(w, 422, "invalid_alert_channel", err.Error())
		return
	}
	if len(input.Channel.Headers) > 0 {
		// Custom headers: the flag, and a secret only
		// from a variable the operator lets console channels read. With
		// the flag off a channel may keep the headers it has (they are not
		// sent), so its other fields stay editable.
		unchanged := false
		for _, ch := range s.current(r).Alerting.Channels {
			if ch.ID == id {
				unchanged = slices.Equal(ch.Headers, input.Channel.Headers)
			}
		}
		if !s.current(r).Features["alert_webhook_headers"] && !unchanged {
			problem(w, 403, "feature_disabled", "Custom webhook headers require the alert_webhook_headers feature")
			return
		}
		for _, h := range input.Channel.Headers {
			if h.ValueEnv != "" && !unchanged && !s.current(r).Alerting.HeaderEnvAllowed(h.ValueEnv) {
				problem(w, 422, "invalid_alert_channel", "Header "+h.Name+" names an environment variable that alerting.webhook_header_envs does not list")
				return
			}
		}
	}
	if input.SigningSecret != "" && (input.Channel.Kind != "webhook" || len(input.SigningSecret) < 16 || len(input.SigningSecret) > 256) {
		problem(w, 422, "invalid_alert_channel", "Signing secrets are 16-256 characters and apply only to generic webhooks")
		return
	}
	if input.SigningSecret != "" && input.ClearSigningSecret {
		problem(w, 400, "invalid_alert_channel", "Set or clear the signing secret, not both")
		return
	}
	if input.RotateSigningSecret {
		if !s.current(r).Features["alert_signing_rotation"] {
			problem(w, 403, "feature_disabled", "Signing secret rotation requires the alert_signing_rotation feature")
			return
		}
		if input.SigningSecret == "" || input.EndSigningOverlap {
			problem(w, 400, "invalid_alert_channel", "A rotation needs a new signing secret and cannot end the overlap it starts")
			return
		}
	}
	exists := false
	for _, ch := range s.current(r).Alerting.Channels {
		exists = exists || ch.ID == id
	}
	record := store.AlertChannelRecord{Channel: input.Channel, RotateSecret: input.RotateSigningSecret, EndOverlap: input.EndSigningOverlap}
	if record.RotateSecret {
		record.RotateOverlap = s.current(r).Alerting.AppliedSigningOverlap()
	}
	var err error
	if input.URL != "" {
		if err = s.base.Alerting.ValidateChannelURL(input.Channel.Kind, input.URL); err != nil {
			problem(w, 422, "invalid_alert_channel", err.Error())
			return
		}
		if record.URLCiphertext, err = encryptProviderSecret(s.base, alertURLLabel(id), input.URL); err != nil {
			s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
			return
		}
	} else if !exists {
		problem(w, 422, "invalid_alert_channel", "A new channel needs a URL")
		return
	}
	if input.SigningSecret != "" {
		if record.SecretCiphertext, err = encryptProviderSecret(s.base, alertSecretLabel(id), input.SigningSecret); err != nil {
			s.fail(w, r, 503, "encryption_unavailable", "Control-plane encryption key unavailable", err)
			return
		}
	}
	// Switching away from webhook drops a stored signing secret.
	keepSecret := input.SigningSecret == "" && !input.ClearSigningSecret && input.Channel.Kind == "webhook"
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	c, err := cloneConfig(s.config.Load())
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	replaced := false
	for i := range c.Alerting.Channels {
		if c.Alerting.Channels[i].ID == id {
			c.Alerting.Channels[i], replaced = input.Channel, true
		}
	}
	if !replaced {
		c.Alerting.Channels = append(c.Alerting.Channels, input.Channel)
	}
	if err = c.Validate(); err != nil {
		problem(w, 422, "invalid_alert_channel", err.Error())
		return
	}
	version, err := s.store.UpsertAlertChannel(ctx, record, keepSecret, *input.Version, requestIDOf(r))
	if !s.alertMutationResult(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version, "channel": s.alertChannelView(ctx, input.Channel, store.AlertChannelStats{})})
}

func (s *Server) alertMutationResult(w http.ResponseWriter, ctx context.Context, err error) bool {
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return false
	case errors.Is(err, store.ErrAlertChannelNotFound):
		problem(w, 404, "alert_channel_not_found", "Console alert channel not found")
		return false
	case errors.Is(err, store.ErrAlertNoSecretToRotate):
		problem(w, 409, "no_signing_secret", "The channel has no stored signing secret to rotate; set one first")
		return false
	case err != nil:
		s.failCtx(w, ctx, 503, "storage_unavailable", "Alert channel could not be saved", err)
		return false
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.failCtx(w, ctx, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return false
	}
	return true
}

func (s *Server) deleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	version, err := s.store.DeleteAlertChannelOverride(ctx, r.PathValue("id"), *input.Version, requestIDOf(r))
	if !s.alertMutationResult(w, ctx, err) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"version": version})
}

// testAlertChannel sends one synthetic message now. It is explicit, bounded
// by the shared heavy-operation admission and never touches the outbox.
func (s *Server) testAlertChannel(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, true) {
		return
	}
	var channel *config.AlertChannel
	c := s.current(r)
	for i := range c.Alerting.Channels {
		if c.Alerting.Channels[i].ID == r.PathValue("id") {
			channel = &c.Alerting.Channels[i]
		}
	}
	if channel == nil {
		problem(w, 404, "alert_channel_not_found", "Alert channel not found")
		return
	}
	select {
	case s.heavyLimit <- struct{}{}:
		defer func() { <-s.heavyLimit }()
	default:
		// gateway:problem-policy bounded operation capacity is exhausted
		problem(w, 503, "busy", "Operation capacity is exhausted")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), alertSendTimeout+2*time.Second)
	defer cancel()
	result := s.sendAlert(ctx, c, *channel, alertPayload{Event: "test", DeliveryID: "test:" + channel.ID + ":" + corekit.RandomHex(8)})
	s.log.InfoContext(r.Context(), "alert_channel_test", "request_id", requestIDOf(r), "channel_id", channel.ID, "delivered", result.Delivered, "http_status", result.HTTPStatus, "error_class", result.ErrorClass)
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, result)
}

func (s *Server) listAlertDeliveries(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, false) {
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && status != "pending" && status != "delivered" && status != "failed" {
		problem(w, 400, "invalid_filter", "status must be pending, delivered or failed")
		return
	}
	channel := q.Get("channel_id")
	if channel != "" && !config.ValidAlertChannelID(channel) {
		problem(w, 400, "invalid_filter", "Invalid channel_id")
		return
	}
	limit, offset := 50, 0
	var err error
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil {
			problem(w, 400, "invalid_page", "Invalid limit")
			return
		}
	}
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil {
			problem(w, 400, "invalid_page", "Invalid offset")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListAlertDeliveries(ctx, channel, status, limit+1, offset)
	if errors.Is(err, store.ErrInventoryFilter) {
		problem(w, 400, "invalid_page", "limit must be 1-99 and offset 0-10000")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Alert deliveries unavailable", err)
		return
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "has_more": more, "next_offset": offset + len(items)})
}

func (s *Server) retryAlertDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.alertingReady(w, r, true) {
		return
	}
	channel, alert := r.PathValue("channel"), r.PathValue("alert")
	if !config.ValidAlertChannelID(channel) || alert == "" || len(alert) > 128 {
		problem(w, 400, "invalid_delivery", "Invalid delivery")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	err := s.store.RetryAlertDelivery(ctx, channel, alert, requestIDOf(r))
	if errors.Is(err, store.ErrAlertDeliveryNotFound) {
		problem(w, 409, "delivery_not_failed", "Only failed deliveries can be retried")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Delivery could not be re-queued", err)
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"status": "pending"})
}
