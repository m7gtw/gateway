package store

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func queueJob(q string, payload string) QueueEnqueue {
	return QueueEnqueue{Queue: q, Payload: []byte(payload), MaxDepth: 10, MaxAttempts: 3, MaxPayload: 64}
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
