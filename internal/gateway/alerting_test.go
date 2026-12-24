package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type alertReceiver struct {
	mu       sync.Mutex
	statuses []int
	requests []*http.Request
	bodies   [][]byte
}

func (a *alertReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests, a.bodies = append(a.requests, r.Clone(context.Background())), append(a.bodies, body)
	status := 200
	if len(a.statuses) > 0 {
		status, a.statuses = a.statuses[0], a.statuses[1:]
	}
	w.WriteHeader(status)
}

func (a *alertReceiver) count() int { a.mu.Lock(); defer a.mu.Unlock(); return len(a.requests) }

func TestAlertChannelOutboxPostgres(t *testing.T) {
	receiver := &alertReceiver{}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_ALERT_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_YAML_ALERT_URL", hook.URL+"/yaml")
	yaml := config.AlertChannel{ID: "ops", Name: "Ops", Kind: "slack", URLEnv: "TEST_YAML_ALERT_URL", Events: []string{"quota_budget_threshold"}, Disabled: true}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Storage.ProviderEncryptionKeyEnv = "TEST_ALERT_KEY"
		c.Alerting = config.AlertingConfig{AllowLoopbackHTTP: true, Channels: []config.AlertChannel{yaml}}
	}
	if got := adminGet(s, "/api/v1/admin/alert-channels", admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features["alert_channels"], c.Features["alert_channel_management"] = true, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	version := s.version.Load()
	put := func(id, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, "PUT", "/api/v1/admin/alert-channels/"+id, admin, csrf, body)
	}
	channel := func(id, kind string) string {
		return `{"id":"` + id + `","name":"Hook ` + id + `","kind":"` + kind + `","events":["quota_budget_threshold"],"disabled":false}`
	}
	secretPath := "/hooks/TEAM/very-secret-path?sig=private-signature"
	for name, tc := range map[string]struct {
		id, body string
		want     int
	}{
		"yaml owned":    {"ops", `{"version":` + jsonInt(version) + `,"channel":` + channel("ops", "slack") + `,"url":"` + hook.URL + `"}`, 409},
		"no url":        {"new", `{"version":` + jsonInt(version) + `,"channel":` + channel("new", "slack") + `}`, 422},
		"plain http":    {"new", `{"version":` + jsonInt(version) + `,"channel":` + channel("new", "slack") + `,"url":"http://hooks.example.com/x"}`, 422},
		"slack secret":  {"new", `{"version":` + jsonInt(version) + `,"channel":` + channel("new", "slack") + `,"url":"` + hook.URL + `","signing_secret":"0123456789abcdef0123"}`, 422},
		"unknown event": {"new", `{"version":` + jsonInt(version) + `,"channel":{"id":"new","name":"N","kind":"slack","events":["everything"],"disabled":false},"url":"` + hook.URL + `"}`, 422},
		"case alias":    {"new", `{"Version":` + jsonInt(version) + `,"channel":` + channel("new", "slack") + `,"url":"` + hook.URL + `"}`, 400},
		"id mismatch":   {"new", `{"version":` + jsonInt(version) + `,"channel":` + channel("other", "slack") + `,"url":"` + hook.URL + `"}`, 400},
	} {
		if got := put(tc.id, tc.body); got.Code != tc.want {
			t.Fatal(name, got.Code, got.Body.String())
		}
	}
	signing := "whsec_0123456789abcdef"
	created := put("audit-hook", `{"version":`+jsonInt(version)+`,"channel":`+channel("audit-hook", "webhook")+`,"url":"`+hook.URL+secretPath+`","signing_secret":"`+signing+`"}`)
	if created.Code != 200 || strings.Contains(created.Body.String(), "very-secret-path") || strings.Contains(created.Body.String(), signing) || !strings.Contains(created.Body.String(), `"signing_secret_configured":true`) {
		t.Fatal(created.Code, created.Body.String())
	}
	list := adminGet(s, "/api/v1/admin/alert-channels", admin)
	if list.Code != 200 || strings.Contains(list.Body.String(), "very-secret-path") || strings.Contains(list.Body.String(), "private-signature") || !strings.Contains(list.Body.String(), `"url_origin":"`+hook.URL+`"`) {
		t.Fatal(list.Code, list.Body.String())
	}
	// Explicit test send uses the same path, signature and payload rules.
	test := adminProviderRequest(s, "POST", "/api/v1/admin/alert-channels/audit-hook/test", admin, csrf, "")
	if test.Code != 200 || !strings.Contains(test.Body.String(), `"delivered":true`) || receiver.count() != 1 {
		t.Fatal(test.Code, test.Body.String())
	}
	first := receiver.requests[0]
	if first.URL.RequestURI() != secretPath || first.Header.Get("X-Gateway-Event") != "test" {
		t.Fatal("test request", first.URL.RequestURI(), first.Header)
	}
	verify := func(r *http.Request, body []byte) {
		t.Helper()
		parts := strings.Split(r.Header.Get("X-Gateway-Signature"), ",")
		if len(parts) != 2 {
			t.Fatal("signature header", r.Header.Get("X-Gateway-Signature"))
		}
		mac := hmac.New(sha256.New, []byte(signing))
		mac.Write([]byte(strings.TrimPrefix(parts[0], "t=") + "."))
		mac.Write(body)
		if strings.TrimPrefix(parts[1], "v1=") != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("signature mismatch")
		}
	}
	verify(first, receiver.bodies[0])
	// First dispatch pins the channel cursor: older alerts are not replayed.
	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	insertAlert := func(threshold int) string {
		t.Helper()
		var id string
		if err := conn.QueryRow(ctx, `INSERT INTO gateway_quota_alerts(policy_id,subject,subject_id,dimension,window_start,threshold,committed_units,budget_units,basis,request_id,trace_id) VALUES('team-budget','team','platform','budget_day',date_trunc('day',now()),$1,800000000000,1000000000000,'settlement','req-alert','trace-alert') RETURNING id`, threshold).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	before := insertAlert(50)
	time.Sleep(5 * time.Millisecond)
	s.runAlertDispatch(ctx)
	if receiver.count() != 1 {
		t.Fatal("backlog before the cursor was delivered", receiver.count())
	}
	_ = before
	receiver.mu.Lock()
	receiver.statuses = []int{503, 200}
	receiver.mu.Unlock()
	alert := insertAlert(80)
	s.runAlertDispatch(ctx)
	deliveries := adminGet(s, "/api/v1/admin/alert-deliveries?channel_id=audit-hook", admin)
	if !strings.Contains(deliveries.Body.String(), `"status":"pending"`) || !strings.Contains(deliveries.Body.String(), `"last_error_class":"upstream_retryable"`) || !strings.Contains(deliveries.Body.String(), `"attempts":1`) {
		t.Fatal("retryable failure", deliveries.Body.String())
	}
	// Not due yet: a second pass sends nothing.
	s.runAlertDispatch(ctx)
	if receiver.count() != 2 {
		t.Fatal("retried before backoff", receiver.count())
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_alert_deliveries SET next_attempt_at=now() WHERE alert_id=$1`, alert); err != nil {
		t.Fatal(err)
	}
	s.runAlertDispatch(ctx)
	if receiver.count() != 3 || receiver.requests[1].Header.Get("Idempotency-Key") != receiver.requests[2].Header.Get("Idempotency-Key") || receiver.requests[2].Header.Get("Idempotency-Key") != "audit-hook:"+alert {
		t.Fatal("retry must keep the idempotency key", receiver.count())
	}
	verify(receiver.requests[2], receiver.bodies[2])
	var payload struct {
		Event string `json:"event"`
		Alert struct {
			ID        string `json:"id"`
			Threshold int    `json:"threshold"`
		} `json:"alert"`
		Message string `json:"message"`
	}
	if json.Unmarshal(receiver.bodies[2], &payload) != nil || payload.Event != "quota_budget_threshold" || payload.Alert.ID != alert || payload.Alert.Threshold != 80 || !strings.Contains(payload.Message, "80%") {
		t.Fatal("payload", string(receiver.bodies[2]))
	}
	deliveries = adminGet(s, "/api/v1/admin/alert-deliveries?status=delivered", admin)
	if !strings.Contains(deliveries.Body.String(), alert) {
		t.Fatal("delivered", deliveries.Body.String())
	}
	// A permanent rejection fails at once; an explicit retry re-queues it.
	receiver.mu.Lock()
	receiver.statuses = []int{400}
	receiver.mu.Unlock()
	rejected := insertAlert(90)
	s.runAlertDispatch(ctx)
	failed := adminGet(s, "/api/v1/admin/alert-deliveries?status=failed", admin)
	if !strings.Contains(failed.Body.String(), rejected) || !strings.Contains(failed.Body.String(), `"last_http_status":400`) {
		t.Fatal("permanent", failed.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/alert-deliveries/audit-hook/"+alert+"/retry", admin, csrf, ""); got.Code != 409 {
		t.Fatal("retry of delivered", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/alert-deliveries/audit-hook/"+rejected+"/retry", admin, csrf, ""); got.Code != 200 {
		t.Fatal("retry", got.Code, got.Body.String())
	}
	s.runAlertDispatch(ctx)
	if receiver.count() != 5 {
		t.Fatal("re-queued delivery not sent", receiver.count())
	}
	// Private destinations are refused by the egress guard without contact.
	version = s.version.Load()
	private := put("private", `{"version":`+jsonInt(version)+`,"channel":`+channel("private", "teams")+`,"url":"https://10.0.0.1/hook"}`)
	if private.Code != 200 {
		t.Fatal(private.Code, private.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/alert-channels/private/test", admin, csrf, ""); !strings.Contains(got.Body.String(), `"error_class":"destination_rejected"`) {
		t.Fatal("private destination", got.Body.String())
	}
	// Update without retyping the URL keeps it; disabling stops delivery.
	version = s.version.Load()
	if got := put("audit-hook", `{"version":`+jsonInt(version)+`,"channel":{"id":"audit-hook","name":"Renamed","kind":"webhook","events":["quota_budget_threshold"],"disabled":true}}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"url_configured":true`) || !strings.Contains(got.Body.String(), `"signing_secret_configured":true`) {
		t.Fatal(got.Code, got.Body.String())
	}
	insertAlert(95)
	s.runAlertDispatch(ctx)
	if receiver.count() != 5 {
		t.Fatal("disabled channel delivered", receiver.count())
	}
	version = s.version.Load()
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/alert-channels/audit-hook", admin, csrf, `{"version":`+jsonInt(version)+`}`); got.Code != 200 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/alert-channels/ops", admin, csrf, `{"version":`+jsonInt(s.version.Load())+`}`); got.Code != 404 {
		t.Fatal("YAML channel delete", got.Code)
	}
	for role, want := range map[string][2]bool{"admin": {true, true}, "viewer": {true, false}, "operator": {false, false}, "team_admin": {false, false}} {
		p := consolePermissions(role)
		if p["alerts:read"] != want[0] || p["alerts:manage"] != want[1] {
			t.Fatal(role)
		}
	}
}

func TestEventWebhooksPostgres(t *testing.T) {
	const endpointPath = "/api/v1/admin/event-webhooks"
	const deliveriesPath = "/api/v1/admin/event-webhook-deliveries"
	receiver := &alertReceiver{statuses: []int{503, 204, 422, 204}}
	hook := httptest.NewServer(receiver)
	defer hook.Close()
	s, _, admin := ownershipFixture(t, "http://localhost:12345/v1")
	csrf := strings.Split(admin, ".")[1]
	t.Setenv("TEST_EVENT_WEBHOOK_KEY", strings.Repeat("37", 32))
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_EVENT_WEBHOOK_KEY"
		c.Alerting.AllowLoopbackHTTP = true
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	createBody := func(target string) string {
		raw, err := json.Marshal(map[string]any{"version": 0, "url": target, "events": []string{"key.created"}})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	mustStatus := func(response *httptest.ResponseRecorder, status int) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("status = %d, want %d: %s", response.Code, status, response.Body.String())
		}
	}
	mustStatus(request("GET", endpointPath, ""), 404)
	mustStatus(request("PUT", endpointPath+"/hook", createBody(hook.URL)), 404)
	for _, c := range []*config.Config{s.base, s.config.Load()} {
		c.Features[config.EventWebhooksFlag] = true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	mustStatus(request("PUT", endpointPath+"/blocked", createBody("http://example.com/hooks")), 422)
	created := request("PUT", endpointPath+"/hook", createBody(hook.URL+"/private-path"))
	mustStatus(created, 201)
	var output struct {
		Endpoint      struct{ Version int64 }
		SigningSecret string `json:"signing_secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &output); err != nil || len(output.SigningSecret) != 64 || output.Endpoint.Version != 1 {
		t.Fatal("missing one-time secret or initial version")
	}
	if !strings.Contains(created.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("one-time secret response may be cached")
	}
	listed := request("GET", endpointPath+"/hook", "")
	mustStatus(listed, 200)
	if strings.Contains(listed.Body.String(), output.SigningSecret) || strings.Contains(listed.Body.String(), "private-path") {
		t.Fatal("lookup returned endpoint credentials")
	}
	mustStatus(request("PUT", endpointPath+"/hook", createBody(hook.URL)), 409)
	stale := request("PUT", endpointPath+"/hook", `{"version":2,"events":["key.created"],"enabled":false}`)
	mustStatus(stale, 409)

	conn, err := pgx.Connect(ctx, os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var ciphertext []byte
	err = conn.QueryRow(ctx, `SELECT secret_ciphertext FROM gateway_event_webhook_endpoints WHERE id='hook'`).Scan(&ciphertext)
	if err != nil || len(ciphertext) == 0 || strings.Contains(string(ciphertext), output.SigningSecret) {
		t.Fatal("secret not stored as ciphertext", err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_identity_audit(occurred_at,action,target_id,actor,request_id)
VALUES(clock_timestamp(),'key.create','event-key','actor','webhook-source-request')`); err != nil {
		t.Fatal(err)
	}
	readDeliveries := func(path string) []eventWebhookDeliveryView {
		t.Helper()
		result := request("GET", deliveriesPath+path, "")
		mustStatus(result, 200)
		var body struct{ Items []eventWebhookDeliveryView }
		if err := json.Unmarshal(result.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Items
	}
	// One source row becomes one delivery. A retryable failure is persisted.
	s.runEventWebhookDispatch(ctx)
	rows := readDeliveries("?endpoint=hook&event=key.created&status=pending")
	if len(rows) != 1 || rows[0].Attempts != 1 || rows[0].LastHTTPStatus == nil || *rows[0].LastHTTPStatus != 503 {
		t.Fatalf("unexpected retryable delivery: %+v", rows)
	}
	eventID := rows[0].EventID
	var backoff bool
	if err := conn.QueryRow(ctx, `SELECT next_attempt_at=updated_at+interval '30 seconds' OR
 next_attempt_at BETWEEN updated_at+interval '29 seconds' AND updated_at+interval '31 seconds'
FROM gateway_alert_deliveries WHERE channel_id='event-webhook:hook' AND alert_id=$1`, eventID).Scan(&backoff); err != nil || !backoff {
		t.Fatal("first retry should be scheduled after 30 seconds", err)
	}
	s.runEventWebhookDispatch(ctx)
	if receiver.count() != 1 {
		t.Fatal("duplicated or retried before due")
	}
	// A flag change pauses delivery while preserving input and queued state.
	s.config.Load().Features[config.EventWebhooksFlag] = false
	mustStatus(request("GET", deliveriesPath, ""), 404)
	if _, err := conn.Exec(ctx, `UPDATE gateway_alert_deliveries SET next_attempt_at=clock_timestamp() WHERE channel_id='event-webhook:hook' AND alert_id=$1`, eventID); err != nil {
		t.Fatal(err)
	}
	s.runEventWebhookDispatch(ctx)
	if receiver.count() != 1 {
		t.Fatal("flag off transmitted a queued delivery")
	}
	s.config.Load().Features[config.EventWebhooksFlag] = true
	s.runEventWebhookDispatch(ctx)
	rows = readDeliveries("?endpoint=hook&event=key.created&status=delivered")
	if len(rows) != 1 || rows[0].EventID != eventID || rows[0].Attempts != 2 || receiver.count() != 2 {
		t.Fatalf("unexpected recorded redelivery: %+v", rows)
	}
	verify := func(i int, event, secret string) {
		t.Helper()
		receiver.mu.Lock()
		defer receiver.mu.Unlock()
		req, body := receiver.requests[i], receiver.bodies[i]
		signature := strings.Split(req.Header.Get("X-Gateway-Signature"), ",")
		if len(signature) != 2 || !strings.HasPrefix(signature[0], "t=") {
			t.Fatal("invalid signature header structure")
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(strings.TrimPrefix(signature[0], "t=") + "."))
		mac.Write(body)
		if signature[1] != "v1="+hex.EncodeToString(mac.Sum(nil)) || req.Header.Get("X-Gateway-Event") != event {
			t.Fatal("signature or event header did not match the wire body")
		}
		var payload eventWebhookMessage
		if err := json.Unmarshal(body, &payload); err != nil || payload.Type != event || payload.ID == "" || payload.CreatedAt.IsZero() || payload.Data == nil {
			t.Fatal("invalid event envelope")
		}
		if event == "key.created" && (payload.Data["key_id"] != "event-key" || req.Header.Get("X-Request-Id") != "webhook-source-request") {
			t.Fatal("key identity or correlation was lost")
		}
	}
	verify(0, "key.created", output.SigningSecret)
	verify(1, "key.created", output.SigningSecret)
	receiver.mu.Lock()
	stable := receiver.requests[0].Header.Get("Idempotency-Key") == receiver.requests[1].Header.Get("Idempotency-Key") &&
		string(receiver.bodies[0]) == string(receiver.bodies[1])
	receiver.mu.Unlock()
	if !stable {
		t.Fatal("redelivery changed its identity or immutable body")
	}
	rotated := request("POST", endpointPath+"/hook/rotate", `{"version":1}`)
	mustStatus(rotated, 200)
	var rotation struct {
		SigningSecret string `json:"signing_secret"`
	}
	if err := json.Unmarshal(rotated.Body.Bytes(), &rotation); err != nil || len(rotation.SigningSecret) != 64 || rotation.SigningSecret == output.SigningSecret {
		t.Fatal("rotation did not issue a fresh signing secret")
	}
	mustStatus(request("POST", endpointPath+"/hook/rotate", `{"version":1}`), 409)
	mustStatus(request("POST", endpointPath+"/hook/test", ""), 202)
	s.runEventWebhookDispatch(ctx)
	verify(2, "webhook.test", rotation.SigningSecret)
	rows = readDeliveries("?endpoint=hook&event=webhook.test&status=failed")
	if len(rows) != 1 || rows[0].Attempts != 1 || rows[0].LastHTTPStatus == nil || *rows[0].LastHTTPStatus != 422 {
		t.Fatalf("permanent failure not recorded: %+v", rows)
	}
	retryPath := endpointPath + "/hook/deliveries/" + rows[0].EventID + "/retry"
	mustStatus(request("POST", retryPath, ""), 202)
	mustStatus(request("POST", retryPath, ""), 409)
	s.runEventWebhookDispatch(ctx)
	verify(3, "webhook.test", rotation.SigningSecret)
	if rows = readDeliveries("?endpoint=hook&event=webhook.test&status=delivered"); len(rows) != 1 {
		t.Fatalf("manual retry did not complete: %+v", rows)
	}
	mustStatus(request("PUT", endpointPath+"/ssrf", createBody("https://169.254.169.254/check")), 201)
	mustStatus(request("POST", endpointPath+"/ssrf/test", ""), 202)
	s.runEventWebhookDispatch(ctx)
	rows = readDeliveries("?endpoint=ssrf&status=failed")
	if len(rows) != 1 || rows[0].LastErrorClass != "destination_rejected" || rows[0].LastHTTPStatus != nil {
		t.Fatalf("link-local egress must be rejected before HTTP: %+v", rows)
	}
	mustStatus(request("DELETE", endpointPath+"/hook", `{"version":2}`), 204)
	mustStatus(request("GET", endpointPath+"/hook", ""), 404)
	if rows = readDeliveries("?endpoint=hook"); len(rows) != 2 {
		t.Fatalf("deletion discarded delivery history: %+v", rows)
	}
	t.Setenv("TEST_YAML_EVENT_WEBHOOK_SECRET", strings.Repeat("42", 24))
	startDisabled := false
	s.base.EventWebhooks.Endpoints = []config.EventWebhookDeclaration{{
		ID: "bootstrap", URL: hook.URL, Events: []string{"key.created"},
		Enabled: &startDisabled, SigningSecretEnv: "TEST_YAML_EVENT_WEBHOOK_SECRET",
	}}
	s.runEventWebhookDispatch(ctx)
	s.runEventWebhookDispatch(ctx)
	seeded := request("GET", endpointPath+"/bootstrap", "")
	mustStatus(seeded, 200)
	if body := seeded.Body.String(); !strings.Contains(body, `"source":"yaml"`) || !strings.Contains(body, `"enabled":false`) || !strings.Contains(body, `"version":1`) {
		t.Fatal("YAML bootstrap was not idempotent")
	}
	declared := &s.base.EventWebhooks.Endpoints[0]
	declared.Version = 1
	declared.Events = []string{"key.revoked"}
	s.runEventWebhookDispatch(ctx)
	s.runEventWebhookDispatch(ctx)
	configured := request("GET", endpointPath+"/bootstrap", "")
	mustStatus(configured, 200)
	if body := configured.Body.String(); !strings.Contains(body, `"events":["key.revoked"]`) || !strings.Contains(body, `"version":2`) {
		t.Fatal("versioned YAML update was not applied once")
	}
	s.base.EventWebhooks.Endpoints[0] = config.EventWebhookDeclaration{ID: "bootstrap", Version: 2, Delete: true}
	s.runEventWebhookDispatch(ctx)
	s.runEventWebhookDispatch(ctx)
	mustStatus(request("GET", endpointPath+"/bootstrap", ""), 404)
}

func TestEventWebhookOperatorBoundaryPostgres(t *testing.T) {
	lab := newTenantLab(t, "http://localhost:12345/v1")
	editLiveConfig(lab.s, func(c *config.Config) {
		c.Features[config.EventWebhooksFlag] = true
	})
	for _, user := range []struct {
		cookie string
		csrf   string
	}{
		{lab.orgAdmin, lab.orgAdminCSRF},
		{lab.acmeUser, lab.acmeUserCSRF},
		{lab.globexUser, lab.globexUserCSRF},
	} {
		for _, path := range []string{"/event-webhooks", "/event-webhook-deliveries"} {
			if got := lab.do(user.cookie, user.csrf, "GET", "/api/v1/admin"+path, ""); got.Code != 403 {
				t.Fatalf("tenant session read gateway-wide %s: %d", path, got.Code)
			}
		}
		if got := lab.do(user.cookie, user.csrf, "POST", "/api/v1/admin/event-webhooks/ops/test", ""); got.Code != 403 {
			t.Fatalf("tenant session used a gateway-wide endpoint: %d", got.Code)
		}
	}
}
