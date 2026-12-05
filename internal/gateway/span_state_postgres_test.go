package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// On PostgreSQL. One request carries the same request, trace,
// key, principal, team and organization IDs in its request log row, every
// log line and every stored span. Two organizations share a W3C trace: an
// organization administrator sees only its organization's spans. A request
// older than the span retention answers "spans expired", a sampled-out one
// "sampled out", and neither offers a trace in its journey.
func TestSpanStateAndIdentityHierarchyPostgres(t *testing.T) {
	testSpanStateAndIdentityHierarchy(t, config.SpanEngineDatabase)
}

// The same with spans.engine analytics_store (spans written to and
// read from ClickHouse, the request log and ledger in PostgreSQL).
func TestSpanStateAndIdentityHierarchyPostgresClickHouse(t *testing.T) {
	testSpanStateAndIdentityHierarchy(t, config.SpanEngineAnalyticsStore)
}

func testSpanStateAndIdentityHierarchy(t *testing.T, engine string) {
	var chConf config.AnalyticsStoreConfig
	if engine == config.SpanEngineAnalyticsStore {
		chConf = clickhouseTestConfig(t)
	}
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer answering.Close()
	s, db, admin := ownershipFixture(t, answering.URL)
	csrf := strings.Split(admin, ".")[1]
	var logs lockedBuffer
	s.log = telemetry.WithContextLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	editLiveConfig(s, func(c *config.Config) {
		for _, flag := range []string{"span_store", "request_journey", "organizations", "organization_management", "organization_admins", "granular_rbac"} {
			c.Features[flag] = true
		}
	})
	write := func(cookie, token, method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, cookie, token, body)
	}
	org := func(name string) string {
		got := write(admin, csrf, "POST", "/api/admin/organizations", `{"name":"`+name+`"}`)
		var o store.Organization
		_ = json.Unmarshal(got.Body.Bytes(), &o)
		if got.Code != 201 {
			t.Fatal("organization", got.Code, got.Body.String())
		}
		return o.ID
	}
	team := func(name, orgID string) string {
		got := write(admin, csrf, "POST", "/api/admin/teams", `{"name":"`+name+`","organization_id":"`+orgID+`"}`)
		var tm store.Team
		_ = json.Unmarshal(got.Body.Bytes(), &tm)
		if got.Code != 201 {
			t.Fatal("team", got.Code, got.Body.String())
		}
		return tm.ID
	}
	acme, globex := org("Acme"), org("Globex")
	acmeTeam, globexTeam := team("Acme team", acme), team("Globex team", globex)
	otherToken := "gw_globex_team_token_with_enough_entropy"
	otherHash := sha256.Sum256([]byte(otherToken))
	editLiveConfig(s, func(c *config.Config) {
		c.Keys[0].Team = acmeTeam
		c.Keys = append(c.Keys, config.Key{ID: "globex", Principal: "globex-app", Kind: "service_account", Team: globexTeam, SHA256: hex.EncodeToString(otherHash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
	})
	source := spanSourceDatabase
	if engine == config.SpanEngineAnalyticsStore {
		withClickHouse(t, s, chConf)
		s.base.Spans.Engine = engine
		source = spanSourceAnalyticsStore
	}
	s.spans = newSpanWriter(s, s.newSpanSink(db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	s.spans.start()
	flush := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if s.spans.snapshot().QueueDepth == 0 {
				time.Sleep(150 * time.Millisecond)
				if s.spans.snapshot().QueueDepth == 0 {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("span queue did not drain")
	}
	send := func(token, requestID, traceparent string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Request-Id", requestID)
		if traceparent != "" {
			r.Header.Set("traceparent", traceparent)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(requestID, w.Code, w.Body.String())
		}
	}
	shared := "5bf92f3577b34da6a3ce929d0e0e4736"
	send(testToken, "req-acme", "00-"+shared+"-00f067aa0ba902b7-01")
	send(otherToken, "req-globex", "00-"+shared+"-00f067aa0ba902b7-01")
	flush()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// The same identity in the request log row, the stored spans and the
	// log lines of req-acme.
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var rowTrace, rowKey, rowPrincipal, rowTeam, rowOrg string
	// A usage write slower than its bound is retried in the background,
	// so under a loaded database the row may come a moment later.
	for deadline := time.Now().Add(30 * time.Second); ; {
		err := conn.QueryRow(ctx, `SELECT trace_id,key_id,principal,team,coalesce(organization_id,'') FROM gateway_usage_events WHERE request_id='req-acme'`).Scan(&rowTrace, &rowKey, &rowPrincipal, &rowTeam, &rowOrg)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if rowTrace != shared || rowKey != "test" || rowPrincipal != "app" || rowTeam != acmeTeam || rowOrg != acme {
		t.Fatalf("request log row %s %s %s %s %s", rowTrace, rowKey, rowPrincipal, rowTeam, rowOrg)
	}
	// flush() sees an empty queue, not a written batch: a batch already
	// taken from the queue may still be in its transaction under a loaded
	// database, so read until both requests' spans are stored.
	var all store.TraceRead
	var allSource string
	for deadline := time.Now().Add(30 * time.Second); ; {
		var err error
		all, allSource, err = s.readStoredTrace(ctx, shared, nil)
		stored := map[string]bool{}
		if err == nil {
			for _, sp := range all.Spans {
				stored[sp.RequestID] = true
			}
		}
		if err == nil && stored["req-acme"] && stored["req-globex"] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(allSource, err, stored)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if allSource != source {
		t.Fatal(allSource)
	}
	acmeSpans := 0
	for _, sp := range all.Spans {
		if sp.RequestID != "req-acme" {
			continue
		}
		acmeSpans++
		if sp.TraceID != shared || sp.KeyID != "test" || sp.Principal != "app" || sp.TeamID != acmeTeam || sp.OrganizationID != acme {
			t.Fatalf("span identity %+v", sp)
		}
	}
	if acmeSpans < 3 {
		t.Fatal("req-acme spans", acmeSpans)
	}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.text()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil || m["request_id"] != "req-acme" {
			continue
		}
		lines++
		if m["trace_id"] != shared || m["key_id"] != "test" || m["principal"] != "app" || m["team"] != acmeTeam || m["organization_id"] != acme {
			t.Fatalf("log line identity: %s", line)
		}
	}
	if lines < 2 {
		t.Fatal("req-acme log lines", lines)
	}

	// An organization administrator reads only its organization's spans of
	// the shared trace, and another organization's request is not found.
	got := write(admin, csrf, "POST", "/api/admin/users", `{"name":"Acme admin","role":"org_admin","organization_id":"`+acme+`"}`)
	var created struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &created)
	if got.Code != 201 {
		t.Fatal("org admin", got.Code, got.Body.String())
	}
	login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+created.Secret+`"}`)
	if login.Code != 200 {
		t.Fatal("login", login.Code, login.Body.String())
	}
	orgAdmin := login.Result().Cookies()[0].String()
	get := func(cookie, path string) (int, map[string]any) {
		t.Helper()
		w := adminProviderRequest(s, "GET", path, cookie, "", "")
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	code, trace := get(orgAdmin, "/api/v1/admin/traces/"+shared)
	if code != 200 || trace["source"] != source {
		t.Fatal(code, trace)
	}
	// One span of another organization is not found, one of its own is.
	for _, sp := range all.Spans {
		want := 404
		if sp.RequestID == "req-acme" {
			want = 200
		}
		if code, out := get(orgAdmin, "/api/v1/admin/traces/"+shared+"/spans/"+sp.SpanID); code != want {
			t.Fatal("span read", sp.RequestID, code, out)
		}
	}
	if code, out := get(orgAdmin, "/api/v1/admin/requests/req-acme/trace"); code != 200 || out["source"] != source {
		t.Fatal("own request trace", code, out)
	}
	for _, raw := range trace["spans"].([]any) {
		sp := raw.(map[string]any)
		if sp["request_id"] != "req-acme" || sp["organization_id"] != acme {
			t.Fatal("an organization administrator sees another organization's span", sp)
		}
	}
	if code, out := get(orgAdmin, "/api/v1/admin/requests/req-globex/trace"); code != 404 {
		t.Fatal("another organization's request trace must be 404", code, out)
	}

	// A request older than the retention: its row answers, its spans are
	// expired, the journey says so and offers no trace.
	oldTrace := "6bf92f3577b34da6a3ce929d0e0e4736"
	input, output := int64(3), int64(2)
	if err := db.Record(ctx, store.UsageEvent{At: time.Now().AddDate(0, 0, -30), RequestID: "req-old", TraceID: oldTrace, Principal: "app", KeyID: "test", Team: acmeTeam, Organization: acme, Operation: "chat", Model: "public", Provider: "a", Status: 200, DurationMS: 5, InputTokens: &input, OutputTokens: &output}); err != nil {
		t.Fatal(err)
	}
	if code, out := get(admin, "/api/v1/admin/traces/"+oldTrace); code != 404 || out["error"].(map[string]any)["code"] != "spans_expired" {
		t.Fatal("expired trace", code, out)
	}
	if code, out := get(admin, "/api/v1/admin/requests/req-old/trace"); code != 404 || out["error"].(map[string]any)["code"] != "spans_expired" {
		t.Fatal("expired request trace", code, out)
	}
	assertJourney := func(requestID, state, gap string) {
		t.Helper()
		code, journey := get(admin, "/api/v1/admin/requests/"+requestID+"/journey")
		if code != 200 || journey["span_state"] != state || journey["stored_trace"] != nil {
			t.Fatal(requestID, code, journey["span_state"], journey["stored_trace"])
		}
		found := false
		for _, raw := range journey["gaps"].([]any) {
			g := raw.(map[string]any)
			if g["code"] == "spans_in_trace_backend" {
				t.Fatal("the journey still says spans are only in a tracing backend")
			}
			found = found || g["code"] == gap
		}
		if !found {
			t.Fatal(requestID, "gap", gap, journey["gaps"])
		}
	}
	assertJourney("req-old", spanStateExpired, "spans_expired")

	// Sampled out: the request log row and the journey answer, the trace
	// is "sampled out".
	editLiveConfig(s, func(c *config.Config) {
		zero, none := 0.0, []string{}
		c.Spans.SampleRate, c.Spans.KeepAlways = &zero, &none
	})
	send(testToken, "req-sampled", "")
	flush()
	if code, out := get(admin, "/api/v1/admin/requests/req-sampled/trace"); code != 404 || out["error"].(map[string]any)["code"] != "spans_sampled_out" {
		t.Fatal("sampled-out request trace", code, out)
	}
	assertJourney("req-sampled", spanStateSampledOut, "spans_sampled_out")
	// A stored request still opens.
	if code, journey := get(admin, "/api/v1/admin/requests/req-acme/journey"); code != 200 || journey["span_state"] != spanStateStored || journey["stored_trace"].(map[string]any)["source"] != source {
		t.Fatal("stored journey", code, journey["span_state"], journey["stored_trace"])
	}
}
