package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

const AlertDigestEvent = "alert_digest"

// The persisted JSONB::text ceiling remains256KiB. Compact snapshots use192KiB
// to leave64KiB for PostgreSQL's separator whitespace; with at most500 fixed-
// shape source records the actual structural expansion is below8KiB.
const maxAlertDigestCompactBytes = 192 << 10

var ErrAlertDigestSource = errors.New("digest source metadata unavailable")

type AlertDigestSummary struct {
	ID          string    `json:"id"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	AlertCount  int       `json:"alert_count"`
	GroupType   string    `json:"group_type"`
	GroupID     string    `json:"group_id"`
}
type AlertDigestSource struct {
	ID        string    `json:"id"`
	Event     string    `json:"event"`
	Subject   string    `json:"subject"`
	CreatedAt time.Time `json:"created_at"`
	RequestID string    `json:"request_id,omitempty"`
	TraceID   string    `json:"trace_id,omitempty"`
}
type AlertDigest struct {
	AlertDigestSummary
	ChannelID   string              `json:"channel_id"`
	Sources     []AlertDigestSource `json:"sources"`
	RequestID   string              `json:"request_id"`
	Traceparent string              `json:"traceparent"`
}

func migrateAlertDigests(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_alert_digest_cursors(channel_id TEXT PRIMARY KEY,activated_at TIMESTAMPTZ NOT NULL,window_start TIMESTAMPTZ NOT NULL,next_due TIMESTAMPTZ NOT NULL,interval_seconds BIGINT NOT NULL CHECK(interval_seconds BETWEEN 60 AND 604800),max_alerts INTEGER NOT NULL CHECK(max_alerts BETWEEN 1 AND 500));
CREATE TABLE gateway_alert_digests(id TEXT PRIMARY KEY,channel_id TEXT NOT NULL,body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=262144),created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp());
CREATE TABLE gateway_alert_digest_members(channel_id TEXT NOT NULL,source_alert_id TEXT NOT NULL,digest_id TEXT NOT NULL REFERENCES gateway_alert_digests(id),PRIMARY KEY(channel_id,source_alert_id));
CREATE INDEX gateway_alert_digests_channel ON gateway_alert_digests(channel_id,created_at);
INSERT INTO gateway_schema_migrations(version) VALUES(116)`)
	return err
}

// EnqueueAlertDigests freezes bounded source memberships and their outbox rows
// in one transaction. The clock is sampled in PostgreSQL, consistently across
// replicas; tests inject it through the package-private variant.
func (s *Store) EnqueueAlertDigests(ctx context.Context, channel string, policy config.AlertDigestPolicy) (int, error) {
	return s.enqueueAlertDigestsAt(ctx, channel, policy, time.Time{})
}
func (s *Store) enqueueAlertDigestsAt(ctx context.Context, channel string, policy config.AlertDigestPolicy, at time.Time) (int, error) {
	if !policy.Enabled {
		return 0, nil
	}
	if err := policy.Validate(); err != nil {
		return 0, err
	}
	interval, maxAlerts := policy.Applied()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if at.IsZero() {
		if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			return 0, err
		}
	}
	at = at.UTC()
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_alert_digest_cursors(channel_id,activated_at,window_start,next_due,interval_seconds,max_alerts) VALUES($1,$2,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, channel, at, at.Add(interval), int64(interval/time.Second), maxAlerts); err != nil {
		return 0, err
	}
	var activation, start, end time.Time
	var seconds int64
	var capturedMax int
	if err = tx.QueryRow(ctx, `SELECT activated_at,window_start,next_due,interval_seconds,max_alerts FROM gateway_alert_digest_cursors WHERE channel_id=$1 FOR UPDATE`, channel).Scan(&activation, &start, &end, &seconds, &capturedMax); err != nil {
		return 0, err
	}
	if at.Before(end) {
		return 0, tx.Commit(ctx)
	}
	// There is deliberately no lower bound at window_start: a late committed
	// source/delivery remains eligible, rather than falling behind a cursor.
	rows, err := tx.Query(ctx, `SELECT d.alert_id,d.event,q.subject,q.subject_id,q.created_at,q.request_id,q.trace_id,e.subject,e.created_at,e.detail
FROM gateway_alert_deliveries d
LEFT JOIN gateway_quota_alerts q ON d.event='quota_budget_threshold' AND q.id=d.alert_id
LEFT JOIN gateway_alert_events e ON d.event<>'quota_budget_threshold' AND e.id=d.alert_id
WHERE d.channel_id=$1 AND d.event<>'alert_digest' AND d.created_at<$3
AND (COALESCE(q.created_at,e.created_at) IS NULL OR (COALESCE(q.created_at,e.created_at)>=$2 AND COALESCE(q.created_at,e.created_at)<$3))
AND NOT EXISTS(SELECT 1 FROM gateway_alert_digest_members m WHERE m.channel_id=d.channel_id AND m.source_alert_id=d.alert_id)
ORDER BY d.created_at,d.alert_id LIMIT $4`, channel, activation, end, capturedMax)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		ref                AlertDigestSource
		groupType, groupID string
	}
	selected := []candidate{}
	for rows.Next() {
		var item candidate
		var qSubject, qID, qRequest, qTrace, eSubject *string
		var qAt, eAt *time.Time
		var detail []byte
		if err = rows.Scan(&item.ref.ID, &item.ref.Event, &qSubject, &qID, &qAt, &qRequest, &qTrace, &eSubject, &eAt, &detail); err != nil {
			rows.Close()
			return 0, err
		}
		if item.ref.Event == "quota_budget_threshold" {
			if qSubject == nil || qID == nil || qAt == nil {
				rows.Close()
				return 0, ErrAlertDigestSource
			}
			item.groupType, item.groupID = "quota_subject/"+*qSubject, *qID
			item.ref.CreatedAt = *qAt
			item.ref.Subject = *qSubject
			if qRequest != nil {
				item.ref.RequestID = safeDigestIdentifier(*qRequest, 128)
			}
			if qTrace != nil {
				item.ref.TraceID = safeDigestTrace(*qTrace)
			}
		} else {
			if eSubject == nil || eAt == nil {
				rows.Close()
				return 0, ErrAlertDigestSource
			}
			item.ref.CreatedAt = *eAt
			item.ref.Subject = *eSubject
			item.groupType, item.groupID = "source_event", item.ref.ID
			var meta map[string]string
			if json.Unmarshal(detail, &meta) == nil {
				item.ref.RequestID = safeDigestIdentifier(meta["request_id"], 128)
				item.ref.TraceID = safeDigestTrace(meta["trace_id"])
				if team := safeDigestIdentifier(meta["team"], 128); team != "" && item.ref.Event != "quota_reservation_overrun" {
					group, _ := json.Marshal([]string{*eSubject, team})
					item.groupType, item.groupID = "event_subject_team/"+item.ref.Event, string(group)
				}
			}
		}
		selected = append(selected, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	// Sorting grouping keys makes the same bounded input deterministic; random
	// IDs are allocated exactly once and persisted with membership before send.
	groups := map[[2]string][]AlertDigestSource{}
	for _, v := range selected {
		k := [2]string{v.groupType, v.groupID}
		groups[k] = append(groups[k], v.ref)
	}
	keys := make([][2]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	batch := &pgx.Batch{}
	snapshots := 0
	for _, key := range keys {
		parts, err := buildAlertDigestParts(channel, start, end, key, groups[key])
		if err != nil {
			return 0, err
		}
		for _, digest := range parts {
			body, err := json.Marshal(digest)
			if err != nil || len(body) > maxAlertDigestCompactBytes {
				return 0, ErrAlertDigestSource
			}
			batch.Queue(`INSERT INTO gateway_alert_digests(id,channel_id,body) VALUES($1,$2,$3)`, digest.ID, channel, body)
			for _, ref := range digest.Sources {
				batch.Queue(`INSERT INTO gateway_alert_digest_members(channel_id,source_alert_id,digest_id) VALUES($1,$2,$3)`, channel, ref.ID, digest.ID)
			}
			batch.Queue(`INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event) VALUES($1,$2,'alert_digest')`, channel, digest.ID)
			snapshots++
		}
	}
	// One bounded protocol batch avoids a round trip for every source/group.
	if batch.Len() > 0 {
		result := tx.SendBatch(ctx, batch)
		for range batch.Len() {
			if _, err = result.Exec(); err != nil {
				_ = result.Close()
				return 0, err
			}
		}
		if err = result.Close(); err != nil {
			return 0, err
		}
	}
	// A full batch may have overflow. Keep this cutoff/policy until a later
	// bounded pass proves the closed window drained; never silently truncate.
	if len(selected) < capturedMax {
		next := end.Add(interval)
		if len(selected) == 0 && !next.After(at) {
			// Empty elapsed periods can be skipped arithmetically; undigested late
			// sources still match the next observation window by activation/membership.
			next = end.Add((at.Sub(end)/interval + 1) * interval)
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_alert_digest_cursors SET window_start=$2,next_due=$3,interval_seconds=$4,max_alerts=$5 WHERE channel_id=$1`, channel, next.Add(-interval), next, int64(interval/time.Second), maxAlerts); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return snapshots, nil
}

// buildAlertDigestParts computes each source's encoded size once and packs
// whole records. Parts retain their exact owner and observation window; IDs
// are allocated once, then persisted atomically with every membership/outbox.
func buildAlertDigestParts(channel string, start, end time.Time, key [2]string, sources []AlertDigestSource) ([]AlertDigest, error) {
	if len(sources) > 500 {
		return nil, ErrAlertDigestSource
	}
	sizes := make([]int, len(sources))
	for i, source := range sources {
		encoded, err := json.Marshal(source)
		if err != nil {
			return nil, ErrAlertDigestSource
		}
		sizes[i] = len(encoded)
	}
	parts := []AlertDigest{}
	for offset := 0; offset < len(sources); {
		random, err := digestRandomHex(16)
		if err != nil {
			return nil, err
		}
		id := "adig_" + random
		trace, err := digestRandomHex(16)
		if err != nil {
			return nil, err
		}
		span, err := digestRandomHex(8)
		if err != nil {
			return nil, err
		}
		digest := AlertDigest{AlertDigestSummary: AlertDigestSummary{ID: id, WindowStart: start.UTC(), WindowEnd: end.UTC(), GroupType: key[0], GroupID: key[1]}, ChannelID: channel, Sources: []AlertDigestSource{}, RequestID: "alert-digest-" + id, Traceparent: "00-" + trace + "-" + span + "-01"}
		header, err := json.Marshal(digest)
		if err != nil {
			return nil, ErrAlertDigestSource
		}
		// Empty[] brackets are already inheader. Add only sourcebytes/commas,
		// reserving two extra digits for the count (0 -> at most500).
		used := len(header) + 2
		count := 0
		for offset+count < len(sources) {
			additional := sizes[offset+count]
			if count > 0 {
				additional++
			}
			if used+additional > maxAlertDigestCompactBytes {
				break
			}
			used += additional
			count++
		}
		if count == 0 {
			return nil, ErrAlertDigestSource
		}
		digest.AlertCount = count
		digest.Sources = sources[offset : offset+count]
		parts = append(parts, digest)
		offset += count
	}
	return parts, nil
}

func digestRandomHex(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func safeDigestIdentifier(v string, max int) string {
	if len(v) > max {
		return ""
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' || c == ':' || c == '/') {
			return ""
		}
	}
	return v
}
func safeDigestTrace(v string) string {
	if len(v) != 32 || v == "00000000000000000000000000000000" {
		return ""
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return v
}
func (s *Store) AlertDigestByID(ctx context.Context, id string) (AlertDigest, error) {
	var d AlertDigest
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM gateway_alert_digests WHERE id=$1`, id).Scan(&body)
	if err != nil {
		return d, err
	}
	err = json.Unmarshal(body, &d)
	return d, err
}
