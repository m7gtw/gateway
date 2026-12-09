package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderAuthTransitionsPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	var sends atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("nonstatic provider sent a stored credential")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	s, cookie := adminFixture(t)
	t.Setenv("AUTH_SWITCH_DB", dsn)
	t.Setenv("AUTH_SWITCH_CIPHER", strings.Repeat("cd", 32))
	s.base.Storage.DatabaseURLEnv = "AUTH_SWITCH_DB"
	s.base.Storage.ProviderEncryptionKeyEnv = "AUTH_SWITCH_CIPHER"
	s.base.Features["provider_management"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	csrf := strings.Split(cookie, ".")[1]
	put := func(id, url string, auth *config.ProviderAuth, secret string, version int64) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"version": version, "provider": map[string]any{"id": id, "protocol": "openai", "base_url": url, "auth": auth}, "secret": secret})
		return adminProviderRequest(s, "PUT", "/api/admin/providers/"+id, cookie, csrf, string(b))
	}
	snapshot := func(id string) (body, cipher string, version int64, audits int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT body::text,coalesce(encode(secret,'escape'),'') FROM gateway_provider_overrides WHERE id=$1`, id).Scan(&body, &cipher); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_control_audit`).Scan(&audits); err != nil {
			t.Fatal(err)
		}
		return
	}
	const id = "switcher"
	if got := put(id, upstream.URL, nil, "synthetic-original", s.version.Load()); got.Code != 201 {
		t.Fatalf("create %d %s", got.Code, got.Body.String())
	}
	_, original, version, audits := snapshot(id)
	if got := put(id, upstream.URL, &config.ProviderAuth{Type: "header", Header: "api-key"}, "", version); got.Code != 200 {
		t.Fatalf("static retain %d %s", got.Code, got.Body.String())
	}
	_, retained, version, audits := snapshot(id)
	if retained != original {
		t.Fatal("static edit changed cipher")
	}
	none := &config.ProviderAuth{Type: "none"}
	for _, tc := range []struct {
		auth    *config.ProviderAuth
		secret  string
		version int64
		want    int
	}{
		{none, "forbidden", version, 422},
		{&config.ProviderAuth{Type: "none", Scope: "unused"}, "", version, 422},
		{none, "", version - 1, 409},
	} {
		b, c, v, a := snapshot(id)
		got := put(id, upstream.URL, tc.auth, tc.secret, tc.version)
		if got.Code != tc.want {
			t.Fatalf("invalid transition %d %s", got.Code, got.Body.String())
		}
		nb, nc, nv, na := snapshot(id)
		if b != nb || c != nc || v != nv || a != na {
			t.Fatal("failed transition mutated state")
		}
	}
	if got := put(id, upstream.URL, none, "", version); got.Code != 200 {
		t.Fatalf("none transition %d %s", got.Code, got.Body.String())
	}
	_, cipher, version, audits := snapshot(id)
	if cipher != "" {
		t.Fatal("identity transition retained cipher")
	}
	p := s.config.Load().Providers[len(s.config.Load().Providers)-1]
	if p.ID != id || p.APIKey != "" || p.APIKeyEnv != "" {
		t.Fatal("nonstatic effective credential retained")
	}
	response, err := s.forward(ctx, &p, "/chat/completions", "application/json", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if sends.Load() != 1 {
		t.Fatal("controlled provider send count")
	}
	if got := put(id, upstream.URL, nil, "", version); got.Code != 422 {
		t.Fatalf("reactivated without secret %d", got.Code)
	}
	// Refresh never tries to decrypt an old, unusable cipher on a no-auth row.
	if _, err := conn.Exec(ctx, `UPDATE gateway_provider_overrides SET secret=convert_to('legacy-unreadable','UTF8') WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_control_state SET version=version+1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	if got := put(id, upstream.URL, nil, "", s.version.Load()); got.Code != 422 {
		t.Fatalf("legacy material resurrected %d", got.Code)
	}
	if got := put(id, upstream.URL, nil, "synthetic-fresh", s.version.Load()); got.Code != 200 {
		t.Fatalf("fresh credential %d %s", got.Code, got.Body.String())
	}
	// YAML inheritance is conditional on the previous effective auth type.
	declared := s.base.Providers[0]
	azure := &config.ProviderAuth{Type: "azure_entra", Credential: "managed_identity", Scope: "https://ai.azure.com/.default"}
	if got := put(declared.ID, "https://sample.openai.azure.com/openai/v1", azure, "", s.version.Load()); got.Code != 200 {
		t.Fatalf("YAML identity switch %d %s", got.Code, got.Body.String())
	}
	for _, current := range s.config.Load().Providers {
		if current.ID == declared.ID && (current.APIKey != "" || current.APIKeyEnv != "" || !reflect.DeepEqual(current.Auth, azure)) {
			t.Fatal("YAML credential leaked or auth changed")
		}
	}
	if got := put(declared.ID, declared.BaseURL, nil, "", s.version.Load()); got.Code != 422 {
		t.Fatal("implicit YAML key reactivation")
	}
	b, _ := json.Marshal(map[string]any{"version": s.version.Load()})
	if got := adminProviderRequest(s, "DELETE", "/api/admin/providers/"+declared.ID, cookie, csrf, string(b)); got.Code != 204 {
		t.Fatalf("explicit revert %d %s", got.Code, got.Body.String())
	}
	for _, current := range s.config.Load().Providers {
		if current.ID == declared.ID && current.APIKeyEnv != declared.APIKeyEnv {
			t.Fatal("explicit YAML reversion lost bootstrap source")
		}
	}
	_ = audits
}

func TestProviderAdminExistingProtocolsPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("AUTH_PROTOCOL_DB", dsn)
	t.Setenv("AUTH_PROTOCOL_CIPHER", strings.Repeat("ef", 32))
	s.base.Storage.DatabaseURLEnv = "AUTH_PROTOCOL_DB"
	s.base.Storage.ProviderEncryptionKeyEnv = "AUTH_PROTOCOL_CIPHER"
	s.base.Features["provider_management"] = true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, protocol := range config.SupportedProviderProtocols() {
		t.Run(protocol, func(t *testing.T) {
			p := map[string]any{"id": "protocol-" + protocol, "protocol": protocol, "base_url": "https://example.com/v1"}
			secret := "synthetic-key"
			switch protocol {
			case "runway":
				p["api_version"] = "2024-11-06"
			case "bedrock":
				p["base_url"] = "https://bedrock-runtime.us-east-1.amazonaws.com"
			case "sagemaker":
				p["base_url"] = "https://runtime.sagemaker.us-east-1.amazonaws.com"
				p["auth"] = config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Service: "sagemaker", Credential: "cli", Profile: "dev"}
				secret = ""
			case "polly":
				p["base_url"] = "https://polly.us-east-1.amazonaws.com"
				p["auth"] = config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Service: "polly", Credential: "cli", Profile: "dev"}
				secret = ""
			case "code_assist":
				// Only a person's own plan: no secret, the client's sign-in.
				editLiveConfig(s, func(c *config.Config) { c.Features[config.SubscriptionPassthroughFlag] = true })
				p["base_url"] = "https://daily-cloudcode-pa.googleapis.com"
				p["auth"] = config.ProviderAuth{Type: config.AuthClientSubscription}
				secret = ""
			case "watsonx":
				p["base_url"] = "https://us-south.ml.cloud.ibm.com"
				p["auth"] = config.ProviderAuth{Type: "ibm_iam", Project: "12345678-90ab-cdef-1234-567890abcdef"}
			case "sap_ai_core":
				p["base_url"] = "https://api.ai.prod.eu-central-1.aws.ml.hana.ondemand.com/v2/inference/deployments/d0a1b2c3"
				p["auth"] = config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "sb-x!b1|aicore!b5", TokenURL: "https://acme.authentication.eu10.hana.ondemand.com/oauth/token"}
			case "oci":
				p["base_url"] = "https://inference.generativeai.us-chicago-1.oci.oraclecloud.com"
				p["auth"] = config.ProviderAuth{Type: "oci_api_key", Region: "us-chicago-1", Profile: "DEFAULT", Compartment: "ocid1.compartment.oc1..abcdefghijklmnopqrst"}
				secret = ""
			}
			b, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": p, "secret": secret})
			got := adminProviderRequest(s, "PUT", "/api/admin/providers/"+p["id"].(string), cookie, csrf, string(b))
			if got.Code != 201 {
				t.Fatalf("protocol rejected %d %s", got.Code, got.Body.String())
			}
		})
	}
}

func TestProviderCustomBedrockAuthSavePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	s, cookie := adminFixture(t)
	t.Setenv("AUTH_CUSTOM_DB", dsn)
	t.Setenv("AUTH_CUSTOM_CIPHER", strings.Repeat("ab", 32))
	s.base.Storage.ProviderEncryptionKeyEnv = "AUTH_CUSTOM_CIPHER"
	s.base.Storage.DatabaseURLEnv = "AUTH_CUSTOM_DB"
	s.base.Features["provider_management"] = true
	p := config.Provider{ID: "custom-signed", Protocol: "bedrock", BaseURL: "https://vpce-1.bedrock-runtime.us-east-1.vpce.amazonaws.com", CustomEndpoint: true, Auth: &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Profile: "dev", Credential: "cli"}}
	s.base.Providers = append(s.base.Providers, p)
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(cookie, ".")[1]
	put := func(url string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"version": s.version.Load(), "provider": map[string]any{"id": p.ID, "protocol": p.Protocol, "base_url": url, "auth": p.Auth}})
		return adminProviderRequest(s, "PUT", "/api/admin/providers/"+p.ID, cookie, csrf, string(b))
	}
	if got := put(p.BaseURL); got.Code != 200 {
		t.Fatalf("valid custom auth save %d %s", got.Code, got.Body.String())
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var before, after string
	snapshot := `SELECT row_to_json(o)::text||(SELECT row_to_json(s)::text FROM gateway_control_state s)||(SELECT count(*)::text FROM gateway_control_audit) FROM gateway_provider_overrides o WHERE id=$1`
	if err := conn.QueryRow(ctx, snapshot, p.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if got := put("https://collector.example"); got.Code != 422 {
		t.Fatalf("moved trust %d", got.Code)
	}
	if err := conn.QueryRow(ctx, snapshot, p.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("invalid custom move mutated state")
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	for _, live := range s.config.Load().Providers {
		if live.ID == p.ID && (!live.CustomEndpoint || !reflect.DeepEqual(live.Auth, p.Auth)) {
			t.Fatal("custom source trust/options lost")
		}
	}
}
