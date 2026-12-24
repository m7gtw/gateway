package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/testwait"
)

// syncBuffer collects logs written by concurrent goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// gatedModel is a chat upstream that counts calls per prompt and, when
// held, answers only after release (or when the caller gives up).
type gatedModel struct {
	srv     *httptest.Server
	mu      sync.Mutex
	calls   map[string]int
	started chan string
	hold    chan struct{}
	once    sync.Once
}

func newGatedModel(t *testing.T, hold bool) *gatedModel {
	m := &gatedModel{calls: map[string]int{}, started: make(chan string, 1000)}
	if hold {
		m.hold = make(chan struct{})
	}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		prompt := ""
		if len(in.Messages) > 0 {
			prompt = textOf(in.Messages[len(in.Messages)-1]["content"])
		}
		m.mu.Lock()
		m.calls[prompt]++
		m.mu.Unlock()
		select {
		case m.started <- prompt:
		default:
		}
		if m.hold != nil {
			holdLimit := testwait.NewDeadline(t, r, "m.hold")
			defer holdLimit.Stop()
			select {
			case <-m.hold:
			case <-r.Context().Done():
				return
			case <-holdLimit.C:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "answer to " + prompt}}}, "usage": map[string]int{"prompt_tokens": 2, "completion_tokens": 2}})
	}))
	t.Cleanup(func() { m.release(); m.srv.Close() })
	return m
}

func (m *gatedModel) release() {
	if m.hold != nil {
		m.once.Do(func() { close(m.hold) })
	}
}

func (m *gatedModel) total() (calls int, duplicated []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for prompt, n := range m.calls {
		calls += n
		if n > 1 {
			duplicated = append(duplicated, prompt)
		}
	}
	return calls, duplicated
}

func (m *gatedModel) waitStarted(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-m.started:
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d upstream calls started", i, n)
		}
	}
}

// workLab is two gateway replicas on one database, sharing a fake model.
type workLab struct {
	a, b   *Server
	db     *store.Store
	conn   *pgx.Conn
	model  *gatedModel
	logs   *syncBuffer
	admin  string
	csrf   string
	team   string
	keyID  string
	secret string
}

var fastWork = workTiming{leaseTTL: 2 * time.Second, leaseRenew: 100 * time.Millisecond, resumeEvery: 100 * time.Millisecond, writeBackoff: []time.Duration{0, 10 * time.Millisecond, 20 * time.Millisecond}, cancelGrace: 2 * time.Second}

func newWorkLab(t *testing.T, hold bool) *workLab {
	t.Helper()
	lab := &workLab{model: newGatedModel(t, hold), logs: &syncBuffer{}}
	lab.a, lab.db, lab.admin = ownershipFixture(t, lab.model.srv.URL)
	lab.csrf = strings.Split(lab.admin, ".")[1]
	c := lab.a.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	t.Setenv("TEST_EVAL_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	c.Storage.ProviderEncryptionKeyEnv = "TEST_EVAL_ENCRYPTION_KEY"
	for _, f := range []string{"chat_completions", "batches", "evals", "eval_capture"} {
		c.Features[f] = true
	}
	c.Models = append(c.Models,
		config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}},
		config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
	addTestTextPrices(c, "a", "good-model", "judge-model")
	var team store.Team
	json.Unmarshal(lab.write("POST", "/api/admin/teams", `{"name":"Work"}`).Body.Bytes(), &team)
	lab.team = team.ID
	created := lab.write("POST", "/api/admin/keys", `{"alias":"w`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["good"],"scopes":["batches:write","route:chat","scores:write"]}`)
	var k struct {
		Key    struct{ ID string } `json:"key"`
		Secret string
	}
	json.Unmarshal(created.Body.Bytes(), &k)
	if k.Key.ID == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	lab.keyID, lab.secret = k.Key.ID, k.Secret
	log := slog.New(slog.NewJSONHandler(lab.logs, nil))
	lab.a.log = log
	lab.b = New(c, log)
	lab.b.SetStore(lab.db, 0)
	for _, s := range []*Server{lab.a, lab.b} {
		s.bg.timing = fastWork
		s.Handler()
	}
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	lab.conn = conn
	t.Cleanup(func() {
		lab.model.release()
		for _, s := range []*Server{lab.a, lab.b} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			s.StopBackgroundWork(ctx)
			cancel()
		}
		conn.Close(context.Background())
	})
	return lab
}

func (l *workLab) write(method, path, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(l.a, method, path, l.admin, l.csrf, body)
}

func (l *workLab) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := l.conn.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (l *workLab) newBatch(t *testing.T, id string, n int) {
	t.Helper()
	ctx := context.Background()
	if _, err := l.db.CreateFile(ctx, store.File{ID: "file-" + id, TeamID: l.team, KeyID: l.keyID, Filename: "in.jsonl", Purpose: "batch", Content: []byte("{}"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	items := make([]store.BatchItem, n)
	for i := range items {
		items[i] = store.BatchItem{Line: i + 1, CustomID: fmt.Sprintf("c%d", i), Body: json.RawMessage(fmt.Sprintf(`{"model":"good","messages":[{"role":"user","content":"%s-%d"}]}`, id, i))}
	}
	if _, err := l.db.CreateBatch(ctx, store.Batch{ID: id, TeamID: l.team, KeyID: l.keyID, InputFileID: "file-" + id, Endpoint: "/v1/chat/completions", Models: []string{"good"}, ExpiresAt: time.Now().Add(time.Hour)}, items); err != nil {
		t.Fatal(err)
	}
}

// itemStates counts batch items by status, and those whose error is the
// drain refusal.
func (l *workLab) itemStates(t *testing.T, batch string) (states map[string]int, drained int) {
	t.Helper()
	rows, err := l.conn.Query(context.Background(), `SELECT status,COALESCE(error,''),COALESCE(response::text,'') FROM gateway_batch_items WHERE batch_id=$1`, batch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	states = map[string]int{}
	for rows.Next() {
		var status, errText, response string
		if err := rows.Scan(&status, &errText, &response); err != nil {
			t.Fatal(err)
		}
		states[status]++
		if strings.Contains(errText+response, "draining") {
			drained++
		}
	}
	return states, drained
}

func (l *workLab) batchRow(t *testing.T, id string) (status string, owner *string) {
	t.Helper()
	if err := l.conn.QueryRow(context.Background(), `SELECT status,lease_owner FROM gateway_batches WHERE id=$1`, id).Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	return status, owner
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for", what)
}

// An internal call made by work admitted before the drain finishes; a
// new client request is still refused.
func TestInternalCallsFinishDuringDrain(t *testing.T) {
	s := fixture(t)
	s.Handler()
	s.BeginDrain()
	if w := call(s, "GET", "/v1/models", testToken, ""); w.Code != 503 || !strings.Contains(w.Body.String(), "draining") {
		t.Fatal("client request admitted while draining", w.Code)
	}
	rec := s.internalCall(context.Background(), "GET", "/v1/models", nil, &config.Key{ID: "eval:x", Principal: "eval:x", Kind: "service_account", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}, "eval.x.1")
	if rec.Code != 200 {
		t.Fatal("internal call refused while draining", rec.Code, rec.Body.String())
	}
	// A request cannot pose as an internal one.
	r := httptest.NewRequest("GET", "/v1/models", nil)
	if isInternalCall(r) || isInternalCall(r.WithContext(context.WithValue(r.Context(), internalCallerKey{}, (*config.Key)(nil)))) {
		t.Fatal("request without an in-process caller taken as internal")
	}
}

// On drain a batch stops dispatching, the items in flight finish and
// are stored (not failed with "draining"), the rest stays pending, the lease
// is released, and another replica finishes the batch without repeating a
// paid call.
func TestBatchDrainLeavesWorkResumablePostgres(t *testing.T) {
	lab := newWorkLab(t, true)
	lab.newBatch(t, "batch_drain", 6)
	lab.a.startBatch("batch_drain")
	lab.model.waitStarted(t, 2)
	lab.a.BeginDrain()
	lab.model.release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	lab.a.StopBackgroundWork(ctx)
	cancel()
	if n := lab.a.bg.inFlight(); n != 0 {
		t.Fatal("background work still running after stop", n)
	}
	states, drained := lab.itemStates(t, "batch_drain")
	if drained != 0 || states["failed"] != 0 || states["completed"] != 2 || states["pending"] != 4 {
		t.Fatalf("items after drain: %v (refused by the drain: %d)", states, drained)
	}
	status, owner := lab.batchRow(t, "batch_drain")
	if status != "in_progress" || owner != nil {
		t.Fatal("batch after drain", status, owner)
	}
	// A draining replica takes no new work, even from a sweep.
	lab.a.ResumeBatches(context.Background())
	if lab.a.localWork() != 0 {
		t.Fatal("draining replica resumed a batch")
	}
	lab.b.ResumeBatches(context.Background())
	waitFor(t, "batch completed by the other replica", func() bool { s, _ := lab.batchRow(t, "batch_drain"); return s == "completed" })
	if calls, dup := lab.model.total(); calls != 6 || len(dup) != 0 {
		t.Fatal("paid calls", calls, dup)
	}
	if b, _ := lab.db.GetBatch(context.Background(), "batch_drain", ""); b.Completed != 6 || b.Failed != 0 || b.OutputFileID == "" {
		t.Fatalf("resumed batch: %+v", b)
	}
}

// Past the shutdown deadline the items in flight are cancelled; they
// stay pending (resumable), never failed, and nothing keeps running.
func TestBatchShutdownDeadlineLeavesItemsPendingPostgres(t *testing.T) {
	lab := newWorkLab(t, true)
	lab.newBatch(t, "batch_deadline", 4)
	before := runtime.NumGoroutine()
	lab.a.startBatch("batch_deadline")
	lab.model.waitStarted(t, 2)
	lab.a.BeginDrain()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	started := time.Now()
	lab.a.StopBackgroundWork(ctx)
	cancel()
	if time.Since(started) > fastWork.cancelGrace+time.Second {
		t.Fatal("stop did not respect its deadline", time.Since(started))
	}
	if n := lab.a.bg.inFlight(); n != 0 {
		t.Fatal("work left running", n)
	}
	states, _ := lab.itemStates(t, "batch_deadline")
	if states["pending"] != 4 {
		t.Fatalf("cancelled items: %v", states)
	}
	if status, owner := lab.batchRow(t, "batch_deadline"); status == "failed" || owner != nil {
		t.Fatal("batch after deadline", status, owner)
	}
	if !strings.Contains(lab.logs.String(), "background_work_cancelled") {
		t.Fatal("deadline cancellation not logged")
	}
	waitFor(t, "batch goroutines to exit", func() bool { return runtime.NumGoroutine() <= before+2 })
}

// Replicas sweeping the same batches at once run every item exactly
// once, and the sweeps keep going until no batch is left.
func TestBatchLeasesAcrossReplicasPostgres(t *testing.T) {
	lab := newWorkLab(t, false)
	const batches, items = 6, 3
	for i := 0; i < batches; i++ {
		lab.newBatch(t, fmt.Sprintf("batch_r%d", i), items)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneA, doneB := lab.a.StartEvalWorker(ctx), lab.b.StartEvalWorker(ctx)
	defer func() { cancel(); <-doneA; <-doneB }()
	waitFor(t, "all batches completed", func() bool {
		var open int
		_ = lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_batches WHERE status<>'completed'`).Scan(&open)
		return open == 0
	})
	if calls, dup := lab.model.total(); calls != batches*items || len(dup) != 0 {
		t.Fatal("paid calls across replicas", calls, dup)
	}
}

// Cancelling on one replica stops the batch running on another at its
// next lease renewal; it pays for nothing more.
func TestBatchCancelReachesOwningReplicaPostgres(t *testing.T) {
	lab := newWorkLab(t, true)
	lab.newBatch(t, "batch_cancel", 10)
	lab.b.ResumeBatches(context.Background())
	lab.model.waitStarted(t, 2)
	if _, owner := lab.batchRow(t, "batch_cancel"); owner == nil || *owner != evalsHost(lab.b).WorkOwner() {
		t.Fatal("batch not owned by replica b", owner)
	}
	if w := lab.write("POST", "/api/admin/batches/batch_cancel/cancel", `{}`); w.Code != 200 {
		t.Fatal("cancel", w.Code, w.Body.String())
	}
	waitFor(t, "replica b to stop", func() bool { return lab.b.bg.inFlight() == 0 })
	lab.model.release()
	time.Sleep(200 * time.Millisecond)
	if calls, _ := lab.model.total(); calls != 2 {
		t.Fatal("calls after a cancel on another replica", calls)
	}
	if status, _ := lab.batchRow(t, "batch_cancel"); status != "cancelled" {
		t.Fatal("status", status)
	}
	if states, _ := lab.itemStates(t, "batch_cancel"); states["failed"] != 0 {
		t.Fatalf("cancel marked items failed: %v", states)
	}
}

// injectWriteFailures makes the next n updates of table fail.
func (l *workLab) injectWriteFailures(t *testing.T, table string, n int) {
	t.Helper()
	l.exec(t, `CREATE SEQUENCE IF NOT EXISTS injected_failures`)
	l.exec(t, `CREATE OR REPLACE FUNCTION injected_write_failure() RETURNS trigger AS $$ BEGIN IF nextval('injected_failures') <= `+fmt.Sprint(n)+` THEN RAISE EXCEPTION 'injected write failure'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql`)
	l.exec(t, `DROP TRIGGER IF EXISTS injected_write_failure ON `+table)
	l.exec(t, `SELECT setval('injected_failures',1,false)`)
	l.exec(t, `CREATE TRIGGER injected_write_failure BEFORE UPDATE ON `+table+` FOR EACH ROW EXECUTE FUNCTION injected_write_failure()`)
}

// A failed write of a paid result is retried; when it keeps failing the
// item stays pending (resumable), the batch is neither finalized nor failed,
// and the cause is logged.
func TestBatchResultWriteRetriedPostgres(t *testing.T) {
	lab := newWorkLab(t, false)
	lab.injectWriteFailures(t, "gateway_batch_items", 2)
	lab.newBatch(t, "batch_retry", 1)
	lab.a.startBatch("batch_retry")
	waitFor(t, "batch completed after write retries", func() bool { s, _ := lab.batchRow(t, "batch_retry"); return s == "completed" })
	if b, _ := lab.db.GetBatch(context.Background(), "batch_retry", ""); b.Completed != 1 || b.Failed != 0 {
		t.Fatalf("retried batch: %+v", b)
	}

	lab.injectWriteFailures(t, "gateway_batch_items", 1000)
	lab.newBatch(t, "batch_lost", 1)
	lab.a.startBatch("batch_lost")
	waitFor(t, "write attempts to end", func() bool { return strings.Contains(lab.logs.String(), "batch_item_result_not_stored") })
	waitFor(t, "work to stop", func() bool { return lab.a.bg.inFlight() == 0 })
	states, _ := lab.itemStates(t, "batch_lost")
	status, owner := lab.batchRow(t, "batch_lost")
	if states["pending"] != 1 || status != "in_progress" || owner != nil {
		t.Fatalf("unsaved result: items %v, batch %s, owner %v", states, status, owner)
	}
	if logs := lab.logs.String(); !strings.Contains(logs, "injected write failure") || !strings.Contains(logs, "batch_interrupted") {
		t.Fatal("cause not logged")
	}
	// Once the database accepts writes, a sweep finishes it.
	lab.exec(t, `DROP TRIGGER injected_write_failure ON gateway_batch_items`)
	lab.b.ResumeBatches(context.Background())
	waitFor(t, "resumed batch", func() bool { s, _ := lab.batchRow(t, "batch_lost"); return s == "completed" })
}

func (l *workLab) newRun(t *testing.T, id string, n int) {
	t.Helper()
	ctx := context.Background()
	l.exec(t, `INSERT INTO gateway_eval_datasets(id,team_id,name) VALUES($1,$2,$1) ON CONFLICT DO NOTHING`, "ds_"+id, l.team)
	items := make([]store.EvalDatasetItem, n)
	for i := range items {
		items[i] = store.EvalDatasetItem{ID: fmt.Sprintf("i%d", i), Input: json.RawMessage(fmt.Sprintf(`"%s-%d"`, id, i))}
	}
	if _, err := l.db.CreateRun(ctx, store.EvalRun{ID: id, TeamID: l.team, Name: id, DatasetID: "ds_" + id, DatasetAsOf: time.Now(), Model: "good", Evaluators: json.RawMessage(`[]`), CreatedBy: "test"}, items, "test", "req"); err != nil {
		t.Fatal(err)
	}
}

func (l *workLab) runItems(t *testing.T, run string) map[string]int {
	t.Helper()
	items, err := l.db.RunItems(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	for _, it := range items {
		states[it.Status]++
	}
	return states
}

// Evaluation runs: a drain leaves them resumable, a failed
// result write leaves the item pending, and another replica finishes.
func TestEvalRunDrainAndResumePostgres(t *testing.T) {
	lab := newWorkLab(t, true)
	lab.newRun(t, "run_drain", 5)
	// The run starts as the eval worker starts a queued one.
	lab.a.ResumeEvalRuns(context.Background())
	lab.model.waitStarted(t, 2)
	lab.a.BeginDrain()
	lab.model.release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	lab.a.StopBackgroundWork(ctx)
	cancel()
	if states := lab.runItems(t, "run_drain"); states["completed"] != 2 || states["pending"] != 3 || states["failed"] != 0 {
		t.Fatalf("run items after drain: %v", states)
	}
	if run, _ := lab.db.GetRun(context.Background(), "run_drain", true, nil); run.Status != "running" {
		t.Fatal("run after drain", run.Status)
	}
	// Replica b cannot store results at first: the items stay pending.
	lab.injectWriteFailures(t, "gateway_eval_run_items", 1000)
	lab.b.ResumeEvalRuns(context.Background())
	waitFor(t, "unsaved run result logged", func() bool { return strings.Contains(lab.logs.String(), "eval_run_item_result_not_stored") })
	waitFor(t, "replica b to stop", func() bool { return lab.b.bg.inFlight() == 0 })
	if run, _ := lab.db.GetRun(context.Background(), "run_drain", true, nil); run.Status != "running" || lab.runItems(t, "run_drain")["pending"] != 3 {
		t.Fatal("run with unsaved results", run.Status, lab.runItems(t, "run_drain"))
	}
	lab.exec(t, `DROP TRIGGER injected_write_failure ON gateway_eval_run_items`)
	lab.b.ResumeEvalRuns(context.Background())
	waitFor(t, "run completed", func() bool {
		run, _ := lab.db.GetRun(context.Background(), "run_drain", true, nil)
		return run.Status == "completed"
	})
	if states := lab.runItems(t, "run_drain"); states["completed"] != 5 {
		t.Fatalf("resumed run: %v", states)
	}
}

// Live evaluation: a storage error looking up the evaluator is
// retried and spends the attempt; a stop of the worker gives the attempt
// back; a deleted evaluator ends the run; a draining worker claims nothing.
func TestRunEvaluatorJobErrorClassesPostgres(t *testing.T) {
	lab := newWorkLab(t, false)
	s := lab.a
	// The job loop runs nothing unless evaluators are on.
	editLiveConfig(s, evaluatorsLive)
	ctx := context.Background()
	out, _ := json.Marshal(map[string]any{"data_type": "boolean"})
	ev, err := lab.db.SaveEvaluator(ctx, store.EvalEvaluator{ID: "ev_classes", TeamID: lab.team, Name: "correct", JudgeModel: "judge", Prompt: "Q {{input}} A {{output}} ok?", Output: out}, store.EvaluatorSave{}, "t", "r")
	if err != nil {
		t.Fatal(err)
	}
	if ev, err = lab.db.PublishEvaluator(ctx, ev.ID, true, nil, ev.Version, "t", "r"); err != nil {
		t.Fatal(err)
	}
	if _, err = lab.db.SetEvaluatorStatus(ctx, ev.ID, true, nil, store.EvaluatorActive, "", "t", "r"); err != nil {
		t.Fatal(err)
	}
	if n, err := lab.db.QueueEvaluatorJobs(ctx, []store.EvaluatorJob{{EvaluatorID: ev.ID, EvaluatorVersion: ev.Version, TeamID: lab.team, Scope: "span", Target: "0123456789abcdef", TraceID: strings.Repeat("ab", 16), SpanID: "0123456789abcdef", Kind: store.EvaluatorJobLive, DueAt: time.Now()}}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// runNow makes the job due and runs it on the module's job loop.
	runNow := func() {
		t.Helper()
		lab.exec(t, `UPDATE gateway_eval_jobs SET next_at=now()`)
		if runDueEvaluatorJobs(t, s, lab.conn) != 1 {
			t.Fatal("the job was not due")
		}
	}
	job := func() (status string, attempts int, errText, outcome string) {
		_ = lab.conn.QueryRow(ctx, `SELECT status,attempts,COALESCE(error,''),COALESCE(outcome,'') FROM gateway_eval_jobs`).Scan(&status, &attempts, &errText, &outcome)
		return
	}

	lab.exec(t, `ALTER TABLE gateway_eval_evaluators RENAME TO gateway_eval_evaluators_away`)
	runNow()
	lab.exec(t, `ALTER TABLE gateway_eval_evaluators_away RENAME TO gateway_eval_evaluators`)
	if status, attempts, errText, _ := job(); status != "pending" || attempts != 1 || errText != "evaluator unavailable" {
		t.Fatal("transient error", status, attempts, errText)
	}

	// The worker stops while the job waits on the database (the test holds
	// the evaluators table): the job goes back to the queue with its
	// attempt.
	loop := evalsLoop(t, s, "evaluatorJobLoop") // before the lock: starting the workers reads the table
	lock, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(context.Background())
	if _, err := lock.Exec(ctx, `BEGIN; LOCK TABLE gateway_eval_evaluators IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	lab.exec(t, `UPDATE gateway_eval_jobs SET next_at=now()`)
	wctx, stop := context.WithCancel(ctx)
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); loop(wctx) }()
	waitFor(t, "the job claimed", func() bool { status, _, _, _ := job(); return status == "running" })
	stop()
	<-loopDone
	if _, err := lock.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if status, attempts, _, _ := job(); status != "pending" || attempts != 1 {
		t.Fatal("a stopped worker spent an attempt", status, attempts)
	}

	if err := lab.db.DeleteEvaluator(ctx, ev.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	runNow()
	if status, _, _, outcome := job(); status != "done" || outcome != "evaluator_deleted" {
		t.Fatal("job of a deleted evaluator", status, outcome)
	}

	// Draining: the worker claims no job.
	lab.exec(t, `UPDATE gateway_eval_jobs SET status='pending',attempts=0,outcome=NULL,next_at=now()`)
	s.BeginDrain()
	wctx, wcancel := context.WithCancel(ctx)
	done := s.StartEvalWorker(wctx)
	time.Sleep(2500 * time.Millisecond)
	wcancel()
	<-done
	if status, attempts, _, _ := job(); status != "pending" || attempts != 0 {
		t.Fatal("a draining worker claimed a job", status, attempts)
	}
}

// A failed purge is logged, and retried sooner than the hourly cadence.
func TestPurgeFailureIsLoggedPostgres(t *testing.T) {
	lab := newWorkLab(t, false)
	if next := lab.a.purgeExpired(context.Background(), lab.a.config.Load()); next != time.Hour {
		t.Fatal("healthy purge cadence", next)
	}
	lab.exec(t, `ALTER TABLE gateway_eval_team_captures RENAME TO gateway_eval_team_captures_away`)
	next := lab.a.purgeExpired(context.Background(), lab.a.config.Load())
	lab.exec(t, `ALTER TABLE gateway_eval_team_captures_away RENAME TO gateway_eval_team_captures`)
	if next != purgeRetry {
		t.Fatal("failed purge cadence", next)
	}
	logs := lab.logs.String()
	if !strings.Contains(logs, `"msg":"eval_captures_purge_failed"`) || !strings.Contains(logs, "gateway_eval_team_captures") {
		t.Fatal("purge failure not logged with its cause", logs)
	}
}

// capture writes are bounded, and StopBackgroundWork waits for them.
func TestCaptureWritesBoundedAndAwaited(t *testing.T) {
	s := fixture(t)
	logs := &syncBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	before := runtime.NumGoroutine()
	release := make(chan struct{})
	var ran atomic.Int32
	for i := 0; i < maxCapturesInFlight+20; i++ {
		s.goCapture(func() { <-release; ran.Add(1) })
	}
	if n := s.bg.inFlight(); n != maxCapturesInFlight {
		t.Fatal("captures in flight", n)
	}
	if !strings.Contains(logs.String(), "eval_capture_dropped") {
		t.Fatal("dropped capture not logged")
	}
	stopped := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s.StopBackgroundWork(ctx)
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("stop returned with captures in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-stopped
	if ran.Load() != maxCapturesInFlight || s.bg.inFlight() != 0 {
		t.Fatal("captures", ran.Load(), s.bg.inFlight())
	}
	waitFor(t, "capture goroutines to exit", func() bool { return runtime.NumGoroutine() <= before+1 })
	// Slots are free again.
	s.goCapture(func() {})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !s.bg.wait(ctx) {
		t.Fatal("capture after stop")
	}
}

// A database error is never shown to the client: an identifier the
// database refuses is a fixed 400, an outage a logged 503.
func TestEvalInputStorageErrorsDoNotLeakPostgres(t *testing.T) {
	lab := newWorkLab(t, false)
	score := func(target string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"name": "helpful", "data_type": "numeric", "value": 1, "target": map[string]string{"type": "request", "id": target}})
		r := httptest.NewRequest("POST", "/v1/scores", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+lab.secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		lab.a.Handler().ServeHTTP(w, r)
		return w
	}
	leaks := func(body string) bool {
		for _, s := range []string{"SQLSTATE", "byte sequence", "0x00", "relation", "gateway_"} {
			if strings.Contains(body, s) {
				return true
			}
		}
		return false
	}
	if w := score("bad\x00id"); w.Code != 400 || leaks(w.Body.String()) {
		t.Fatal("refused identifier", w.Code, w.Body.String())
	}
	if w := score("unknown-request"); w.Code != 400 || !strings.Contains(w.Body.String(), "target request not found") {
		t.Fatal("validation message kept", w.Code, w.Body.String())
	}
	q := url.Values{"team_id": {lab.team}, "target_type": {"request"}, "target_id": {"bad\x00id"}}
	if w := adminGet(lab.a, "/api/admin/evals/comments?"+q.Encode(), lab.admin); w.Code != 404 || leaks(w.Body.String()) {
		t.Fatal("comments on a refused identifier", w.Code, w.Body.String())
	}
	body, _ := json.Marshal(map[string]string{"team_id": lab.team, "target_type": "session", "target_id": "s\x00", "content": "note"})
	if w := lab.write("POST", "/api/admin/evals/comments", string(body)); w.Code != 400 || leaks(w.Body.String()) {
		t.Fatal("comment on a refused identifier", w.Code, w.Body.String())
	}
	lab.exec(t, `ALTER TABLE gateway_usage_events RENAME TO gateway_usage_events_away`)
	w := score("any-request")
	lab.exec(t, `ALTER TABLE gateway_usage_events_away RENAME TO gateway_usage_events`)
	if w.Code != 503 || leaks(w.Body.String()) {
		t.Fatal("storage outage", w.Code, w.Body.String())
	}
	if logs := lab.logs.String(); !strings.Contains(logs, "eval_storage_failed") || !strings.Contains(logs, "eval_input_refused_by_storage") {
		t.Fatal("causes not logged server-side")
	}
}
