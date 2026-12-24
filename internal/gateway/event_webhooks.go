package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

const eventWebhookTestType = "webhook.test"

type eventWebhookMessage struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	CreatedAt time.Time      `json:"created_at"`
	Data      map[string]any `json:"data"`
}

func (s *Server) encryptEventWebhookURL(endpoint *store.EventWebhookEndpoint, raw string) error {
	target, err := url.Parse(raw)
	if err != nil {
		return err
	}
	endpoint.URLOrigin = target.Scheme + "://" + target.Host
	endpoint.URLCipher, err = encryptProviderSecret(s.base, store.EventWebhookCredentialLabel(endpoint.ID, "url"), raw)
	return err
}

func (s *Server) seedEventWebhooks(ctx context.Context) {
	for _, declaration := range s.base.EventWebhooks.Endpoints {
		if ctx.Err() != nil {
			return
		}
		err := s.seedEventWebhook(ctx, declaration)
		if err != nil && !errors.Is(err, store.ErrConflict) && ctx.Err() == nil {
			s.log.WarnContext(ctx, "event_webhook_bootstrap_failed", "endpoint_id", declaration.ID, "error_class", "endpoint_unavailable")
		}
	}
}

func (s *Server) seedEventWebhook(ctx context.Context, declaration config.EventWebhookDeclaration) error {
	action := "bootstrap"
	endpoint := store.EventWebhookEndpoint{
		ID: declaration.ID, Version: declaration.Version, Events: declaration.Events,
		Enabled: declaration.Enabled == nil || *declaration.Enabled, Source: "yaml",
	}
	var current store.EventWebhookEndpoint
	var err error
	if endpoint.Version == 0 {
		known, err := s.store.EventWebhookEndpointKnown(ctx, endpoint.ID)
		if err != nil || known {
			return err
		}
	} else {
		current, err = s.store.EventWebhookEndpoint(ctx, endpoint.ID)
		if errors.Is(err, store.ErrEventWebhookMissing) {
			return nil
		}
		if err != nil || current.Version != endpoint.Version {
			return err
		}
		action = "configure"
	}
	requestID := "event-webhook-yaml." + endpoint.ID + "." + strconv.FormatInt(endpoint.Version, 10)
	if declaration.Delete {
		_, err := s.store.SaveEventWebhook(ctx, endpoint, "delete", requestID)
		return err
	}
	secret := config.Secret(declaration.SigningSecretEnv)
	if !validEventWebhookSecret(secret) {
		return errors.New("signing secret unavailable")
	}
	urlLabel := store.EventWebhookCredentialLabel(endpoint.ID, "url")
	if raw, _ := decryptProviderSecret(s.base, urlLabel, current.URLCipher); raw != declaration.URL {
		if err := s.encryptEventWebhookURL(&endpoint, declaration.URL); err != nil {
			return err
		}
	}
	secretLabel := store.EventWebhookCredentialLabel(endpoint.ID, "secret")
	if existing, _ := decryptProviderSecret(s.base, secretLabel, current.SecretCipher); existing != secret {
		endpoint.SecretCipher, err = encryptProviderSecret(s.base, secretLabel, secret)
		if err != nil {
			return err
		}
	}
	if endpoint.URLCipher == nil && endpoint.SecretCipher == nil && current.Source == endpoint.Source &&
		current.Enabled == endpoint.Enabled && slices.Equal(current.Events, endpoint.Events) {
		return nil
	}
	_, err = s.store.SaveEventWebhook(ctx, endpoint, action, requestID)
	return err
}

func validEventWebhookSecret(secret string) bool {
	return len(secret) >= 32 && len(secret) <= 256
}

func (s *Server) startEventWebhookDispatcher(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "eventWebhookDispatcher")
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if !s.Panicked() {
				s.runEventWebhookDispatch(ctx)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

func (s *Server) runEventWebhookDispatch(ctx context.Context) {
	if s.store == nil || !s.config.Load().Features[config.EventWebhooksFlag] {
		return
	}
	bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	s.seedEventWebhooks(bounded)
	endpoints, err := s.store.EventWebhookEndpoints(bounded)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "event_webhook_endpoints_unavailable", "error_class", "storage_unavailable")
		}
		return
	}
	ids := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if !endpoint.Enabled {
			continue
		}
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		err := s.store.QueueEventWebhookSources(bounded, endpoint)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "event_webhook_enqueue_failed", "endpoint_id", endpoint.ID, "error_class", "storage_unavailable")
		}
		ids = append(ids, endpoint.ID)
	}
	bounded, cancel = s.backgroundStoreContext(ctx, 5*time.Second)
	due, err := s.store.ClaimEventWebhookDeliveries(bounded, ids, alertBatch, alertLease)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "event_webhook_claim_failed", "error_class", "storage_unavailable")
		}
		return
	}
	for _, d := range due {
		if ctx.Err() != nil {
			return
		}
		s.deliverEventWebhook(ctx, d)
	}
}

func (s *Server) deliverEventWebhook(ctx context.Context, d store.AlertDelivery) {
	bounded, cancel := s.backgroundStoreContext(ctx, alertSendTimeout+5*time.Second)
	defer cancel()
	endpoint, err := s.store.EventWebhookAttemptEndpoint(bounded, d)
	if err != nil && !errors.Is(err, store.ErrEventWebhookMissing) {
		s.log.WarnContext(ctx, "event_webhook_attempt_deferred", "endpoint_id", d.ChannelID, "event_id", d.AlertID)
		return
	}
	c := s.config.Load()
	if err != nil || !c.Features[config.EventWebhooksFlag] {
		if err := s.store.ReleaseEventWebhookClaim(bounded, d); err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "event_webhook_release_failed", "endpoint_id", d.ChannelID, "event_id", d.AlertID)
		}
		return
	}
	// An already queued event can be retried after re-enabling its endpoint.
	// Removing a subscription cancels attempts for that event type.
	result := alertResult{ErrorClass: "subscription_removed", Permanent: true}
	if d.Event == eventWebhookTestType || slices.Contains(endpoint.Events, d.Event) {
		payload, span, sourceErr := s.eventWebhookPayload(bounded, d)
		if sourceErr != nil {
			result = alertResult{ErrorClass: "source_unavailable"}
		} else {
			ctx = telemetry.ContextWithSpan(ctx, span)
			started := time.Now()
			result = s.sendEventWebhook(telemetry.ContextWithSpan(bounded, span), c, endpoint, payload)
			status := result.HTTPStatus
			if status == 0 {
				status = http.StatusBadGateway
			}
			if s.tracer != nil {
				s.tracer.Record(telemetry.Span{Context: span, Name: "event_webhook.deliver", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: span.RequestID})
			}
		}
	}
	finish, cancelFinish := s.backgroundStoreContext(context.WithoutCancel(ctx), alertFinishTimeout)
	defer cancelFinish()
	err = s.store.FinishEventWebhookDelivery(finish, d, result.Delivered, result.Permanent, result.HTTPStatus, result.ErrorClass)
	if err != nil {
		s.log.ErrorContext(ctx, "event_webhook_finish_failed", "endpoint_id", d.ChannelID, "event_id", d.AlertID)
		return
	}
	s.log.InfoContext(ctx, "event_webhook_delivery", "endpoint_id", d.ChannelID, "event_id", d.AlertID, "attempt", d.Attempts, "http_status", result.HTTPStatus, "error_class", result.ErrorClass)
}

func (s *Server) eventWebhookPayload(ctx context.Context, d store.AlertDelivery) (eventWebhookMessage, telemetry.SpanContext, error) {
	source, err := s.store.EventWebhookSource(ctx, d.AlertID)
	payload := eventWebhookMessage{ID: d.AlertID, Type: d.Event, CreatedAt: source.CreatedAt, Data: source.Data}
	for key, value := range payload.Data {
		if text, ok := value.(string); ok {
			payload.Data[key] = redactCredentials(text)
		}
	}
	span := telemetry.NewRoot("00-" + source.TraceID + "-" + source.SpanID + "-01")
	if telemetry.ValidTraceID(source.TraceID) {
		span.TraceID = source.TraceID
	}
	keyID, _ := payload.Data["key_id"].(string)
	team, _ := payload.Data["team"].(string)
	organization, _ := payload.Data["organization"].(string)
	span.Identity = &telemetry.Identity{KeyID: keyID, Team: team, Organization: organization}
	span.RequestID = source.RequestID
	if span.RequestID == "" {
		span.RequestID = "event-webhook." + d.AlertID
	}
	return payload, span, err
}

func (s *Server) sendEventWebhook(ctx context.Context, c *config.Config, endpoint store.EventWebhookEndpoint, payload eventWebhookMessage) alertResult {
	target, err := decryptProviderSecret(s.base, store.EventWebhookCredentialLabel(endpoint.ID, "url"), endpoint.URLCipher)
	if err != nil {
		return alertResult{ErrorClass: "credentials_unavailable"}
	}
	secret, err := decryptProviderSecret(s.base, store.EventWebhookCredentialLabel(endpoint.ID, "secret"), endpoint.SecretCipher)
	if err != nil || !validEventWebhookSecret(secret) {
		return alertResult{ErrorClass: "credentials_unavailable"}
	}
	client, err := s.alertHTTPClient(target)
	if err != nil {
		return alertResult{ErrorClass: "destination_rejected", Permanent: true}
	}
	defer client.CloseIdleConnections()
	body, err := json.Marshal(payload)
	if err != nil {
		return alertResult{ErrorClass: "payload_invalid", Permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return alertResult{ErrorClass: "destination_rejected", Permanent: true}
	}
	corekit.PropagateTrace(ctx, req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "m7gtw-event-webhooks/1")
	req.Header.Set("Idempotency-Key", "event-webhook:"+endpoint.ID+":"+payload.ID)
	req.Header.Set("X-Gateway-Event", payload.Type)
	req.Header.Set("X-Gateway-Signature", alertSignature(c, alertCredentials{Secret: secret}, time.Now().UTC(), body))
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, mcpclient.ErrTrust) {
			return alertResult{ErrorClass: "destination_rejected", Permanent: true}
		}
		if ctx.Err() != nil {
			return alertResult{ErrorClass: "timeout"}
		}
		return alertResult{ErrorClass: "network"}
	}
	return alertHTTPResult(resp)
}

func parseEventWebhookPage(r *http.Request) (limit, offset int, valid bool) {
	limit, offset = 50, 0
	query := r.URL.Query()
	for key, target := range map[string]*int{"limit": &limit, "offset": &offset} {
		if raw := query.Get(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				return 0, 0, false
			}
			*target = n
		}
	}
	return limit, offset, limit >= 1 && limit <= 100 && offset >= 0 && offset <= 10000
}

func (s *Server) recordModelNotListed(ctx context.Context, c *config.Config, version int64, alias string, warning modelListingWarning) {
	if s.store == nil || !c.Features[config.EventWebhooksFlag] {
		return
	}
	detail := map[string]string{
		"provider": redactCredentials(warning.Provider),
		"model":    redactCredentials(warning.Model),
	}
	// One event per listing finding in a published configuration, even if
	// several replicas observe it.
	key := "model-not-listed:" + strconv.FormatInt(version, 10) + ":" + alias + ":" + strconv.Itoa(warning.TargetIndex)
	bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	if err := s.store.RecordAlertEvent(bounded, modelNotListed, redactCredentials(alias), detail, key); err != nil && ctx.Err() == nil {
		s.log.WarnContext(ctx, "event_webhook_model_record_failed", "error_class", "storage_unavailable")
	}
}
