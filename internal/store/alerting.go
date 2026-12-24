package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var (
	ErrAlertChannelNotFound  = controlrepo.ErrAlertChannelNotFound
	ErrAlertNoSecretToRotate = controlrepo.ErrAlertNoSecretToRotate
	ErrAlertDeliveryNotFound = errors.New("alert delivery not found or not failed")
)

// AlertChannelRecord is a console channel override. Ciphertexts are opaque
// to the store; the gateway encrypts and decrypts them.
type AlertChannelRecord = controlrepo.AlertChannelRecord

type AlertDelivery struct {
	Digest         *AlertDigestSummary `json:"digest,omitempty"`
	ChannelID      string              `json:"channel_id"`
	AlertID        string              `json:"alert_id"`
	Event          string              `json:"event"`
	Status         string              `json:"status"`
	Attempts       int                 `json:"attempts"`
	NextAttemptAt  time.Time           `json:"next_attempt_at"`
	LastHTTPStatus *int                `json:"last_http_status,omitempty"`
	LastErrorClass string              `json:"last_error_class,omitempty"`
	CreatedAt      time.Time           `json:"created_at"`
	DeliveredAt    *time.Time          `json:"delivered_at,omitempty"`
}

type AlertChannelStats struct {
	Pending       int64      `json:"pending"`
	Delivered     int64      `json:"delivered"`
	Failed        int64      `json:"failed"`
	LastDelivered *time.Time `json:"last_delivered_at,omitempty"`
}

// MaxAlertAttempts bounds retries; after it the delivery is failed and only
// an explicit retry re-queues it.
const MaxAlertAttempts = 8

func migrateAlerting(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=42)`).Scan(&exists); e != nil {
		return e
	}
	if exists {
		return nil
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_alert_channel_overrides(id TEXT PRIMARY KEY,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=8192),url_ciphertext BYTEA NOT NULL,secret_ciphertext BYTEA,updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_alert_channel_cursors(channel_id TEXT PRIMARY KEY,since TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE TABLE gateway_alert_deliveries(channel_id TEXT NOT NULL,alert_id TEXT NOT NULL,event TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN('pending','delivered','failed')),attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts>=0),next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),last_http_status INTEGER,last_error_class TEXT,created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),delivered_at TIMESTAMPTZ,updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),PRIMARY KEY(channel_id,alert_id));
CREATE INDEX gateway_alert_deliveries_due ON gateway_alert_deliveries(next_attempt_at) WHERE status='pending';
CREATE INDEX gateway_alert_deliveries_recent ON gateway_alert_deliveries(created_at DESC,channel_id,alert_id);
INSERT INTO gateway_schema_migrations(version) VALUES(42)`)
	return e
}

func alertChannelOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.AlertChannel, error) {
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_alert_channel_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]config.AlertChannel{}
	for rows.Next() {
		var id string
		var raw []byte
		var ch config.AlertChannel
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &ch); err != nil {
			return nil, err
		}
		if ch.ID != id {
			return nil, fmt.Errorf("alert channel override ID mismatch: %s", id)
		}
		out[id] = ch
	}
	return out, rows.Err()
}

// AlertChannelSecrets returns the encrypted URL and signing secret of a
// console channel, or nil when the channel is declared in YAML only.
func (s *Store) AlertChannelSecrets(ctx context.Context, id string) (*AlertChannelRecord, error) {
	r := AlertChannelRecord{}
	// An overlap is judged on the database clock, so every replica stops
	// signing with a retired secret at the same instant.
	err := s.pool.QueryRow(ctx, `SELECT url_ciphertext,secret_ciphertext,CASE WHEN previous_secret_expires_at>clock_timestamp() THEN previous_secret_ciphertext END,CASE WHEN previous_secret_expires_at>clock_timestamp() THEN previous_secret_expires_at END FROM gateway_alert_channel_overrides WHERE id=$1`, id).Scan(&r.URLCiphertext, &r.SecretCiphertext, &r.PreviousSecretCiphertext, &r.PreviousSecretUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

func (s *Store) controlMutation(ctx context.Context, expected int64, requestID, action, target string, apply func(pgx.Tx) error) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	if err = apply(tx); err != nil {
		return version, err
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, target, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}

// UpsertAlertChannel stores a console channel. A nil URL ciphertext keeps the
// stored one (the editor does not have to retype the secret); keepSecret does
// the same for the signing secret.
func (s *Store) UpsertAlertChannel(ctx context.Context, r AlertChannelRecord, keepSecret bool, expected int64, requestID string) (int64, error) {
	ch := r.Channel
	ch.Source = ""
	body, err := json.Marshal(ch)
	if err != nil {
		return 0, err
	}
	if r.RotateSecret && (r.SecretCiphertext == nil || r.RotateOverlap <= 0) {
		return 0, errors.New("alert secret rotation needs a new secret and an overlap")
	}
	action := "alert_channel.upsert"
	switch {
	case r.RotateSecret:
		action = "alert_channel.rotate_signing_secret"
	case r.EndOverlap:
		action = "alert_channel.end_signing_overlap"
	}
	return s.controlMutation(ctx, expected, requestID, action, ch.ID, func(tx pgx.Tx) error {
		if r.RotateSecret {
			// The stored secret becomes the previous one before the new one is
			// written; a second rotation retires the older previous secret.
			tag, err := tx.Exec(ctx, `UPDATE gateway_alert_channel_overrides SET previous_secret_ciphertext=secret_ciphertext,previous_secret_expires_at=clock_timestamp()+$2*interval '1 microsecond' WHERE id=$1 AND secret_ciphertext IS NOT NULL`, ch.ID, r.RotateOverlap.Microseconds())
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrAlertNoSecretToRotate
			}
		} else {
			// Any other change of the secret drops the previous one; an
			// expired previous secret is dropped on every write as well.
			if _, err := tx.Exec(ctx, `UPDATE gateway_alert_channel_overrides SET previous_secret_ciphertext=NULL,previous_secret_expires_at=NULL WHERE id=$1 AND ($2 OR previous_secret_expires_at<=clock_timestamp())`, ch.ID, !keepSecret || r.EndOverlap); err != nil {
				return err
			}
		}
		if r.URLCiphertext == nil {
			tag, err := tx.Exec(ctx, `UPDATE gateway_alert_channel_overrides SET body=$2,secret_ciphertext=CASE WHEN $4 THEN secret_ciphertext ELSE $3 END,updated_at=now() WHERE id=$1`, ch.ID, body, r.SecretCiphertext, keepSecret)
			if err == nil && tag.RowsAffected() == 0 {
				return ErrAlertChannelNotFound
			}
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO gateway_alert_channel_overrides(id,body,url_ciphertext,secret_ciphertext,updated_at) VALUES($1,$2,$3,$4,now()) ON CONFLICT(id) DO UPDATE SET body=EXCLUDED.body,url_ciphertext=EXCLUDED.url_ciphertext,secret_ciphertext=CASE WHEN $5 THEN gateway_alert_channel_overrides.secret_ciphertext ELSE EXCLUDED.secret_ciphertext END,updated_at=now()`, ch.ID, body, r.URLCiphertext, r.SecretCiphertext, keepSecret)
		return err
	})
}

// DeleteAlertChannelOverride removes a console channel; delivery history is
// kept for audit.
func (s *Store) DeleteAlertChannelOverride(ctx context.Context, id string, expected int64, requestID string) (int64, error) {
	return s.controlMutation(ctx, expected, requestID, "alert_channel.delete", id, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_alert_channel_overrides WHERE id=$1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrAlertChannelNotFound
		}
		return err
	})
}

// EnqueueAlertDeliveries records the channel's start cursor on first sight
// and queues each newer quota alert once. A new channel never receives the
// backlog that existed before it.
func (s *Store) EnqueueAlertDeliveries(ctx context.Context, channelID string, events []string) (int64, error) {
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_channel_cursors(channel_id) VALUES($1) ON CONFLICT DO NOTHING`, channelID); err != nil {
		return 0, err
	}
	var total int64
	for _, event := range events {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return total, err
		}
		n, err := enqueueAlertEventDeliveriesTx(ctx, tx, channelID, event)
		if err == nil {
			err = tx.Commit(ctx)
		}
		_ = tx.Rollback(ctx)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// An event's detail is final once any channel queues it. Lock the event
// before creating deliveries, sharing the fold's lock. One transaction per
// event type avoids retaining locks across differently ordered channel lists.
func enqueueAlertEventDeliveriesTx(ctx context.Context, tx pgx.Tx, channelID, event string) (int64, error) {
	if event == config.AlertRuleEvent || event == config.MonitorAlertEvent || event == config.MonitorRecoveredEvent {
		// An alert of a rule goes only to the channels that rule names
		// (RaiseAlert queues them), and a monitor's event only to the
		// monitor's channels (FinishMonitor queues them); subscribing
		// makes a channel selectable.
		return 0, nil
	}
	if event == "quota_budget_threshold" {
		tag, err := tx.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event)
SELECT $1,a.id,'quota_budget_threshold' FROM gateway_quota_alerts a JOIN gateway_alert_channel_cursors c ON c.channel_id=$1
WHERE a.created_at>=c.since AND a.created_at>now()-interval '7 days'
AND NOT EXISTS(SELECT 1 FROM gateway_alert_deliveries d WHERE d.channel_id=$1 AND d.alert_id=a.id)
ORDER BY a.created_at,a.id LIMIT 500 ON CONFLICT DO NOTHING`, channelID)
		return tag.RowsAffected(), err
	}
	rows, err := tx.Query(ctx, `SELECT e.id FROM gateway_alert_events e JOIN gateway_alert_channel_cursors c ON c.channel_id=$1
WHERE e.event=$2 AND e.created_at>=c.since AND e.created_at>now()-interval '7 days'
AND NOT EXISTS(SELECT 1 FROM gateway_alert_deliveries d WHERE d.channel_id=$1 AND d.alert_id=e.id)
ORDER BY e.created_at,e.id LIMIT 500 FOR UPDATE OF e`, channelID, event)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event)
SELECT $1,id,event FROM gateway_alert_events WHERE id=ANY($2::text[]) ON CONFLICT DO NOTHING`, channelID, ids)
	return tag.RowsAffected(), err
}

// ClaimAlertDeliveries leases due deliveries for enabled channels across
// replicas with SKIP LOCKED; the lease is the next attempt time, so a crashed
// sender is retried after it expires.
func (s *Store) ClaimAlertDeliveries(ctx context.Context, channels []string, limit int, lease time.Duration) ([]AlertDelivery, error) {
	return s.ClaimAlertDeliveriesWithDigests(ctx, channels, nil, limit, lease)
}

// Digest channels are admitted separately before leasing, so disabling the
// digest flag/policy never spends an attempt on a retained summary.
func (s *Store) ClaimAlertDeliveriesWithDigests(ctx context.Context, channels, digestChannels []string, limit int, lease time.Duration) ([]AlertDelivery, error) {
	if len(channels) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `UPDATE gateway_alert_deliveries d SET attempts=d.attempts+1,next_attempt_at=clock_timestamp()+$3::interval,updated_at=clock_timestamp() FROM (SELECT channel_id,alert_id FROM gateway_alert_deliveries WHERE status='pending' AND next_attempt_at<=clock_timestamp() AND channel_id=ANY($1) AND (event<>'alert_digest' OR channel_id=ANY($4::text[])) ORDER BY next_attempt_at LIMIT $2 FOR UPDATE SKIP LOCKED) due WHERE d.channel_id=due.channel_id AND d.alert_id=due.alert_id RETURNING d.channel_id,d.alert_id,d.event,d.status,d.attempts,d.next_attempt_at,d.last_http_status,COALESCE(d.last_error_class,''),d.created_at,d.delivered_at,`+alertDigestSummarySQL+``, channels, limit, fmt.Sprintf("%d milliseconds", lease.Milliseconds()), digestChannels)
	if err != nil {
		return nil, err
	}
	return scanAlertDeliveries(rows)
}

func scanAlertDeliveries(rows pgx.Rows) ([]AlertDelivery, error) {
	defer rows.Close()
	out := []AlertDelivery{}
	for rows.Next() {
		var d AlertDelivery
		var digest []byte
		if err := rows.Scan(&d.ChannelID, &d.AlertID, &d.Event, &d.Status, &d.Attempts, &d.NextAttemptAt, &d.LastHTTPStatus, &d.LastErrorClass, &d.CreatedAt, &d.DeliveredAt, &digest); err != nil {
			return nil, err
		}
		if len(digest) > 0 {
			d.Digest = &AlertDigestSummary{}
			if err := json.Unmarshal(digest, d.Digest); err != nil {
				return nil, err
			}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// QuotaAlert loads one alert for a delivery payload.
func (s *Store) QuotaAlert(ctx context.Context, id string) (QuotaAlert, error) {
	var v QuotaAlert
	var committed, budget int64
	err := s.pool.QueryRow(ctx, `SELECT id,policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id,created_at,acknowledged_at,acknowledged_by FROM gateway_quota_alerts WHERE id=$1`, id).Scan(&v.ID, &v.PolicyID, &v.Subject, &v.SubjectID, &v.Dimension, &v.WindowStart, &v.Threshold, &committed, &budget, &v.Basis, &v.RequestID, &v.TraceID, &v.CreatedAt, &v.AcknowledgedAt, &v.AcknowledgedBy)
	v.CommittedUSD, v.BudgetUSD = config.QuotaUSD(committed), config.QuotaUSD(budget)
	return v, err
}

// FinishAlertDelivery records one attempt. Retryable failures back off
// exponentially (30 s doubling, capped at 1 h) until MaxAlertAttempts.
func (s *Store) FinishAlertDelivery(ctx context.Context, d AlertDelivery, delivered, permanent bool, httpStatus int, errorClass string) error {
	var status *int
	if httpStatus > 0 {
		status = &httpStatus
	}
	if delivered {
		_, err := s.pool.Exec(ctx, `UPDATE gateway_alert_deliveries SET status='delivered',delivered_at=clock_timestamp(),last_http_status=$3,last_error_class=NULL,updated_at=clock_timestamp() WHERE channel_id=$1 AND alert_id=$2 AND status='pending' AND (NOT starts_with(channel_id,$4) OR next_attempt_at=$5)`, d.ChannelID, d.AlertID, status, eventWebhookChannelPrefix, d.NextAttemptAt)
		return err
	}
	if permanent || d.Attempts >= MaxAlertAttempts {
		_, err := s.pool.Exec(ctx, `UPDATE gateway_alert_deliveries SET status='failed',last_http_status=$3,last_error_class=$4,updated_at=clock_timestamp() WHERE channel_id=$1 AND alert_id=$2 AND status='pending' AND (NOT starts_with(channel_id,$5) OR next_attempt_at=$6)`, d.ChannelID, d.AlertID, status, errorClass, eventWebhookChannelPrefix, d.NextAttemptAt)
		return err
	}
	backoff := 30 * time.Second << (d.Attempts - 1)
	if backoff > time.Hour || backoff <= 0 {
		backoff = time.Hour
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_alert_deliveries SET next_attempt_at=clock_timestamp()+$5::interval,last_http_status=$3,last_error_class=$4,updated_at=clock_timestamp() WHERE channel_id=$1 AND alert_id=$2 AND status='pending' AND (NOT starts_with(channel_id,$6) OR next_attempt_at=$7)`, d.ChannelID, d.AlertID, status, errorClass, fmt.Sprintf("%d milliseconds", backoff.Milliseconds()), eventWebhookChannelPrefix, d.NextAttemptAt)
	return err
}

// RedeliverFailedAlert runs send for a delivery the outbox gave up on, while
// holding its row (the alert_delivery queue). A row that is no longer
// failed (retried by hand, or already redelivered) is not sent again:
// found is false. A manual retry waits for the lock, then finds the row
// delivered or still failed, so the two never send the same delivery at
// once. A delivered send marks the row delivered in the same transaction.
func (s *Store) RedeliverFailedAlert(ctx context.Context, channelID, alertID string, send func() (delivered bool, httpStatus int)) (found bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var one int
	err = tx.QueryRow(ctx, `SELECT 1 FROM gateway_alert_deliveries WHERE channel_id=$1 AND alert_id=$2 AND status='failed' FOR UPDATE`, channelID, alertID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	delivered, httpStatus := send()
	if !delivered {
		return true, nil
	}
	var status *int
	if httpStatus > 0 {
		status = &httpStatus
	}
	// The send reached the channel: record it even if the attempt's
	// context ended meanwhile.
	record := context.WithoutCancel(ctx)
	if _, err = tx.Exec(record, `UPDATE gateway_alert_deliveries SET status='delivered',delivered_at=clock_timestamp(),last_http_status=$3,last_error_class=NULL,updated_at=clock_timestamp() WHERE channel_id=$1 AND alert_id=$2`, channelID, alertID, status); err != nil {
		return true, err
	}
	return true, tx.Commit(record)
}

// RetryAlertDelivery re-queues a failed delivery after an explicit request.
func (s *Store) RetryAlertDelivery(ctx context.Context, channelID, alertID, requestID string) error {
	if strings.HasPrefix(channelID, eventWebhookChannelPrefix) {
		return ErrAlertDeliveryNotFound
	}
	return s.retryAlertDelivery(ctx, channelID, alertID, requestID, false)
}

func (s *Store) retryAlertDelivery(ctx context.Context, channelID, alertID, requestID string, eventWebhook bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	action := "alert_delivery.retry"
	if eventWebhook {
		endpoint, err := scanEventWebhookEndpoint(tx.QueryRow(ctx, `SELECT `+eventWebhookColumns+`
FROM gateway_event_webhook_endpoints WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, strings.TrimPrefix(channelID, eventWebhookChannelPrefix)))
		if err != nil {
			return err
		}
		if !endpoint.Enabled {
			return ErrEventWebhookDisabled
		}
		action = "event_webhook.retry"
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_alert_deliveries SET status='pending',attempts=0,next_attempt_at=clock_timestamp(),updated_at=clock_timestamp() WHERE channel_id=$1 AND alert_id=$2 AND status='failed' AND (NOT $3::boolean OR last_error_class IS DISTINCT FROM 'destination_changed')`, channelID, alertID, eventWebhook)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlertDeliveryNotFound
	}
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($5,$1,$2,$3,$4)`, channelID+"/"+alertID, auditActor(ctx), requestID, version, action); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListAlertDeliveries(ctx context.Context, channelID, status string, limit, offset int) ([]AlertDelivery, error) {
	if limit < 1 || limit > 100 || offset < 0 || offset > 10000 {
		return nil, ErrInventoryFilter
	}
	rows, err := s.pool.Query(ctx, `SELECT channel_id,alert_id,event,status,attempts,next_attempt_at,last_http_status,COALESCE(last_error_class,''),created_at,delivered_at,`+alertDigestSummarySQL+` FROM gateway_alert_deliveries d WHERE NOT starts_with(channel_id,$5) AND ($1='' OR channel_id=$1) AND ($2='' OR status=$2) ORDER BY created_at DESC,channel_id,alert_id LIMIT $3 OFFSET $4`, channelID, status, limit, offset, eventWebhookChannelPrefix)
	if err != nil {
		return nil, err
	}
	return scanAlertDeliveries(rows)
}

func (s *Store) AlertChannelStats(ctx context.Context) (map[string]AlertChannelStats, error) {
	rows, err := s.pool.Query(ctx, `SELECT channel_id,count(*) FILTER(WHERE status='pending'),count(*) FILTER(WHERE status='delivered'),count(*) FILTER(WHERE status='failed'),max(delivered_at) FROM gateway_alert_deliveries WHERE NOT starts_with(channel_id,$1) GROUP BY channel_id`, eventWebhookChannelPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]AlertChannelStats{}
	for rows.Next() {
		var id string
		var v AlertChannelStats
		if err := rows.Scan(&id, &v.Pending, &v.Delivered, &v.Failed, &v.LastDelivered); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// Project only small safe summary fields, never the stored source collection,
// into bounded delivery pages and leases.
const alertDigestSummarySQL = `(SELECT jsonb_build_object('id',g.id,'window_start',g.body->'window_start','window_end',g.body->'window_end','alert_count',g.body->'alert_count','group_type',g.body->'group_type','group_id',g.body->'group_id') FROM gateway_alert_digests g WHERE g.id=d.alert_id AND g.channel_id=d.channel_id)`

// migrateAlertSigningRotation adds the overlapping previous signing
// secret of a console webhook. Both columns are set or cleared together.
func migrateAlertSigningRotation(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=168)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_alert_channel_overrides ADD COLUMN previous_secret_ciphertext BYTEA,ADD COLUMN previous_secret_expires_at TIMESTAMPTZ,ADD CONSTRAINT gateway_alert_channel_previous_secret CHECK((previous_secret_ciphertext IS NULL)=(previous_secret_expires_at IS NULL));
INSERT INTO gateway_schema_migrations(version) VALUES(168)`)
	return err
}

// PurgeExpiredAlertSigningSecrets drops previous signing secrets whose
// overlap ended, so a retired secret does not stay in the row, in
// backups or in the re-encryption pass. It returns how many it cleared.
func (s *Store) PurgeExpiredAlertSigningSecrets(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_alert_channel_overrides SET previous_secret_ciphertext=NULL,previous_secret_expires_at=NULL WHERE previous_secret_expires_at<=clock_timestamp()`)
	return tag.RowsAffected(), err
}
