package gateway

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

const eventWebhookManagePermission = "event_webhooks:manage"

func (s *Server) eventWebhooksReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session := r.Context().Value(adminSessionContextKey{}).(adminSession)
	if session.OrganizationID != "" || !effectiveConsolePermissions(session)[eventWebhookManagePermission] {
		problem(w, http.StatusForbidden, "role_forbidden", "Gateway-wide webhook management requires the event_webhooks:manage permission")
		return false
	}
	if !s.current(r).Features[config.EventWebhooksFlag] {
		problem(w, http.StatusNotFound, "feature_disabled", "Event webhooks are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Event webhook storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func (s *Server) listEventWebhooks(w http.ResponseWriter, r *http.Request) {
	if !s.eventWebhooksReady(w, r, false) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.EventWebhookEndpoints(ctx)
	if !s.eventWebhookOperationOK(w, r, err) {
		return
	}
	corekit.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items, "events": config.EventWebhookEvents, "max_endpoints": config.MaxEventWebhookEndpoints, "max_attempts": store.MaxAlertAttempts,
	})
}

func (s *Server) getEventWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.eventWebhooksReady(w, r, false) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidAlertChannelID(id) {
		problem(w, http.StatusBadRequest, "invalid_endpoint", "Invalid endpoint ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	endpoint, err := s.store.EventWebhookEndpoint(ctx, id)
	if s.eventWebhookOperationOK(w, r, err) {
		corekit.WriteJSON(w, http.StatusOK, endpoint)
	}
}

type eventWebhookEndpointInput struct {
	Version *int64   `json:"version"`
	URL     string   `json:"url"`
	Events  []string `json:"events"`
	Enabled *bool    `json:"enabled"`
}

func (s *Server) mutateEventWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.eventWebhooksReady(w, r, true) {
		return
	}
	id := r.PathValue("id")
	if !config.ValidAlertChannelID(id) {
		problem(w, http.StatusBadRequest, "invalid_endpoint", "Invalid endpoint ID")
		return
	}
	var input eventWebhookEndpointInput
	fields := map[string]map[string]bool{"version": nil}
	if r.Method == http.MethodPut {
		fields["url"], fields["events"], fields["enabled"] = nil, nil, nil
	}
	if !decodeCanonicalLimit(w, r, &input, fields, 4<<10) {
		return
	}
	if input.Version == nil || *input.Version < 0 || (*input.Version == 0 && r.Method != http.MethodPut) {
		problem(w, http.StatusBadRequest, "invalid_version", "A valid endpoint version is required")
		return
	}
	endpoint := store.EventWebhookEndpoint{ID: id, Version: *input.Version, Source: "console", Events: input.Events, Enabled: input.Enabled == nil || *input.Enabled}
	var action, secret string
	switch r.Method {
	case http.MethodPut:
		action = "update"
		if endpoint.Version == 0 {
			action, secret = "create", corekit.RandomHex(32)
			if input.URL == "" {
				problem(w, http.StatusUnprocessableEntity, "invalid_endpoint", "A new endpoint requires a URL")
				return
			}
		}
		if err := s.base.Alerting.ValidateEventWebhook(id, input.URL, input.Events); err != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid_endpoint", err.Error())
			return
		}
		if input.URL != "" {
			if err := s.encryptEventWebhookURL(&endpoint, input.URL); err != nil {
				s.fail(w, r, http.StatusServiceUnavailable, "encryption_unavailable", "Control-plane encryption key unavailable", err)
				return
			}
		}
	case http.MethodDelete:
		action = "delete"
	default:
		action, secret = "rotate", corekit.RandomHex(32)
	}
	if secret != "" {
		ciphertext, err := encryptProviderSecret(s.base, store.EventWebhookCredentialLabel(id, "secret"), secret)
		if err != nil {
			s.fail(w, r, http.StatusServiceUnavailable, "encryption_unavailable", "Control-plane encryption key unavailable", err)
			return
		}
		endpoint.SecretCipher = ciphertext
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	// A declared ID is materialized before handling the first operator update.
	// An absent or invalid bootstrap secret must never allow a competing create.
	if endpoint.Version == 0 {
		for _, declared := range s.base.EventWebhooks.Endpoints {
			if declared.ID == id && declared.Version == 0 {
				problem(w, http.StatusConflict, "yaml_owned", "This endpoint ID is reserved by the YAML bootstrap configuration")
				return
			}
		}
	}
	saved, err := s.store.SaveEventWebhook(ctx, endpoint, action, requestIDOf(r))
	if !s.eventWebhookOperationOK(w, r, err) {
		return
	}
	if action == "delete" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	response := struct {
		Endpoint      store.EventWebhookEndpoint `json:"endpoint"`
		SigningSecret string                     `json:"signing_secret,omitempty"`
	}{Endpoint: saved, SigningSecret: secret}
	status := http.StatusOK
	if action == "create" {
		status = http.StatusCreated
	}
	corekit.WriteJSON(w, status, response)
}

func (s *Server) eventWebhookOperationOK(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrEventWebhookMissing):
		problem(w, http.StatusNotFound, "endpoint_not_found", "Webhook endpoint not found")
	case errors.Is(err, store.ErrConflict):
		problem(w, http.StatusConflict, "version_conflict", "Endpoint changed or the ID is already reserved. Reload before saving.")
	case errors.Is(err, store.ErrEventWebhookLimit):
		problem(w, http.StatusConflict, "endpoint_limit", "The gateway supports at most 32 webhook endpoints")
	case errors.Is(err, store.ErrEventWebhookDisabled):
		problem(w, http.StatusConflict, "endpoint_disabled", "Enable the endpoint before sending a delivery")
	case errors.Is(err, store.ErrAlertDeliveryNotFound):
		problem(w, http.StatusConflict, "delivery_not_retryable", "Only failed deliveries to the current destination can be retried")
	default:
		s.fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Event webhook storage unavailable", err)
	}
	return false
}

func (s *Server) listEventWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	if !s.eventWebhooksReady(w, r, false) {
		return
	}
	query := r.URL.Query()
	endpoint, event, status := query.Get("endpoint"), query.Get("event"), query.Get("status")
	limit, offset, valid := parseEventWebhookPage(r)
	if !valid || (endpoint != "" && !config.ValidAlertChannelID(endpoint)) ||
		(event != "" && event != eventWebhookTestType && !slices.Contains(config.EventWebhookEvents, event)) ||
		(status != "" && status != "pending" && status != "delivered" && status != "failed") {
		problem(w, http.StatusBadRequest, "invalid_delivery_filter", "Invalid delivery filter or page")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.ListEventWebhookDeliveries(ctx, endpoint, event, status, limit+1, offset)
	if !s.eventWebhookOperationOK(w, r, err) {
		return
	}
	items := make([]eventWebhookDeliveryView, 0, min(limit, len(rows)))
	for _, d := range rows[:min(limit, len(rows))] {
		items = append(items, eventWebhookDeliveryView{
			EndpointID: d.ChannelID, EventID: d.AlertID, Event: d.Event, Status: d.Status, Attempts: d.Attempts,
			CreatedAt: d.CreatedAt, NextAttemptAt: d.NextAttemptAt, LastHTTPStatus: d.LastHTTPStatus, LastErrorClass: d.LastErrorClass, DeliveredAt: d.DeliveredAt,
		})
	}
	corekit.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "has_more": len(rows) > limit, "next_offset": offset + len(items)})
}

type eventWebhookDeliveryView struct {
	EndpointID     string     `json:"endpoint_id"`
	EventID        string     `json:"event_id"`
	Event          string     `json:"event"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	CreatedAt      time.Time  `json:"created_at"`
	NextAttemptAt  time.Time  `json:"next_attempt_at"`
	LastHTTPStatus *int       `json:"last_http_status,omitempty"`
	LastErrorClass string     `json:"last_error_class,omitempty"`
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
}

func (s *Server) queueEventWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.eventWebhooksReady(w, r, true) {
		return
	}
	id, existing := r.PathValue("id"), r.PathValue("event_id")
	if !config.ValidAlertChannelID(id) || len(existing) > 128 {
		problem(w, http.StatusBadRequest, "invalid_delivery", "Invalid webhook delivery")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	eventID := existing
	var err error
	if existing == "" {
		eventID, err = s.store.QueueEventWebhookTest(ctx, id, requestIDOf(r))
	} else {
		err = s.store.RetryEventWebhook(ctx, id, existing, requestIDOf(r))
	}
	if s.eventWebhookOperationOK(w, r, err) {
		corekit.WriteJSON(w, http.StatusAccepted, map[string]string{"event_id": eventID, "status": "pending"})
	}
}
