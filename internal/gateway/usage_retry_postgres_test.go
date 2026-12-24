package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// TestUsageWriteRetriedAfterSlowDatabasePostgres: a served request whose
// usage write outlasts its 1.5 s bound (the usage table locked for 2.5 s,
// the admission bound below it) is recorded once the database answers,
// exactly once. Before the retry, the request answered 200 and its usage
// row was lost.
func TestUsageWriteRetriedAfterSlowDatabasePostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	l.s.databaseBounds.admission.Store(int64(250 * time.Millisecond))
	ctx := context.Background()
	lock, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(ctx)
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_usage_events IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(2500 * time.Millisecond)
		_ = tx.Commit(ctx)
		close(released)
	}()
	if got := l.send(testToken, "POST", "/v1/chat/completions", "slow-db-1", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	<-released
	l.waitFor("the retried usage row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='slow-db-1'`) == 1
	})
	time.Sleep(1500 * time.Millisecond)
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='slow-db-1'`); n != 1 {
		t.Fatalf("%d usage rows, want exactly one", n)
	}
	if err := l.s.FlushUsageRetries(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestUsageWriteFollowsARaisedAdmissionBoundPostgres: with
// storage.database.admission_timeout raised for a far or busy database,
// the usage write at the end of a request gets that bound: a write held
// 3 s commits on its first try. Its fixed 1.5 s failed it (counted in
// gateway_usage_write_failures_total) and left the row to the retrier.
func TestUsageWriteFollowsARaisedAdmissionBoundPostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	l.s.databaseBounds.admission.Store(int64(6 * time.Second))
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_usage_events")
	time.AfterFunc(3*time.Second, release)
	if got := l.send(testToken, "POST", "/v1/chat/completions", "raised-bound-1", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if n := l.s.metrics.Operational().UsageWriteFailures; n != 0 {
		t.Fatal("the first usage write failed within the admission bound", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='raised-bound-1'`); n != 1 {
		t.Fatalf("%d usage rows right after the request, want one", n)
	}
}

// TestChargedUsageBacklogRefusesInferencePostgres: while the charged
// usage records waiting for the database fill the deferred writer, a new
// inference request is refused with 503 before its provider is called:
// usage is never held only in memory. It is served again once the backlog
// drains.
func TestChargedUsageBacklogRefusesInferencePostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	l := newTenantLab(t, upstream.URL)
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := l.send(testToken, "POST", "/v1/chat/completions", "backlog-0", request); got.Code != 200 {
		t.Fatal("before the backlog", got.Code, got.Body.String())
	}
	before := calls.Load()
	r := l.s.usageRetries()
	var down atomic.Bool
	down.Store(true)
	write := func(context.Context) error {
		if down.Load() {
			return context.DeadlineExceeded
		}
		return nil
	}
	for range usageRetryQueue {
		r.add("held", true, write)
	}
	got := l.send(testToken, "POST", "/v1/chat/completions", "backlog-1", request)
	if got.Code != 503 || !strings.Contains(got.Body.String(), "provider was not called") || calls.Load() != before {
		t.Fatalf("a full charged backlog = %d %s (provider calls %d -> %d)", got.Code, got.Body.String(), before, calls.Load())
	}
	down.Store(false)
	l.waitFor("the backlog to drain", func() bool { return r.charged.Load() == 0 })
	if got := l.send(testToken, "POST", "/v1/chat/completions", "backlog-2", request); got.Code != 200 {
		t.Fatal("after the backlog", got.Code, got.Body.String())
	}
	for _, reason := range telemetry.DeferredDropReasons {
		if got := dropped(t, l.s, telemetry.DeferredUsage, reason); got != "0" {
			t.Fatal("a charged record was dropped", reason, got)
		}
	}
}

// TestExecutionAuditRecordRetriedAfterSlowDatabasePostgres: an execution
// audit record whose first write outlasts its 2 s bound (the table closed
// to writes, reads still answered) is written by the deferred writer once
// the database takes writes again, once; before, it was counted in a field
// nothing read, logged, and lost.
func TestExecutionAuditRecordRetriedAfterSlowDatabasePostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE gateway_extension_executions IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	x := store.ExtensionExecution{ID: newExecutionID(), Runtime: "javascript", Hook: "code_mode", TeamID: l.acmeTeam, KeyID: "test", Outcome: "ok", DurationMS: 3, RequestID: "audit-slow-1"}
	l.s.recordExecution(ctx, telemetry.DeferredCodeModeAudit, x)
	if n := l.count(`SELECT count(*) FROM gateway_extension_executions WHERE request_id='audit-slow-1'`); n != 0 {
		t.Fatal("the first write was not held", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	l.waitFor("the retried audit record", func() bool {
		return l.count(`SELECT count(*) FROM gateway_extension_executions WHERE request_id='audit-slow-1'`) == 1
	})
	if err := l.s.FlushUsageRetries(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := l.count(`SELECT count(*) FROM gateway_extension_executions WHERE request_id='audit-slow-1'`); n != 1 {
		t.Fatal("audit rows", n)
	}
	if got := dropped(t, l.s, telemetry.DeferredCodeModeAudit, telemetry.DropShutdown); got != "0" {
		t.Fatal("dropped", got)
	}
}

// TestRefusedUsageRecordKeepsValuationPostgres: a charged usage
// record PostgreSQL refuses for good (here a CHECK constraint that refuses
// the full row) is not retried for ever and not dropped: the request is
// kept as an accounting-only row with its tokens, valuation and the
// usage_record_refused error code. It is counted as refused_kept and leaves the backlog.
// Before, the record stayed queued for as long as the process ran, counted
// toward the backlog that refuses inference, and no row ever appeared.
func TestRefusedUsageRecordKeepsValuationPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	t.Cleanup(upstream.Close)
	l := newTenantLab(t, upstream.URL)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["usage_valuation"] = true })
	ctx := context.Background()
	if _, err := l.sql.Exec(ctx, `ALTER TABLE gateway_usage_events ADD CONSTRAINT test_refuse_full_row CHECK (request_id<>'refused-1' OR coalesce(error_code,'')='usage_record_refused') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = l.sql.Exec(context.Background(), `ALTER TABLE gateway_usage_events DROP CONSTRAINT IF EXISTS test_refuse_full_row`)
	})
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := l.send(testToken, "POST", "/v1/chat/completions", "refused-1", request); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.waitFor("the accounting-only row", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='refused-1'`) == 1
	})
	// The fixture charges USD 1 per million input tokens and USD 2 per million output tokens.
	if n := l.count(`SELECT count(*) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='refused-1' AND e.error_code='usage_record_refused' AND e.input_tokens=7 AND e.output_tokens=3 AND e.status=200 AND v.state='known' AND v.amount_usd=0.000013`); n != 1 {
		var row string
		_ = l.sql.QueryRow(ctx, `SELECT row_to_json(x)::text FROM (SELECT e.error_code,e.input_tokens,e.output_tokens,e.status,v.state,v.reason,v.amount_usd FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id='refused-1') x`).Scan(&row)
		t.Fatal("the kept row must carry the measured tokens and their original cost", n, row)
	}
	r := l.s.usageRetries()
	l.waitFor("the refused record to leave the backlog", func() bool { return r.charged.Load() == 0 })
	if got := dropped(t, l.s, telemetry.DeferredUsage, telemetry.DropRefusedKept); got != "1" {
		t.Fatal("refused_kept", got)
	}
	// The next request is written as usual, once.
	if got := l.send(testToken, "POST", "/v1/chat/completions", "after-refused", request); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='after-refused' AND error_code IS NULL`); n != 1 {
		t.Fatal("the next request's row", n)
	}
	if err := l.s.FlushUsageRetries(ctx); err != nil {
		t.Fatal(err)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='refused-1'`); n != 1 {
		t.Fatal("kept rows", n)
	}
}

// TestUsageWriteTakesTheAdmissionReservePostgres: the usage write carries
// the request's charge, so it may take the connections reserved for
// admission. With the unreserved share held by two slow steps (a pool of
// three, one reserved), the usage write still commits at once. Before, it
// waited for an unreserved slot until acquire_timeout and went to the
// deferred writer.
func TestUsageWriteTakesTheAdmissionReservePostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	_, url := isolatedPostgresStore(t)
	ctx := context.Background()
	maxConns, reserved := int32(3), int32(1)
	db, err := store.OpenConfigured(ctx, url, config.Storage{Database: config.DatabaseConfig{MaxConns: maxConns, AdmissionReservedConnections: &reserved, AcquireTimeout: "300ms"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s := fixture(t, upstream.URL)
	s.SetStore(db, 0)
	editLiveConfig(s, func(c *config.Config) { c.Features["usage_analytics"] = true })
	release := lockTables(t, url, "gateway_request_client_sources")
	// Two ordinary steps hold the two unreserved connections, waiting on
	// the lock.
	held := make(chan error, 2)
	for i := range 2 {
		go func() {
			stepCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			held <- db.RecordClientSource(stepCtx, store.ClientSource{RequestID: fmt.Sprintf("holder-%d", i), KeyID: "test", ClientIP: netip.MustParseAddr("192.0.2.1"), ObservedAt: time.Now()}, 1)
		}()
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rtEventually(t, "the two holders to wait on the lock", func() bool {
		return rtInt(t, conn, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE 'INSERT INTO gateway_request_client_sources%'`) == 2
	})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("X-Request-Id", "reserve-1")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE request_id='reserve-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 || s.metrics.Operational().UsageWriteFailures != 0 {
		t.Fatal("the usage write did not take the admission reserve", n, s.metrics.Operational().UsageWriteFailures)
	}
	release()
	for range 2 {
		if err := <-held; err != nil {
			t.Fatal(err)
		}
	}
	_ = s.FlushUsageRetries(ctx)
}

// TestExecutionAuditWriteStaysShortPostgres: the execution audit write on
// the request path keeps its 2 s whatever the background bound says
// (30 s in the fixture): with the table held 4 s, it gives up after about
// 2 s and the deferred writer writes it once the table is free. Before, it
// took the background bound and the background share, and waited out the
// lock on the request path.
func TestExecutionAuditWriteStaysShortPostgres(t *testing.T) {
	l := newTenantLab(t, (&recordingUpstream{}).serve(t))
	if l.s.backgroundBound() < 10*time.Second {
		t.Fatal("the fixture's background bound", l.s.backgroundBound())
	}
	release := lockTables(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"), "gateway_extension_executions")
	time.AfterFunc(4*time.Second, release)
	x := store.ExtensionExecution{ID: newExecutionID(), Runtime: "javascript", Hook: "code_mode", TeamID: l.acmeTeam, KeyID: "test", Outcome: "ok", DurationMS: 3, RequestID: "audit-short-1"}
	start := time.Now()
	l.s.recordExecution(context.Background(), telemetry.DeferredCodeModeAudit, x)
	if took := time.Since(start); took >= 3500*time.Millisecond {
		t.Fatal("the audit write held the request path", took)
	}
	l.waitFor("the deferred audit record", func() bool {
		return l.count(`SELECT count(*) FROM gateway_extension_executions WHERE request_id='audit-short-1'`) == 1
	})
}

// TestGatewayReadsAnswerWhileUsageBacklogIsFullPostgres: the usage
// backlog refuses only requests that will call a provider. The reads the
// gateway answers from its own records (files, batch status, the model
// list, the fine-tuning job and container lists, whose provider refresh is
// skipped while the backlog is full) keep answering and call no provider;
// an inference request is still refused. Before, the fine-tuning and
// container lists answered 503 with the backlog full.
func TestGatewayReadsAnswerWhileUsageBacklogIsFullPostgres(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"upstream-model","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	l := newTenantLab(t, upstream.URL)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		for _, f := range []string{"batches", "fine_tuning", "openai_responses", "containers"} {
			c.Features[f] = true
		}
		c.Keys[0].Scopes = append(c.Keys[0].Scopes, "batches:write")
	})
	answer := fillUsageBacklog(l.s)
	defer answer()
	// A job that may still change: listing it would refresh it from the
	// provider, which waits while the backlog is full.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("purpose", "fine-tune")
	fw, _ := mw.CreateFormFile("file", "train.jsonl")
	_, _ = fw.Write([]byte(`{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}` + "\n"))
	_ = mw.Close()
	upload := httptest.NewRequest("POST", "/v1/files", &body)
	upload.Header.Set("Authorization", "Bearer "+testToken)
	upload.Header.Set("Content-Type", mw.FormDataContentType())
	uploaded := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(uploaded, upload)
	var file struct{ ID string }
	if err := json.Unmarshal(uploaded.Body.Bytes(), &file); err != nil || uploaded.Code != 200 {
		t.Fatal("upload with the backlog full", uploaded.Code, uploaded.Body.String())
	}
	if _, err := l.db.CreateFineTuningJob(context.Background(), store.FineTuningJob{ID: "ftjob-backlog", TeamID: l.acmeTeam, KeyID: "test", ProviderID: l.s.config.Load().Providers[0].ID, Model: "public", UpstreamModel: "upstream-model", TrainingFileID: file.ID, Status: "running", Snapshot: json.RawMessage(`{}`), RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
	if got := l.send(testToken, "GET", "/v1/fine_tuning/jobs", "", ""); got.Code != 200 || !strings.Contains(got.Body.String(), "ftjob-backlog") {
		t.Fatal("the stored job", got.Code, got.Body.String())
	}
	for _, path := range []string{"/v1/files", "/v1/batches", "/v1/models", "/v1/fine_tuning/jobs", "/v1/containers"} {
		if got := l.send(testToken, "GET", path, "", ""); got.Code != 200 {
			t.Errorf("GET %s with the backlog full: %d %s", path, got.Code, got.Body.String())
		}
	}
	if got := l.send(testToken, "POST", "/v1/chat/completions", "", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`); got.Code != 503 || !strings.Contains(got.Body.String(), "storage_unavailable") {
		t.Fatal("inference with the backlog full", got.Code, got.Body.String())
	}
	if n := calls.Load(); n != 0 {
		t.Fatal("a provider was called with the backlog full", n)
	}
}
