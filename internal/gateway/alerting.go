package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// The lease must outlast a whole sequential batch (alertBatch sends of up to
// alertSendTimeout plus bookkeeping), or another replica could claim a
// delivery that is still being sent.
const (
	alertSendTimeout = 10 * time.Second
	alertBatch       = 10
	alertLease       = 5 * time.Minute
	// alertFinishTimeout bounds recording an attempt's outcome, which runs
	// even after shutdown cancelled the dispatcher.
	alertFinishTimeout = 5 * time.Second
	// alertEventWriteLimit bounds the operational events written at once;
	// alertEventWait bounds how long shutdown waits for them.
	alertEventWriteLimit = 16
	alertEventWait       = 5 * time.Second
)

// alertEventWriters runs the best-effort writes of operational events off
// the request path, at most alertEventWriteLimit at a time, and lets the
// dispatcher wait for them on shutdown. The zero value is ready to use.
type alertEventWriters struct {
	mu      sync.Mutex
	running int
	idle    chan struct{}
}

// start runs fn in the background, or reports false when the limit is
// reached: with the database slow or down, piling up one goroutine per
// event would only grow memory, and the events are best effort.
func (w *alertEventWriters) start(fn func()) bool {
	w.mu.Lock()
	if w.running >= alertEventWriteLimit {
		w.mu.Unlock()
		return false
	}
	w.running++
	w.mu.Unlock()
	go func() {
		defer corekit.RecoverWorker(nil, "alertEventWriter")
		defer w.finish()
		fn()
	}()
	return true
}

func (w *alertEventWriters) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	if w.running == 0 && w.idle != nil {
		close(w.idle)
		w.idle = nil
	}
}

// wait blocks until no write is running or ctx ends, and reports which.
func (w *alertEventWriters) wait(ctx context.Context) bool {
	for {
		w.mu.Lock()
		if w.running == 0 {
			w.mu.Unlock()
			return true
		}
		if w.idle == nil {
			w.idle = make(chan struct{})
		}
		idle := w.idle
		w.mu.Unlock()
		select {
		case <-idle:
		case <-ctx.Done():
			return false
		}
	}
}

func alertURLLabel(id string) string    { return "alert-channel:" + id + ":url" }
func alertSecretLabel(id string) string { return "alert-channel:" + id + ":secret" }

// StartAlertDispatcher moves durable alerts through the outbox. Every replica
// may run it: claims use SKIP LOCKED leases, so a delivery is attempted by one
// replica at a time and retried after a crash.
func (s *Server) StartAlertDispatcher(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	ops := s.startOperationalAlerts(ctx)
	webhooks := s.startEventWebhookDispatcher(ctx)
	go func() {
		defer corekit.RecoverWorker(s.log, "StartAlertDispatcher")
		defer close(done)
		defer func() {
			<-ops
			<-webhooks
		}()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			if !s.Panicked() {
				s.runAlertDispatch(ctx)
			}
			select {
			case <-ctx.Done():
				// Shutdown waits on done after the HTTP drain, so operational
				// events recorded by the last requests are written first.
				// timeout-policy:local shutdown waits on the in-flight event writers, each bounded by the background bound
				wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), alertEventWait)
				if !s.alertEvents.wait(wait) {
					s.log.WarnContext(ctx, "alert_event_writes_abandoned", "error", wait.Err())
				}
				cancel()
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Server) runAlertDispatch(ctx context.Context) {
	c := s.config.Load()
	if !c.Features["alert_channels"] || s.store == nil {
		return
	}
	// Retired signing secrets leave storage once their overlap ends;
	// a failure only delays that, delivery already ignores them.
	purge, cancelPurge := s.backgroundStoreContext(ctx, 5*time.Second)
	if _, err := s.store.PurgeExpiredAlertSigningSecrets(purge); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "alert_signing_secret_purge_failed", "error", err)
	}
	cancelPurge()
	channels := map[string]config.AlertChannel{}
	ids := []string{}
	digestIDs := []string{}
	for _, ch := range c.Alerting.Channels {
		if ch.Disabled {
			continue
		}
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		_, err := s.store.EnqueueAlertDeliveries(bounded, ch.ID, ch.Events)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "alert_enqueue_failed", "channel_id", ch.ID, "error", err)
			}
			continue
		}
		if c.Features["alert_digests"] && ch.Digest != nil && ch.Digest.Enabled {
			bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
			_, err := s.store.EnqueueAlertDigests(bounded, ch.ID, *ch.Digest)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.log.ErrorContext(ctx, "alert_digest_enqueue_failed", "channel_id", ch.ID, "error", err)
			}
			digestIDs = append(digestIDs, ch.ID)
		}
		channels[ch.ID] = ch
		ids = append(ids, ch.ID)
	}
	bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	due, err := s.store.ClaimAlertDeliveriesWithDigests(bounded, ids, digestIDs, alertBatch, alertLease)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.ErrorContext(ctx, "alert_claim_failed", "error", err)
		}
		return
	}
	for _, d := range due {
		if ctx.Err() != nil {
			// Shutting down: the rest keep their lease and are sent after it
			// expires, without spending an attempt here.
			return
		}
		s.deliverAlert(ctx, c, channels[d.ChannelID], d)
	}
}

func (s *Server) deliverAlert(ctx context.Context, c *config.Config, ch config.AlertChannel, d store.AlertDelivery) {
	bounded, cancel := s.backgroundStoreContext(ctx, alertSendTimeout+5*time.Second)
	defer cancel()
	payload, ctx, bounded, err := s.alertSource(ctx, bounded, d)
	if err != nil {
		if ctx.Err() != nil {
			return // shutdown, not a missing source: the lease brings it back
		}
		s.log.WarnContext(ctx, "alert_source_unavailable", "channel_id", d.ChannelID, "alert_id", d.AlertID, "error", err)
		s.finishAlertDelivery(ctx, d, alertResult{ErrorClass: "source_unavailable"})
		return
	}
	started := time.Now()
	result := s.sendAlert(bounded, c, ch, payload)
	s.traceAlertDelivery(bounded, payload, result, started)
	outcome := "retry"
	if result.Delivered {
		outcome = "delivered"
	} else if result.Permanent || d.Attempts >= store.MaxAlertAttempts {
		outcome = "failed"
	}
	s.metrics.AlertDelivery(d.ChannelID, outcome)
	recorded := s.finishAlertDelivery(ctx, d, result)
	s.log.InfoContext(ctx, "alert_delivery", "channel_id", d.ChannelID, "alert_id", d.AlertID, "attempt", d.Attempts, "delivered", result.Delivered, "http_status", result.HTTPStatus, "error_class", result.ErrorClass)
	// Only once the row is recorded failed: an unrecorded failure keeps its
	// lease and the outbox itself sends it again.
	if recorded && outcome == "failed" && !result.Permanent {
		// The outbox spent its attempts on a failure that may heal: the
		// durable queue keeps trying, then holds a dead letter.
		s.spillAlertDelivery(d)
	}
}

// alertSource loads what a delivery sends, with the span of its source.
func (s *Server) alertSource(ctx, bounded context.Context, d store.AlertDelivery) (alertPayload, context.Context, context.Context, error) {
	payload := alertPayload{Event: d.Event, DeliveryID: d.ChannelID + ":" + d.AlertID}
	var err error
	if d.Event == store.AlertDigestEvent {
		var digest store.AlertDigest
		if digest, err = s.store.AlertDigestByID(bounded, d.AlertID); err == nil {
			payload.Digest = &digest
			span := telemetry.NewRoot(digest.Traceparent)
			span.RequestID = digest.RequestID
			ctx = telemetry.ContextWithSpan(ctx, span)
			bounded = telemetry.ContextWithSpan(bounded, span)
		}
	} else if d.Event == "quota_budget_threshold" {
		var alert store.QuotaAlert
		if alert, err = s.store.QuotaAlert(bounded, d.AlertID); err == nil {
			payload.Alert = &alert
		}
	} else {
		var event store.AlertEvent
		if event, err = s.store.AlertEventByID(bounded, d.AlertID); err == nil {
			payload.Operational = &event
			if event.Event == config.MonitorAlertEvent || event.Event == config.MonitorRecoveredEvent {
				// A monitor's event names its transition; the typed body
				// is read from it.
				var notice *monitorNotice
				if notice, err = s.monitorNoticeByEvent(bounded, event); err == nil {
					payload.Monitor = notice
				}
			}
			if event.Event == "key_expiring" || event.Event == "key_expired" {
				span := keyExpiryDeliverySpan(event)
				ctx = telemetry.ContextWithSpan(ctx, span)
				bounded = telemetry.ContextWithSpan(bounded, span)
			}
		}
	}
	return payload, ctx, bounded, err
}

func (s *Server) traceAlertDelivery(bounded context.Context, payload alertPayload, result alertResult, started time.Time) {
	expiryNotice := payload.Operational != nil && (payload.Event == "key_expiring" || payload.Event == "key_expired")
	if payload.Digest != nil || expiryNotice {
		status := result.HTTPStatus
		if status == 0 {
			if result.Delivered {
				status = 200
			} else if result.ErrorClass == "timeout" {
				status = 504
			} else {
				status = 502
			}
		}
		name := "alert.digest.deliver"
		requestID := telemetry.FromContext(bounded).RequestID
		if expiryNotice {
			name = "alert.key_expiry.deliver"
		}
		s.tracer.Record(telemetry.Span{Context: telemetry.FromContext(bounded), Name: name, Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: requestID})
	}
}

// finishAlertDelivery records an attempt's outcome. It must not inherit the
// dispatcher's cancellation: shutdown cancels it while a send may already
// have reached the channel, and an unrecorded delivery is sent again after
// the restart (a duplicate), while an unrecorded failure keeps its lease.
func (s *Server) finishAlertDelivery(ctx context.Context, d store.AlertDelivery, r alertResult) bool {
	finish, cancel := s.backgroundStoreContext(context.WithoutCancel(ctx), alertFinishTimeout)
	defer cancel()
	if err := s.store.FinishAlertDelivery(finish, d, r.Delivered, r.Permanent, r.HTTPStatus, r.ErrorClass); err != nil {
		s.log.ErrorContext(ctx, "alert_finish_failed", "channel_id", d.ChannelID, "alert_id", d.AlertID, "delivered", r.Delivered, "error", err)
		return false
	}
	return true
}

type alertPayload struct {
	Digest     *store.AlertDigest `json:"digest,omitempty"`
	Event      string             `json:"event"`
	DeliveryID string             `json:"delivery_id"`
	SentAt     time.Time          `json:"sent_at"`
	Alert      *store.QuotaAlert  `json:"alert,omitempty"`
	// Operational carries non-ledger events (guardrail blocks, MCP health).
	Operational *store.AlertEvent `json:"operational_event,omitempty"`
	// Monitor is the typed body of evaluation_monitor_alert and
	// evaluation_monitor_recovered.
	Monitor *monitorNotice `json:"monitor,omitempty"`
	Message string         `json:"message"`
}

type alertResult struct {
	Delivered  bool   `json:"delivered"`
	Permanent  bool   `json:"-"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ErrorClass string `json:"error_class,omitempty"`
	LatencyMS  int64  `json:"latency_ms"`
}

func alertText(c *config.Config, p alertPayload) string {
	name := c.Branding.ProductName
	if name == "" {
		name = "m7gtw"
	}
	if p.Digest != nil {
		d := p.Digest
		return fmt.Sprintf("%s: alert digest %s: %d alerts for %s %s, observation window %s to %s. Individual alerts remain available.", name, d.ID, d.AlertCount, d.GroupType, d.GroupID, d.WindowStart.Format(time.RFC3339), d.WindowEnd.Format(time.RFC3339))
	}
	if p.Monitor != nil {
		return monitorText(name, *p.Monitor)
	}
	if p.Operational != nil {
		var detail map[string]string
		_ = json.Unmarshal(p.Operational.Detail, &detail)
		switch p.Operational.Event {
		case "guardrail_blocked":
			return fmt.Sprintf("%s: guardrail %s blocked a request (model %s).", name, p.Operational.Subject, detail["model"])
		case config.AlertRuleEvent:
			owner := ""
			if detail["team"] != "" {
				owner = " (team " + detail["team"] + ")"
			} else if detail["organization"] != "" {
				owner = " (organization " + detail["organization"] + ")"
			}
			if detail["state"] == opsResolved {
				return fmt.Sprintf("%s: alert resolved%s: %s [%s, alert %s].", name, owner, detail["title"], detail["severity"], detail["alert_id"])
			}
			return fmt.Sprintf("%s: %s alert%s: %s [alert %s].", name, detail["severity"], owner, detail["title"], detail["alert_id"])
		case config.RateLimitWouldLimitEvent:
			target := detail["subject"] + " " + detail["subject_id"]
			if detail["model_id"] != "" {
				target += " on " + detail["model_id"]
			}
			return fmt.Sprintf("%s: observe-only rate policy %s (%s) went past its limit of %s requests per %s; the requests were admitted, not refused.", name, p.Operational.Subject, target, detail["limit"], detail["window"])
		case "evaluator_health_changed":
			return fmt.Sprintf("%s: evaluator %s (%s) of team %s is %s (%s).", name, detail["evaluator"], detail["evaluator_id"], detail["team"], detail["state"], detail["reason"])
		case "mcp_health_failed":
			return fmt.Sprintf("%s: MCP server %s failed its health check (%s).", name, p.Operational.Subject, detail["error_class"])
		case "mcp_tool_drift":
			return fmt.Sprintf("%s: MCP server %s lists tools that differ from the reviewed set (%s); review them before they run.", name, p.Operational.Subject, detail["summary"])
		case "key_expiring", "key_expired":
			return fmt.Sprintf("%s: API key %s is %s (expiry %s).", name, p.Operational.Subject, strings.TrimPrefix(p.Operational.Event, "key_"), detail["expires_at"])
		case "key_created":
			return fmt.Sprintf("%s: API key %s (%s) was created in team %s by %s.", name, p.Operational.Subject, detail["alias"], detail["team"], detail["actor"])
		case config.PromptCreatedEvent, config.PromptPublishedEvent, config.PromptDeletedEvent:
			return promptEventText(name, p.Operational.Event, p.Operational.Subject, detail)
		case config.ExperimentFinishedEvent:
			return experimentFinishedText(name, detail)
		case "key_revoked", "key_deleted":
			return fmt.Sprintf("%s: API key %s was %s by %s.", name, p.Operational.Subject, strings.TrimPrefix(p.Operational.Event, "key_"), detail["actor"])
		case store.CustomerBudgetCrossedEvent:
			who := "organization " + detail["org"]
			if detail["level"] != "org" {
				who = detail["level"] + " " + detail["customer_id"] + " of organization " + detail["org"]
			}
			return fmt.Sprintf("%s: customer %s (team %s) reached %s%% of its %s budget: %s of %s USD committed.", name, who, detail["team"], detail["threshold"], detail["budget_period"], detail["committed_usd"], detail["budget_usd"])
		case store.CustomerOverrideRequestedEvent:
			return fmt.Sprintf("%s: %s requests a %s USD override until %s for member %s of customer organization %s (team %s); request %s awaits a decision.", name, detail["requested_by"], detail["budget_usd"], detail["expires_at"], detail["member"], detail["org"], detail["team"], detail["request"])
		case store.CustomerOverrideDecidedEvent:
			return fmt.Sprintf("%s: override request %s for member %s of customer organization %s (team %s) was %s by %s.", name, detail["request"], detail["member"], detail["org"], detail["team"], detail["state"], detail["decided_by"])
		case "model_follow_changed":
			if detail["model"] == "" {
				return fmt.Sprintf("%s: moving model alias %s no longer resolves (was %s, %s); it serves nothing until a model qualifies.", name, p.Operational.Subject, detail["previous_model"], detail["reason"])
			}
			from := detail["previous_model"]
			if from == "" {
				from = "nothing"
			}
			return fmt.Sprintf("%s: moving model alias %s now serves %s (upstream %s on %s), previously %s.", name, p.Operational.Subject, detail["model"], detail["upstream_model"], detail["provider"], from)
		}
		if text, ok := operationalAlertText(name, p.Operational.Event, p.Operational.Subject, detail); ok && detail["replica"] != "" {
			return strings.TrimSuffix(text, ".") + " (replica " + detail["replica"] + ")."
		} else if ok {
			return text
		}
		return fmt.Sprintf("%s: %s for %s.", name, p.Operational.Event, p.Operational.Subject)
	}
	if p.Alert == nil {
		return name + ": test alert. This channel is configured correctly."
	}
	a := p.Alert
	return fmt.Sprintf("%s budget alert: %s %s reached %d%% of its %s budget (%s of %s USD, policy %s, %s).", name, a.Subject, a.SubjectID, a.Threshold, a.Dimension, a.CommittedUSD, a.BudgetUSD, a.PolicyID, a.Basis)
}

// alertBody renders one payload per channel kind. Slack and Teams receive
// plain text; generic webhooks receive the structured event.
func alertBody(c *config.Config, kind string, p alertPayload) ([]byte, error) {
	p.Message = alertText(c, p)
	switch kind {
	case "slack", "teams":
		return json.Marshal(map[string]string{"text": p.Message})
	case "pagerduty":
		summary := p.Message
		if len(summary) > 1024 {
			summary = summary[:1024]
		}
		source := c.Branding.ProductName
		if source == "" {
			source = "m7gtw"
		}
		action, dedup := "trigger", p.DeliveryID
		severity := alertSeverity(p.Event)
		if p.Operational != nil && p.Event == config.AlertRuleEvent {
			// One PagerDuty incident per alert: firing triggers it, a
			// repeat after the cooldown updates it and resolved closes it.
			var detail map[string]string
			_ = json.Unmarshal(p.Operational.Detail, &detail)
			dedup = config.AlertRuleEvent + ":" + detail["alert_id"]
			if detail["state"] == opsResolved {
				action = "resolve"
			}
			if detail["severity"] != "" {
				severity = detail["severity"]
			}
		}
		if p.Monitor != nil {
			// One PagerDuty incident per monitor: warn or alert triggers
			// it (a renotification updates it) and recovered closes it. A
			// test notification is its own incident.
			severity = p.Monitor.Severity
			if p.Monitor.Kind != "test" {
				dedup = monitorAlertSource + ":" + p.Monitor.MonitorID
			}
			if p.Monitor.Kind == "recovered" {
				action = "resolve"
			}
		}
		if p.Operational != nil && slices.Contains(config.OperationalAlertEvents, p.Event) {
			// One PagerDuty incident per condition: firing triggers it and
			// resolved closes it, both under the same key.
			var detail map[string]string
			_ = json.Unmarshal(p.Operational.Detail, &detail)
			dedup = p.Event + ":" + p.Operational.Subject + ":" + detail["replica"]
			if detail["state"] == opsResolved {
				action = "resolve"
			}
		}
		return json.Marshal(map[string]any{"event_action": action, "dedup_key": dedup, "payload": map[string]string{"summary": summary, "source": source, "severity": severity, "component": p.Event}})
	}
	if p.Alert != nil {
		alert := *p.Alert
		alert.AcknowledgedAt, alert.AcknowledgedBy = nil, nil
		p.Alert = &alert
	}
	return json.Marshal(p)
}

// alertCredentials are a channel's decrypted destination and signing
// secrets. Previous is the secret being retired during a rotation overlap;
// PreviousUntil is its database-clock end for a console channel and
// nil for a YAML one, which the operator ends by removing the variable.
type alertCredentials struct {
	Target, Secret, Previous string
	PreviousUntil            *time.Time
}

func (s *Server) alertSecrets(ctx context.Context, ch config.AlertChannel) (alertCredentials, error) {
	if ch.Source != "console" {
		creds := alertCredentials{Target: config.Secret(ch.URLEnv)}
		if ch.SigningSecretEnv != "" {
			creds.Secret = config.Secret(ch.SigningSecretEnv)
		}
		if ch.PreviousSigningSecretEnv != "" && creds.Secret != "" {
			creds.Previous = config.Secret(ch.PreviousSigningSecretEnv)
		}
		if creds.Target == "" {
			return alertCredentials{}, errors.New("credentials_unavailable")
		}
		return creds, nil
	}
	record, err := s.store.AlertChannelSecrets(ctx, ch.ID)
	if err != nil || record == nil {
		return alertCredentials{}, errors.New("credentials_unavailable")
	}
	creds := alertCredentials{}
	if creds.Target, err = decryptProviderSecret(s.base, alertURLLabel(ch.ID), record.URLCiphertext); err != nil {
		return alertCredentials{}, errors.New("credentials_unavailable")
	}
	if len(record.SecretCiphertext) > 0 {
		if creds.Secret, err = decryptProviderSecret(s.base, alertSecretLabel(ch.ID), record.SecretCiphertext); err != nil {
			return alertCredentials{}, errors.New("credentials_unavailable")
		}
	}
	if len(record.PreviousSecretCiphertext) > 0 && creds.Secret != "" {
		// A previous secret that no longer decrypts never blocks delivery: the
		// current signature is still sent and the receiver keeps working.
		if previous, decErr := decryptProviderSecret(s.base, alertSecretLabel(ch.ID), record.PreviousSecretCiphertext); decErr == nil {
			creds.Previous, creds.PreviousUntil = previous, record.PreviousSecretUntil
		}
	}
	return creds, nil
}

// alertSignature returns the X-Gateway-Signature value: one v1 entry for the
// current secret and, during a rotation overlap with
// features.alert_signing_rotation on, a second one for the previous secret,
// so a receiver that holds either secret accepts the delivery.
func alertSignature(c *config.Config, creds alertCredentials, sentAt time.Time, body []byte) string {
	ts := strconv.FormatInt(sentAt.Unix(), 10)
	sign := func(secret string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		return hex.EncodeToString(mac.Sum(nil))
	}
	value := "t=" + ts + ",v1=" + sign(creds.Secret)
	if creds.Previous != "" && creds.Previous != creds.Secret && c.Features["alert_signing_rotation"] {
		value += ",v1=" + sign(creds.Previous)
	}
	return value
}

// alertHTTPClient reuses the MCP egress guard: every DNS answer is checked
// against the boot network policy and the validated address is dialed
// directly, so a rebinding answer cannot redirect delivery to a private host.
func (s *Server) alertHTTPClient(target string) (*http.Client, error) {
	a := s.base.Alerting
	if err := a.ValidateAlertURL(target); err != nil {
		return nil, err
	}
	u, _ := url.Parse(target)
	check := *u
	check.RawQuery, check.ForceQuery = "", false
	origin := u.Scheme + "://" + u.Host
	client, err := mcpclient.NewHTTPClient(check.String(), mcpclient.NetworkPolicy{AllowedOrigins: []string{origin}, AllowedPrivateCIDRs: a.AllowedPrivateCIDRs, AllowLoopbackHTTP: a.AllowLoopbackHTTP})
	if err != nil {
		return nil, err
	}
	client.Timeout = alertSendTimeout // timeout-policy:outbound one webhook delivery to the channel's receiver
	return client, nil
}

func (s *Server) sendAlert(ctx context.Context, c *config.Config, ch config.AlertChannel, p alertPayload) alertResult {
	started := time.Now()
	finish := func(r alertResult) alertResult {
		r.LatencyMS = time.Since(started).Milliseconds()
		return r
	}
	creds, err := s.alertSecrets(ctx, ch)
	target, secret := creds.Target, creds.Secret
	if err != nil {
		return finish(alertResult{ErrorClass: "credentials_unavailable"})
	}
	if ch.Kind == "email" {
		p.SentAt = time.Now().UTC()
		return s.sendEmail(ctx, c, target, p, started)
	}
	client, err := s.alertHTTPClient(target)
	if err != nil {
		return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
	}
	defer client.CloseIdleConnections()
	p.SentAt = time.Now().UTC()
	body, err := alertBody(c, ch.Kind, p)
	if err != nil {
		return finish(alertResult{ErrorClass: "payload_invalid", Permanent: true})
	}
	if ch.Kind == "pagerduty" {
		// The routing key moves from the secret URL into the body.
		endpoint, routingKey, splitErr := config.SplitPagerDutyURL(target)
		if splitErr != nil {
			return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
		}
		var envelope map[string]any
		_ = json.Unmarshal(body, &envelope)
		envelope["routing_key"] = routingKey
		body, _ = json.Marshal(envelope)
		target = endpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
	}
	if ch.Kind == "webhook" && c.Features["alert_webhook_headers"] {
		// The channel's own headers, before the
		// gateway's, which they cannot name.
		for _, h := range ch.Headers {
			value := h.Value
			if h.ValueEnv != "" {
				var ok bool
				if value, ok = alertHeaderEnvValue(c, ch, h); !ok {
					return finish(alertResult{ErrorClass: "credentials_unavailable"})
				}
			}
			req.Header.Set(h.Name, value)
		}
	}
	corekit.PropagateTrace(ctx, req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "m7gtw-alerts/1")
	req.Header.Set("Idempotency-Key", p.DeliveryID)
	req.Header.Set("X-Gateway-Event", p.Event)
	if secret != "" {
		req.Header.Set("X-Gateway-Signature", alertSignature(c, creds, p.SentAt, body))
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, mcpclient.ErrTrust) {
			return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
		}
		if ctx.Err() != nil {
			return finish(alertResult{ErrorClass: "timeout"})
		}
		return finish(alertResult{ErrorClass: "network"})
	}
	return finish(alertHTTPResult(resp))
}

func alertHTTPResult(resp *http.Response) alertResult {
	_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return alertResult{Delivered: true, HTTPStatus: resp.StatusCode}
	case resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500:
		return alertResult{HTTPStatus: resp.StatusCode, ErrorClass: "upstream_retryable"}
	}
	return alertResult{HTTPStatus: resp.StatusCode, ErrorClass: "upstream_rejected", Permanent: true}
}

// recordAlertEvent stores an operational event for subscribed channels. It is
// best effort and off the request path: a storage failure never fails the
// request that triggered it. The dedupe key turns bursts into one alert.
func (s *Server) recordAlertEvent(c *config.Config, event, subject string, detail map[string]string, bucket time.Duration) bool {
	return s.recordAlertEventKey(c, event, subject, detail, event+":"+subject+":"+strconv.FormatInt(time.Now().UTC().Truncate(bucket).Unix(), 10))
}

// recordAlertEventKey is recordAlertEvent with the caller's dedupe key, for
// an event that names its own occurrence (a moving-alias change per control
// version) instead of a time bucket.
func (s *Server) recordAlertEventKey(c *config.Config, event, subject string, detail map[string]string, dedupe string) bool {
	if !c.Features["alert_channels"] || s.store == nil {
		return false
	}
	subscribed := false
	for _, ch := range c.Alerting.Channels {
		for _, e := range ch.Events {
			subscribed = subscribed || (!ch.Disabled && e == event)
		}
	}
	if !subscribed {
		return false
	}
	started := s.alertEvents.start(func() {
		ctx, cancel := s.backgroundStoreContext(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.store.RecordAlertEvent(ctx, event, subject, detail, dedupe); err != nil {
			s.log.Error("alert_event_record_failed", "event", event, "error", err)
		}
	})
	if !started {
		s.log.Warn("alert_event_dropped", "event", event, "error", errAlertEventsBusy)
	}
	return started
}

var errAlertEventsBusy = fmt.Errorf("%d operational event writes already pending", alertEventWriteLimit)

// operationalAlertText renders the events; ok is false for others.
func operationalAlertText(name, event, subject string, d map[string]string) (string, bool) {
	firing := d["state"] == opsFiring
	pick := func(on, off string) string {
		if firing {
			return on
		}
		return off
	}
	switch event {
	case "provider_circuit_open":
		return fmt.Sprintf("%s: circuit breaker for %s %s (%s open destinations).", name, subject, pick("opened", "closed"), d["open_destinations"]), true
	case "provider_error_rate":
		return fmt.Sprintf("%s: provider %s error ratio %s (%s of %s attempts, threshold %s).", name, subject, pick("is high", "recovered"), d["error_ratio"], d["attempts"], d["threshold"]), true
	case "provider_slow":
		return fmt.Sprintf("%s: provider %s p95 latency %s (%s s, threshold %s s).", name, subject, pick("is high", "recovered"), d["p95_seconds"], d["threshold_seconds"]), true
	case "database_down":
		return fmt.Sprintf("%s: %s.", name, pick("a replica could not reach PostgreSQL", "a replica reaches PostgreSQL again")), true
	case "usage_write_failures":
		return fmt.Sprintf("%s: usage records %s (%s in the last interval).", name, pick("are failing to be written", "are being written again"), d["failures"]), true
	case "secret_manager_failures":
		return fmt.Sprintf("%s: %s (%s failing secrets).", name, pick("secret manager refreshes are failing", "secret manager refreshes recovered"), d["failing_secrets"]), true
	case "telemetry_export_drops":
		return fmt.Sprintf("%s: OTLP %s export %s (%s records in the last interval).", name, subject, pick("is dropping records", "stopped dropping records"), d["dropped"]), true
	}
	return "", false
}

func alertSeverity(event string) string {
	switch event {
	case "provider_circuit_open", "provider_error_rate", "database_down", "usage_write_failures":
		return "error"
	case "provider_slow", "secret_manager_failures", "telemetry_export_drops":
		return "warning"
	case "mcp_health_failed":
		return "error"
	case "mcp_tool_drift":
		return "warning"
	case "quota_budget_threshold", "quota_reservation_overrun", "guardrail_blocked", "model_follow_changed", "customer_budget_crossed", "evaluator_health_changed", config.MonitorAlertEvent:
		return "warning"
	}
	return "info"
}

// Only lifecycle notices carry the issuance origin.
func keyExpiryDeliverySpan(event store.AlertEvent) telemetry.SpanContext {
	var detail map[string]string
	_ = json.Unmarshal(event.Detail, &detail)
	request := detail["request_id"]
	if request == "" {
		request = "key-expiry." + event.ID
	}
	return keyLifecycleSpan(store.KeyLifecycleEvent{KeyID: event.Subject, CredentialID: detail["credential_id"], RequestID: request, TraceID: detail["trace_id"], SpanID: detail["span_id"]})
}

// experimentFinishedText is the message of an experiment_finished event.
func experimentFinishedText(name string, d map[string]string) string {
	owner := "team " + d["team"]
	if d["organization"] != "" {
		owner += " (organization " + d["organization"] + ")"
	}
	text := fmt.Sprintf("%s: experiment %s (%s) of %s %s on dataset %s version %s: %s of %s items done, %s failed, in %s ms.", name, d["name"], d["run_id"], owner, d["status"], d["dataset_id"], d["dataset_version"], d["done"], d["items"], d["failed"], d["duration_ms"])
	if d["verdict"] != "" {
		text += " Suite " + d["suite_id"] + ": " + d["verdict"] + "."
	}
	if d["scores"] != "" {
		text += " Scores: " + d["scores"] + "."
	}
	return text
}
