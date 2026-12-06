package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Comments, mentions, review queue items, content captures, durable
// receipts and the other rows about a request record the organization they
// were written in, and readers decide by it. Before, readers placed them
// by the request log row nearest in time, comparing the gateway's clock
// (the request log) with the database's (the rows). A team sends one
// request ID and one session in its former organization and again after it
// moved; the request log rows are then moved in time as a gateway clock
// ahead of the database's, and then behind it, would stamp them, far
// enough that the nearest row is the other organization's. Neither side
// reads what the other wrote. At the end the rows are taken back to the
// schema before migration 270, with their true times, and the migration's
// backfill places each one where the time rule did.
func TestRecordedOrganizationUnderClockSkewPostgres(t *testing.T) {
	l := newLadderLab(t, false)
	ctx := context.Background()
	team, token := l.team("Movable", l.acme), "gw_skew_token_with_enough_entropy_"+corekit.RandomHex(8)
	hash := sha256.Sum256([]byte(token))
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"agent_sessions", "usage_analytics"} {
			c.Features[f] = true
		}
		c.Keys = append(c.Keys, config.Key{ID: "movable", Principal: "movable-app", Kind: "service_account", Team: team, SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("capture policy", got.Code, got.Body.String())
	}
	if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+team+`","name":"tone","data_type":"numeric"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	queue := func(name string) string {
		var q struct {
			ID string `json:"id"`
		}
		if got := l.asAdmin("POST", "/api/v1/admin/evals/queues", `{"team_id":"`+team+`","name":"`+name+`","score_names":["tone"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &q) != nil {
			t.Fatal("queue", got.Code, got.Body.String())
		}
		return q.ID
	}
	// The former organization's administrator, and later the team's reader
	// in its new organization, each with its ID for the mentions.
	acmeAdminID, secret := l.user(`{"name":"Acme reader","role":"org_admin","organization_id":"` + l.acme + `"}`)
	acmeAdmin, _ := l.login(secret)

	const request, session = "skew-request", "skew-session"
	// record sends the request ID and the session once more, and writes a
	// comment on each and a review queue item of the request.
	record := func(when, trace, queueID string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(l.chatBody("a question", nil, "", false)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", request)
		r.Header.Set(corekit.SessionHeader, session)
		r.Header.Set("traceparent", "00-"+trace+"-00f067aa0ba902b7-01")
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		l.s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatal(when, w.Code, w.Body.String())
		}
		l.waitFor("the rows of "+when, func() bool {
			return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id=$1 AND trace_id=$2`, request, trace) == 1 &&
				l.count(`SELECT count(*) FROM gateway_durable_usage WHERE request_id=$1 AND trace_id=$2`, request, trace) == 1 &&
				l.count(`SELECT count(*) FROM gateway_content_captures WHERE request_id=$1 AND team_id=$2`, request, team) == map[string]int{"before": 1, "after": 2}[when] &&
				l.count(`SELECT count(*) FROM gateway_agent_steps WHERE request_id=$1 AND trace_id=$2`, request, trace) == 1
		})
		for kind, id := range map[string]string{"request": request, "session": session} {
			if got := l.asAdmin("POST", "/api/v1/admin/evals/comments", `{"team_id":"`+team+`","target_type":"`+kind+`","target_id":"`+id+`","content":"`+kind+`-note-`+when+`"}`); got.Code != 201 {
				t.Fatal("comment of "+when, got.Code, got.Body.String())
			}
		}
		if got := l.asAdmin("POST", "/api/v1/admin/evals/queues/"+queueID+"/items", `{"targets":[{"type":"request","id":"`+request+`"}]}`); got.Code != 200 {
			t.Fatal("queue item of "+when, got.Code, got.Body.String())
		}
	}
	traces := map[string]string{"before": "4bf92f3577b34da6a3ce929d0e0e5801", "after": "4bf92f3577b34da6a3ce929d0e0e5802"}
	queueBefore := queue("before")
	record("before", traces["before"], queueBefore)
	if got := l.asAdmin("PUT", "/api/admin/teams/"+team+"/organization", `{"organization_id":"`+l.globex+`","version":`+l.teamVersion(team)+`}`); got.Code != 200 {
		t.Fatal("move", got.Code, got.Body.String())
	}
	readerID, secret := l.user(`{"name":"Globex reader","role":"team_admin","organization_id":"` + l.globex + `","team_ids":["` + team + `"]}`)
	reader, _ := l.login(secret)
	queueAfter := queue("after")
	record("after", traces["after"], queueAfter)
	// Each side's comment on the request mentions both readers: a mention
	// follows its comment's organization, not its person.
	for _, user := range []string{readerID, acmeAdminID} {
		l.exec(`INSERT INTO gateway_eval_mentions(comment_id,user_id,team_id) SELECT id,$1,team_id FROM gateway_eval_comments WHERE team_id=$2 AND content IN('request-note-before','request-note-after')`, user, team)
	}

	// Every row records where it was written: the request's own rows the
	// organization its request log row names, comments and queue items the
	// one the team was in.
	stamped := func(stage string) {
		t.Helper()
		for q, want := range map[string]int{
			`SELECT count(*) FROM gateway_durable_usage d JOIN gateway_usage_events ue ON ue.internal_event_id=d.internal_event_id WHERE d.request_id=$1 AND d.organization_id=ue.organization_id`:                                                  2,
			`SELECT count(*) FROM gateway_agent_steps a JOIN gateway_usage_events ue ON ue.trace_id=a.trace_id AND ue.request_id=a.request_id WHERE a.request_id=$1 AND a.organization_id=ue.organization_id`:                                       2,
			`SELECT count(*) FROM gateway_content_captures c JOIN gateway_usage_events ue ON ue.request_id=c.request_id AND ue.organization_id=c.organization_id WHERE c.request_id=$1 AND abs(extract(epoch FROM ue.occurred_at-c.occurred_at))<1`: 2,
			`SELECT count(*) FROM gateway_eval_comments c WHERE c.target_id IN($1,'` + session + `') AND c.organization_id=CASE WHEN c.content LIKE '%-before' THEN '` + l.acme + `' ELSE '` + l.globex + `' END`:                                   4,
			`SELECT count(*) FROM gateway_eval_queue_items i WHERE i.target_id=$1 AND i.organization_id=CASE i.queue_id WHEN '` + queueBefore + `' THEN '` + l.acme + `' ELSE '` + l.globex + `' END`:                                               2,
		} {
			if n := l.count(q, request); n != want {
				t.Errorf("%s: %d rows record their organization (want %d): %s", stage, n, want, q)
			}
		}
	}
	stamped("as written")

	get := func(cookie, path string) string {
		t.Helper()
		got := adminGet(l.s, path, cookie)
		if got.Code != 200 {
			t.Errorf("%s: %d %s", path, got.Code, got.Body.String())
		}
		return got.Body.String()
	}
	thread := func(cookie, kind, id string) string {
		return get(cookie, "/api/v1/admin/evals/comments?team_id="+team+"&target_type="+kind+"&target_id="+id)
	}
	captureOf := func(organization string) string {
		var id string
		if err := l.sql.QueryRow(ctx, `SELECT id FROM gateway_content_captures WHERE request_id=$1 AND team_id=$2 AND organization_id=$3`, request, team, organization).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	capture := map[string]string{"before": captureOf(l.acme), "after": captureOf(l.globex)}
	// check: each side reads its own rows and none of the other's.
	check := func(skew string) {
		t.Helper()
		for when, cookie := range map[string]string{"before": acmeAdmin, "after": reader} {
			other := map[string]string{"before": "after", "after": "before"}[when]
			who := map[string]string{"before": "the former organization's administrator", "after": "the team's reader"}[when]
			for kind, id := range map[string]string{"request": request, "session": session} {
				body := thread(cookie, kind, id)
				if !strings.Contains(body, kind+"-note-"+when) || strings.Contains(body, kind+"-note-"+other) {
					t.Errorf("%s, %s: the %s thread: %s", skew, who, kind, body)
				}
			}
			mentions := get(cookie, "/api/v1/admin/evals/mentions")
			if !strings.Contains(mentions, "request-note-"+when) || strings.Contains(mentions, "note-"+other) {
				t.Errorf("%s, %s: the mentions (want its own side's, not the other's): %s", skew, who, mentions)
			}
			captures := get(cookie, "/api/v1/admin/content-captures?team="+team)
			if !strings.Contains(captures, capture[when]) || strings.Contains(captures, capture[other]) {
				t.Errorf("%s, %s: content captures: %s", skew, who, captures)
			}
			receipts := get(cookie, "/api/v1/admin/durable-usage?team="+team)
			if n := strings.Count(receipts, `"request_id":"`+request+`"`); n != 1 || !strings.Contains(receipts, traces[when]) || strings.Contains(receipts, traces[other]) {
				t.Errorf("%s, %s: %d receipts of the request (want its own one, trace %s): %s", skew, who, n, traces[when], receipts)
			}
		}
		// The review queues are the team's, and list their items; one about
		// what the former organization recorded is marked as such (nobody
		// can read or complete it), the one written after the move is not.
		for queueID, former := range map[string]bool{queueBefore: true, queueAfter: false} {
			body := get(reader, "/api/v1/admin/evals/queues/"+queueID+"/items")
			var items struct {
				Data []struct {
					TargetID string `json:"target_id"`
					Former   bool   `json:"former_organization"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(body), &items) != nil || len(items.Data) != 1 || items.Data[0].TargetID != request || items.Data[0].Former != former {
				t.Errorf("%s: the team's reader, the queue item of %s (want former_organization %v): %s", skew, map[bool]string{true: "before", false: "after"}[former], former, body)
			}
		}
	}
	check("no skew")
	// The request ID sent again after the move cannot be queued again in the
	// queue that holds the former organization's item: the add answers it
	// as a duplicate, and the item stays the former organization's (it
	// fails closed; the default until it is decided).
	if got := l.asAdmin("POST", "/api/v1/admin/evals/queues/"+queueBefore+"/items", `{"targets":[{"type":"request","id":"`+request+`"}]}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"added":0`) || !strings.Contains(got.Body.String(), `"duplicates":1`) {
		t.Errorf("adding the reused request ID to the queue of the former organization's item: %d %s", got.Code, got.Body.String())
	}
	check("after the duplicate add")

	// The instants the time rule compared, and the true request log times.
	span := func(side string) (time.Time, time.Time) {
		var first, last time.Time
		if err := l.sql.QueryRow(ctx, `SELECT min(t),max(t) FROM (
 SELECT created_at t FROM gateway_eval_comments WHERE team_id=$1 AND content LIKE '%-note-'||$2
 UNION ALL SELECT i.created_at FROM gateway_eval_queue_items i WHERE i.queue_id=$3
 UNION ALL SELECT occurred_at FROM gateway_content_captures WHERE id=$4
 UNION ALL SELECT d.accepted_at FROM gateway_durable_usage d WHERE d.request_id=$5 AND d.organization_id=$6
 UNION ALL SELECT a.event_at FROM gateway_agent_steps a WHERE a.request_id=$5 AND a.organization_id=$6) x`,
			team, side, map[string]string{"before": queueBefore, "after": queueAfter}[side], capture[side], request, map[string]string{"before": l.acme, "after": l.globex}[side]).Scan(&first, &last); err != nil {
			t.Fatal(err)
		}
		return first, last
	}
	type logRow struct {
		organization string
		at           time.Time
	}
	var truth []logRow
	rows, err := l.sql.Query(ctx, `SELECT organization_id,occurred_at FROM gateway_usage_events WHERE request_id=$1`, request)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var r logRow
		if err := rows.Scan(&r.organization, &r.at); err != nil {
			t.Fatal(err)
		}
		truth = append(truth, r)
	}
	rows.Close()
	place := func(organization string, at time.Time) {
		l.exec(`UPDATE gateway_usage_events SET occurred_at=$3 WHERE request_id=$1 AND organization_id=$2`, request, organization, at)
	}
	// A gateway clock ahead: the new organization's request log row is
	// stamped after everything written about it, and the former
	// organization's row is the nearest one (and the newest before each).
	first, last := span("after")
	place(l.acme, first.Add(-time.Second))
	place(l.globex, last.Add(3*time.Second))
	check("gateway clock ahead")
	// A gateway clock behind: the new organization's row is stamped before
	// what the former organization wrote, nearer to it than its own row.
	first, _ = span("before")
	place(l.acme, first.Add(-3*time.Second))
	place(l.globex, first.Add(-time.Second))
	check("gateway clock behind")

	// The backfill after migration 270, on the rows as an earlier release
	// left them: no organization columns, the true times, moved twelve
	// hours back (older than the settle time). One comment of that release
	// is about a request the request log no longer holds: the backfill
	// cannot place it, marks it, and it keeps the time rule.
	for _, r := range truth {
		place(r.organization, r.at)
	}
	tables := map[string]string{"gateway_agent_steps": "event_at", "gateway_content_captures": "occurred_at", "gateway_durable_usage": "accepted_at", "gateway_eval_team_captures": "created_at", "gateway_quota_reservations": "created_at", "gateway_eval_comments": "created_at", "gateway_eval_queue_items": "created_at"}
	l.exec(`UPDATE gateway_usage_events SET occurred_at=occurred_at-interval '12 hours' WHERE team=$1`, team)
	for table, at := range tables {
		l.exec(`UPDATE ` + table + ` SET ` + at + `=` + at + `-interval '12 hours'`)
		l.exec(`ALTER TABLE ` + table + ` DROP COLUMN organization_id, DROP COLUMN organization_unplaced`)
	}
	l.exec(`INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author,created_at) VALUES('cm_unplaced',$1,'request','purged-request','unplaced','admin',now()-interval '12 hours')`, team)
	l.exec(`DROP TABLE gateway_recorded_organization_backfill`)
	l.exec(`DELETE FROM gateway_schema_migrations WHERE version=270`)
	upgraded, err := openTestStore(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	upgraded.Close()
	// The migration places nothing; the retention worker does, a page
	// range at a time, until every table is finished, and builds the index
	// sweep's indexes.
	if n := l.count(`SELECT count(*) FROM gateway_eval_comments WHERE organization_id IS NOT NULL`); n != 0 {
		t.Errorf("migration 270 placed %d comments itself", n)
	}
	l.s.recordedOrganizationsPlaced.Store(false)
	l.s.recordedOrganizationIndexes.Store(false)
	l.s.runRecordedOrganizationBackfill(ctx)
	if !l.s.recordedOrganizationsPlaced.Load() || !l.s.recordedOrganizationIndexes.Load() {
		t.Errorf("the backfill did not finish every table (%v) or build every index (%v)", l.s.recordedOrganizationsPlaced.Load(), l.s.recordedOrganizationIndexes.Load())
	}
	if n := l.count(`SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname LIKE '%_organization_pending' AND i.indisvalid AND c.relnamespace=to_regnamespace(current_schema())`); n != len(tables) {
		t.Errorf("%d valid index sweep indexes (want %d)", n, len(tables))
	}
	stamped("after the page sweep")
	if n := l.count(`SELECT count(*) FROM gateway_eval_comments WHERE content='unplaced' AND organization_id IS NULL AND organization_unplaced`); n != 1 {
		t.Errorf("page sweep: the comment on a request with no log row is not marked")
	}
	check("after the page sweep")

	// A rolling upgrade: replicas of the earlier release kept writing rows
	// with no organization after the migration (here the later receipt,
	// the later comment on the request, and a comment on a request the log
	// no longer holds). The index sweep places each once it is older than
	// the settle time, marks the one it cannot place, and a second pass
	// finds nothing to do.
	l.exec(`UPDATE gateway_durable_usage SET organization_id=NULL WHERE request_id=$1 AND trace_id=$2`, request, traces["after"])
	l.exec(`UPDATE gateway_eval_comments SET organization_id=NULL WHERE content='request-note-after'`)
	l.exec(`INSERT INTO gateway_eval_comments(id,team_id,target_type,target_id,content,author,created_at) VALUES('cm_unplaced2',$1,'request','purged-request-2','unplaced-2','admin',now()-interval '12 hours')`, team)
	placed, unplaced, err := l.db.SweepRecordedOrganizations(ctx, 1000)
	if err != nil || placed != 2 || unplaced != 1 {
		t.Errorf("index sweep: %d placed, %d unplaced (want 2 and 1), %v", placed, unplaced, err)
	}
	if placed, unplaced, err := l.db.SweepRecordedOrganizations(ctx, 1000); err != nil || placed+unplaced != 0 {
		t.Errorf("a second index sweep tried %d rows again, %v", placed+unplaced, err)
	}
	if n := l.count(`SELECT count(*) FROM gateway_eval_comments WHERE content LIKE 'unplaced%' AND organization_id IS NULL AND organization_unplaced`); n != 2 {
		t.Errorf("index sweep: %d unplaceable comments marked (want 2)", n)
	}
	stamped("after the index sweep")
	check("after the index sweep")
}
