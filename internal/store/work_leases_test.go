package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"
)

func leaseTestBatch(t *testing.T, s *Store, ctx context.Context, id string) {
	t.Helper()
	if _, err := s.CreateFile(ctx, File{ID: "file-" + id, TeamID: "team_a", KeyID: "key_a", Filename: "in.jsonl", Purpose: "batch", Content: []byte("{}"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	items := []BatchItem{{Line: 1, CustomID: "one", Body: json.RawMessage(`{"model":"m"}`)}}
	if _, err := s.CreateBatch(ctx, Batch{ID: id, TeamID: "team_a", KeyID: "key_a", InputFileID: "file-" + id, Endpoint: "/v1/chat/completions", Models: []string{"m"}, ExpiresAt: time.Now().Add(time.Hour)}, items); err != nil {
		t.Fatal(err)
	}
}

// Two replicas claiming at once never take the same batch, a lease
// held by a live owner is not taken, and an expired one is.
func TestBatchLeasesPostgresSingleOwner(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	const total = 130 // above the old boot-only LIMIT 100
	for i := 0; i < total; i++ {
		leaseTestBatch(t, s, ctx, fmt.Sprintf("batch_%03d", i))
	}
	var mu sync.Mutex
	owners := map[string]string{}
	var wg sync.WaitGroup
	for _, owner := range []string{"replica-a", "replica-b", "replica-c", "replica-d"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				ids, err := s.ClaimBatches(ctx, owner, time.Minute, 7)
				if err != nil {
					t.Error(err)
					return
				}
				if len(ids) == 0 {
					return
				}
				mu.Lock()
				for _, id := range ids {
					if prev, dup := owners[id]; dup {
						t.Errorf("%s claimed by %s and %s", id, prev, owner)
					}
					owners[id] = owner
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(owners) != total {
		t.Fatalf("claimed %d of %d batches: repeated sweeps must reach past any fixed limit", len(owners), total)
	}
	id, owner := "batch_000", owners["batch_000"]
	other := "replica-x"
	if ok, err := s.ClaimBatch(ctx, id, other, time.Minute); err != nil || ok {
		t.Fatal("live lease taken", ok, err)
	}
	if ok, err := s.RenewBatchLease(ctx, id, other, time.Minute); err != nil || ok {
		t.Fatal("non-owner renewed", ok, err)
	}
	if ok, err := s.RenewBatchLease(ctx, id, owner, time.Minute); err != nil || !ok {
		t.Fatal("owner could not renew", ok, err)
	}
	// The owner stops renewing: the lease expires and another replica takes it.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_batches SET lease_until=now()-interval '1 second' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.ClaimBatches(ctx, other, time.Minute, 10); err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatal("expired lease not resumed", ids, err)
	}
	if ok, _ := s.RenewBatchLease(ctx, id, owner, time.Minute); ok {
		t.Fatal("the old owner kept a lease it lost")
	}
	// A release by the old owner is a no-op; by the new one frees it at once.
	if err := s.ReleaseBatchLease(ctx, id, owner); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.ClaimBatch(ctx, id, "replica-y", time.Minute); ok {
		t.Fatal("a stale owner released someone else's lease")
	}
	if err := s.ReleaseBatchLease(ctx, id, other); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimBatch(ctx, id, "replica-y", time.Minute); err != nil || !ok {
		t.Fatal("released lease not claimable", ok, err)
	}
	// Cancelling closes the batch: the owner's next renewal fails, so a
	// worker on another replica stops.
	if err := s.SetBatchStatus(ctx, id, "cancelled", ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RenewBatchLease(ctx, id, "replica-y", time.Minute); err != nil || ok {
		t.Fatal("cancelled batch renewed", ok, err)
	}
	if ok, _ := s.ClaimBatch(ctx, id, "replica-z", time.Minute); ok {
		t.Fatal("cancelled batch claimed")
	}
	if ids, err := s.ClaimBatches(ctx, "replica-z", time.Minute, 0); err != nil || len(ids) != 0 {
		t.Fatal("zero limit claimed", ids, err)
	}
}

// Completing a batch someone cancelled meanwhile changes nothing and
// leaves no output file behind.
func TestCompleteBatchPostgresClosedLeavesNoFile(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	leaseTestBatch(t, s, ctx, "batch_closed")
	if err := s.SetBatchStatus(ctx, "batch_closed", "in_progress", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBatchStatus(ctx, "batch_closed", "cancelled", ""); err != nil {
		t.Fatal(err)
	}
	out := &File{ID: "file-out-closed", TeamID: "team_a", KeyID: "key_a", Filename: "out.jsonl", Content: []byte("{}\n"), ExpiresAt: time.Now().Add(time.Hour)}
	b, _ := s.GetBatch(ctx, "batch_closed", "")
	if err := s.CompleteBatch(ctx, b, out, nil); !errors.Is(err, ErrBatchClosed) {
		t.Fatal("completed a cancelled batch", err)
	}
	var files int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_files WHERE id='file-out-closed'`).Scan(&files); err != nil || files != 0 {
		t.Fatal("orphan output file", files, err)
	}
	if b, _ = s.GetBatch(ctx, "batch_closed", ""); b.Status != "cancelled" || b.OutputFileID != "" {
		t.Fatal("batch changed", b.Status, b.OutputFileID)
	}
	// The open case still completes, clears the lease and stores the file.
	leaseTestBatch(t, s, ctx, "batch_open")
	_ = s.SetBatchStatus(ctx, "batch_open", "in_progress", "")
	if ok, _ := s.ClaimBatch(ctx, "batch_open", "replica-a", time.Minute); !ok {
		t.Fatal("claim")
	}
	b, _ = s.GetBatch(ctx, "batch_open", "")
	out.ID = "file-out-open"
	if err := s.CompleteBatch(ctx, b, out, nil); err != nil {
		t.Fatal(err)
	}
	var owner *string
	_ = s.pool.QueryRow(ctx, `SELECT lease_owner FROM gateway_batches WHERE id='batch_open'`).Scan(&owner)
	if b, _ = s.GetBatch(ctx, "batch_open", ""); b.Status != "completed" || b.OutputFileID != "file-out-open" || owner != nil {
		t.Fatal("open batch", b.Status, b.OutputFileID, owner)
	}
}

// Evaluation runs follow the same lease.
func TestEvalRunLeasesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_datasets(id,team_id,name) VALUES('ds','team_a','ds')`); err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{"queued", "running", "completed", "canceled", "queued"} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_runs(id,team_id,name,dataset_id,dataset_as_of,model,evaluators,status,created_by,created_at) VALUES($1,'team_a','r','ds',now(),'m','[]',$2,'t',now()+make_interval(secs=>$3))`, fmt.Sprintf("run_%d", i), status, i); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.ClaimEvalRuns(ctx, "replica-a", time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(a)
	if fmt.Sprint(a) != "[run_0 run_1 run_4]" {
		t.Fatal("open runs", a)
	}
	if b, _ := s.ClaimEvalRuns(ctx, "replica-b", time.Minute, 10); len(b) != 0 {
		t.Fatal("live leases taken", b)
	}
	if err := s.SetRunStatus(ctx, "run_1", "canceled", ""); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.RenewEvalRunLease(ctx, "run_1", "replica-a", time.Minute); ok {
		t.Fatal("canceled run renewed")
	}
	if ok, _ := s.RenewEvalRunLease(ctx, "run_0", "replica-a", time.Minute); !ok {
		t.Fatal("owner renewal")
	}
	_ = s.ReleaseEvalRunLease(ctx, "run_0", "replica-a")
	if ok, err := s.ClaimEvalRun(ctx, "run_0", "replica-b", time.Minute); err != nil || !ok {
		t.Fatal("released run", ok, err)
	}
}

// A booting replica only takes back jobs whose lease expired; jobs of a
// live replica keep running, and a released job gives its attempt back.
func TestEvalJobLeasesPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	queue := []EvaluatorJob{}
	for _, target := range []string{"span-1", "span-2", "span-3"} {
		queue = append(queue, EvaluatorJob{EvaluatorID: "ev", EvaluatorVersion: 1, TeamID: "team_a", Scope: EvaluatorScopeSpan, Target: target, Kind: EvaluatorJobLive, DueAt: time.Now().Add(-time.Second)})
	}
	if _, err := s.QueueEvaluatorJobs(ctx, queue); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.ClaimEvaluatorJobs(ctx, "replica-a", 2)
	if err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	// Replica B boots: replica A is alive, its jobs stay with it.
	if n, err := s.RecoverJobs(ctx); err != nil || n != 0 {
		t.Fatal("live jobs requeued", n, err)
	}
	if more, _ := s.ClaimEvaluatorJobs(ctx, "replica-b", 4); len(more) != 1 {
		t.Fatal("only the free job is claimable", more)
	}
	// Replica A dies: once its lease expires the job comes back.
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET lease_until=now()-interval '1 second' WHERE id=$1`, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecoverJobs(ctx); err != nil || n != 1 {
		t.Fatal("expired job not recovered", n, err)
	}
	// A job stopped before judging returns with its attempt.
	if err := s.ReleaseJob(ctx, jobs[1].ID); err != nil {
		t.Fatal(err)
	}
	var status string
	var attempts int
	var owner *string
	_ = s.pool.QueryRow(ctx, `SELECT status,attempts,lease_owner FROM gateway_eval_jobs WHERE id=$1`, jobs[1].ID).Scan(&status, &attempts, &owner)
	if status != "pending" || attempts != 0 || owner != nil {
		t.Fatal("released job", status, attempts, owner)
	}
	// A running job without a lease (claimed by an older replica) gets one
	// and is not requeued at once.
	again, _ := s.ClaimEvaluatorJobs(ctx, "replica-c", 1)
	if len(again) != 1 {
		t.Fatal("claim")
	}
	_, _ = s.pool.Exec(ctx, `UPDATE gateway_eval_jobs SET lease_until=NULL,lease_owner=NULL WHERE id=$1`, again[0].ID)
	if n, _ := s.RecoverJobs(ctx); n != 0 {
		t.Fatal("legacy running job requeued at once")
	}
	var until *time.Time
	_ = s.pool.QueryRow(ctx, `SELECT lease_until FROM gateway_eval_jobs WHERE id=$1`, again[0].ID).Scan(&until)
	if until == nil || time.Until(*until) < 4*time.Minute {
		t.Fatal("legacy job lease", until)
	}
	// Finishing clears the lease.
	if err := s.FinishEvaluatorJob(ctx, again[0].ID, "done", "ok", "", "", 0); err != nil {
		t.Fatal(err)
	}
	_ = s.pool.QueryRow(ctx, `SELECT lease_until FROM gateway_eval_jobs WHERE id=$1`, again[0].ID).Scan(&until)
	if until != nil {
		t.Fatal("finished job kept its lease")
	}
}

// Errors the database raises on the bytes of a value are input errors.
func TestIsInvalidInputPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	_, err := s.RequestBelongsTo(ctx, "team", "bad\x00id")
	if err == nil || !IsInvalidInput(err) {
		t.Fatal("NUL byte", err)
	}
	if IsInvalidInput(nil) || IsInvalidInput(ErrIdentityNotFound) || IsInvalidInput(context.Canceled) {
		t.Fatal("non-database errors are not input errors")
	}
	_, err = s.pool.Exec(ctx, `SELECT * FROM table_that_does_not_exist`)
	if err == nil || IsInvalidInput(err) {
		t.Fatal("a missing relation is not an input error", err)
	}
}
