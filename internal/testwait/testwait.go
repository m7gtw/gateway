// Package testwait bounds what a test's fake HTTP server waits on.
//
// A fake server that holds a request until the test releases it (a bare
// receive on a channel, or a select on that channel and the request's
// context) has no deadline of its own: when the test fails before the
// release, or a call it did not expect arrives, the handler waits forever,
// httptest.Server.Close waits on the handler, and the run ends at the
// package timeout, minutes later, without the failure's message. The request
// context does not help by itself: net/http ends it for a client that went
// away only once the request body has been read.
//
// Every hold in a test handler therefore goes through this package, which
// adds the two bounds the handler lacks: the test's own context, which ends
// before the test's cleanups run, and Limit, after which the test fails
// naming the request and what it waited on. The static test-hygiene check
// (internal/testhygiene) refuses a handler that holds any other way.
package testwait

import (
	"fmt"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"time"
)

// Limit is the longest a fake server holds one request. A test's hold lasts
// milliseconds, or the few seconds of the bound it proves; a hold that
// reaches Limit is a stuck test, reported at once instead of at the package
// timeout.
const Limit = 30 * time.Second

// limit is Limit, shortened by this package's own tests.
var limit = Limit

// Hold keeps the request until release delivers or closes, the client goes
// away, or the test ends; it reports whether the hold was released. When
// Limit passes first the test fails, naming the request and what.
func Hold[T any](t testing.TB, r *http.Request, release <-chan T, what string) bool {
	deadline := newDeadline(t, r, what, 2)
	defer deadline.Stop()
	select {
	case <-release:
		return true
	case <-r.Context().Done():
		return false
	case <-deadline.C:
		return false
	}
}

// Gone keeps the request until its client goes away or the test ends, for
// a fake server that never answers. When Limit passes first the test fails.
func Gone(t testing.TB, r *http.Request) {
	deadline := newDeadline(t, r, "the client to go away", 2)
	defer deadline.Stop()
	select {
	case <-r.Context().Done():
	case <-deadline.C:
	}
}

// Deadline is the bound of a select a handler writes itself. C closes when
// the test ends, without a failure, or when Limit passes, after failing the
// test with the request and what it waited on. Stop ends the watch: a
// handler defers it, so a hold that was released is never reported later,
// however long its test runs on.
//
//	deadline := testwait.NewDeadline(t, r, "release")
//	defer deadline.Stop()
//	select {
//	case <-release:
//	case <-r.Context().Done():
//	case <-deadline.C:
//	}
type Deadline struct {
	C    <-chan struct{}
	stop chan struct{}
	once sync.Once
}

// Stop ends the watch without a failure. It may be called more than once.
func (d *Deadline) Stop() { d.once.Do(func() { close(d.stop) }) }

// NewDeadline starts the bound of one hold of the request.
func NewDeadline(t testing.TB, r *http.Request, what string) *Deadline {
	return newDeadline(t, r, what, 2)
}

func newDeadline(t testing.TB, r *http.Request, what string, skip int) *Deadline {
	_, file, line, _ := runtime.Caller(skip)
	request := r.Method + " " + r.URL.Path
	// Read once, here: the watch below may outlive its hold's test, and a
	// read from it would race with a later test that changes the limit.
	bound := limit
	done := make(chan struct{})
	d := &Deadline{C: done, stop: make(chan struct{})}
	go func() {
		timer := time.NewTimer(bound)
		defer timer.Stop()
		select {
		case <-d.stop:
			// Released, or the handler returned: nothing is owed.
			return
		case <-t.Context().Done():
		case <-timer.C:
			// A hold that ended in the same instant is not a stuck one.
			select {
			case <-d.stop:
				return
			default:
			}
			fail(t, request, what, file, line, bound)
		}
		close(done)
	}()
	return d
}

func fail(t testing.TB, request, what, file string, line int, bound time.Duration) {
	// A test that ended in the same instant must not be written to.
	if t.Context().Err() != nil {
		return
	}
	t.Errorf("%s", message(request, what, file, line, bound))
}

func message(request, what, file string, line int, bound time.Duration) string {
	return fmt.Sprintf("fake server held %s for %s waiting on %s (%s:%d): nothing released it; the hold ends here so the test fails now instead of at the package timeout",
		request, bound, what, file, line)
}
