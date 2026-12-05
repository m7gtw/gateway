package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func digestThreshold(t *testing.T, s *Store, id, owner string, threshold int, at, delivery time.Time) {
	t.Helper()
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_quota_alerts(id,policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id,created_at) VALUES($1,$1,'team',$2,'usd_month',$3,$4,80,100,'settlement',$1,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',$3)`, id, owner, at, threshold)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,created_at) VALUES('digest', $1,'quota_budget_threshold',$2)`, id, delivery)
	if err != nil {
		t.Fatal(err)
	}
}
func TestAlertDigestDurableWindowsOverflowOwnersAndLateSources(t *testing.T) {
	s := validatorStore(t)
	ctx := context.Background()
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	policy := config.AlertDigestPolicy{Enabled: true, Interval: "1m", MaxAlerts: 2}
	if n, err := s.enqueueAlertDigestsAt(ctx, "digest", policy, at); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	digestThreshold(t, s, "old", "oldowner", 20, at.Add(-time.Minute), at.Add(time.Second))
	digestThreshold(t, s, "a1", "a", 50, at.Add(time.Second), at.Add(time.Second))
	digestThreshold(t, s, "a2", "a", 80, at.Add(2*time.Second), at.Add(2*time.Second))
	digestThreshold(t, s, "b1", "b", 90, at.Add(3*time.Second), at.Add(3*time.Second))
	if n, err := s.enqueueAlertDigestsAt(ctx, "digest", policy, at.Add(time.Minute)); err != nil || n != 1 {
		t.Fatal("first bounded part", n, err)
	}
	var due time.Time
	var max int
	if err := s.pool.QueryRow(ctx, `SELECT next_due,max_alerts FROM gateway_alert_digest_cursors WHERE channel_id='digest'`).Scan(&due, &max); err != nil || !due.Equal(at.Add(time.Minute)) || max != 2 {
		t.Fatal("overflow cutoff advanced", due, max, err)
	}
	policy.Interval, policy.MaxAlerts = "2m", 1
	if n, err := s.enqueueAlertDigestsAt(ctx, "digest", policy, at.Add(time.Minute)); err != nil || n != 1 {
		t.Fatal("second isolated owner", n, err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT next_due,max_alerts FROM gateway_alert_digest_cursors WHERE channel_id='digest'`).Scan(&due, &max); err != nil || !due.Equal(at.Add(3*time.Minute)) || max != 1 {
		t.Fatal("next window policy", due, max, err)
	}
	var members, original int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_digest_members`).Scan(&members); err != nil || members != 3 {
		t.Fatal("lost/mixed/history members", members, err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_deliveries WHERE event='quota_budget_threshold' AND status='pending' AND attempts=0`).Scan(&original); err != nil || original != 4 {
		t.Fatal("individual alerts changed", original, err)
	}
	rows, err := s.pool.Query(ctx, `SELECT body FROM gateway_alert_digests ORDER BY body->>'group_id'`)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for rows.Next() {
		var body []byte
		var d AlertDigest
		if err = rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		if json.Unmarshal(body, &d) != nil {
			t.Fatal("body")
		}
		counts[d.GroupID] = d.AlertCount
		if d.RequestID == "" || len(d.Traceparent) != 55 || d.Sources[0].TraceID == "" {
			t.Fatal("correlation")
		}
	}
	rows.Close()
	if counts["a"] != 2 || counts["b"] != 1 {
		t.Fatal("owner isolation", counts)
	}
	// A fresh Store instance on the same real database resumes durable state.
	reopened, err := OpenConfigured(ctx, s.pool.Config().ConnString(), config.Storage{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	digestThreshold(t, s, "late", "a", 99, at.Add(30*time.Second), at.Add(30*time.Second))
	paused := policy
	paused.Enabled = false
	if n, err := reopened.enqueueAlertDigestsAt(ctx, "digest", paused, at.Add(3*time.Minute)); n != 0 || err != nil {
		t.Fatal("pause", n, err)
	}
	var wg sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := reopened.enqueueAlertDigestsAt(ctx, "digest", policy, at.Add(3*time.Minute))
			failures <- err
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal("replicas", err)
		}
	}
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_alert_digest_members WHERE source_alert_id='late'`).Scan(&members); err != nil || members != 1 {
		t.Fatal("late source lost/repeated", members, err)
	}
	ordinary, err := s.ClaimAlertDeliveries(ctx, []string{"digest"}, 100, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ordinary {
		if d.Event == AlertDigestEvent {
			t.Fatal("disabled claim spent digestattempt")
		}
	}
	var attempts int
	if err = s.pool.QueryRow(ctx, `SELECT coalesce(sum(attempts),0) FROM gateway_alert_deliveries WHERE event='alert_digest'`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatal("paused attempts", attempts, err)
	}
	claimed, err := s.ClaimAlertDeliveriesWithDigests(ctx, []string{"digest"}, []string{"digest"}, 100, time.Minute)
	if err != nil || len(claimed) != 3 {
		t.Fatal("resume delivery", len(claimed), err)
	}
	for _, d := range claimed {
		if d.Digest == nil || d.Digest.ID != d.AlertID || d.Digest.AlertCount < 1 {
			t.Fatal("summary projection", d)
		}
	}
	// A source disappearance is not an empty successful digest/cursor advance.
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,created_at) VALUES('digest','missing','key_created',$1)`, at.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.enqueueAlertDigestsAt(ctx, "digest", policy, at.Add(6*time.Minute)); !errors.Is(err, ErrAlertDigestSource) {
		t.Fatal("missing source accepted", err)
	}
}
func TestAlertDigestUnknownOwnerAndOperationalTeamIsolation(t *testing.T) {
	s := validatorStore(t)
	ctx := context.Background()
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	p := config.AlertDigestPolicy{Enabled: true, Interval: "1m"}
	if _, err := s.enqueueAlertDigestsAt(ctx, "digest", p, at); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct{ id, event, subject, detail string }{{"o1", "quota_reservation_overrun", "same-model", `{"team":"a"}`}, {"o2", "quota_reservation_overrun", "same-model", `{"team":"b"}`}, {"g1", "guardrail_blocked", "shared", `{"team":"a"}`}, {"g2", "guardrail_blocked", "shared", `{"team":"a"}`}, {"g3", "guardrail_blocked", "shared", `{"team":"b"}`}, {"g4", "guardrail_blocked", "shared", `{}`}} {
		_, err := s.pool.Exec(ctx, `INSERT INTO gateway_alert_events(id,event,subject,detail,created_at) VALUES($1,$2,$3,$4,$5);`, v.id, v.event, v.subject, v.detail, at.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.pool.Exec(ctx, `INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,created_at) VALUES('digest',$1,$2,$3)`, v.id, v.event, at.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.enqueueAlertDigestsAt(ctx, "digest", p, at.Add(time.Minute)); err != nil || n != 5 {
		t.Fatal("owners collapsed", n, err)
	}
}

func TestAlertDigestBytePartitionKeepsAllSources(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, subject := range []string{strings.Repeat("😀", 128), strings.Repeat("<>&\x01", 32)} {
		sources := make([]AlertDigestSource, 500)
		for i := range sources {
			sources[i] = AlertDigestSource{ID: fmt.Sprintf("aevt_%032d", i), Event: "guardrail_blocked", Subject: subject, CreatedAt: at, RequestID: strings.Repeat("r", 128), TraceID: strings.Repeat("a", 32)}
		}
		parts, err := buildAlertDigestParts("digest", at, at.Add(time.Minute), [2]string{"event_subject_team/guardrail_blocked", subject}, sources)
		if err != nil || len(parts) < 2 {
			t.Fatal("valid metadata was not split", len(parts), err)
		}
		count := 0
		seen := map[string]bool{}
		for _, part := range parts {
			body, err := json.Marshal(part)
			if err != nil || len(body) > maxAlertDigestCompactBytes || part.AlertCount != len(part.Sources) || part.GroupID != subject || part.WindowStart != at || part.WindowEnd != at.Add(time.Minute) {
				t.Fatal("invalid byte partition", len(body), err)
			}
			for _, source := range part.Sources {
				if seen[source.ID] || source.Subject != subject {
					t.Fatal("dropped/truncated/repeated source")
				}
				seen[source.ID] = true
				count++
			}
		}
		if count != 500 {
			t.Fatal("lost source", count)
		}
	}
}

func TestAlertDigestBytePartitionsAndAtomicRollbackPostgres(t *testing.T) {
	s := validatorStore(t)
	ctx := context.Background()
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	p := config.AlertDigestPolicy{Enabled: true, Interval: "1m", MaxAlerts: 500}
	for _, tc := range []struct {
		name, subject string
		fail          bool
	}{{"unicode", strings.Repeat("😀", 128), false}, {"escaped", strings.Repeat("<>&\x01", 32), false}, {"rollback", strings.Repeat("😀", 128), true}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.enqueueAlertDigestsAt(ctx, tc.name, p, at); err != nil {
				t.Fatal(err)
			}
			detail, _ := json.Marshal(map[string]string{"team": "exact-team", "request_id": strings.Repeat("r", 128), "trace_id": strings.Repeat("a", 32)})
			_, err := s.pool.Exec(ctx, `WITH sources AS (
INSERT INTO gateway_alert_events(id,event,subject,detail,created_at)
SELECT $1||'-'||lpad(i::text,6,'0'),'guardrail_blocked',$2,$3,$4 FROM generate_series(1,500) i
RETURNING id,event,created_at)
INSERT INTO gateway_alert_deliveries(channel_id,alert_id,event,created_at) SELECT $1,id,event,created_at FROM sources`, tc.name, tc.subject, detail, at.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				_, err = s.pool.Exec(ctx, `CREATE FUNCTION fail_digest_member() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.source_alert_id='rollback-000500' THEN RAISE EXCEPTION 'synthetic digest batch failure'; END IF; RETURN NEW; END $$;
CREATE TRIGGER fail_digest_member BEFORE INSERT ON gateway_alert_digest_members FOR EACH ROW EXECUTE FUNCTION fail_digest_member()`)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.enqueueAlertDigestsAt(ctx, tc.name, p, at.Add(time.Minute)); err == nil || !strings.Contains(err.Error(), "synthetic digest batch failure") {
					t.Fatal("batch failure was not exercised", err)
				}
				var snapshots, members, deliveries int
				if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_alert_digests WHERE channel_id=$1),(SELECT count(*) FROM gateway_alert_digest_members WHERE channel_id=$1),(SELECT count(*) FROM gateway_alert_deliveries WHERE channel_id=$1 AND event='alert_digest')`, tc.name).Scan(&snapshots, &members, &deliveries); err != nil || snapshots != 0 || members != 0 || deliveries != 0 {
					t.Fatal("partial snapshot committed", snapshots, members, deliveries, err)
				}
				var due time.Time
				if err = s.pool.QueryRow(ctx, `SELECT next_due FROM gateway_alert_digest_cursors WHERE channel_id=$1`, tc.name).Scan(&due); err != nil || !due.Equal(at.Add(time.Minute)) {
					t.Fatal("failed batch advanced cutoff", due, err)
				}
				if _, err = s.pool.Exec(ctx, `DROP TRIGGER fail_digest_member ON gateway_alert_digest_members; DROP FUNCTION fail_digest_member()`); err != nil {
					t.Fatal(err)
				}
			}
			count, err := s.enqueueAlertDigestsAt(ctx, tc.name, p, at.Add(time.Minute))
			if err != nil || count < 2 {
				t.Fatal("large valid group wedged", count, err)
			}
			rows, err := s.pool.Query(ctx, `SELECT body,octet_length(body::text) FROM gateway_alert_digests WHERE channel_id=$1 ORDER BY id`, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			parts := 0
			for rows.Next() {
				var body []byte
				var storedBytes int
				var digest AlertDigest
				if err = rows.Scan(&body, &storedBytes); err != nil {
					t.Fatal(err)
				}
				if json.Unmarshal(body, &digest) != nil || storedBytes > 256<<10 || digest.AlertCount != len(digest.Sources) || digest.GroupType != "event_subject_team/guardrail_blocked" || digest.WindowStart != at || digest.WindowEnd != at.Add(time.Minute) {
					t.Fatal("stored partition exceeds contract", storedBytes)
				}
				compact, _ := json.Marshal(digest)
				if len(compact) > maxAlertDigestCompactBytes {
					t.Fatal("compact partition exceeded budget", len(compact))
				}
				for _, source := range digest.Sources {
					if seen[source.ID] || source.Subject != tc.subject || len(source.RequestID) != 128 || source.TraceID != strings.Repeat("a", 32) {
						t.Fatal("source metadata truncated/repeated")
					}
					seen[source.ID] = true
				}
				parts++
			}
			err = rows.Err()
			rows.Close()
			if err != nil || len(seen) != 500 || parts != count {
				t.Fatal("lost source or wrong snapshot count", len(seen), parts, count, err)
			}
			var members, ordinary int
			if err = s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_alert_digest_members WHERE channel_id=$1),(SELECT count(*) FROM gateway_alert_deliveries WHERE channel_id=$1 AND event='guardrail_blocked' AND status='pending' AND attempts=0)`, tc.name).Scan(&members, &ordinary); err != nil || members != 500 || ordinary != 500 {
				t.Fatal("membership or immediate alerts changed", members, ordinary, err)
			}
			if n, err := s.enqueueAlertDigestsAt(ctx, tc.name, p, at.Add(time.Minute)); err != nil || n != 0 {
				t.Fatal("partition replay duplicated", n, err)
			}
		})
	}
}
