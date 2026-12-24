package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"

	"github.com/jackc/pgx/v5"
)

// queueDestination is a log destination whose answer the test sets: 200,
// 503, 400, or 0 to hang until the request is cancelled.
type queueDestination struct {
	srv     *httptest.Server
	status  atomic.Int32
	hits    atomic.Int32
	ok      atomic.Int32
	entered chan struct{}
	mu      sync.Mutex
	bodies  []string
}

func newQueueDestination(t *testing.T) *queueDestination {
	d := &queueDestination{entered: make(chan struct{}, 16)}
	release := make(chan struct{})
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.hits.Add(1)
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		status := int(d.status.Load())
		if status == 0 {
			d.entered <- struct{}{}
			holdLimit := testwait.NewDeadline(t, r, "release")
			defer holdLimit.Stop()
			select {
			case <-r.Context().Done():
			case <-release:
			case <-holdLimit.C:
			}
			return
		}
		if status == 200 {
			d.ok.Add(1)
			d.mu.Lock()
			d.bodies = append(d.bodies, b.String())
			d.mu.Unlock()
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(func() { close(release); d.srv.Close() })
	return d
}

func enableQueues(s *Server, endpoint string) {
	editLiveConfig(s, func(c *config.Config) {
		c.Features["durable_queues"], c.Features["log_destinations"] = true, true
		c.LogDestinations = []config.LogDestination{{ID: "siem", Type: "http", Endpoint: endpoint}}
		c.DurableQueues.LogDelivery = config.QueueProfile{MaxAttempts: 2, BackoffBaseSeconds: 1, BackoffMaxSeconds: 1, VisibilityTimeoutSeconds: 4, HeartbeatSeconds: 1, JobTimeoutSeconds: 2}
	})
}

// spill offers one record to the destination and flushes; with the
// destination failing, the batch goes to the queue.
func spillRecord(t *testing.T, s *Server, record string) *logSink {
	t.Helper()
	sink := s.logs.sinksFor(s.config.Load()).sinks["siem"]
	sink.queue <- []byte(record)
	sink.queued.Add(1)
	if err := sink.flushNow(context.Background()); err == nil {
		t.Fatal("flush succeeded against a failing destination")
	}
	return sink
}

// runQueuesOnce claims due jobs and waits for them.
func runQueuesOnce(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.runDurableQueues(ctx)
	if !s.bg.wait(ctx) {
		t.Fatal("queue jobs did not finish")
	}
}

func queueConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

type queueList struct {
	Data []durableQueueView `json:"data"`
}

func queueStats(t *testing.T, s *Server, cookie string) store.QueueStats {
	t.Helper()
	got := adminGet(s, "/api/v1/admin/queues", cookie)
	var list queueList
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, q := range list.Data {
		if q.Name == "log_delivery" {
			return q.Stats
		}
	}
	t.Fatal("no log_delivery queue", got.Body.String())
	return store.QueueStats{}
}

func deadLetters(t *testing.T, s *Server, cookie string) []store.QueueJob {
	t.Helper()
	got := adminGet(s, "/api/v1/admin/queues/log_delivery/dead-letters", cookie)
	var list struct {
		Data []store.QueueJob `json:"data"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &list) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	return list.Data
}

// TestDurableQueueLogDeliveryRetryDeadLetterReprocessPostgres wires the
// log_delivery workload end to end: a batch that exhausted its in-memory
// retries is queued, delivered later, dead-lettered when it keeps failing,
// inspected and reprocessed by an operator, purged in bulk; permissions are
// default-deny and revocation is live; payloads never reach the logs.
func TestDurableQueueLogDeliveryRetryDeadLetterReprocessPostgres(t *testing.T) {
	old := logRetryBase
	logRetryBase = time.Millisecond
	t.Cleanup(func() { logRetryBase = old })
	s, _, admin := ownershipFixture(t, "http://127.0.0.1:1")
	csrf := cookieCSRF(admin)
	if csrf == "" {
		t.Fatal("bootstrap administrator session has no CSRF token")
	}
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	if got := adminGet(s, "/api/v1/admin/queues", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	dest := newQueueDestination(t)
	enableQueues(s, dest.srv.URL)
	editLiveConfig(s, func(c *config.Config) { c.Features["granular_rbac"] = true })
	_, viewer := namedConsoleUser(t, s, admin, csrf, "viewer")
	operatorID, operator := namedConsoleUser(t, s, admin, csrf, "operator")
	viewerCSRF, operatorCSRF := cookieCSRF(viewer), cookieCSRF(operator)
	if viewerCSRF == "" || operatorCSRF == "" {
		t.Fatal("viewer or operator session has no CSRF token")
	}
	team := adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Queue team"}`)
	var teamRow store.Team
	json.Unmarshal(team.Body.Bytes(), &teamRow)
	_, teamAdmin := namedConsoleUser(t, s, admin, csrf, "team_admin", teamRow.ID)
	asOperator := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, operator, operatorCSRF, body)
	}

	// A failed batch is queued, not dropped; the same batch is admitted once.
	dest.status.Store(503)
	sink := spillRecord(t, s, `{"request_id":"req-1","model":"m"}`)
	if sink.durable.Load() != 1 || sink.dropped.Load() != 0 {
		t.Fatal("durable", sink.durable.Load(), "dropped", sink.dropped.Load())
	}
	spillRecord(t, s, `{"request_id":"req-1","model":"m"}`)
	if st := queueStats(t, s, admin); st.Ready != 1 {
		t.Fatalf("idempotent spill %+v", st)
	}
	// The destination recovers: the queue delivers it.
	dest.status.Store(200)
	runQueuesOnce(t, s)
	if st := queueStats(t, s, admin); st.Ready != 0 || st.Done != 1 || dest.ok.Load() != 1 || sink.redelivered.Load() != 1 {
		t.Fatalf("%+v ok=%d", st, dest.ok.Load())
	}

	// A poison batch: every attempt fails, then it is a dead letter.
	dest.status.Store(503)
	spillRecord(t, s, `{"request_id":"req-poison","end_user":"poison-secret-value"}`)
	runQueuesOnce(t, s)
	if st := queueStats(t, s, admin); st.Delayed != 1 {
		t.Fatalf("backoff %+v", st)
	}
	time.Sleep(1100 * time.Millisecond)
	runQueuesOnce(t, s)
	letters := deadLetters(t, s, viewer)
	if len(letters) != 1 || letters[0].Attempts != 2 || letters[0].LastErrorClass != "failed" || letters[0].Subject != "siem" {
		t.Fatalf("%+v", letters)
	}
	poison := letters[0].ID
	// A batch the destination rejects on redelivery dead-letters at once.
	spillRecord(t, s, `{"request_id":"req-rejected"}`)
	dest.status.Store(400)
	runQueuesOnce(t, s)
	if letters = deadLetters(t, s, admin); len(letters) != 2 || letters[0].LastErrorClass != "rejected" || letters[0].Attempts != 1 {
		t.Fatalf("%+v", letters)
	}

	// Viewers read counts and metadata only; team roles nothing.
	for _, call := range []struct{ method, path, body string }{
		{"GET", "/api/v1/admin/queues/log_delivery/dead-letters/" + poison, ""},
		{"POST", "/api/v1/admin/queues/log_delivery/dead-letters/" + poison + "/reprocess", "{}"},
		{"DELETE", "/api/v1/admin/queues/log_delivery/dead-letters/" + poison, ""},
		{"POST", "/api/v1/admin/queues/log_delivery/dead-letters/reprocess", `{"all":true}`},
		{"POST", "/api/v1/admin/queues/log_delivery/dead-letters/purge", `{"all":true,"confirm":true}`},
	} {
		if got := adminProviderRequest(s, call.method, call.path, viewer, viewerCSRF, call.body); got.Code != 403 {
			t.Fatal("viewer", call.method, call.path, got.Code)
		}
	}
	for _, path := range []string{"/api/v1/admin/queues", "/api/v1/admin/queues/log_delivery/dead-letters"} {
		if got := adminGet(s, path, teamAdmin); got.Code != 403 {
			t.Fatal("team admin", path, got.Code)
		}
	}
	if got := adminGet(s, "/api/v1/admin/queues/other/dead-letters", admin); got.Code != 404 {
		t.Fatal("unknown queue", got.Code)
	}

	// The operator inspects (audited) and reprocesses the poison batch.
	inspect := asOperator("GET", "/api/v1/admin/queues/log_delivery/dead-letters/"+poison, "")
	var view store.QueueJobPreview
	if inspect.Code != 200 || json.Unmarshal(inspect.Body.Bytes(), &view) != nil || !strings.Contains(view.Preview, "req-poison") || view.PayloadBytes == 0 {
		t.Fatal(inspect.Code, inspect.Body.String())
	}
	if got := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/qj_00000000000000000000000000000000/reprocess", "{}"); got.Code != 404 {
		t.Fatal("unknown dead letter", got.Code)
	}
	if got := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/"+poison+"/reprocess", "{}"); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	dest.status.Store(200)
	runQueuesOnce(t, s)
	if letters = deadLetters(t, s, admin); len(letters) != 1 || dest.ok.Load() != 2 {
		t.Fatalf("reprocess delivered: %+v ok=%d", letters, dest.ok.Load())
	}
	// Bulk purge of everything needs explicit confirmation.
	if got := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/purge", `{"all":true}`); got.Code != 400 {
		t.Fatal("unconfirmed purge", got.Code)
	}
	if got := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/purge", `{"ids":[],"all":false}`); got.Code != 400 {
		t.Fatal("empty selection", got.Code)
	}
	purged := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/purge", `{"all":true,"confirm":true}`)
	if purged.Code != 200 || !strings.Contains(purged.Body.String(), `"count":1`) {
		t.Fatal(purged.Code, purged.Body.String())
	}
	conn := queueConn(t)
	var audited int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_identity_audit WHERE action IN('queue.dead_letter.inspect','queue.dead_letter.reprocess','queue.dead_letter.purge')`).Scan(&audited); err != nil || audited != 3 {
		t.Fatal("audit", audited, err)
	}
	// Revocation is live: a disabled operator is refused at once.
	if got := adminProviderRequest(s, "DELETE", "/api/admin/users/"+operatorID, admin, csrf, ""); got.Code/100 != 2 {
		t.Fatal(got.Code, got.Body.String())
	}
	if got := asOperator("POST", "/api/v1/admin/queues/log_delivery/dead-letters/reprocess", `{"all":true}`); got.Code != 401 && got.Code != 403 {
		t.Fatal("revoked operator", got.Code)
	}
	// No payload ever reaches the logs.
	if out := logs.text(); strings.Contains(out, "poison-secret-value") || !strings.Contains(out, "queue_job_dead_lettered") {
		t.Fatal("logs", out)
	}
	// With the flag off nothing is queued: the old drop is kept.
	editLiveConfig(s, func(c *config.Config) { c.Features["durable_queues"] = false })
	dest.status.Store(503)
	before := sink.dropped.Load()
	spillRecord(t, s, `{"request_id":"req-off"}`)
	if sink.dropped.Load() != before+1 {
		t.Fatal("flag off still queued")
	}
}

// TestDurableQueueDrainAndRacePostgres: on shutdown an in-flight job past
// the deadline is released with its attempt refunded, and two replicas
// racing for one job deliver it once.
func TestDurableQueueDrainAndRacePostgres(t *testing.T) {
	old := logRetryBase
	logRetryBase = time.Millisecond
	t.Cleanup(func() { logRetryBase = old })
	s, _, _ := ownershipFixture(t, "http://127.0.0.1:1")
	dest := newQueueDestination(t)
	enableQueues(s, dest.srv.URL)
	conn := queueConn(t)
	attempts := func() (n int, leased bool) {
		if err := conn.QueryRow(context.Background(), `SELECT attempts,lease_owner IS NOT NULL FROM gateway_queue_jobs WHERE status='ready'`).Scan(&n, &leased); err != nil {
			t.Fatal(err)
		}
		return
	}
	dest.status.Store(503)
	spillRecord(t, s, `{"request_id":"req-drain"}`)
	dest.status.Store(0) // the redelivery hangs
	s.runDurableQueues(context.Background())
	select {
	case <-dest.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("job not started")
	}
	if n, leased := attempts(); n != 1 || !leased {
		t.Fatal("in flight", n, leased)
	}
	s.BeginDrain()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	s.StopBackgroundWork(ctx)
	cancel()
	if n, leased := attempts(); n != 0 || leased {
		t.Fatal("not released on drain", n, leased)
	}
	// A draining replica claims nothing.
	s.runDurableQueues(context.Background())
	if s.bg.inFlight() != 0 {
		t.Fatal("claimed while draining")
	}
	// A job claimed just before the drain began is given back, refunded.
	q, p, _ := s.durableQueue(logDeliveryQueue)
	claimed, err := s.store.ClaimQueueJobs(context.Background(), logDeliveryQueue, "straddle/1", time.Minute, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatal(claimed, err)
	}
	s.runQueueJob(q, p, claimed[0])
	if n, leased := attempts(); n != 0 || leased || s.bg.inFlight() != 0 {
		t.Fatal("straddling claim not released", n, leased)
	}

	// Two fresh replicas on the same database race for the job.
	db2, err := openTestStore(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db2.Close)
	replicas := []*Server{}
	for i := 0; i < 2; i++ {
		r := fixture(t, "http://127.0.0.1:1")
		r.SetStore(db2, 0)
		enableQueues(r, dest.srv.URL)
		replicas = append(replicas, r)
	}
	dest.status.Store(200)
	var wg sync.WaitGroup
	for _, r := range replicas {
		wg.Add(1)
		go func(r *Server) { defer wg.Done(); runQueuesOnce(t, r) }(r)
	}
	wg.Wait()
	for _, r := range replicas {
		runQueuesOnce(t, r)
	}
	if dest.ok.Load() != 1 {
		t.Fatal("deliveries", dest.ok.Load())
	}
	var done int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_queue_jobs WHERE status='done'`).Scan(&done); err != nil || done != 1 {
		t.Fatal(done, err)
	}
}

func TestDurableQueueBackoffAndPermissions(t *testing.T) {
	p := config.QueueProfile{BackoffBaseSeconds: 2, BackoffMaxSeconds: 10}
	for attempt, want := range map[int]time.Duration{1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 4: 10 * time.Second, 30: 10 * time.Second} {
		for i := 0; i < 50; i++ {
			if got := queueBackoff(p, attempt); got < want/2 || got > want {
				t.Fatal(attempt, got)
			}
		}
	}
	if consolePermissions("viewer")["queues:manage"] || !consolePermissions("viewer")["queues:read"] || !consolePermissions("operator")["queues:manage"] || consolePermissions("team_admin")["queues:read"] || !consolePermissions("admin")["queues:manage"] {
		t.Fatal("queue permissions")
	}
	if controlRoutePermissions["GET /api/admin/queues/{queue}/dead-letters/{id}"] != "queues:manage" {
		t.Fatal("inspection exposes payloads: it needs manage")
	}
	if class, perm := queueFailureOf(queuePermanent("Bad Class!")); class != "failed" || !perm {
		t.Fatal(class, perm)
	}
}
