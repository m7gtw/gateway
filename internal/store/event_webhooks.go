package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Alert channel IDs start with a letter. This namespace is reserved for the
// event webhook outbox so normal alert APIs and dispatch cannot address it.
const eventWebhookChannelPrefix = "event-webhook:"

var (
	ErrEventWebhookMissing  = errors.New("webhook endpoint not found")
	ErrEventWebhookLimit    = errors.New("webhook endpoint limit reached")
	ErrEventWebhookDisabled = errors.New("webhook endpoint is disabled")
)

type EventWebhookEndpoint struct {
	ID           string   `json:"id"`
	Version      int64    `json:"version"`
	Events       []string `json:"events"`
	Enabled      bool     `json:"enabled"`
	Source       string   `json:"source"`
	URLOrigin    string   `json:"url_origin"`
	URLCipher    []byte   `json:"-"`
	SecretCipher []byte   `json:"-"`
}

func migrateEventWebhooks(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=461)`).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.Exec(ctx, `
CREATE TABLE gateway_event_webhook_endpoints (
 id TEXT PRIMARY KEY CHECK(id ~ '^[a-z][a-z0-9_-]{0,63}$'),
 version BIGINT NOT NULL DEFAULT 1 CHECK(version > 0),
 events TEXT[] NOT NULL CHECK(cardinality(events) BETWEEN 1 AND 8),
 enabled BOOLEAN NOT NULL,
 source TEXT NOT NULL CHECK(source IN ('yaml','console')),
 url_origin TEXT NOT NULL,
 url_ciphertext BYTEA,
 secret_ciphertext BYTEA,
 since TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 deleted_at TIMESTAMPTZ,
 CHECK(deleted_at IS NOT NULL OR (url_ciphertext IS NOT NULL AND secret_ciphertext IS NOT NULL))
);
CREATE TABLE gateway_event_webhook_events (
 id TEXT PRIMARY KEY,
 created_at TIMESTAMPTZ NOT NULL,
 data JSONB NOT NULL CHECK(jsonb_typeof(data)='object'),
 request_id TEXT NOT NULL DEFAULT '',
 trace_id TEXT NOT NULL DEFAULT '',
 span_id TEXT NOT NULL DEFAULT ''
);
INSERT INTO gateway_schema_migrations(version) VALUES(461)`)
	return err
}

const eventWebhookColumns = "id,version,events,enabled,source,url_origin,url_ciphertext,secret_ciphertext"

func scanEventWebhookEndpoint(row pgx.Row) (EventWebhookEndpoint, error) {
	var e EventWebhookEndpoint
	err := row.Scan(&e.ID, &e.Version, &e.Events, &e.Enabled, &e.Source, &e.URLOrigin, &e.URLCipher, &e.SecretCipher)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrEventWebhookMissing
	}
	return e, err
}

func (s *Store) EventWebhookEndpoints(ctx context.Context) ([]EventWebhookEndpoint, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+eventWebhookColumns+` FROM gateway_event_webhook_endpoints WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (EventWebhookEndpoint, error) {
		return scanEventWebhookEndpoint(row)
	})
}

func (s *Store) EventWebhookEndpoint(ctx context.Context, id string) (EventWebhookEndpoint, error) {
	return scanEventWebhookEndpoint(s.pool.QueryRow(ctx, `SELECT `+eventWebhookColumns+` FROM gateway_event_webhook_endpoints WHERE id=$1 AND deleted_at IS NULL`, id))
}

func (s *Store) EventWebhookEndpointKnown(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_event_webhook_endpoints WHERE id=$1)`, id).Scan(&exists)
	return exists, err
}

// SaveEventWebhook applies a per-endpoint CAS. Version zero creates a new ID.
// A deleted ID remains reserved for its delivery history and YAML bootstrap.
func (s *Store) SaveEventWebhook(ctx context.Context, endpoint EventWebhookEndpoint, action, requestID string) (EventWebhookEndpoint, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EventWebhookEndpoint{}, err
	}
	defer tx.Rollback(ctx)
	var saved EventWebhookEndpoint
	if endpoint.Version == 0 {
		// The shared control lock serializes the endpoint limit across creations.
		var version int64
		if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
			return saved, err
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_event_webhook_endpoints WHERE deleted_at IS NULL`).Scan(&count); err != nil {
			return saved, err
		}
		if count >= config.MaxEventWebhookEndpoints {
			return saved, ErrEventWebhookLimit
		}
		saved, err = scanEventWebhookEndpoint(tx.QueryRow(ctx, `
INSERT INTO gateway_event_webhook_endpoints(id,events,enabled,source,url_origin,url_ciphertext,secret_ciphertext)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING RETURNING `+eventWebhookColumns,
			endpoint.ID, endpoint.Events, endpoint.Enabled, endpoint.Source, endpoint.URLOrigin, endpoint.URLCipher, endpoint.SecretCipher))
	} else {
		switch action {
		case "delete":
			saved, err = scanEventWebhookEndpoint(tx.QueryRow(ctx, `
UPDATE gateway_event_webhook_endpoints SET enabled=false,deleted_at=clock_timestamp(),url_ciphertext=NULL,secret_ciphertext=NULL,version=version+1
WHERE id=$1 AND version=$2 AND deleted_at IS NULL RETURNING `+eventWebhookColumns, endpoint.ID, endpoint.Version))
		case "rotate":
			saved, err = scanEventWebhookEndpoint(tx.QueryRow(ctx, `
UPDATE gateway_event_webhook_endpoints SET secret_ciphertext=$3,source='console',version=version+1
WHERE id=$1 AND version=$2 AND deleted_at IS NULL RETURNING `+eventWebhookColumns, endpoint.ID, endpoint.Version, endpoint.SecretCipher))
		default:
			saved, err = scanEventWebhookEndpoint(tx.QueryRow(ctx, `
UPDATE gateway_event_webhook_endpoints SET events=$3,enabled=$4,source=$7,url_origin=COALESCE(NULLIF($5,''),url_origin),
url_ciphertext=COALESCE($6,url_ciphertext),secret_ciphertext=COALESCE($8,secret_ciphertext),since=CASE WHEN $6::bytea IS NULL THEN since ELSE clock_timestamp() END,version=version+1
WHERE id=$1 AND version=$2 AND deleted_at IS NULL RETURNING `+eventWebhookColumns,
				endpoint.ID, endpoint.Version, endpoint.Events, endpoint.Enabled, endpoint.URLOrigin, endpoint.URLCipher, endpoint.Source, endpoint.SecretCipher))
		}
	}
	if errors.Is(err, ErrEventWebhookMissing) {
		return saved, ErrConflict
	}
	if err != nil {
		return saved, err
	}
	if action == "delete" || (endpoint.Version > 0 && endpoint.URLCipher != nil) {
		if _, err := tx.Exec(ctx, `
UPDATE gateway_alert_deliveries SET status='failed',last_error_class='destination_changed',updated_at=clock_timestamp()
WHERE channel_id=$1 AND status<>'delivered'`, eventWebhookChannelID(endpoint.ID)); err != nil {
			return saved, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)
SELECT $1,$2,$3,$4,version FROM gateway_control_state WHERE id=1`, "event_webhook."+action, endpoint.ID, auditActor(ctx), requestID); err != nil {
		return saved, err
	}
	return saved, tx.Commit(ctx)
}

// EventWebhookCredentialLabel binds ciphertext to its endpoint and field.
func EventWebhookCredentialLabel(id, field string) string {
	return eventWebhookChannelPrefix + id + ":" + field
}

func eventWebhookChannelID(id string) string {
	return eventWebhookChannelPrefix + id
}

// QueueEventWebhookSources projects only supported durable records. Taking a
// shared lock on the endpoint fences changes to its URL and subscriptions.
func (s *Store) QueueEventWebhookSources(ctx context.Context, endpoint EventWebhookEndpoint) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM gateway_event_webhook_endpoints
WHERE id=$1 AND version=$2 AND enabled AND deleted_at IS NULL FOR SHARE`, endpoint.ID, endpoint.Version).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// The same event can feed several endpoints. Every endpoint visits the
	// event kinds in the same order when locking snapshots.
	for _, event := range config.EventWebhookEvents {
		if !slices.Contains(endpoint.Events, event) {
			continue
		}
		source, match := "gateway_alert_events e", "e.event=$4"
		eventID, created := "e.id", "e.created_at"
		data, request, trace, span := "'{}'::jsonb", "''", "''", "''"
		internalName := event
		switch event {
		case "key.created", "key.revoked":
			source, match = "gateway_identity_audit e", "e.action=$4"
			eventID, created = "'identity-audit:'||e.id::text", "e.occurred_at"
			data, request = "jsonb_build_object('key_id',e.target_id)", "e.request_id"
			internalName = "key.create"
			if event == "key.revoked" {
				internalName = "key.revoke"
			}
		case "key.expired":
			internalName = "webhook_key_expired"
			data = "jsonb_build_object('key_id',e.subject,'team',e.detail->>'team','expires_at',e.detail->>'expires_at')"
			request, trace, span = "e.detail->>'request_id'", "e.detail->>'trace_id'", "e.detail->>'span_id'"
		case "budget.threshold":
			source, match = "gateway_quota_alerts e", "$4<>''"
			data = "jsonb_build_object('policy_id',e.policy_id,'subject',e.subject,'subject_id',e.subject_id,'dimension',e.dimension,'threshold',e.threshold,'basis',e.basis)"
			request, trace = "e.request_id", "e.trace_id"
		case "provider.unhealthy", "provider.recovered":
			match = "e.event='webhook_provider_circuit' AND e.detail->>'state'=$4"
			data = "jsonb_build_object('provider',split_part(e.subject,'/',1),'target',e.subject,'replica',e.detail->>'replica')"
			internalName = "firing"
			if event == "provider.recovered" {
				internalName = "resolved"
			}
		case "model.not_listed":
			internalName = "model_not_listed"
			data = "jsonb_build_object('alias',e.subject,'provider',e.detail->>'provider','model',e.detail->>'model')"
		case "alert.fired":
			source, match = "gateway_alerts e", "e.source=$4 AND e.last_seen_at>=w.since"
			created, internalName = "e.first_seen_at", "rule"
			data = "jsonb_build_object('alert_id',e.id,'rule_id',e.rule_id,'scope',e.scope,'team',e.team_id,'organization',e.organization_id)"
		}
		query := fmt.Sprintf(`
WITH sources AS MATERIALIZED (
 SELECT %[1]s AS id,%[4]s AS created_at,%[5]s AS data,
 COALESCE(%[6]s,'') AS request_id,COALESCE(%[7]s,'') AS trace_id,COALESCE(%[8]s,'') AS span_id
 FROM %[2]s JOIN gateway_event_webhook_endpoints w ON w.id=$3
 WHERE %[3]s AND %[4]s>=GREATEST(w.since,now()-interval '7 days')
 AND NOT EXISTS(SELECT 1 FROM gateway_alert_deliveries d WHERE d.channel_id=$1 AND d.alert_id=%[1]s)
 ORDER BY %[4]s,%[1]s LIMIT 100
), snapshots AS (
 INSERT INTO gateway_event_webhook_events(id,created_at,data,request_id,trace_id,span_id)
 SELECT id,created_at,data,request_id,trace_id,span_id FROM sources ORDER BY created_at,id ON CONFLICT DO NOTHING
)
INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event)
SELECT $1,id,$2 FROM sources ORDER BY created_at,id ON CONFLICT DO NOTHING`, eventID, source, match, created, data, request, trace, span)
		if _, err := tx.Exec(ctx, query, eventWebhookChannelID(id), event, id, internalName); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) QueueEventWebhookTest(ctx context.Context, id, requestID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	endpoint, err := scanEventWebhookEndpoint(tx.QueryRow(ctx, `SELECT `+eventWebhookColumns+` FROM gateway_event_webhook_endpoints
WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, id))
	if err != nil {
		return "", err
	}
	if !endpoint.Enabled {
		return "", ErrEventWebhookDisabled
	}
	digest := sha256.Sum256([]byte(id + ":" + requestID))
	eventID := "webhook-test:" + hex.EncodeToString(digest[:])
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_event_webhook_events(id,created_at,data,request_id)
VALUES($1,clock_timestamp(),'{}'::jsonb,$2) ON CONFLICT DO NOTHING`, eventID, requestID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event)
VALUES($1,$2,'webhook.test') ON CONFLICT DO NOTHING`, eventWebhookChannelID(id), eventID); err != nil {
		return "", err
	}
	return eventID, tx.Commit(ctx)
}

func (s *Store) RetryEventWebhook(ctx context.Context, id, eventID, requestID string) error {
	return s.retryAlertDelivery(ctx, eventWebhookChannelID(id), eventID, requestID, true)
}

func (s *Store) ClaimEventWebhookDeliveries(ctx context.Context, endpoints []string, limit int, lease time.Duration) ([]AlertDelivery, error) {
	channels := make([]string, 0, len(endpoints))
	for _, id := range endpoints {
		channels = append(channels, eventWebhookChannelID(id))
	}
	deliveries, err := s.ClaimAlertDeliveries(ctx, channels, limit, lease)
	for i := range deliveries {
		deliveries[i].ChannelID = strings.TrimPrefix(deliveries[i].ChannelID, eventWebhookChannelPrefix)
	}
	return deliveries, err
}

func (s *Store) ListEventWebhookDeliveries(ctx context.Context, endpoint, event, status string, limit, offset int) ([]AlertDelivery, error) {
	rows, err := s.pool.Query(ctx, `
SELECT substring(channel_id from length($1::text)+1),alert_id,event,status,attempts,next_attempt_at,last_http_status,
 COALESCE(last_error_class,''),created_at,delivered_at,NULL::jsonb
FROM gateway_alert_deliveries
WHERE starts_with(channel_id,$1) AND ($2='' OR channel_id=$1||$2) AND ($3='' OR event=$3) AND ($4='' OR status=$4)
ORDER BY created_at DESC,channel_id,alert_id LIMIT $5 OFFSET $6`, eventWebhookChannelPrefix, endpoint, event, status, limit, offset)
	if err != nil {
		return nil, err
	}
	return scanAlertDeliveries(rows)
}

// EventWebhookAttemptEndpoint checks the current destination against the
// claimed row. Editing a URL or deleting an endpoint invalidates old claims.
func (s *Store) EventWebhookAttemptEndpoint(ctx context.Context, d AlertDelivery) (EventWebhookEndpoint, error) {
	return scanEventWebhookEndpoint(s.pool.QueryRow(ctx, `
SELECT w.id,w.version,w.events,w.enabled,w.source,w.url_origin,w.url_ciphertext,w.secret_ciphertext
FROM gateway_event_webhook_endpoints w JOIN gateway_alert_deliveries d ON d.channel_id=$1 AND d.alert_id=$2
WHERE w.id=$3 AND w.enabled AND w.deleted_at IS NULL AND d.status='pending' AND d.attempts=$4 AND d.next_attempt_at=$5`,
		eventWebhookChannelID(d.ChannelID), d.AlertID, d.ChannelID, d.Attempts, d.NextAttemptAt))
}

func (s *Store) ReleaseEventWebhookClaim(ctx context.Context, d AlertDelivery) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_alert_deliveries
SET attempts=attempts-1,next_attempt_at=clock_timestamp()
WHERE channel_id=$1 AND alert_id=$2 AND status='pending' AND attempts=$3 AND next_attempt_at=$4`,
		eventWebhookChannelID(d.ChannelID), d.AlertID, d.Attempts, d.NextAttemptAt)
	return err
}

func (s *Store) FinishEventWebhookDelivery(ctx context.Context, d AlertDelivery, delivered, permanent bool, status int, class string) error {
	d.ChannelID = eventWebhookChannelID(d.ChannelID)
	return s.FinishAlertDelivery(ctx, d, delivered, permanent, status, class)
}

type EventWebhookSource struct {
	Data                       map[string]any
	CreatedAt                  time.Time
	RequestID, TraceID, SpanID string
}

func (s *Store) EventWebhookSource(ctx context.Context, id string) (EventWebhookSource, error) {
	var event EventWebhookSource
	err := s.pool.QueryRow(ctx, `SELECT data,created_at,request_id,trace_id,span_id FROM gateway_event_webhook_events WHERE id=$1`, id).
		Scan(&event.Data, &event.CreatedAt, &event.RequestID, &event.TraceID, &event.SpanID)
	return event, err
}
