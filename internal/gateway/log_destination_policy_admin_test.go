package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/testwait"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func closePolicyLogSinks(t *testing.T, m *logSinks) {
	t.Helper()
	m.mu.Lock()
	var sinks []*logSink
	if set := m.current.Load(); set != nil {
		for _, sink := range set.sinks {
			sinks = append(sinks, sink)
		}
	}
	sinks = append(sinks, m.retired...)
	for _, sink := range sinks {
		sink.abort()
	}
	m.mu.Unlock()
	for _, sink := range sinks {
		<-sink.done
	}
}

func TestLogDestinationPolicyManagementPostgresTrustCASWorkersAndCorrelation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	a, aGot := captureServer(t, 200)
	b, bGot := captureServer(t, 200)
	entered, release := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		testwait.Hold(t, r, release, "release")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"PRIVATE_RESPONSE"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer provider.Close()
	one, cookie := adminFixture(t)
	c := one.base
	t.Setenv("TEST_DESTINATION_POLICY_DATABASE", dsn)
	t.Setenv("TEST_DESTINATION_AUTH", "Bearer PRIVATE_CREDENTIAL")
	c.Storage.DatabaseURLEnv = "TEST_DESTINATION_POLICY_DATABASE"
	c.Features["log_destinations"], c.Features["log_destination_management"], c.Features["feature_management"] = true, true, true
	c.Providers[0].BaseURL = provider.URL
	c.LogDestinations = []config.LogDestination{{ID: "boot-a", Type: "http", Endpoint: a.URL + "/path?private-query=CANARY", AuthHeaderEnv: "TEST_DESTINATION_AUTH", FlushSeconds: 23, MaxBatch: 11, AllowInsecureHTTP: true}, {ID: "boot-b", Type: "http", Endpoint: b.URL + "/next", AuthHeaderEnv: "TEST_DESTINATION_AUTH", AllowInsecureHTTP: true}}
	boot := c.IntegrationPolicySettings()
	one.SetStore(db, 0)
	two := New(c, nil)
	two.SetStore(db, 0)
	t.Cleanup(func() { closePolicyLogSinks(t, one.logs); closePolicyLogSinks(t, two.logs) })
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/log-destination-policy", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", id)
		r.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	row := config.LogDestinationBinding{ID: "export", TemplateID: "boot-b", FlushSeconds: 0, MaxBatch: 1, Prefix: "runtime/", Service: "gw"}
	body := func(v int64) string {
		raw, _ := json.Marshal(map[string]any{"version": v, "destinations": config.LogDestinationPolicy{row}})
		return string(raw)
	}
	initial := adminGet(one, "/api/v1/admin/log-destination-policy", cookie)
	if initial.Code != 200 || initial.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(initial.Body.String(), "TEST_DESTINATION_AUTH") || strings.Contains(initial.Body.String(), "CANARY") || strings.Contains(initial.Body.String(), "PRIVATE_CREDENTIAL") {
		t.Fatal("unsafe policy view")
	}
	version := one.version.Load()
	bad := []string{`{}`, `{"version":0,"destinations":null}`, `{"version":0,"destinations":{}}`, strings.Replace(body(version), `"version":`, `"Version":`, 1), strings.Replace(body(version), `"id":"export"`, `"id":"export","id":"other"`, 1), strings.Replace(body(version), `"template_id":"boot-b"`, `"template_id":"unknown"`, 1), strings.Replace(body(version), `"service":"gw"`, `"service":"gw","auth_header_env":"TEST_DESTINATION_AUTH"`, 1), strings.Replace(body(version), `"service":"gw"`, `"service":"gw","endpoint":"https://attacker.invalid"`, 1), strings.Replace(body(version), `"max_batch":1`, `"max_batch":5001`, 1), strings.Replace(body(version), `"prefix":"runtime/"`, `"prefix":"../secret"`, 1)}
	for _, raw := range bad {
		if got := write(one, "PUT", raw, csrf, "bad-policy"); got.Code != 400 {
			t.Fatalf("bad accepted %d", got.Code)
		}
	}
	if write(one, "PUT", body(version), "bad-csrf", "denied").Code != 403 {
		t.Fatal("CSRF missing")
	}
	snapshot, err := db.ControlSnapshot(ctx)
	if err != nil || snapshot.Version != version || snapshot.LogDestinationPolicy != nil {
		t.Fatal("negative mutated state")
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, s := range []*Server{one, two} {
		wg.Add(1)
		go func(s *Server) { defer wg.Done(); codes <- write(s, "PUT", body(version), csrf, "policy-cas").Code }(s)
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatal(counts)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(ctx); err != nil {
			t.Fatal(err)
		}
		if len(s.config.Load().LogDestinations) != 1 || s.config.Load().LogDestinations[0].Endpoint != c.LogDestinations[1].Endpoint || s.config.Load().LogDestinations[0].AuthHeaderEnv != "TEST_DESTINATION_AUTH" {
			t.Fatal("trust rebinding or replica divergence")
		}
	}
	if !reflect.DeepEqual(boot, one.config.Load().IntegrationPolicySettings()) {
		t.Fatal("boot inspection changed")
	}
	// Begin an actual request while no sinks exist; completion must follow the
	// latest generation instead of its empty admission-time snapshot.
	version = one.version.Load()
	if write(one, "PUT", fmt.Sprintf(`{"version":%d,"destinations":[]}`, version), csrf, "empty").Code != 204 {
		t.Fatal("empty policy")
	}
	requestDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"PRIVATE_PROMPT"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Request-Id", "origin-request")
		r.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
		w := httptest.NewRecorder()
		one.Handler().ServeHTTP(w, r)
		requestDone <- w
	}()
	<-entered
	if write(one, "PUT", body(one.version.Load()), csrf, "policy-newest").Code != 204 {
		t.Fatal("restore new generation")
	}
	close(release)
	result := <-requestDone
	if result.Code != 200 {
		t.Fatal(result.Code)
	}
	one.FlushLogDestinations(ctx)
	got := bGot()
	if len(got) != 1 || got[0].auth != "Bearer PRIVATE_CREDENTIAL" || got[0].header.Get("X-Request-Id") != "origin-request.logs.export" || !strings.Contains(string(got[0].body), "origin-request") || strings.Contains(string(got[0].body), "PRIVATE_PROMPT") || strings.Contains(string(got[0].body), "PRIVATE_RESPONSE") || len(aGot()) != 0 {
		t.Fatal("latest generation/correlation/privacy")
	}
	trace, parent, _, ok := telemetry.ParseTraceparent(got[0].header.Get("traceparent"))
	_, root, _, rootOK := telemetry.ParseTraceparent(result.Header().Get("traceparent"))
	var event map[string]any
	_ = json.Unmarshal(got[0].body, &event)
	if !ok || !rootOK || trace != "1234567890abcdef1234567890abcdef" || event["span_id"] != root || parent == root {
		t.Fatal("actual origin span not propagated into metadata/child")
	}
	// Synthetic test is another correlated action, not an unrelated random ID.
	r := httptest.NewRequest("POST", "/api/v1/admin/log-destinations/export/test", strings.NewReader(`{}`))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("X-CSRF-Token", csrf)
	r.Header.Set("X-Request-Id", "action-request")
	tw := httptest.NewRecorder()
	one.Handler().ServeHTTP(tw, r)
	if tw.Code != 200 {
		t.Fatal(tw.Code)
	}
	got = bGot()
	if len(got) != 2 || got[1].header.Get("X-Request-Id") != "action-request.logtest.logs.export" {
		t.Fatal("test action lost correlation")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	before := one.config.Load()
	version = one.version.Load()
	if _, err = conn.Exec(ctx, `UPDATE gateway_log_destination_policy_override SET body='[{"private-stored-canary":true}]'::jsonb`); err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err == nil || one.config.Load() != before || one.version.Load() != version || strings.Contains(err.Error(), "private-stored-canary") {
		t.Fatal("corrupt override published")
	}
	raw, _ := json.Marshal(config.LogDestinationPolicy{row})
	if _, err = conn.Exec(ctx, `UPDATE gateway_log_destination_policy_override SET body=$1`, raw); err != nil {
		t.Fatal(err)
	}
	off := false
	version, err = db.SetFeatureOverride(ctx, "log_destination_management", &off, version, "management-off")
	if err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err != nil || len(one.config.Load().LogDestinations) != 2 || adminGet(one, "/api/v1/admin/log-destination-policy", cookie).Code != 404 {
		t.Fatal("baseline/dormant")
	}
	on := true
	if _, err = db.SetFeatureOverride(ctx, "log_destination_management", &on, version, "management-on"); err != nil {
		t.Fatal(err)
	}
	if err = one.RefreshControl(ctx); err != nil || len(one.config.Load().LogDestinations) != 1 {
		t.Fatal("reenable")
	}
	if write(one, "DELETE", fmt.Sprintf(`{"version":%d,"destinations":null}`, one.version.Load()), csrf, "bad-delete").Code != 400 {
		t.Fatal("delete accepts extra")
	}
	if write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf, "revert").Code != 204 {
		t.Fatal("revert")
	}
	if len(one.config.Load().LogDestinations) != 2 {
		t.Fatal("revert baseline")
	}
	v := one.version.Load()
	if write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, v), csrf, "missing").Code != 404 || one.version.Load() != v {
		t.Fatal("missing revert mutated")
	}
	var actor, id string
	if err = conn.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='log_destination_policy.set' ORDER BY version LIMIT 1`).Scan(&actor, &id); err != nil || actor == "" || id != "policy-cas" {
		t.Fatal("audit metadata")
	}
}

func TestLogDestinationPolicyAllTransportsPropagateActualParentAndRedactAzureQuery(t *testing.T) {
	standInLogClouds(t)
	sink, captured := captureServer(t, 200)
	otel, otlpCaptured := captureServer(t, 200)
	tracer, err := telemetry.NewTracer(otel.URL, telemetry.ProtocolJSON)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer tracer.Shutdown(ctx)
	t.Setenv("TEST_LF_PK", "public")
	t.Setenv("TEST_LF_SK", "secret")
	t.Setenv("TEST_DD_KEY", "datadog-key")
	c := &config.Config{Features: map[string]bool{"log_destinations": true}, LogDestinations: []config.LogDestination{
		{ID: "s3", Type: "s3", Endpoint: sink.URL, Bucket: "logs", Region: "us-east-1", MaxBatch: 1, AllowInsecureHTTP: true},
		{ID: "gcs", Type: "gcs", Endpoint: sink.URL, Bucket: "logs", MaxBatch: 1, AllowInsecureHTTP: true},
		{ID: "azure", Type: "azure_blob", AccountURL: sink.URL + "?private-query=PRIVATE_CANARY", Container: "logs", MaxBatch: 1, AllowInsecureHTTP: true},
		{ID: "langfuse", Type: "langfuse", Endpoint: sink.URL, PublicKeyEnv: "TEST_LF_PK", SecretKeyEnv: "TEST_LF_SK", MaxBatch: 1, AllowInsecureHTTP: true},
		{ID: "datadog", Type: "datadog", Endpoint: sink.URL, APIKeyEnv: "TEST_DD_KEY", MaxBatch: 1, AllowInsecureHTTP: true},
		{ID: "http", Type: "http", Endpoint: sink.URL, MaxBatch: 1, AllowInsecureHTTP: true},
	}}
	m := &logSinks{}
	m.tracer.Store(tracer)
	defer closePolicyLogSinks(t, m)
	parent := telemetry.SpanContext{TraceID: "1234567890abcdef1234567890abcdef", SpanID: "1122334455667788", Flags: "01", RequestID: "all-transports"}
	m.offer(c, store.UsageEvent{RequestID: parent.RequestID, TraceID: parent.TraceID, Model: "model", Operation: "chat", At: time.Unix(1700000000, 0)}, nil, parent)
	m.flush(ctx)
	got := captured()
	if len(got) != 6 {
		t.Fatalf("want six transport deliveries got%d", len(got))
	}
	for _, request := range got {
		trace, child, _, ok := telemetry.ParseTraceparent(request.header.Get("traceparent"))
		if !ok || trace != parent.TraceID || child == parent.SpanID || !strings.HasPrefix(request.header.Get("X-Request-Id"), "all-transports.logs.") {
			t.Fatal("outbound trace context lost")
		}
		if strings.Contains(request.path, "otel") {
			var body struct {
				ResourceSpans []struct {
					ScopeSpans []struct {
						Spans []struct {
							TraceID string `json:"traceId"`
							Parent  string `json:"parentSpanId"`
						} `json:"spans"`
					} `json:"scopeSpans"`
				} `json:"resourceSpans"`
			}
			if json.Unmarshal(request.body, &body) != nil || body.ResourceSpans[0].ScopeSpans[0].Spans[0].TraceID != parent.TraceID || body.ResourceSpans[0].ScopeSpans[0].Spans[0].Parent != parent.SpanID {
				t.Fatal("Langfuse origin trace invented")
			}
		}
	}
	for _, status := range m.status(c) {
		raw, _ := json.Marshal(status)
		if strings.Contains(string(raw), "PRIVATE_CANARY") || strings.Contains(string(raw), "private-query") {
			t.Fatal("Azure legacy query leaked in target/object")
		}
	}
	if err = tracer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var exported struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID string `json:"traceId"`
					Parent  string `json:"parentSpanId"`
					Name    string `json:"name"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	records := otlpCaptured()
	if len(records) != 1 || json.Unmarshal(records[0].body, &exported) != nil || len(exported.ResourceSpans[0].ScopeSpans[0].Spans) != 6 {
		t.Fatal("actual export lost child spans")
	}
	for _, span := range exported.ResourceSpans[0].ScopeSpans[0].Spans {
		if span.TraceID != parent.TraceID || span.Parent != parent.SpanID || !strings.HasPrefix(span.Name, "log_destination.") {
			t.Fatal("exported span ancestry")
		}
	}
}

func TestLogDestinationPolicyBoundsRetiredWorkersAndCancelsObsoleteDelivery(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		testwait.Gone(t, r)
		close(cancelled)
	}))
	defer blocked.Close()
	success, _ := captureServer(t, 200)
	a := &config.Config{Features: map[string]bool{"log_destinations": true, "log_destination_management": true}, LogDestinations: []config.LogDestination{{ID: "one", Type: "http", Endpoint: blocked.URL, MaxBatch: 1}}}
	b := &config.Config{Features: map[string]bool{"log_destinations": true, "log_destination_management": true}, LogDestinations: []config.LogDestination{{ID: "two", Type: "http", Endpoint: success.URL, MaxBatch: 1}}}
	c := &config.Config{Features: map[string]bool{"log_destinations": true, "log_destination_management": true}, LogDestinations: []config.LogDestination{{ID: "three", Type: "http", Endpoint: success.URL, MaxBatch: 1}}}
	m := &logSinks{}
	defer closePolicyLogSinks(t, m)
	first := m.sinksFor(a).sinks["one"]
	m.offer(a, store.UsageEvent{RequestID: "blocked"}, nil)
	<-started
	m.sinksFor(b)
	if len(m.retired) != 1 {
		t.Fatal("first retirement missing")
	}
	m.sinksFor(c)
	<-cancelled
	select {
	case <-first.done:
	default:
		t.Fatal("older worker not reaped")
	}
	if len(m.retired) > 1 || first.dropped.Load() != 1 {
		t.Fatal("unbounded generations or uncounted cancellation drop")
	}
}

func TestLogDestinationPolicyOffersNeverWaitForReplacementMutex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := &config.Config{Features: map[string]bool{"log_destinations": false}}
		after := &config.Config{Features: map[string]bool{"log_destinations": true, "log_destination_management": true}, LogDestinations: []config.LogDestination{{ID: "next", Type: "http", Endpoint: "https://unused.invalid"}}}
		m := &logSinks{live: func() *config.Config { return after }}
		m.current.Store(&logSinkSet{key: logKey(before), sinks: map[string]*logSink{}})
		m.mu.Lock()
		defer m.mu.Unlock()
		done := make(chan struct{})
		go func() { m.offer(before, store.UsageEvent{RequestID: "handoff"}, nil); close(done) }()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("request waited for control replacement")
		}
		if m.droppedDuringReconfiguration.Load() != 1 {
			t.Fatal("handoff drop not counted")
		}
	})
}

func TestLogDestinationPolicyBatchChoosesFirstAvailableParentWithoutInventingLegacyAncestry(t *testing.T) {
	legacy, _ := json.Marshal(store.UsageEvent{RequestID: "legacy", TraceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	parent := telemetry.SpanContext{TraceID: "1234567890abcdef1234567890abcdef", SpanID: "1122334455667788", Flags: "01", RequestID: "current"}
	current, _ := json.Marshal(logRecord(store.UsageEvent{RequestID: parent.RequestID}, ledgerFields{}, parent))
	batch := logBatchSpan([][]byte{legacy, current}, "http")
	if batch.TraceID != parent.TraceID || batch.ParentID != parent.SpanID || batch.RequestID != "current.logs.http" {
		t.Fatal("valid later parent lost")
	}
	standalone := logBatchSpan([][]byte{legacy}, "http")
	if standalone.ParentID != "" || standalone.TraceID == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || standalone.RequestID != "legacy.logs.http" {
		t.Fatal("invented legacy ancestry")
	}
}

func TestLogDestinationPolicyEnablingManagementReapsLegacyRetiredWithoutFingerprintChange(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"log_destinations": true}, LogDestinations: []config.LogDestination{{ID: "sink", Type: "http", Endpoint: "https://unused.invalid"}}}
	m := &logSinks{}
	defer closePolicyLogSinks(t, m)
	old := m.sinksFor(c).sinks["sink"]
	for i := 0; i < 12; i++ {
		retired := newLogSink(c.LogDestinations[0])
		retired.retire()
		m.retired = append(m.retired, retired)
	}
	next := *c
	next.Features = map[string]bool{"log_destinations": true, "log_destination_management": true}
	current := m.sinksFor(&next)
	if current.sinks["sink"] != old || len(m.retired) != 0 {
		t.Fatal("unchanged fingerprint bypassed management ownership bound")
	}
}

func TestLogDestinationPolicyTargetEscapingAndSecretProjection(t *testing.T) {
	raw := "https://user:password@logs.example/events%3Fpartition%23piece?token=PRIVATE_CANARY#PRIVATE_FRAGMENT"
	want := "https://logs.example/events%3Fpartition%23piece"
	if got := logURLTarget(raw); got != want {
		t.Fatalf("escaped path changed: %q", got)
	}
	if got := logURLTarget("https://logs.example/events?"); got != "https://logs.example/events" {
		t.Fatal("empty query marker retained")
	}
	for _, kind := range []string{"http", "langfuse", "azure_blob"} {
		d := config.LogDestination{ID: "export", Type: kind, Endpoint: raw, AccountURL: raw, Container: "logs", Prefix: "prefix"}
		got := logTarget(d)
		expected := want
		if kind == "azure_blob" {
			expected += "/logs/prefix"
		}
		if got != expected {
			t.Fatalf("%s target escaping changed", kind)
		}
		u, err := url.Parse(got)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			t.Fatal("target projection leaked credentials or changed delimiters")
		}
	}
	if logURLTarget("https://logs.example/%") != "" {
		t.Fatal("malformed path projected")
	}
}

func TestLogDestinationPolicyAzureEscapedPathProjectionUsesUnchangedWireTarget(t *testing.T) {
	standInLogClouds(t)
	sink, captured := captureServer(t, 201)
	d := config.LogDestination{ID: "azure", Type: "azure_blob", AccountURL: sink.URL + "/account%3Fpartition%23piece?token=PRIVATE_CANARY", Container: "logs", Prefix: "prefix", MaxBatch: 1, AllowInsecureHTTP: true}
	c := &config.Config{Features: map[string]bool{"log_destinations": true}, LogDestinations: []config.LogDestination{d}}
	if err := c.ValidateLogDestinations(); err != nil {
		t.Fatal(err)
	}
	m := &logSinks{}
	defer closePolicyLogSinks(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.offer(c, store.UsageEvent{RequestID: "escaped-azure"}, nil)
	m.flush(ctx)
	got := captured()
	if len(got) != 1 || got[0].path != "/account%3Fpartition%23piece" || !strings.HasPrefix(got[0].query, "token=PRIVATE_CANARY/") {
		t.Fatal("operator wire target changed")
	}
	status := m.status(c)
	if len(status) != 1 {
		t.Fatal("missing status")
	}
	for _, label := range []string{logTarget(d), status[0].Target, status[0].LastObject} {
		u, err := url.Parse(label)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || u.User != nil || !strings.Contains(u.EscapedPath(), "account%3Fpartition%23piece") || strings.Contains(label, "PRIVATE_CANARY") {
			t.Fatal("escaped Azure label is unsafe or changed path semantics")
		}
	}
}
