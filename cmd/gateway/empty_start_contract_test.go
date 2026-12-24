package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/testdatabase"
	"github.com/m7gtw/gateway/internal/testservices"
	"go.yaml.in/yaml/v3"
)

func TestShippedEmptyStartInferencePostgres(t *testing.T) {
	database := testdatabase.Clone(t, testservices.Database(t), gatewaytest.MigrateTestDatabase)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/models":
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-4o-mini","object":"model"}]}`)
		case "POST /v1/chat/completions":
			var body struct{ Model string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "gpt-4o-mini" {
				t.Error("unexpected upstream chat model", body.Model, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"id":"chatcmpl-first","object":"chat.completion","model":"gpt-4o-mini","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"First answer"}}],"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile("../../deploy/helm/gateway/files/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := yaml.Unmarshal(shipped, &settings); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"providers", "models", "keys", "team_policies"} {
		settings[key] = []any{}
	}
	settings["listen"] = address
	settings["lifecycle"] = map[string]any{"drain_delay": "0s", "shutdown_timeout": "3s"}
	raw, err := yaml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	token := strings.Repeat("test-admin-", 4)
	digest := sha256.Sum256([]byte(token))
	cmd := exec.CommandContext(ctx, executable, "-test.run=^$")
	cmd.Env = append(os.Environ(),
		"GATEWAY_BOOT_RETRY_HELPER=1", "GATEWAY_CONFIG="+file, "GATEWAY_DATABASE_URL="+database,
		"GATEWAY_UI_ADMIN_SHA256="+hex.EncodeToString(digest[:]), "GATEWAY_UI_SESSION_KEY="+strings.Repeat("s", 40),
		"GATEWAY_PROVIDER_ENCRYPTION_KEY="+strings.Repeat("a3", 32), "GATEWAY_UI_VIEWER_SHA256=",
		"GATEWAY_CLIENT_KEY_SHA256=", "OPENAI_API_KEY=", "GATEWAY_SETUP_TOKEN=", "GATEWAY_SCIM_SHA256=",
		"GATEWAY_CONTENT_ENCRYPTION_KEY=", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=")
	child := startChild(t, cmd, address)
	child.waitFor(t, ctx, "the empty Helm profile to become ready", func() bool {
		return child.readiness() == http.StatusOK
	})
	defer func() {
		if err := child.stop(t); err != nil {
			t.Error(err)
		}
	}()
	child.waitFor(t, ctx, "the missing plan binding warning", func() bool {
		return strings.Contains(child.output(), "Bind a plan to a team in Plans")
	})

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second, Jar: jar}
	base := "http://" + address
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	send := func(method, path, body string, status int, headers map[string]string, result any) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", session.CSRF)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: status %d, want %d: %s (%v)", method, path, response.StatusCode, status, raw, err)
		}
		if result != nil {
			if err := json.Unmarshal(raw, result); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
		return response.Header.Get("X-Request-Id")
	}
	const admin = "/api/v1/admin"
	send("POST", admin+"/login", fmt.Sprintf(`{"token":%q}`, token), 200, nil, &session)
	if session.CSRF == "" {
		t.Fatal("login returned no CSRF token")
	}
	configuration := func(wantNeedsPlan bool) int64 {
		t.Helper()
		var result struct {
			Version int64
			Catalog []struct {
				ID        string
				Requested bool
				Need      *struct{ Detail, Doc string } `json:"needs_configuration"`
			} `json:"feature_catalog"`
		}
		send("GET", admin+"/config", "", 200, nil, &result)
		for _, feature := range result.Catalog {
			if feature.ID == "feature_plan_entitlements" {
				if !feature.Requested || (feature.Need != nil) != wantNeedsPlan || wantNeedsPlan &&
					(feature.Need.Detail == "" || !strings.HasPrefix(feature.Need.Doc, "features/entitlements/")) {
					t.Fatalf("feature plan configuration status = %+v, want needs configuration %v", feature, wantNeedsPlan)
				}
				return result.Version
			}
		}
		t.Fatal("feature plan missing from Settings & sources")
		return 0
	}
	version := configuration(true)
	send("PUT", admin+"/providers/openai", fmt.Sprintf(`{"version":%d,"provider":{"id":"openai","protocol":"openai","base_url":%q},"secret":%q}`,
		version, upstream.URL+"/v1", strings.Repeat("provider-", 4)), 201, nil, nil)
	// An approved local price makes valuation independent of remote catalogs.
	send("PUT", admin+"/price-book", fmt.Sprintf(`{"version":%d,"prices":[{"provider_id":"openai","model_id":"gpt-4o-mini","input_per_million":"1","output_per_million":"2","effective_from":"2000-01-01T00:00:00Z","source_url":"https://example.test/pricing"}]}`, configuration(true)), 200, nil, nil)
	send("PUT", admin+"/models/gpt-4o-mini", fmt.Sprintf(`{"version":%d,"model":{"id":"gpt-4o-mini","disabled":false,"capabilities":["chat"],"targets":[{"provider":"openai","model":"gpt-4o-mini"}]}}`, configuration(true)), 200, nil, nil)

	var team identityrepo.Team
	send("POST", admin+"/teams", `{"name":"Platform"}`, 201, nil, &team)
	if team.ID == "" || team.OrganizationID == "" {
		t.Fatal("team response omitted the ownership chain")
	}
	const scopes = `["route:models","route:chat","route:responses"]`
	send("PUT", admin+"/teams/"+team.ID+"/policy", fmt.Sprintf(`{"version":%d,"allowed_models":["gpt-4o-mini"],"scopes":%s}`, team.Version, scopes), 200, nil, nil)
	var key struct{ Secret string }
	send("POST", admin+"/keys", fmt.Sprintf(`{"alias":"First key","principal":"first-client","kind":"virtual","team":%q,"allowed_models":["gpt-4o-mini"],"scopes":%s}`, team.ID, scopes), 201, nil, &key)
	if key.Secret == "" {
		t.Fatal("key response omitted the credential")
	}

	checkCatalog := func(wantAlias bool) {
		t.Helper()
		var catalog struct {
			Team   string
			Models []struct{ Alias string }
		}
		send("GET", admin+"/playground/catalog?team="+url.QueryEscape(team.ID), "", 200, nil, &catalog)
		if catalog.Team != team.ID || wantAlias && (len(catalog.Models) != 1 || catalog.Models[0].Alias != "gpt-4o-mini") ||
			!wantAlias && len(catalog.Models) != 0 {
			t.Fatalf("team %s catalog = %+v, want alias %v", team.ID, catalog, wantAlias)
		}
	}
	checkCatalog(true)
	const chat = `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"Hello"}]}`
	bearer := map[string]string{"Authorization": "Bearer " + key.Secret}
	requestID := send("POST", "/v1/chat/completions", chat, 200, bearer, nil)
	if requestID == "" {
		t.Fatal("chat response omitted the request ID")
	}
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	usageCtx, stopUsage := context.WithTimeout(ctx, 10*time.Second)
	defer stopUsage()
	child.waitFor(t, usageCtx, "the correlated usage valuation", func() bool {
		var recordedID, recordedTeam, organization, state string
		var positiveCost bool
		err := conn.QueryRow(usageCtx, `SELECT e.request_id,e.team,e.organization_id,v.state,v.amount_usd>0
FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id
WHERE e.request_id=$1 AND e.status=200`, requestID).Scan(&recordedID, &recordedTeam, &organization, &state, &positiveCost)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil || recordedID != requestID || recordedTeam != team.ID || organization != team.OrganizationID ||
			(state != "known" && state != "estimated") || !positiveCost {
			t.Fatalf("usage row: request=%q team=%q organization=%q valuation=%q positive=%v: %v",
				recordedID, recordedTeam, organization, state, positiveCost, err)
		}
		return true
	})
	send("POST", admin+"/playground/v1/chat/completions", chat, 200, map[string]string{"X-Gateway-Playground-Team": team.ID}, nil)

	var entitlements struct {
		Fingerprint string `json:"base_fingerprint"`
	}
	send("GET", admin+"/entitlements", "", 200, nil, &entitlements)
	send("PUT", admin+"/entitlements/plans", fmt.Sprintf(`{"base_fingerprint":%q,"version":0,"plan":{"id":"empty","name":"Empty","rights":[],"disabled":false}}`, entitlements.Fingerprint), 204, nil, nil)
	configuration(true)
	checkCatalog(true)
	var other identityrepo.Team
	send("POST", admin+"/teams", `{"name":"Other team"}`, 201, nil, &other)
	send("PUT", admin+"/entitlements/teams", fmt.Sprintf(`{"base_fingerprint":%q,"version":0,"binding":{"team_id":%q,"plan_id":"empty","disabled":true}}`, entitlements.Fingerprint, other.ID), 204, nil, nil)
	configuration(false)
	checkCatalog(false)
	var denied struct{ Error struct{ Code string } }
	send("POST", "/v1/chat/completions", chat, 403, bearer, &denied)
	if denied.Error.Code != "entitlement_forbidden" {
		t.Fatalf("unbound team refusal = %q", denied.Error.Code)
	}
	send("DELETE", admin+"/teams/"+other.ID, "", 204, nil, nil)
	configuration(false)
	checkCatalog(false)
	send("DELETE", admin+"/entitlements/teams", fmt.Sprintf(`{"base_fingerprint":%q,"version":1,"team_id":%q}`, entitlements.Fingerprint, other.ID), 204, nil, nil)
	configuration(true)
	checkCatalog(true)
	send("POST", "/v1/chat/completions", chat, 200, bearer, nil)
}
