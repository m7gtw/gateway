package gateway

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// cloudAuthFixture returns a gateway whose single provider points at an
// upstream that records the credential headers it received.
func cloudAuthFixture(t *testing.T, auth *config.ProviderAuth) (*Server, *atomic.Value) {
	t.Helper()
	var seen atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Clone())
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(upstream.Close)
	s := fixture(t, upstream.URL)
	p := &s.config.Load().Providers[0]
	p.Auth = auth
	if auth != nil && auth.Type != "header" && auth.Type != "bearer" {
		p.APIKeyEnv = ""
	}
	return s, &seen
}

func chatOnce(t *testing.T, s *Server) *httptest.ResponseRecorder {
	t.Helper()
	return call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
}

func TestUpstreamHeaderAuth(t *testing.T) {
	s, seen := cloudAuthFixture(t, &config.ProviderAuth{Type: "header", Header: "api-key"})
	if got := chatOnce(t, s); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	h := seen.Load().(http.Header)
	if h.Get("api-key") != "upstream-secret" || h.Get("Authorization") != "" {
		t.Fatal("header auth", h)
	}
}

func TestUpstreamAzureEntraTokenIsCachedAndNeverTheClientKey(t *testing.T) {
	var calls atomic.Int32
	entra := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		r.ParseForm()
		if r.URL.Path != "/tenant-1/oauth2/v2.0/token" || r.Form.Get("client_secret") != "azure-secret" || r.Form.Get("scope") != "https://cognitiveservices.azure.com/.default" {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "entra-token", "expires_in": 3600})
	}))
	defer entra.Close()
	s, seen := cloudAuthFixture(t, &config.ProviderAuth{Type: "azure_entra", Credential: "client_secret"})
	env := map[string]string{"AZURE_TENANT_ID": "tenant-1", "AZURE_CLIENT_ID": "app", "AZURE_CLIENT_SECRET": "azure-secret"}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }, AzureAuthority: entra.URL}
	for i := 0; i < 3; i++ {
		if got := chatOnce(t, s); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
	}
	h := seen.Load().(http.Header)
	if h.Get("Authorization") != "Bearer entra-token" || strings.Contains(h.Get("Authorization"), testToken) {
		t.Fatal("entra auth", h)
	}
	if calls.Load() != 1 {
		t.Fatal("token not cached", calls.Load())
	}
	// A broken identity fails the request without reaching the provider.
	env["AZURE_CLIENT_SECRET"] = "wrong"
	s.cloudAuth = upstreamAuth{env: s.cloudAuth.env}
	seen.Store(http.Header{})
	if got := chatOnce(t, s); got.Code < 500 {
		t.Fatal("request sent without a credential", got.Code)
	}
	if len(seen.Load().(http.Header)) != 0 {
		t.Fatal("provider reached without a token")
	}
}

func TestUpstreamSigV4WithContainerCredentials(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "pod-identity-token" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIAEXAMPLE", "SecretAccessKey": "secret", "Token": "session", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	var body []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		r.Body.Read(buf)
		body = buf
		// Re-sign what arrived with the same credentials: the signature
		// must match, so host, date, token and body hash were all signed.
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		cloudauth.SignV4(check, body, cloudauth.AWSCredentials{AccessKeyID: "ASIAEXAMPLE", SecretAccessKey: "secret", SessionToken: "session"}, "us-east-1", "bedrock", at)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") || r.Header.Get("X-Amz-Security-Token") != "session" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	p := &s.config.Load().Providers[0]
	p.Auth, p.APIKeyEnv = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}, ""
	env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL, "AWS_CONTAINER_AUTHORIZATION_TOKEN": "pod-identity-token"}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	if got := chatOnce(t, s); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if !strings.Contains(string(body), `"model":"upstream-model"`) {
		t.Fatal("signed body", string(body))
	}
}

func TestUpstreamGoogleADCServiceAccount(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || r.Form.Get("assertion") == "" {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "google-token", "expires_in": 3600, "token_type": "Bearer"})
	}))
	defer tokens.Close()
	file := filepath.Join(t.TempDir(), "sa.json")
	sa, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "gw@example.iam.gserviceaccount.com", "private_key": string(pemKey), "private_key_id": "k1", "token_uri": tokens.URL, "project_id": "p"})
	os.WriteFile(file, sa, 0o600)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
	s, seen := cloudAuthFixture(t, &config.ProviderAuth{Type: "gcp_adc"})
	if got := chatOnce(t, s); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	if h := seen.Load().(http.Header); h.Get("Authorization") != "Bearer google-token" {
		t.Fatal("adc", h)
	}
}

func TestProviderAuthNeverLeavesItsCloud(t *testing.T) {
	base := func(url string, auth *config.ProviderAuth) *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "app", Kind: "service_account", SHA256: strings.Repeat("ab", 32), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}), Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: url, Auth: auth}}, Models: []config.Model{{ID: "m", Targets: []config.Target{{Provider: "p", Model: "x"}}}}}
	}
	for name, c := range map[string]*config.Config{
		"entra to a lookalike":     base("https://res.openai.azure.com.evil.example/openai/v1", &config.ProviderAuth{Type: "azure_entra"}),
		"entra over http":          base("http://res.openai.azure.com/openai/v1", &config.ProviderAuth{Type: "azure_entra"}),
		"adc to another google":    base("https://storage.googleapis.com/v1", &config.ProviderAuth{Type: "gcp_adc"}),
		"sigv4 region mismatch":    base("https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1", &config.ProviderAuth{Type: "aws_sigv4", Region: "eu-west-1"}),
		"sigv4 to another aws":     base("https://s3.us-east-1.amazonaws.com", &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"}),
		"header without a name":    base("https://api.example.com/v1", &config.ProviderAuth{Type: "header"}),
		"unknown azure credential": base("https://res.openai.azure.com/openai/v1", &config.ProviderAuth{Type: "azure_entra", Credential: "password"}),
		"bedrock outside aws": func() *config.Config {
			c := base("https://bedrock.evil.example", &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1"})
			c.Providers[0].Protocol = "bedrock"
			return c
		}(),
	} {
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), `provider "p"`) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	ok := base("https://res.openai.azure.com/openai/v1", &config.ProviderAuth{Type: "azure_entra"})
	if err := ok.Validate(); err != nil {
		t.Fatal("valid azure_entra rejected", err)
	}
}

func TestBootstrapSigningServiceUsesSharedDefaultWithoutChangingExplicit(t *testing.T) {
	for _, tc := range []struct{ protocol, raw, want string }{{"bedrock", "", "bedrock"}, {"sagemaker", "", "sagemaker"}, {"openai", "bedrock", "bedrock"}} {
		p := config.Provider{Protocol: tc.protocol, Auth: &config.ProviderAuth{Type: "aws_sigv4", Service: tc.raw}}
		if p.SigningService() != tc.want {
			t.Fatal("shared signing default")
		}
	}
}
