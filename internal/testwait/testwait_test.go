package testwait

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder stands for the test a held handler belongs to: its context and
// the failures reported to it.
type recorder struct {
	testing.TB
	ctx    context.Context
	mu     sync.Mutex
	errors []string
}

func (r *recorder) Context() context.Context { return r.ctx }
func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recorder) failures() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

func shorten(t *testing.T, d time.Duration) {
	old := limit
	limit = d
	t.Cleanup(func() { limit = old })
}

func request(ctx context.Context) *http.Request {
	return httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader("{}"))
}

// A released hold returns true and reports nothing.
func TestHoldReleased(t *testing.T) {
	owner := &recorder{ctx: t.Context()}
	release := make(chan struct{})
	close(release)
	if !Hold(owner, request(t.Context()), release, "release") {
		t.Fatal("a released hold must report true")
	}
	if got := owner.failures(); len(got) != 0 {
		t.Fatalf("unexpected failures %q", got)
	}
}

// The hang this package exists for: nothing releases the hold and the client never goes away
// (the handler never read the body, so net/http never ends the request's
// context). The hold ends at the limit and fails the test naming the
// request, what it waited on and where.
func TestHoldFailsAtTheLimitNamingWhatItWaitedOn(t *testing.T) {
	shorten(t, 20*time.Millisecond)
	owner := &recorder{ctx: context.Background()}
	started := time.Now()
	if Hold(owner, request(context.Background()), make(chan struct{}), "the provider's release") {
		t.Fatal("an unreleased hold must report false")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the hold took %s, far past its limit", elapsed)
	}
	got := owner.failures()
	if len(got) != 1 {
		t.Fatalf("failures %q, want exactly one", got)
	}
	for _, want := range []string{"POST /v1/chat/completions", "the provider's release", "testwait_test.go:"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("failure %q does not name %q", got[0], want)
		}
	}
}

// The test's end frees the hold without a failure: a server's Close in a
// cleanup never waits on a held handler.
func TestHoldEndsWithTheTest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	owner := &recorder{ctx: ctx}
	done := make(chan bool, 1)
	go func() { done <- Hold(owner, request(context.Background()), make(chan struct{}), "release") }()
	cancel()
	select {
	case released := <-done:
		if released {
			t.Fatal("the test's end is not a release")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hold outlived the test's context")
	}
	if got := owner.failures(); len(got) != 0 {
		t.Fatalf("the test's end must not fail it: %q", got)
	}
}

// Through a real server: a handler held by Gone returns when the client
// leaves, and the server closes at once.
func TestGoneReturnsWhenTheClientLeaves(t *testing.T) {
	entered := make(chan struct{})
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		Gone(t, r)
		close(returned)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if response, err := http.DefaultClient.Do(req); err == nil {
			response.Body.Close()
		}
	}()
	<-entered
	cancel()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler did not return after its client left")
	}
}

// Deadline in a handler's own select: closed by the limit after one failure,
// even when the client is already gone and the select has no case for it.
func TestDeadlineOutlastsAGoneClient(t *testing.T) {
	shorten(t, 20*time.Millisecond)
	owner := &recorder{ctx: context.Background()}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	deadline := NewDeadline(owner, request(gone), "a signal that never comes")
	defer deadline.Stop()
	select {
	case <-deadline.C:
	case <-time.After(10 * time.Second):
		t.Fatal("the deadline never closed")
	}
	if got := owner.failures(); len(got) != 1 || !strings.Contains(got[0], "a signal that never comes") {
		t.Fatalf("failures %q", got)
	}
}

// A hold that was released is over: its test may run on past the limit
// without the released hold being reported as stuck.
func TestAReleasedHoldIsNeverReportedHoweverLongTheTestRuns(t *testing.T) {
	shorten(t, 30*time.Millisecond)
	owner := &recorder{ctx: context.Background()}
	release := make(chan struct{})
	close(release)
	// The request's context never ends, as for a handler called directly.
	if !Hold(owner, request(context.Background()), release, "release") {
		t.Fatal("a released hold must report true")
	}
	Gone(owner, request(goneContext()))
	own := NewDeadline(owner, request(context.Background()), "release")
	own.Stop()
	own.Stop()
	// Well past the limit: a watch still running would have failed by now.
	outlived := time.NewTimer(10 * limit)
	defer outlived.Stop()
	<-outlived.C
	if got := owner.failures(); len(got) != 0 {
		t.Fatalf("a hold that ended was reported later: %q", got)
	}
	select {
	case <-own.C:
		t.Fatal("a stopped deadline must not fire")
	default:
	}
}

func goneContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
