package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

type logAWS struct{}

func (logAWS) Credentials(context.Context) (cloudauth.AWSCredentials, error) {
	return cloudauth.AWSCredentials{AccessKeyID: "AKIDLOG", SecretAccessKey: "secret", SessionToken: "session"}, nil
}

type logToken string

func (t logToken) Token(context.Context) (string, error) { return string(t), nil }

type captured struct {
	method, path, query, auth string
	header                    http.Header
	body                      []byte
}

func captureServer(t *testing.T, status int) (*httptest.Server, func() []captured) {
	t.Helper()
	var mu sync.Mutex
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, captured{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Clone(), body})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []captured { mu.Lock(); defer mu.Unlock(); return append([]captured(nil), got...) }
}

func standInLogClouds(t *testing.T) {
	aws, google, azure := logAWSCredentials, logGoogleTokens, logAzureTokens
	logAWSCredentials = func(string, string, string) cloudauth.AWSSource { return logAWS{} }
	logGoogleTokens = func() cloudauth.TokenSource { return logToken("gcs-token") }
	logAzureTokens = func(string) cloudauth.TokenSource { return logToken("azure-token") }
	t.Cleanup(func() { logAWSCredentials, logGoogleTokens, logAzureTokens = aws, google, azure })
}

// A chat request becomes one metadata record per destination; the
// prompt and the answer never leave.
func TestLogDestinationsDeliverRequestMetadata(t *testing.T) {
	standInLogClouds(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"secret-answer-text"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`))
	}))
	defer upstream.Close()
	s3, s3Got := captureServer(t, 200)
	gcs, gcsGot := captureServer(t, 200)
	blob, blobGot := captureServer(t, 201)
	lf, lfGot := captureServer(t, 200)
	dd, ddGot := captureServer(t, 202)
	s, admin := adminFixture(t)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Providers[0].BaseURL = upstream.URL
	t.Setenv("LF_PK", "pk-lf-test")
	t.Setenv("LF_SK", "sk-lf-test")
	t.Setenv("DD_KEY", "dd-test-key")
	c.Features["log_destinations"] = true
	c.LogDestinations = []config.LogDestination{
		{ID: "s3", Type: "s3", Bucket: "m7gtw-logs", Region: "us-east-1", Prefix: "gw", Endpoint: s3.URL, AllowInsecureHTTP: true},
		{ID: "gcs", Type: "gcs", Bucket: "m7gtw-logs", Prefix: "gw/", Endpoint: gcs.URL, AllowInsecureHTTP: true},
		{ID: "blob", Type: "azure_blob", AccountURL: blob.URL, Container: "logs", Prefix: "gw", AllowInsecureHTTP: true},
		{ID: "langfuse", Type: "langfuse", Endpoint: lf.URL, PublicKeyEnv: "LF_PK", SecretKeyEnv: "LF_SK", AllowInsecureHTTP: true},
		{ID: "datadog", Type: "datadog", Endpoint: dd.URL, APIKeyEnv: "DD_KEY", AllowInsecureHTTP: true},
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"secret-prompt-text"}]}`)
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.FlushLogDestinations(ctx)
	requestID := got.Header().Get("X-Request-Id")
	check := func(name string, body []byte) {
		t.Helper()
		if !strings.Contains(string(body), requestID) || strings.Contains(string(body), "secret-prompt-text") || strings.Contains(string(body), "secret-answer-text") {
			t.Fatalf("%s body %s", name, body)
		}
	}
	// Amazon S3: path-style object, payload hash signed.
	puts := s3Got()
	if len(puts) != 1 || puts[0].method != "PUT" || !strings.HasPrefix(puts[0].path, "/m7gtw-logs/gw/") || !strings.HasSuffix(puts[0].path, ".jsonl") {
		t.Fatalf("s3 %+v", puts)
	}
	sum := sha256.Sum256(puts[0].body)
	if puts[0].header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) || !strings.Contains(puts[0].auth, "x-amz-content-sha256") || !strings.Contains(puts[0].auth, "/us-east-1/s3/aws4_request") {
		t.Fatalf("s3 signing %s", puts[0].auth)
	}
	var rec map[string]any
	line, _ := bufio.NewReader(strings.NewReader(string(puts[0].body))).ReadString('\n')
	if json.Unmarshal([]byte(line), &rec) != nil || rec["type"] != "request" || rec["model"] != "public" || rec["input_tokens"] != 7.0 {
		t.Fatalf("record %s", line)
	}
	check("s3", puts[0].body)
	// GCS: media upload with the object name in the query.
	g := gcsGot()
	if len(g) != 1 || g[0].path != "/upload/storage/v1/b/m7gtw-logs/o" || !strings.Contains(g[0].query, "uploadType=media") || !strings.Contains(g[0].query, "name=gw%2F") || g[0].auth != "Bearer gcs-token" {
		t.Fatalf("gcs %+v", g)
	}
	check("gcs", g[0].body)
	// Azure Blob: block blob with a storage token.
	b := blobGot()
	if len(b) != 1 || b[0].method != "PUT" || !strings.HasPrefix(b[0].path, "/logs/gw/") || b[0].header.Get("X-Ms-Blob-Type") != "BlockBlob" || b[0].auth != "Bearer azure-token" {
		t.Fatalf("blob %+v", b)
	}
	check("blob", b[0].body)
	// Langfuse: one generation span over OTLP/HTTP JSON (The
	// legacy ingestion API refuses traces on Langfuse v4).
	l := lfGot()
	if len(l) != 1 || l[0].path != "/api/public/otel/v1/traces" || l[0].auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("pk-lf-test:sk-lf-test")) {
		t.Fatalf("langfuse %+v", l)
	}
	var otlp struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID    string `json:"traceId"`
					SpanID     string `json:"spanId"`
					Attributes []struct {
						Key   string         `json:"key"`
						Value map[string]any `json:"value"`
					} `json:"attributes"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	json.Unmarshal(l[0].body, &otlp)
	if len(otlp.ResourceSpans) != 1 || len(otlp.ResourceSpans[0].ScopeSpans[0].Spans) != 1 {
		t.Fatalf("langfuse body %s", l[0].body)
	}
	span := otlp.ResourceSpans[0].ScopeSpans[0].Spans[0]
	attrs := map[string]any{}
	for _, a := range span.Attributes {
		for _, v := range a.Value {
			attrs[a.Key] = v
		}
	}
	if len(span.TraceID) != 32 || len(span.SpanID) != 16 || attrs["langfuse.observation.type"] != "generation" || attrs["gen_ai.usage.input_tokens"] != "7" || attrs["gen_ai.usage.output_tokens"] != "3" || attrs["langfuse.trace.metadata.request_id"] != requestID || attrs["gen_ai.request.model"] != "public" {
		t.Fatalf("langfuse span %s", l[0].body)
	}
	check("langfuse", l[0].body)
	// Datadog: logs intake with the API key header.
	d := ddGot()
	if len(d) != 1 || d[0].path != "/api/v2/logs" || d[0].header.Get("Dd-Api-Key") != "dd-test-key" || !strings.Contains(string(d[0].body), `"service":"m7gtw"`) {
		t.Fatalf("datadog %+v", d)
	}
	check("datadog", d[0].body)
	// Status shows targets and counts, never credentials.
	st := adminGet(s, "/api/v1/admin/log-destinations", admin)
	if st.Code != 200 || !strings.Contains(st.Body.String(), `"target":"s3://m7gtw-logs/gw"`) || strings.Contains(st.Body.String(), "dd-test-key") || strings.Contains(st.Body.String(), "sk-lf-test") {
		t.Fatal(st.Code, st.Body.String())
	}
	var status struct {
		Data []logDestinationStatus `json:"data"`
	}
	json.Unmarshal(st.Body.Bytes(), &status)
	for _, x := range status.Data {
		if x.Sent != 1 || x.Batches != 1 || x.Dropped != 0 || x.LastFlush == nil {
			t.Fatalf("status %+v", x)
		}
	}
	// The test action sends a synthetic record at once.
	tw := adminProviderRequest(s, "POST", "/api/v1/admin/log-destinations/gcs/test", admin, csrf, "")
	if tw.Code != 200 || len(gcsGot()) != 2 || !strings.Contains(string(gcsGot()[1].body), "log_destination_test") {
		t.Fatal(tw.Code, tw.Body.String())
	}
	if adminProviderRequest(s, "POST", "/api/v1/admin/log-destinations/ghost/test", admin, csrf, "").Code != 404 {
		t.Fatal("unknown destination")
	}
	c.Features["log_destinations"] = false
	if adminGet(s, "/api/v1/admin/log-destinations", admin).Code != 404 {
		t.Fatal("flag off")
	}
}

// A refused credential is not retried; a server error is retried twice and
// then counted as dropped.
func TestLogDestinationFailuresAreCountedNotRetriedForever(t *testing.T) {
	var denied, broken atomic.Int32
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { denied.Add(1); w.WriteHeader(403) }))
	defer deny.Close()
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { broken.Add(1); w.WriteHeader(503) }))
	defer fail.Close()
	a := newLogSink(config.LogDestination{ID: "a", Type: "http", Endpoint: deny.URL})
	defer a.close()
	a.queue <- []byte(`{"request_id":"x"}`)
	if err := a.flushNow(context.Background()); err == nil || denied.Load() != 1 || a.dropped.Load() != 1 || a.lastError != "denied" {
		t.Fatalf("denied err=%v calls=%d dropped=%d class=%s", err, denied.Load(), a.dropped.Load(), a.lastError)
	}
	b := newLogSink(config.LogDestination{ID: "b", Type: "http", Endpoint: fail.URL})
	defer b.close()
	b.queue <- []byte(`{"request_id":"y"}`)
	if err := b.flushNow(context.Background()); err == nil || broken.Load() != 3 || b.failed.Load() != 1 || b.lastError != "failed" {
		t.Fatalf("broken err=%v calls=%d", err, broken.Load())
	}
	// A partial answer is a loss, not a delivery: Langfuse's ingestion API
	// answers 207 when it refuses events, and OTLP reports refused spans.
	for _, answer := range []struct {
		status int
		body   string
	}{{207, `{"successes":[],"errors":[{"status":400}]}`}, {200, `{"partialSuccess":{"rejectedSpans":"2","errorMessage":"bad"}}`}, {200, `{"partialSuccess":{"rejectedSpans":1}}`}} {
		partial := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(answer.status)
			io.WriteString(w, answer.body)
		}))
		p := newLogSink(config.LogDestination{ID: "p", Type: "http", Endpoint: partial.URL})
		p.queue <- []byte(`{"request_id":"p"}`)
		if err := p.flushNow(context.Background()); err == nil || p.sent.Load() != 0 || p.lastError != "rejected" {
			t.Fatalf("partial %d %s: err=%v sent=%d class=%s", answer.status, answer.body, err, p.sent.Load(), p.lastError)
		}
		p.close()
		partial.Close()
	}
	accepted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"partialSuccess":{"rejectedSpans":"0"}}`)
	}))
	defer accepted.Close()
	ok := newLogSink(config.LogDestination{ID: "ok", Type: "http", Endpoint: accepted.URL})
	defer ok.close()
	ok.queue <- []byte(`{"request_id":"ok"}`)
	if err := ok.flushNow(context.Background()); err != nil || ok.sent.Load() != 1 {
		t.Fatalf("partial success with no rejection err=%v", err)
	}
	// Once the destination recovers, the stale error is cleared.
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer healthy.Close()
	b.cfg.Endpoint = healthy.URL
	b.queue <- []byte(`{"request_id":"z"}`)
	if err := b.flushNow(context.Background()); err != nil || b.lastError != "" || b.sent.Load() != 1 {
		t.Fatalf("recovery err=%v last=%q", err, b.lastError)
	}
}

func TestLogDestinationConfigValidation(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Features: map[string]bool{"log_destinations": true}}
	}
	ok := []config.LogDestination{
		{ID: "s3", Type: "s3", Bucket: "my-bucket", Region: "us-east-1", Prefix: "gw/logs"},
		{ID: "gcs", Type: "gcs", Bucket: "my-bucket"},
		{ID: "az", Type: "azure_blob", AccountURL: "https://acct.blob.core.windows.net", Container: "logs"},
		{ID: "lf", Type: "langfuse", Endpoint: "https://cloud.langfuse.com", PublicKeyEnv: "PK", SecretKeyEnv: "SK"},
		{ID: "dd", Type: "datadog", APIKeyEnv: "DD", Site: "us5.datadoghq.com"},
		{ID: "web", Type: "http", Endpoint: "https://logs.example/ingest", AuthHeaderEnv: "AUTH"},
	}
	c := base()
	c.LogDestinations = ok
	if err := c.ValidateLogDestinations(); err != nil {
		t.Fatal(err)
	}
	bad := []config.LogDestination{
		{ID: "x", Type: "ftp"},
		{ID: "Bad", Type: "gcs", Bucket: "b"},
		{ID: "x", Type: "s3", Bucket: "my-bucket"},
		{ID: "x", Type: "s3", Bucket: "My_Bucket", Region: "us-east-1"},
		{ID: "x", Type: "gcs", Bucket: "my-bucket", Prefix: "../up"},
		{ID: "x", Type: "gcs", Bucket: "my-bucket", Prefix: "/abs"},
		{ID: "x", Type: "azure_blob", AccountURL: "http://acct.blob.core.windows.net", Container: "logs"},
		{ID: "x", Type: "langfuse", Endpoint: "https://cloud.langfuse.com"},
		{ID: "x", Type: "datadog", APIKeyEnv: "DD", Site: "evil.example"},
		{ID: "x", Type: "http", Endpoint: "http://logs.example"},
		{ID: "x", Type: "http", Endpoint: "https://u:p@logs.example"},
		{ID: "x", Type: "gcs", Bucket: "my-bucket", FlushSeconds: 301},
		{ID: "x", Type: "gcs", Bucket: "my-bucket", MaxBatch: 5001},
		{ID: "x", Type: "s3", Bucket: "my-bucket", Region: "us-east-1", Credential: "root"},
	}
	for i, d := range bad {
		c := base()
		c.LogDestinations = []config.LogDestination{d}
		if c.ValidateLogDestinations() == nil {
			t.Fatalf("bad %d accepted: %+v", i, d)
		}
	}
	dup := base()
	dup.LogDestinations = []config.LogDestination{ok[1], ok[1]}
	if dup.ValidateLogDestinations() == nil {
		t.Fatal("duplicate id")
	}
	clone := fixture(t, "http://localhost:1/v1").config.Load()
	clone.LogDestinations = ok
	out, err := cloneConfig(clone)
	if err != nil || len(out.LogDestinations) != len(ok) {
		t.Fatal("clone dropped log destinations", err)
	}
}

// A full queue drops instead of blocking the request, and changing the
// declared destinations replaces the sinks.
func TestLogDestinationQueueAndReconfiguration(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"log_destinations": true}, LogDestinations: []config.LogDestination{{ID: "one", Type: "http", Endpoint: "https://logs.example/a"}}}
	m := &logSinks{}
	// No worker drains this sink, so its one-slot queue fills.
	stuck := &logSink{cfg: c.LogDestinations[0], queue: make(chan []byte, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go func() { <-stuck.stop; close(stuck.done) }()
	m.current.Store(&logSinkSet{key: logKey(c), fingerprint: logFingerprint(c), sinks: map[string]*logSink{"one": stuck}, order: []string{"one"}})
	m.offer(c, store.UsageEvent{RequestID: "a"}, nil)
	m.offer(c, store.UsageEvent{RequestID: "b"}, nil)
	if stuck.queued.Load() != 1 || stuck.dropped.Load() != 1 {
		t.Fatalf("queued=%d dropped=%d", stuck.queued.Load(), stuck.dropped.Load())
	}
	<-stuck.queue
	c.LogDestinations = []config.LogDestination{{ID: "two", Type: "http", Endpoint: "https://logs.example/b"}}
	st := m.status(c)
	if len(st) != 1 || st[0].ID != "two" || st[0].Target != "https://logs.example/b" {
		t.Fatalf("not reconfigured: %+v", st)
	}
	two := m.current.Load().sinks["two"]
	c.Features["log_destinations"] = false
	if len(m.status(c)) != 0 {
		t.Fatal("flag off keeps sinks")
	}
	two.close() // already closing: closing twice is harmless
}

// An error becomes an ERROR observation; tags, session and the end user
// keep Langfuse's names; the same request always maps to the same trace.
func TestLangfuseSpansCarryErrorsAndIdentity(t *testing.T) {
	raw, _ := json.Marshal(store.UsageEvent{At: time.Unix(1700000000, 0), DurationMS: 250, RequestID: "req-1", Principal: "key-owner", EndUser: "ana", SessionID: "s-1", Operation: "chat", Model: "m", Provider: "openai", Status: 429, Tags: map[string]string{"env": "dev", "app": "web"}})
	body, err := langfuseSpans([][]byte{raw})
	again, _ := langfuseSpans([][]byte{raw})
	if err != nil || string(body) != string(again) {
		t.Fatal(err)
	}
	for _, want := range []string{`"langfuse.observation.level","value":{"stringValue":"ERROR"}`, `"langfuse.observation.status_message","value":{"stringValue":"HTTP 429"}`, `"status":{"code":2,"message":"HTTP 429"}`, `"langfuse.session.id","value":{"stringValue":"s-1"}`, `"langfuse.user.id","value":{"stringValue":"ana"}`, `{"stringValue":"app:web"},{"stringValue":"env:dev"}`, `"startTimeUnixNano":"1700000000000000000"`, `"endTimeUnixNano":"1700000000250000000"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(string(body), "gen_ai.usage") {
		t.Fatal("usage without tokens")
	}
	raw, _ = json.Marshal(store.UsageEvent{RequestID: "req-2", Principal: "key-owner", Status: 200})
	if body, _ := langfuseSpans([][]byte{raw}); !strings.Contains(string(body), `"langfuse.user.id","value":{"stringValue":"key-owner"}`) || strings.Contains(string(body), "ERROR") || strings.Contains(string(body), "session.id") {
		t.Fatalf("plain span %s", body)
	}
}

// close retires the sink and waits for its worker without a deadline;
// shutdown uses logSinks.flush, which is bounded by a context.
func (s *logSink) close() {
	s.retire()
	<-s.done
}

func newLogSink(d config.LogDestination, tracers ...*atomic.Pointer[telemetry.Tracer]) *logSink {
	return newSpillingLogSink(d, nil, tracers...)
}

// langfuseAttributes is the attributes of the one generation span of a
// Langfuse batch, by key.
func langfuseAttributes(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var otlp struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					Attributes []struct {
						Key   string `json:"key"`
						Value struct {
							StringValue string `json:"stringValue"`
							IntValue    string `json:"intValue"`
						} `json:"value"`
					} `json:"attributes"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(body, &otlp); err != nil || len(otlp.ResourceSpans) != 1 || len(otlp.ResourceSpans[0].ScopeSpans[0].Spans) != 1 {
		t.Fatalf("langfuse body %s: %v", body, err)
	}
	out := map[string]string{}
	for _, a := range otlp.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes {
		out[a.Key] = a.Value.StringValue + a.Value.IntValue
	}
	return out
}

// The Langfuse generation carries the gateway's own cost (Langfuse keeps an
// ingested cost instead of repricing from its table) and the token buckets
// Langfuse stores flat usage in: equal to the cost the client was sent,
// with its parts and price source; no cost at all when the request is not
// priced, never a zero.
func TestLangfuseGenerationCarriesLedgerCostAndUsage(t *testing.T) {
	tc := bodyCostRoutes()[0]
	answer := tc.answer
	s, post := bodyCostGateway(t, tc, &answer)
	lf, lfGot := captureServer(t, 200)
	t.Setenv("LF_PK", "pk-lf-test")
	t.Setenv("LF_SK", "sk-lf-test")
	c := s.config.Load()
	c.Features["log_destinations"] = true
	c.LogDestinations = []config.LogDestination{{ID: "langfuse", Type: "langfuse", Endpoint: lf.URL, PublicKeyEnv: "LF_PK", SecretKeyEnv: "LF_SK", AllowInsecureHTTP: true}}
	// The handler offers the record after the client has the answer, so
	// each request's batch is waited for: flush until it arrives.
	flush := func(before int) map[string]string {
		t.Helper()
		want := before + 1
		waitFor(t, "the request's batch at Langfuse", func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.FlushLogDestinations(ctx)
			return len(lfGot()) >= want
		})
		got := lfGot()
		return langfuseAttributes(t, got[len(got)-1].body)
	}

	resp, _ := post()
	cost := answerCost(resp)
	if resp.StatusCode != 200 || cost != tc.cost {
		t.Fatalf("answer %d cost %q", resp.StatusCode, cost)
	}
	attrs := flush(0)
	if want := `{"total":` + cost + `,"input":0.000009,"output":0.000008}`; !sameJSON(attrs["langfuse.observation.cost_details"], want) {
		t.Fatalf("cost_details = %s, want %s", attrs["langfuse.observation.cost_details"], want)
	}
	if attrs["langfuse.observation.metadata.price_source"] != "price_book" {
		t.Fatalf("price source = %q", attrs["langfuse.observation.metadata.price_source"])
	}
	// The answer reported 9 prompt and 4 completion tokens, no cache.
	if want := `{"input":9,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output":4,"total":13}`; !sameJSON(attrs["langfuse.observation.usage_details"], want) {
		t.Fatalf("usage_details = %s, want %s", attrs["langfuse.observation.usage_details"], want)
	}

	// With valuation off, the tokens still go and the cost and its source are absent.
	c.Features["usage_valuation"] = false
	before := len(lfGot())
	resp, _ = post()
	if answerCost(resp) != "" {
		t.Fatalf("an unpriced answer was sent a cost %q", answerCost(resp))
	}
	attrs = flush(before)
	if _, ok := attrs["langfuse.observation.cost_details"]; ok {
		t.Fatalf("an unpriced request carries cost_details %s", attrs["langfuse.observation.cost_details"])
	}
	if _, ok := attrs["langfuse.observation.metadata.price_source"]; ok || attrs["gen_ai.usage.input_tokens"] != "9" || !strings.Contains(attrs["langfuse.observation.usage_details"], `"output":4`) {
		t.Fatalf("unpriced attributes %v", attrs)
	}
}

// The buckets follow Langfuse's flat usage contract: each token in one key,
// input without the cache reads and writes of the measured split, and a
// total that does not add reasoning a second time. Without the split no
// cache key is guessed; without tokens no usage is sent.
func TestLangfuseUsageBuckets(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	record := func(e store.UsageEvent, l ledgerFields) map[string]string {
		raw, _ := json.Marshal(logRecord(e, l))
		body, err := langfuseSpans([][]byte{raw})
		if err != nil {
			t.Fatal(err)
		}
		return langfuseAttributes(t, body)
	}
	split := record(store.UsageEvent{RequestID: "r1", Status: 200, InputTokens: n(30), OutputTokens: n(20)}, ledgerFields{PromptTokens: n(100), CacheReadTokens: n(60), CacheWriteTokens: n(10), ReasoningTokens: n(5), CostUSD: "0.0123", InputCostUSD: "0.01", OutputCostUSD: "0.0023", PriceSource: "catalog"})
	if want := `{"input":30,"cache_read_input_tokens":60,"cache_creation_input_tokens":10,"output":20,"total":120,"reasoning_tokens":5}`; !sameJSON(split["langfuse.observation.usage_details"], want) {
		t.Fatalf("split usage = %s", split["langfuse.observation.usage_details"])
	}
	if !sameJSON(split["langfuse.observation.cost_details"], `{"total":0.0123,"input":0.01,"output":0.0023}`) || split["langfuse.observation.metadata.price_source"] != "catalog" {
		t.Fatalf("split cost = %v", split)
	}
	// Parts the ledger did not split: the total alone.
	total := record(store.UsageEvent{RequestID: "r2", Status: 200, InputTokens: n(9), OutputTokens: n(4)}, ledgerFields{CostUSD: "0.5"})
	if !sameJSON(total["langfuse.observation.cost_details"], `{"total":0.5}`) || !sameJSON(total["langfuse.observation.usage_details"], `{"input":9,"output":4,"total":13}`) {
		t.Fatalf("total only = %v", total)
	}
	estimate := record(store.UsageEvent{RequestID: "estimate", Status: 502}, ledgerFields{
		CostUSD: "0.000001", CostState: "estimated", CostBasis: []string{"Receipt admission estimate"},
	})
	if !sameJSON(estimate["langfuse.observation.cost_details"], `{"total":0.000001}`) || estimate["langfuse.observation.metadata.cost_state"] != "estimated" ||
		estimate["langfuse.observation.metadata.cost_basis"] != "Receipt admission estimate" {
		t.Fatalf("estimate lost its state or basis: %v", estimate)
	}
	none := record(store.UsageEvent{RequestID: "r3", Status: 499}, ledgerFields{})
	for _, key := range []string{"langfuse.observation.usage_details", "langfuse.observation.cost_details", "langfuse.observation.metadata.price_source"} {
		if _, ok := none[key]; ok {
			t.Fatalf("%s without a measurement: %v", key, none)
		}
	}
}

// sameJSON says two JSON documents hold the same values; numbers compare
// by their decimal text.
func sameJSON(got, want string) bool {
	decode := func(s string) any {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var v any
		if d.Decode(&v) != nil {
			return nil
		}
		return v
	}
	g, w := decode(got), decode(want)
	return g != nil && reflect.DeepEqual(g, w)
}
