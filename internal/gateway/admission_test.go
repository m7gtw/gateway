package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func admissionFixture(t *testing.T, max, queue int, timeout string) (*Server, *config.Config, config.Target, *config.Provider) {
	t.Helper()
	s := fixture(t, "https://one.example/v1")
	c := s.config.Load()
	c.Features["destination_limits"] = true
	c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: max, QueueCapacity: queue, QueueTimeout: timeout}
	return s, c, c.Models[0].Targets[0], &c.Providers[0]
}

func TestDestinationAdmissionWildcardWithoutPolicy(t *testing.T) {
	s := fixture(t, "https://one.example/v1")
	c := s.config.Load()
	c.Features["destination_limits"] = true
	c.Features["wildcard_aliases"] = true
	ordinary := c.Models[0]
	p := &c.Providers[0]
	c.Models = append(c.Models, config.Model{
		ID:      "upstream/*",
		Targets: []config.Target{{Provider: p.ID, Model: "*"}},
	})

	for _, alias := range []string{ordinary.ID, "upstream/dynamic-model"} {
		t.Run(alias, func(t *testing.T) {
			model, ok := c.ResolveModel(alias)
			if !ok || model == nil || len(model.Targets) != 1 {
				t.Fatalf("resolve %q: %v", alias, model)
			}
			release, err := s.acquireDestination(context.Background(), c, model.Targets[0], p)
			if err != nil {
				t.Fatalf("admit %q: %v", alias, err)
			}
			release()
		})
	}

	next := *c
	next.Models = []config.Model{c.Models[len(c.Models)-1]}
	s.config.Store(&next)
	if release, err := s.acquireDestination(context.Background(), c, ordinary.Targets[0], p); !errors.Is(err, ErrDestinationRemoved) {
		release()
		t.Fatalf("removed ordinary target: got %v, want %v", err, ErrDestinationRemoved)
	}
}

func TestDestinationAdmissionWildcardSharesLimit(t *testing.T) {
	s := fixture(t, "https://one.example/v1")
	c := s.config.Load()
	c.Features["destination_limits"] = true
	c.Features["wildcard_aliases"] = true
	c.Features["routing_strategies"] = true
	ordinary, p := c.Models[0].Targets[0], &c.Providers[0]
	c.Models = append(c.Models, config.Model{
		ID:      "upstream/*",
		Targets: []config.Target{{Provider: p.ID, Model: "*", Admission: &config.TargetAdmission{MaxConcurrency: 1}}},
	})
	resolve := func(alias string) config.Target {
		t.Helper()
		model, ok := c.ResolveModel(alias)
		if !ok || model == nil || len(model.Targets) != 1 {
			t.Fatalf("resolve %q: %v", alias, model)
		}
		return model.Targets[0]
	}
	first := resolve("upstream/dynamic-one")
	second := resolve("upstream/dynamic-two")
	exact := resolve("upstream/" + ordinary.Model)
	if first.Model == second.Model || first.Model == "*" || second.Model == "*" || exact.Model != ordinary.Model {
		t.Fatalf("unexpected resolved models: %q, %q, %q", first.Model, second.Model, exact.Model)
	}

	ctx := context.Background()
	release, err := s.acquireDestination(ctx, c, first, p)
	if err != nil {
		t.Fatalf("admit first wildcard model: %v", err)
	}
	defer release()
	host := serverHost{s}
	if local, _ := host.DestinationInFlight(c, second, p); local != 1 {
		t.Errorf("wildcard busy count = %d, want 1", local)
	}
	var metrics strings.Builder
	s.writeRoutingMetrics(&metrics)
	if !strings.Contains(metrics.String(), "gateway_destination_in_flight 1\n") {
		t.Errorf("in-flight metrics do not count the held wildcard slot: %s", metrics.String())
	}
	if releaseSecond, err := s.acquireDestination(ctx, c, second, p); !errors.Is(err, ErrDestinationOverflow) {
		releaseSecond()
		t.Fatalf("second wildcard model: got %v, want %v", err, ErrDestinationOverflow)
	}
	releaseExact, err := s.acquireDestination(ctx, c, exact, p)
	if err != nil {
		t.Fatalf("admit independently declared exact destination: %v", err)
	}
	releaseExact()
	release()
	if local, _ := host.DestinationInFlight(c, second, p); local != 0 {
		t.Errorf("wildcard busy count after release = %d, want 0", local)
	}
	releaseSecond, err := s.acquireDestination(ctx, c, second, p)
	if err != nil {
		t.Fatalf("admit second wildcard model after release: %v", err)
	}
	releaseSecond()

	rows, _ := s.routingDestinations()
	if len(rows) != 1 || !rows[0].Observed || rows[0].ModelID != "*" || rows[0].InFlight != 0 || rows[0].Counters["admitted"] != uint64(2) {
		t.Fatalf("want one wildcard destination with two admissions and no held slots, got %+v", rows)
	}
}

func BenchmarkDestinationAdmissionExact(b *testing.B) {
	target := config.Target{Provider: "upstream", Model: "sample-model"}
	c := &config.Config{
		Features:  map[string]bool{"destination_limits": true, "routing_strategies": true},
		Providers: []config.Provider{{ID: target.Provider, Protocol: "openai", BaseURL: "https://one.example/v1"}},
		Models:    []config.Model{{ID: "sample", Targets: []config.Target{target}}},
	}
	s := &Server{admission: newDestinationAdmission()}
	s.config.Store(c)
	ctx, provider := context.Background(), &c.Providers[0]
	b.ReportAllocs()
	for b.Loop() {
		release, err := s.acquireDestination(ctx, c, target, provider)
		if err != nil {
			b.Fatal(err)
		}
		release()
	}
}

func waitAdmissionQueue(t *testing.T, s *Server, count int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.admission.mu.Lock()
		n := 0
		for _, entry := range s.admission.entries {
			n += len(entry.queue)
		}
		s.admission.mu.Unlock()
		if n == count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("queue did not reach %d", count)
}

func TestDestinationAdmissionFIFOOverflowCancellationAndNoSlotLeak(t *testing.T) {
	s, c, target, p := admissionFixture(t, 1, 2, "1s")
	release, err := s.acquireDestination(context.Background(), c, target, p)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		release func()
		err     error
		id      int
	}
	results := make(chan result, 3)
	for i := 0; i < 2; i++ {
		go func(id int) {
			next, err := s.acquireDestination(context.Background(), c, target, p)
			results <- result{next, err, id}
		}(i)
		waitAdmissionQueue(t, s, i+1)
	}
	if _, err := s.acquireDestination(context.Background(), c, target, p); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("overflow=%v", err)
	}
	release()
	release()
	first := <-results
	if first.err != nil || first.id != 0 {
		t.Fatalf("FIFO first=%+v", first)
	}
	first.release()
	second := <-results
	if second.err != nil || second.id != 1 {
		t.Fatalf("FIFO second=%+v", second)
	}
	second.release()
	hold, _ := s.acquireDestination(context.Background(), c, target, p)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { next, err := s.acquireDestination(ctx, c, target, p); results <- result{next, err, 2} }()
	waitAdmissionQueue(t, s, 1)
	cancel()
	canceled := <-results
	if !errors.Is(canceled.err, context.Canceled) {
		t.Fatalf("cancel=%v", canceled.err)
	}
	waitAdmissionQueue(t, s, 0)
	hold()
	_, totals := s.routingDestinations()
	if totals["in_flight"] != 0 || totals["queued"] != 0 || totals["canceled"] != uint64(1) || totals["overflow"] != uint64(1) {
		t.Fatalf("counters=%v", totals)
	}
}

func TestDestinationAdmissionTimeoutAndFlagOff(t *testing.T) {
	s, c, target, p := admissionFixture(t, 1, 1, "5ms")
	release, _ := s.acquireDestination(context.Background(), c, target, p)
	defer release()
	if _, err := s.acquireDestination(context.Background(), c, target, p); !errors.Is(err, ErrDestinationTimeout) {
		t.Fatalf("timeout=%v", err)
	}
	waitAdmissionQueue(t, s, 0)
	c.Features["destination_limits"] = false
	bypass, err := s.acquireDestination(context.Background(), c, target, p)
	if err != nil {
		t.Fatalf("flag off=%v", err)
	}
	bypass()
}

func TestDestinationAdmissionResizeKeepsInflightAndRemovalDrains(t *testing.T) {
	s, c, target, p := admissionFixture(t, 2, 1, "1s")
	first, _ := s.acquireDestination(context.Background(), c, target, p)
	second, _ := s.acquireDestination(context.Background(), c, target, p)
	next := *c
	next.Models = append([]config.Model(nil), c.Models...)
	next.Models[0].Targets = append([]config.Target(nil), c.Models[0].Targets...)
	next.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1, QueueTimeout: "1s"}
	s.config.Store(&next)
	acquired := make(chan func(), 1)
	errs := make(chan error, 1)
	go func() {
		release, err := s.acquireDestination(context.Background(), &next, next.Models[0].Targets[0], p)
		if err != nil {
			errs <- err
		} else {
			acquired <- release
		}
	}()
	waitAdmissionQueue(t, s, 1)
	first()
	select {
	case <-acquired:
		t.Fatal("config decrease bypassed existing inflight")
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	second()
	var release func()
	select {
	case release = <-acquired:
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("queue never admitted")
	}
	removed := next
	removed.Models = nil
	s.config.Store(&removed)
	items, _ := s.routingDestinations()
	if len(items) != 1 || !items[0].Retired || items[0].InFlight != 1 {
		t.Fatalf("retirement=%+v", items)
	}
	release()
	items, _ = s.routingDestinations()
	if len(items) != 0 {
		t.Fatalf("removed state resurrected=%+v", items)
	}
}

type heldDestinationBody struct {
	first   bool
	started chan struct{}
	finish  chan struct{}
	once    sync.Once
}

func (b *heldDestinationBody) Read(p []byte) (int, error) {
	if !b.first {
		b.first = true
		return copy(p, "data: first-byte\n\n"), nil
	}
	b.once.Do(func() { close(b.started) })
	<-b.finish
	return 0, io.EOF
}
func (b *heldDestinationBody) Close() error { return nil }

func TestDestinationAdmissionHoldsSlotForEntireStream(t *testing.T) {
	s, c, target, p := admissionFixture(t, 1, 0, "1s")
	body := &heldDestinationBody{started: make(chan struct{}), finish: make(chan struct{})}
	defer close(body.finish)
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body}, nil
	})
	complete := make(chan struct{})
	go func() {
		defer close(complete)
		call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"test"}]}`)
	}()
	select {
	case <-body.started:
	case <-time.After(time.Second):
		t.Fatal("stream did not start")
	}
	if _, err := s.acquireDestination(context.Background(), c, target, p); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("slot released after headers: %v", err)
	}
	// Avoid a race reading the response recorder; inspect only admission state while the stream is held.
	items, _ := s.routingDestinations()
	if len(items) != 1 || items[0].InFlight != 1 {
		t.Fatalf("stream slot=%+v", items)
	}
	body.finish <- struct{}{}
	select {
	case <-complete:
	case <-time.After(time.Second):
		t.Fatal("stream did not finish")
	}
	items, _ = s.routingDestinations()
	if len(items) != 1 || items[0].InFlight != 0 {
		t.Fatal("stream leaked slot")
	}
}

func TestRoutingStatusAndMetricsExposeNoDestinationSecrets(t *testing.T) {
	s, cookie := adminFixture(t)
	if got := adminGet(s, "/api/admin/routing-status", cookie); got.Code != 404 {
		t.Fatalf("flags off=%d", got.Code)
	}
	c := s.config.Load()
	c.Features["destination_limits"] = true
	c.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 0}
	c.Providers[0].APIKey = "never-publish-routing-key"
	release, err := s.acquireDestination(context.Background(), c, c.Models[0].Targets[0], &c.Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got := adminGet(s, "/api/admin/routing-status", cookie)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"in_flight":1`) || strings.Contains(got.Body.String(), "never-publish") || strings.Contains(got.Body.String(), c.Providers[0].BaseURL) {
		t.Fatalf("status=%d %s", got.Code, got.Body.String())
	}
	var metrics strings.Builder
	s.writeRoutingMetrics(&metrics)
	if !strings.Contains(metrics.String(), "gateway_destination_in_flight 1") || strings.Contains(metrics.String(), c.Models[0].Targets[0].Model) {
		t.Fatalf("metric cardinality=%s", metrics.String())
	}
}

type admissionMeasuredBody struct {
	io.ReadCloser
	finish func()
	once   sync.Once
}

func (b *admissionMeasuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.finish)
	}
	return n, err
}
func (b *admissionMeasuredBody) Close() error { b.once.Do(b.finish); return b.ReadCloser.Close() }

func TestDestinationAdmissionConcurrentRoutesNeverExceedConfiguredSlots(t *testing.T) {
	s, _, _, _ := admissionFixture(t, 3, 32, "1s")
	var active, peak atomic.Int32
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		n := active.Add(1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: &admissionMeasuredBody{ReadCloser: io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)), finish: func() { active.Add(-1) }}}, nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"test"}]}`)
			if got.Code != 200 {
				t.Errorf("concurrent response=%d %s", got.Code, got.Body.String())
			}
		}()
	}
	wg.Wait()
	if peak.Load() > 3 || peak.Load() < 1 || active.Load() != 0 {
		t.Fatalf("peak=%d active=%d", peak.Load(), active.Load())
	}
	_, totals := s.routingDestinations()
	if totals["in_flight"] != 0 || totals["queued"] != 0 {
		t.Fatalf("slots leaked: %+v", totals)
	}
}

func TestDestinationAdmissionSharedCeilingAllowsIndependentAliasEdits(t *testing.T) {
	s, c, target, p := admissionFixture(t, 4, 5, "1s")
	second := c.Models[0]
	second.ID = "second"
	second.Targets = append([]config.Target(nil), second.Targets...)
	second.Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 2, QueueCapacity: 0, QueueTimeout: "500ms"}
	third := c.Models[0]
	third.ID = "inherited"
	third.Targets = append([]config.Target(nil), third.Targets...)
	third.Targets[0].Admission = nil
	c.Models = append(c.Models, second, third)
	if err := c.ValidateRouting(); err != nil {
		t.Fatal(err)
	}
	items, _ := s.routingDestinations()
	if len(items) != 1 || items[0].Observed || items[0].MaxConcurrency != 2 || items[0].QueueCapacity != 0 || items[0].QueueTimeoutMS != 500 {
		t.Fatalf("effective config=%+v", items)
	}
	firstRelease, err := s.acquireDestination(context.Background(), c, third.Targets[0], p)
	if err != nil {
		t.Fatalf("inherited admission=%v", err)
	}
	secondRelease, err := s.acquireDestination(context.Background(), c, target, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.acquireDestination(context.Background(), c, third.Targets[0], p); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("alias bypass=%v", err)
	}
	next := *c
	next.Models = append([]config.Model(nil), c.Models...)
	next.Models[0].Targets = append([]config.Target(nil), c.Models[0].Targets...)
	next.Models[0].Targets[0].Admission = &config.TargetAdmission{MaxConcurrency: 1, QueueCapacity: 5, QueueTimeout: "1s"}
	s.config.Store(&next)
	if err := next.ValidateRouting(); err != nil {
		t.Fatalf("single alias edit rejected=%v", err)
	}
	items, _ = s.routingDestinations()
	if items[0].MaxConcurrency != 1 || items[0].InFlight != 2 {
		t.Fatalf("update lost inflight=%+v", items)
	}
	firstRelease()
	if _, err := s.acquireDestination(context.Background(), &next, third.Targets[0], p); !errors.Is(err, ErrDestinationOverflow) {
		t.Fatalf("ceiling decreased but granted=%v", err)
	}
	secondRelease()
	release, err := s.acquireDestination(context.Background(), &next, third.Targets[0], p)
	if err != nil {
		t.Fatal(err)
	}
	release()
	disabled := next
	disabled.Models = append([]config.Model(nil), next.Models...)
	disabled.Models[0].Disabled = true
	disabled.Models[1].Disabled = true
	s.config.Store(&disabled)
	items, _ = s.routingDestinations()
	if len(items) != 0 {
		t.Fatalf("disabled aliases contributed stale ceiling=%+v", items)
	}
}

func TestDestinationAdmissionTransportFailureAlwaysReleases(t *testing.T) {
	s, _, _, _ := admissionFixture(t, 1, 0, "1s")
	calls := 0
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("transport down") })
	for i := 0; i < 2; i++ {
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"test"}]}`)
		if got.Code != 502 {
			t.Fatalf("transport status=%d %s", got.Code, got.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("transport failure leaked slot")
	}
	_, totals := s.routingDestinations()
	if totals["in_flight"] != 0 {
		t.Fatalf("inflight=%v", totals)
	}
}
