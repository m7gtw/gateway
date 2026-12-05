package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func queueJob(q string, payload string) QueueEnqueue {
	return QueueEnqueue{Queue: q, Payload: []byte(payload), MaxDepth: 10, MaxAttempts: 3, MaxPayload: 64}
}

func queueScalar(t *testing.T, s *Store, ctx context.Context, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestQueueAdmissionIdempotencyAndCommitPostgres: bounded admission refuses
// explicitly, a known key admits nothing, and a job exists only once its
// transaction commits: a rollback or a connection killed before COMMIT
// leaves no phantom job.
func TestQueueAdmissionIdempotencyAndCommitPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	e := queueJob("orders", `{"n":1}`)
	e.MaxDepth, e.IdempotencyKey = 2, "order-1"
	first, dup, err := s.EnqueueQueueJob(ctx, e)
	if err != nil || dup || !ValidQueueJobID(first.ID) || first.State != "ready" || first.PayloadBytes != 7 || !first.Idempotent {
		t.Fatal(first, dup, err)
	}
	again, dup, err := s.EnqueueQueueJob(ctx, e)
	if err != nil || !dup || again.ID != first.ID {
		t.Fatal("idempotency", again.ID, dup, err)
	}
	e.IdempotencyKey = ""
	if _, _, err = s.EnqueueQueueJob(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.EnqueueQueueJob(ctx, e); !errors.Is(err, ErrQueueFull) {
		t.Fatal("admission past max_depth", err)
	}
	big := queueJob("orders", strings.Repeat("x", 65))
	if _, _, err = s.EnqueueQueueJob(ctx, big); !errors.Is(err, ErrQueuePayloadTooLarge) {
		t.Fatal("payload limit", err)
	}
	// Concurrent admission stays exact: 20 writers, depth 5.
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, refused := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := queueJob("burst", fmt.Sprint(i))
			c.MaxDepth = 5
			_, _, err := s.EnqueueQueueJob(ctx, c)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrQueueFull):
				refused++
			default:
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if admitted != 5 || refused != 15 || queueScalar(t, s, ctx, `SELECT count(*) FROM gateway_queue_jobs WHERE queue='burst'`) != 5 {
		t.Fatal("concurrent admission", admitted, refused)
	}
	// Rollback: nothing.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = EnqueueQueueJobTx(ctx, tx, queueJob("phantom", "a")); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	// Crash before COMMIT: the backend is killed with the insert done.
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err = conn.Begin(ctx2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = EnqueueQueueJobTx(ctx2, tx, queueJob("phantom", "b")); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = tx.QueryRow(ctx2, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx2); err == nil {
		t.Fatal("commit after the backend died succeeded")
	}
	conn.Release()
	if n := queueScalar(t, s, ctx, `SELECT count(*) FROM gateway_queue_jobs WHERE queue='phantom'`); n != 0 {
		t.Fatal("phantom jobs", n)
	}
	if _, _, err = s.EnqueueQueueJob(ctx, QueueEnqueue{Queue: "Bad-Name", MaxDepth: 1, MaxAttempts: 1, MaxPayload: 1}); err == nil {
		t.Fatal("invalid queue name admitted")
	}
}

// TestQueueClaimRaceDeliversOncePerLeasePostgres: concurrent workers never
// lease the same job twice, and every job is leased exactly once.
func TestQueueClaimRaceDeliversOncePerLeasePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	single := queueJob("race", "one")
	if _, _, err := s.EnqueueQueueJob(ctx, single); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		var wg sync.WaitGroup
		var mu sync.Mutex
		got := 0
		start := make(chan struct{})
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				<-start
				jobs, err := s.ClaimQueueJobs(ctx, "race", fmt.Sprintf("worker-%d-%d", round, w), time.Minute, 1)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				got += len(jobs)
				mu.Unlock()
			}(w)
		}
		close(start)
		wg.Wait()
		want := 1
		if round == 1 {
			want = 0 // still leased by the round-0 winner
		}
		if got != want {
			t.Fatal("round", round, "claims", got)
		}
	}
	for i := 0; i < 40; i++ {
		e := queueJob("many", fmt.Sprint(i))
		e.MaxDepth = 100
		if _, _, err := s.EnqueueQueueJob(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]int{}
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for {
				jobs, err := s.ClaimQueueJobs(ctx, "many", fmt.Sprintf("m-%d", w), time.Minute, 3)
				if err != nil {
					t.Error(err)
					return
				}
				if len(jobs) == 0 {
					return
				}
				mu.Lock()
				for _, j := range jobs {
					seen[j.ID]++
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	if len(seen) != 40 {
		t.Fatal("claimed", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatal("job leased twice", id, n)
		}
	}
}

// TestQueueLeaseExpiryRetryDeadLetterAndReprocessPostgres covers the job
// lifecycle: visibility timeout redelivery fences the old lease, retries
// back off, the last attempt dead-letters (also when its worker crashed),
// release refunds an attempt, and operator actions are bounded and audited.
func TestQueueLeaseExpiryRetryDeadLetterAndReprocessPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	job, _, err := s.EnqueueQueueJob(ctx, queueJob("life", `{"secret":"never-logged"}`))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimQueueJobs(ctx, "life", "a/1", time.Second, 5)
	if err != nil || len(claimed) != 1 || claimed[0].Attempts != 1 || string(claimed[0].Payload) != `{"secret":"never-logged"}` || claimed[0].State != "leased" {
		t.Fatal(claimed, err)
	}
	if again, _ := s.ClaimQueueJobs(ctx, "life", "b/1", time.Second, 5); len(again) != 0 {
		t.Fatal("redelivered inside the visibility timeout")
	}
	if ok, err := s.RenewQueueJobLease(ctx, job.ID, "a/1", time.Second); !ok || err != nil {
		t.Fatal("heartbeat", ok, err)
	}
	time.Sleep(1200 * time.Millisecond)
	redelivered, err := s.ClaimQueueJobs(ctx, "life", "b/1", 30*time.Second, 5)
	if err != nil || len(redelivered) != 1 || redelivered[0].Attempts != 2 {
		t.Fatal("redelivery after the visibility timeout", redelivered, err)
	}
	// The first worker's lease is fenced: its heartbeat and outcome fail.
	if ok, _ := s.RenewQueueJobLease(ctx, job.ID, "a/1", time.Second); ok {
		t.Fatal("old lease renewed")
	}
	if err = s.CompleteQueueJob(ctx, job.ID, "a/1"); !errors.Is(err, ErrQueueLeaseLost) {
		t.Fatal("old lease completed", err)
	}
	// Release on drain refunds the attempt.
	if err = s.ReleaseQueueJob(ctx, job.ID, "b/1"); err != nil {
		t.Fatal(err)
	}
	if n := queueScalar(t, s, ctx, `SELECT attempts FROM gateway_queue_jobs WHERE id=$1`, job.ID); n != 1 {
		t.Fatal("refund", n)
	}
	// Retryable failure: delayed, not due.
	c, _ := s.ClaimQueueJobs(ctx, "life", "c/1", time.Minute, 1)
	if len(c) != 1 || c[0].Attempts != 2 {
		t.Fatal(c)
	}
	dead, err := s.FailQueueJob(ctx, job.ID, "c/1", "timeout", false, time.Hour)
	if err != nil || dead {
		t.Fatal(dead, err)
	}
	if more, _ := s.ClaimQueueJobs(ctx, "life", "c/2", time.Minute, 1); len(more) != 0 {
		t.Fatal("claimed during backoff")
	}
	if st, _ := s.QueueStatistics(ctx, []string{"life"}); st["life"].Delayed != 1 {
		t.Fatalf("%+v", st)
	}
	// The last attempt crashes: its expired lease makes a dead letter.
	s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET available_at=now() WHERE id=$1`, job.ID)
	c, _ = s.ClaimQueueJobs(ctx, "life", "d/1", time.Second, 1)
	if len(c) != 1 || c[0].Attempts != 3 {
		t.Fatal(c)
	}
	time.Sleep(1200 * time.Millisecond)
	if more, _ := s.ClaimQueueJobs(ctx, "life", "e/1", time.Minute, 1); len(more) != 0 {
		t.Fatal("delivered past max_attempts")
	}
	letters, next, err := s.ListDeadLetters(ctx, "life", "", "", 10)
	if err != nil || len(letters) != 1 || next != "" || letters[0].LastErrorClass != "lease_expired" || letters[0].State != "dead" || letters[0].DeadAt == nil {
		t.Fatal(letters, err)
	}
	// Poison message with a permanent failure dead-letters at once.
	poison, _, _ := s.EnqueueQueueJob(ctx, queueJob("life", "poison"))
	c, _ = s.ClaimQueueJobs(ctx, "life", "f/1", time.Minute, 1)
	if dead, err = s.FailQueueJob(ctx, poison.ID, "f/1", "Rejected: payload {secret}", true, 0); err != nil || !dead {
		t.Fatal(dead, err)
	}
	letters, _, _ = s.ListDeadLetters(ctx, "life", "", "", 1)
	page2, _, _ := s.ListDeadLetters(ctx, "life", "", "", 1)
	if len(letters) != 1 || len(page2) != 1 {
		t.Fatal(letters)
	}
	_, cursor, _ := s.ListDeadLetters(ctx, "life", "", "", 1)
	rest, _, err := s.ListDeadLetters(ctx, "life", "", cursor, 1)
	if err != nil || len(rest) != 1 || rest[0].ID == letters[0].ID {
		t.Fatal("cursor page", rest, err)
	}
	if only, _, _ := s.ListDeadLetters(ctx, "life", "failed", "", 10); len(only) != 1 || only[0].ID != poison.ID {
		t.Fatal("class filter: unsafe class text stored as failed", only)
	}
	if _, _, err = s.ListDeadLetters(ctx, "life", "", "garbage", 10); !errors.Is(err, ErrInvalidCursor) {
		t.Fatal(err)
	}
	// Inspection shows a bounded preview and is audited.
	view, err := s.InspectDeadLetter(ctx, "life", job.ID, "user:ops", "req-inspect")
	if err != nil || view.Preview != `{"secret":"never-logged"}` || view.Truncated || view.Binary {
		t.Fatal(view, err)
	}
	if _, err = s.InspectDeadLetter(ctx, "other", job.ID, "user:ops", "req-x"); !errors.Is(err, ErrQueueJobNotFound) {
		t.Fatal("cross-queue inspection", err)
	}
	// Reprocess restores a fresh attempt budget; bulk purge removes the rest.
	if _, err = s.ReprocessDeadLetters(ctx, "life", DeadLetterSelection{}, "user:ops", "req-r0"); !errors.Is(err, ErrInvalidDeadLetterSelection) {
		t.Fatal("empty selection", err)
	}
	ids, err := s.ReprocessDeadLetters(ctx, "life", DeadLetterSelection{IDs: []string{job.ID}}, "user:ops", "req-r1")
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	c, _ = s.ClaimQueueJobs(ctx, "life", "g/1", time.Minute, 5)
	if len(c) != 1 || c[0].ID != job.ID || c[0].Attempts != 1 {
		t.Fatal("reprocessed job not delivered", c)
	}
	if err = s.CompleteQueueJob(ctx, job.ID, "g/1"); err != nil {
		t.Fatal(err)
	}
	if n := queueScalar(t, s, ctx, `SELECT length(payload) FROM gateway_queue_jobs WHERE id=$1 AND status='done'`, job.ID); n != 0 {
		t.Fatal("done job kept its payload")
	}
	gone, err := s.PurgeDeadLetters(ctx, "life", DeadLetterSelection{All: true}, "user:ops", "req-p1")
	if err != nil || len(gone) != 1 || gone[0] != poison.ID {
		t.Fatal(gone, err)
	}
	if n := queueScalar(t, s, ctx, `SELECT count(*) FROM gateway_identity_audit WHERE action LIKE 'queue.dead_letter.%' AND actor='user:ops'`); n != 3 {
		t.Fatal("audit rows", n)
	}
	// Retention prunes done jobs, never ready ones.
	s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET completed_at=now()-interval '2 days' WHERE id=$1`, job.ID)
	if _, _, err = s.EnqueueQueueJob(ctx, queueJob("life", "keep")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneQueueJobs(ctx, "life", 24*time.Hour, 24*time.Hour, 100); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n := queueScalar(t, s, ctx, `SELECT count(*) FROM gateway_queue_jobs WHERE queue='life'`); n != 1 {
		t.Fatal("prune removed a ready job", n)
	}
}

// TestQueuePruneSparesAReprocessedDeadLetterPostgres: retention never
// deletes a dead letter an operator is reprocessing at the same moment.
func TestQueuePruneSparesAReprocessedDeadLetterPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	job, _, err := s.EnqueueQueueJob(ctx, queueJob("prune", "rescue me"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE gateway_queue_jobs SET status='dead',dead_at=now()-interval '10 days' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	// The reprocess holds the row, not yet committed.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_queue_jobs SET status='ready',dead_at=NULL,attempts=0 WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan int64, 1)
	go func() {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		n, err := s.PruneQueueJobs(pctx, "prune", time.Hour, time.Hour, 10)
		if err != nil {
			t.Error(err)
		}
		done <- n
	}()
	var pruned int64
	select {
	case pruned = <-done:
	case <-time.After(2 * time.Second):
		// Waiting on the row would delete it after the commit below.
		_ = tx.Commit(ctx)
		pruned = <-done
		t.Fatal("prune waited on a row being reprocessed; pruned", pruned)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if pruned != 0 || queueScalar(t, s, ctx, `SELECT count(*) FROM gateway_queue_jobs WHERE id=$1 AND status='ready'`, job.ID) != 1 {
		t.Fatal("reprocessed dead letter pruned", pruned)
	}
}

// TestQueueWorkerCrashRedeliversPostgres kills (SIGKILL) a real worker
// process that holds a job under a live heartbeat; the job is redelivered
// only after its visibility timeout.
func TestQueueWorkerCrashRedeliversPostgres(t *testing.T) {
	if os.Getenv("GATEWAY_QUEUE_CRASH_CHILD") != "" {
		return
	}
	s, ctx := inventoryTestStore(t)
	job, _, err := s.EnqueueQueueJob(ctx, queueJob("crash", "work"))
	if err != nil {
		t.Fatal(err)
	}
	// The child reaches the same database and schema (a clone of the
	// template, internal/testdatabase).
	var schema, database string
	if err = s.pool.QueryRow(ctx, `SELECT current_schema(),current_database()`).Scan(&schema, &database); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestQueueCrashChildWorker$", "-test.count=1")
	cmd.Env = append(os.Environ(), "GATEWAY_QUEUE_CRASH_CHILD="+schema, "GATEWAY_QUEUE_CRASH_DATABASE="+database)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "claimed ") {
				line <- sc.Text()
				return
			}
		}
		line <- ""
	}()
	select {
	case got := <-line:
		if got != "claimed "+job.ID {
			_ = cmd.Process.Kill()
			t.Fatal("child", got)
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("child never claimed")
	}
	// The heartbeat keeps it leased past the 2 s visibility timeout.
	time.Sleep(2500 * time.Millisecond)
	if c, _ := s.ClaimQueueJobs(ctx, "crash", "parent/1", time.Minute, 1); len(c) != 0 {
		t.Fatal("taken from a live worker")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	deadline := time.Now().Add(6 * time.Second)
	for {
		c, err := s.ClaimQueueJobs(ctx, "crash", "parent/2", time.Minute, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(c) == 1 {
			if c[0].ID != job.ID || c[0].Attempts != 2 {
				t.Fatal(c)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not redelivered after the crash")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestQueueCrashChildWorker is the worker process the crash test kills.
func TestQueueCrashChildWorker(t *testing.T) {
	schema := os.Getenv("GATEWAY_QUEUE_CRASH_CHILD")
	if schema == "" {
		t.Skip("child of TestQueueWorkerCrashRedeliversPostgres")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(os.Getenv("GATEWAY_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	if database := os.Getenv("GATEWAY_QUEUE_CRASH_DATABASE"); database != "" {
		cfg.ConnConfig.Database = database
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	jobs, err := s.ClaimQueueJobs(ctx, "crash", "child/1", 2*time.Second, 1)
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	fmt.Println("claimed " + jobs[0].ID)
	for {
		time.Sleep(500 * time.Millisecond)
		if ok, err := s.RenewQueueJobLease(ctx, jobs[0].ID, "child/1", 2*time.Second); !ok || err != nil {
			t.Fatal("lease lost", ok, err)
		}
	}
}
