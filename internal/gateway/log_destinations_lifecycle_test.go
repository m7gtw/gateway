package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// recordCounter counts the JSON Lines records each path receives; delay
// holds the answer back, as a slow destination does.
type recordCounter struct {
	mu     sync.Mutex
	byPath map[string]int
	delay  time.Duration
}

func (r *recordCounter) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	time.Sleep(r.delay)
	r.mu.Lock()
	if r.byPath == nil {
		r.byPath = map[string]int{}
	}
	r.byPath[req.URL.Path] += bytes.Count(body, []byte("\n"))
	r.mu.Unlock()
	w.WriteHeader(200)
}

func (r *recordCounter) count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byPath[path]
}

func (r *recordCounter) total() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, v := range r.byPath {
		n += v
	}
	return n
}

func withLogDestinations(t *testing.T, base *config.Config, dests ...config.LogDestination) *config.Config {
	t.Helper()
	c, err := cloneConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	c.Features["log_destinations"] = true
	c.LogDestinations = dests
	return c
}

func httpLogDestination(id, endpoint string) config.LogDestination {
	return config.LogDestination{ID: id, Type: "http", Endpoint: endpoint, AllowInsecureHTTP: true}
}

func flushLogs(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.FlushLogDestinations(ctx)
}

// A request that started before a reload finishes with the older snapshot;
// its record must go to the newest destinations, and the sinks must not
// swap back to the older ones.
func TestLogSinksIgnoreStaleRequestSnapshots(t *testing.T) {
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	s := fixture(t)
	old := withLogDestinations(t, s.config.Load(), httpLogDestination("one", srv.URL+"/one"))
	fresh := withLogDestinations(t, s.config.Load(), httpLogDestination("two", srv.URL+"/two"))
	s.config.Store(fresh)
	s.logs.offer(fresh, store.UsageEvent{RequestID: "a"}, nil)
	s.logs.offer(old, store.UsageEvent{RequestID: "b"}, nil)
	s.logs.offer(fresh, store.UsageEvent{RequestID: "c"}, nil)
	flushLogs(t, s)
	if recv.count("/two") != 3 || recv.count("/one") != 0 {
		t.Fatalf("records went to /two=%d /one=%d", recv.count("/two"), recv.count("/one"))
	}
	st := s.logs.status(old)
	if len(st) != 1 || st[0].ID != "two" || st[0].Sent != 3 {
		t.Fatalf("a stale snapshot reconfigured the sinks: %+v", st)
	}
}

// Many requests, some carrying stale snapshots, race with reloads that
// replace the sink every time: every record is delivered once, none is
// stranded in a retired queue, and shutdown waits for the retired sinks.
func TestLogSinksDeliverEveryRecordAcrossReloads(t *testing.T) {
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	s := fixture(t)
	configs := make([]*config.Config, 12)
	for i := range configs {
		configs[i] = withLogDestinations(t, s.config.Load(), httpLogDestination("d", srv.URL+"/gen"+strconv.Itoa(i)))
	}
	s.config.Store(configs[0])
	const writers, each = 8, 150
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for _, c := range configs[1:] {
			s.config.Store(c)
			_ = s.logs.status(c)
			time.Sleep(time.Millisecond)
		}
	}()
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < each; i++ {
				snapshot := s.config.Load()
				if i%3 == 0 {
					snapshot = configs[(w+i)%len(configs)] // a request older (or newer) than the reload
				}
				s.logs.offer(snapshot, store.UsageEvent{RequestID: strconv.Itoa(w) + "-" + strconv.Itoa(i)}, nil)
			}
		}()
	}
	close(start)
	wg.Wait()
	flushLogs(t, s)
	if got := recv.total(); got != writers*each {
		t.Fatalf("delivered %d of %d records", got, writers*each)
	}
	last := "/gen" + strconv.Itoa(len(configs)-1)
	st := s.logs.status(configs[len(configs)-1])
	if len(st) != 1 || st[0].Target != srv.URL+last || st[0].Dropped != 0 || st[0].Queued != 0 {
		t.Fatalf("final sinks %+v", st)
	}
}

// Shutdown flushes the current sinks and also waits for a sink a reload
// just replaced, so its last batch is not lost with the process.
func TestLogFlushWaitsForReplacedSinks(t *testing.T) {
	slow := &recordCounter{delay: 300 * time.Millisecond}
	slowSrv := httptest.NewServer(slow)
	defer slowSrv.Close()
	fast := &recordCounter{}
	fastSrv := httptest.NewServer(fast)
	defer fastSrv.Close()
	s := fixture(t)
	first := withLogDestinations(t, s.config.Load(), httpLogDestination("slow", slowSrv.URL+"/slow"))
	second := withLogDestinations(t, s.config.Load(), httpLogDestination("fast", fastSrv.URL+"/fast"))
	s.config.Store(first)
	s.logs.offer(first, store.UsageEvent{RequestID: "before-reload"}, nil)
	s.config.Store(second)
	s.logs.offer(second, store.UsageEvent{RequestID: "after-reload"}, nil)
	flushLogs(t, s)
	if slow.count("/slow") != 1 || fast.count("/fast") != 1 {
		t.Fatalf("slow=%d fast=%d", slow.count("/slow"), fast.count("/fast"))
	}
}

// The request path does not serialize on the replacement lock once the
// sinks match the configuration (the destinations are not marshalled per
// request under a global mutex).
func TestLogOfferDoesNotTakeTheLockWhenUnchanged(t *testing.T) {
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	s := fixture(t)
	c := withLogDestinations(t, s.config.Load(), httpLogDestination("d", srv.URL+"/d"))
	s.config.Store(c)
	s.logs.offer(c, store.UsageEvent{RequestID: "warm"}, nil)
	s.logs.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			s.logs.offer(c, store.UsageEvent{RequestID: "hot"}, nil)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.logs.mu.Unlock()
		<-done
		t.Fatal("offer waited for the replacement lock")
	}
	s.logs.mu.Unlock()
	flushLogs(t, s)
	if recv.count("/d") != 101 {
		t.Fatalf("delivered %d", recv.count("/d"))
	}
}

// flakyCredentials stands in for a cloud credential source that fails until
// told otherwise, as an instance metadata endpoint does during a restart.
type flakyCredentials struct {
	failing atomic.Bool
	calls   atomic.Int32
}

func (f *flakyCredentials) Credentials(context.Context) (cloudauth.AWSCredentials, error) {
	f.calls.Add(1)
	if f.failing.Load() {
		return cloudauth.AWSCredentials{}, errors.New("metadata endpoint: connection refused")
	}
	return cloudauth.AWSCredentials{AccessKeyID: "AKIDLOG", SecretAccessKey: "secret"}, nil
}

func (f *flakyCredentials) Token(context.Context) (string, error) {
	f.calls.Add(1)
	if f.failing.Load() {
		return "", errors.New("metadata endpoint: connection refused")
	}
	return "token", nil
}

func fastLogRetries(t *testing.T) {
	base, held := logRetryBase, logHeldMax
	logRetryBase = time.Millisecond
	t.Cleanup(func() { logRetryBase, logHeldMax = base, held })
}

func standInFlakyClouds(t *testing.T, f *flakyCredentials) {
	aws, google, azure := logAWSCredentials, logGoogleTokens, logAzureTokens
	logAWSCredentials = func(string, string, string) cloudauth.AWSSource { return f }
	logGoogleTokens = func() cloudauth.TokenSource { return f }
	logAzureTokens = func(string) cloudauth.TokenSource { return f }
	t.Cleanup(func() { logAWSCredentials, logGoogleTokens, logAzureTokens = aws, google, azure })
}

func sinkError(s *logSink) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastError
}

// A cloud credential that cannot be obtained is transient: the batch is
// retried and kept, the failure is reported as a credential problem (not a
// refusal by the destination), and it is delivered once the credential is
// back. Every cloud type behaves the same.
func TestLogSinkKeepsBatchWhileCredentialUnavailable(t *testing.T) {
	fastLogRetries(t)
	creds := &flakyCredentials{}
	standInFlakyClouds(t, creds)
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	for _, d := range []config.LogDestination{
		{ID: "s3", Type: "s3", Bucket: "b", Region: "us-east-1", Endpoint: srv.URL, AllowInsecureHTTP: true},
		{ID: "gcs", Type: "gcs", Bucket: "b", Endpoint: srv.URL, AllowInsecureHTTP: true},
		{ID: "blob", Type: "azure_blob", AccountURL: srv.URL, Container: "c", AllowInsecureHTTP: true},
	} {
		creds.failing.Store(true)
		creds.calls.Store(0)
		before := recv.total()
		s := newLogSink(d)
		if queued, open := s.enqueue([]byte(`{"request_id":"held"}`)); !queued || !open {
			t.Fatal(d.Type, "enqueue")
		}
		err := s.flushNow(context.Background())
		if !errors.Is(err, errLogCredential) || logErrorClass(err) != "credential_unavailable" || sinkError(s) != "credential_unavailable" {
			t.Fatalf("%s: err=%v class=%q", d.Type, err, sinkError(s))
		}
		if creds.calls.Load() != 3 || s.dropped.Load() != 0 || s.failed.Load() != 1 || s.sent.Load() != 0 {
			t.Fatalf("%s: calls=%d dropped=%d failed=%d", d.Type, creds.calls.Load(), s.dropped.Load(), s.failed.Load())
		}
		creds.failing.Store(false)
		if err := s.flushNow(context.Background()); err != nil || s.sent.Load() != 1 || sinkError(s) != "" || recv.total() != before+1 {
			t.Fatalf("%s: recovery err=%v sent=%d last=%q", d.Type, err, s.sent.Load(), sinkError(s))
		}
		s.close()
	}
}

// Held records are bounded (the oldest go first), a full batch does not
// retry before the backoff ends, and what is still held at shutdown is
// counted as dropped.
func TestLogSinkHeldRecordsAreBoundedAndBackedOff(t *testing.T) {
	fastLogRetries(t)
	logHeldMax = 3
	creds := &flakyCredentials{}
	creds.failing.Store(true)
	standInFlakyClouds(t, creds)
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	s := newLogSink(config.LogDestination{ID: "s3", Type: "s3", Bucket: "b", Region: "us-east-1", Endpoint: srv.URL, AllowInsecureHTTP: true, MaxBatch: 2, FlushSeconds: 60})
	for i := 0; i < 5; i++ {
		s.enqueue([]byte(`{"request_id":"r` + strconv.Itoa(i) + `"}`))
	}
	_ = s.flushNow(context.Background())
	if s.dropped.Load() != 2 {
		t.Fatalf("dropped %d, want the 2 oldest", s.dropped.Load())
	}
	calls := creds.calls.Load()
	// A full batch arrives during the backoff: no new attempt.
	s.enqueue([]byte(`{"request_id":"r5"}`))
	s.enqueue([]byte(`{"request_id":"r6"}`))
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && s.queued.Load() > 0 {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if creds.calls.Load() != calls {
		t.Fatalf("retried during backoff: %d -> %d", calls, creds.calls.Load())
	}
	if s.dropped.Load() != 4 {
		t.Fatalf("bound not kept: dropped %d", s.dropped.Load())
	}
	// Shutdown while the credential is still missing: the 3 held are lost
	// and counted.
	s.close()
	if s.dropped.Load() != 7 || s.sent.Load() != 0 || recv.total() != 0 {
		t.Fatalf("after close dropped=%d sent=%d", s.dropped.Load(), s.sent.Load())
	}
	// A stopped sink answers at once instead of hanging.
	if err := s.flushNow(context.Background()); !errors.Is(err, errLogSinkStopped) {
		t.Fatal("flush after stop", err)
	}
	if _, open := s.enqueue([]byte(`{}`)); open {
		t.Fatal("a retired sink accepted a record")
	}
}

// A reload that keeps the same destinations keeps the running sinks and
// their counters; turning the flag off retires them, and a stale snapshot
// does not revive them.
func TestLogSinksSurviveUnrelatedReloads(t *testing.T) {
	recv := &recordCounter{}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	s := fixture(t)
	c := withLogDestinations(t, s.config.Load(), httpLogDestination("d", srv.URL+"/d"))
	s.config.Store(c)
	s.logs.offer(c, store.UsageEvent{RequestID: "a"}, nil)
	first := s.logs.current.Load().sinks["d"]
	reloaded := withLogDestinations(t, c, httpLogDestination("d", srv.URL+"/d"))
	reloaded.Features["chat_completions"] = false
	s.config.Store(reloaded)
	s.logs.offer(reloaded, store.UsageEvent{RequestID: "b"}, nil)
	if s.logs.current.Load().sinks["d"] != first {
		t.Fatal("an unrelated reload restarted the sink")
	}
	off, err := cloneConfig(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	off.Features["log_destinations"] = false
	s.config.Store(off)
	if st := s.logs.status(off); len(st) != 0 {
		t.Fatalf("flag off keeps sinks %+v", st)
	}
	s.logs.offer(c, store.UsageEvent{RequestID: "stale-after-off"}, nil)
	if len(s.logs.current.Load().sinks) != 0 {
		t.Fatal("a stale snapshot revived the sinks")
	}
	flushLogs(t, s)
	if recv.count("/d") != 2 || first.dropped.Load() != 0 {
		t.Fatalf("delivered %d dropped %d", recv.count("/d"), first.dropped.Load())
	}
	// Without a live configuration (no server), the snapshot decides.
	m := &logSinks{}
	empty := &config.Config{Features: map[string]bool{}}
	m.offer(empty, store.UsageEvent{RequestID: "x"}, nil)
	if len(m.status(empty)) != 0 {
		t.Fatal("no destinations")
	}
}
