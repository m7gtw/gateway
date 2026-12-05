package cloudauth

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// The cache held a plain mutex across the fetch, so while one slow fetch
// ran every other caller waited on the lock, past its own deadline.
func TestCachedTokenWaitersHonourTheirContext(t *testing.T) {
	release := make(chan struct{})
	c := &cached{now: time.Now, fetch: func(context.Context) (string, time.Time, error) {
		<-release
		return "tok", time.Now().Add(time.Hour), nil
	}}
	defer close(release)
	go c.Token(context.Background())
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := c.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatal("waiter ignored its context for", elapsed)
	}
}

func TestCachedTokenSharesOneFetch(t *testing.T) {
	var fetches atomic.Int32
	release := make(chan struct{})
	c := &cached{now: time.Now, fetch: func(context.Context) (string, time.Time, error) {
		fetches.Add(1)
		<-release
		return "tok", time.Now().Add(time.Hour), nil
	}}
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tok, err := c.Token(context.Background()); err != nil || tok != "tok" {
				t.Error(tok, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if fetches.Load() != 1 {
		t.Fatal("fetches", fetches.Load())
	}
}

// The caller that started a fetch can go away without failing the others.
func TestCachedTokenLeaderCancellationDoesNotFailWaiters(t *testing.T) {
	release := make(chan struct{})
	var sawCancel atomic.Bool
	c := &cached{now: time.Now, fetch: func(ctx context.Context) (string, time.Time, error) {
		<-release
		sawCancel.Store(ctx.Err() != nil)
		return "tok", time.Now().Add(time.Hour), nil
	}}
	leader, cancel := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() { _, err := c.Token(leader); leaderDone <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waiter := make(chan string, 1)
	go func() { tok, _ := c.Token(context.Background()); waiter <- tok }()
	close(release)
	if tok := <-waiter; tok != "tok" || sawCancel.Load() {
		t.Fatal("waiter got", tok, "fetch cancelled:", sawCancel.Load())
	}
}

// Failures were not cached, so a down metadata server was asked again by
// every request. They are now remembered with a growing backoff, and a still
// valid token keeps being served meanwhile.
func TestCachedTokenNegativeCacheWithBackoff(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	var fetches atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	c := &cached{now: clock.Now, fetch: func(context.Context) (string, time.Time, error) {
		fetches.Add(1)
		if fail.Load() {
			return "", time.Time{}, errors.New("metadata server down")
		}
		return "tok", clock.Now().Add(time.Hour), nil
	}}
	for range 10 {
		if _, err := c.Token(context.Background()); err == nil || err.Error() != "metadata server down" {
			t.Fatal(err)
		}
	}
	if fetches.Load() != 1 {
		t.Fatal("failure not cached; fetches", fetches.Load())
	}
	clock.Add(failureBackoffMin + time.Millisecond)
	c.Token(context.Background())
	if fetches.Load() != 2 {
		t.Fatal("not retried after the backoff", fetches.Load())
	}
	// The second failure waits twice as long.
	clock.Add(failureBackoffMin + time.Millisecond)
	c.Token(context.Background())
	if fetches.Load() != 2 {
		t.Fatal("backoff did not grow", fetches.Load())
	}
	clock.Add(failureBackoffMin)
	fail.Store(false)
	if tok, err := c.Token(context.Background()); err != nil || tok != "tok" || fetches.Load() != 3 {
		t.Fatal(tok, err, fetches.Load())
	}
	// The backoff is capped.
	fail.Store(true)
	c.failures = 50
	clock.Add(time.Hour - refreshMargin + time.Second)
	c.Token(context.Background())
	if until := c.failUntil.Sub(clock.Now()); until > failureBackoffMax {
		t.Fatal("backoff above the cap", until)
	}
	// Inside the refresh margin with a failing source, the previous token is
	// still valid and keeps being served.
	if tok, err := c.Token(context.Background()); err != nil || tok != "tok" {
		t.Fatal("valid token not served during a failure", tok, err)
	}
	// An empty token is a failure too.
	empty := &cached{now: time.Now, fetch: func(context.Context) (string, time.Time, error) {
		return "", time.Now().Add(time.Hour), nil
	}}
	if _, err := empty.Token(context.Background()); err == nil {
		t.Fatal("empty token accepted")
	}
}

// Discovery ran under sync.Once, so a transient failure at the first
// call disabled Google credentials until the process restarted. The
// token source must use the bounded client, not http.DefaultClient.
func TestGoogleDiscoveryRetriesAndUsesTheBoundedClient(t *testing.T) {
	clock := &fakeClock{now: time.Now()}
	client := &http.Client{Timeout: time.Second}
	var calls atomic.Int32
	original := findGoogleCredentials
	t.Cleanup(func() { findGoogleCredentials = original })
	findGoogleCredentials = func(ctx context.Context, scopes ...string) (*google.Credentials, error) {
		if got, _ := ctx.Value(oauth2.HTTPClient).(*http.Client); got != client {
			t.Error("discovery does not carry the bounded HTTP client")
		}
		if calls.Add(1) == 1 {
			return nil, errors.New("metadata server timed out")
		}
		return &google.Credentials{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "vertex", Expiry: time.Now().Add(time.Hour)})}, nil
	}
	source := NewGoogle("", Env{Client: client, Now: clock.Now})
	if _, err := source.Token(context.Background()); err == nil {
		t.Fatal("first discovery should fail")
	}
	clock.Add(failureBackoffMin + time.Millisecond)
	tok, err := source.Token(context.Background())
	if err != nil || tok != "vertex" || calls.Load() != 2 {
		t.Fatal("discovery not retried", tok, err, calls.Load())
	}
	// Once found, the credentials are reused.
	clock.Add(time.Hour)
	source.Token(context.Background())
	if calls.Load() != 2 {
		t.Fatal("discovery repeated after success", calls.Load())
	}
}
