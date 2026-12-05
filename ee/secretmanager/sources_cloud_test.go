package secretmanager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

type staticAWS struct{}

func (staticAWS) Credentials(context.Context) (cloudauth.AWSCredentials, error) {
	return cloudauth.AWSCredentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "test-secret-key", SessionToken: "test-session"}, nil
}

type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

func standIn(t *testing.T) {
	t.Helper()
	aws, google, azure := newAWSCredentials, newGoogleTokens, newAzureTokens
	newAWSCredentials = func(string, string, string) cloudauth.AWSSource { return staticAWS{} }
	newGoogleTokens = func() cloudauth.TokenSource { return staticToken("google-token") }
	newAzureTokens = func(string) cloudauth.TokenSource { return staticToken("azure-token") }
	t.Cleanup(func() { newAWSCredentials, newGoogleTokens, newAzureTokens = aws, google, azure })
}

func TestSecretManagerAWSSecretsManager(t *testing.T) {
	standIn(t)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.Method != "POST" || r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" || !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/") || !strings.Contains(auth, "/us-east-1/secretsmanager/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "test-session" {
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"InvalidSignatureException"}`)
			return
		}
		var q struct{ SecretId string }
		json.NewDecoder(r.Body).Decode(&q)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		switch q.SecretId {
		case "m7gtw/OPENAI_API_KEY":
			io.WriteString(w, `{"Name":"m7gtw/OPENAI_API_KEY","SecretString":"{\"key\":\"sk-from-aws\",\"other\":\"x\"}"}`)
		case "m7gtw/LOCKED":
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"com.amazonaws.secretsmanager#AccessDeniedException"}`)
		case "m7gtw/BINARY":
			io.WriteString(w, `{"SecretBinary":"AAEC"}`)
		default:
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"ResourceNotFoundException"}`)
		}
	}))
	defer store.Close()
	for _, n := range []string{"OPENAI_API_KEY", "LOCKED", "BINARY", "GONE"} {
		t.Setenv(n, "")
	}
	useSecretManager(t, config.SecretManagerConfig{Kind: "aws_secrets_manager", Region: "us-east-1", Address: store.URL, AllowInsecureHTTP: true, PathPrefix: "m7gtw", Field: "key"})
	if got := config.Secret("OPENAI_API_KEY"); got != "sk-from-aws" {
		t.Fatalf("aws read %q", got)
	}
	for _, n := range []string{"LOCKED", "BINARY", "GONE"} {
		if config.Secret(n) != "" {
			t.Fatalf("%s resolved", n)
		}
	}
	got := map[string]string{}
	for _, e := range config.SecretManagerState().Entries {
		got[e.Name] = e.Error
	}
	if got["LOCKED"] != "denied" || got["BINARY"] != "not_found" || got["GONE"] != "not_found" || got["OPENAI_API_KEY"] != "" {
		t.Fatalf("aws classes %v", got)
	}
}

func TestSecretManagerGoogleSecretManager(t *testing.T) {
	standIn(t)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer google-token" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/projects/my-project-01/secrets/m7gtw_GEMINI_API_KEY/versions/latest:access":
			io.WriteString(w, `{"name":"x","payload":{"data":"`+base64.StdEncoding.EncodeToString([]byte("gemini-from-gcp"))+`"}}`)
		case "/v1/projects/my-project-01/secrets/m7gtw_LOCKED/versions/latest:access":
			w.WriteHeader(403)
		case "/v1/projects/my-project-01/secrets/m7gtw_OFF/versions/latest:access":
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"code":400,"message":"Secret Version [projects/1/secrets/m7gtw_OFF/versions/2] is in DISABLED state.","status":"FAILED_PRECONDITION"}}`)
		case "/v1/projects/my-project-01/secrets/m7gtw_BAD/versions/latest:access":
			w.WriteHeader(400)
		default:
			w.WriteHeader(404)
		}
	}))
	defer store.Close()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("LOCKED", "")
	useSecretManager(t, config.SecretManagerConfig{Kind: "gcp_secret_manager", Project: "my-project-01", Address: store.URL, AllowInsecureHTTP: true, PathPrefix: "m7gtw"})
	if got := config.Secret("GEMINI_API_KEY"); got != "gemini-from-gcp" {
		t.Fatalf("gcp read %q", got)
	}
	if config.Secret("LOCKED") != "" || config.SecretManagerState().Entries[1].Error != "denied" {
		t.Fatalf("gcp denied %+v", config.SecretManagerState().Entries)
	}
	t.Setenv("OFF", "")
	t.Setenv("BAD", "")
	if config.Secret("OFF") != "" || config.Secret("BAD") != "" {
		t.Fatal("a secret without an enabled version resolved")
	}
	got := map[string]string{}
	for _, e := range config.SecretManagerState().Entries {
		got[e.Name] = e.Error
	}
	if got["OFF"] != "not_found" || got["BAD"] != "invalid_response" {
		t.Fatalf("gcp classes %v", got)
	}
}

func TestSecretManagerAzureKeyVault(t *testing.T) {
	standIn(t)
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer azure-token" || r.URL.Query().Get("api-version") != "7.4" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/secrets/m7gtw-ANTHROPIC-API-KEY":
			io.WriteString(w, `{"value":"sk-ant-from-azure","attributes":{"enabled":true}}`)
		case "/secrets/m7gtw-DISABLED-KEY":
			io.WriteString(w, `{"value":"old","attributes":{"enabled":false}}`)
		case "/secrets/m7gtw-OFF-KEY":
			w.WriteHeader(403)
			io.WriteString(w, `{"error":{"code":"Forbidden","message":"Operation get is not allowed on a disabled secret.","innererror":{"code":"SecretDisabled"}}}`)
		case "/secrets/m7gtw-LOCKED-KEY":
			w.WriteHeader(403)
			io.WriteString(w, `{"error":{"code":"Forbidden","message":"Caller is not authorized"}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer store.Close()
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DISABLED_KEY", "")
	useSecretManager(t, config.SecretManagerConfig{Kind: "azure_key_vault", Address: store.URL, AllowInsecureHTTP: true, PathPrefix: "m7gtw"})
	if got := config.Secret("ANTHROPIC_API_KEY"); got != "sk-ant-from-azure" {
		t.Fatalf("azure read %q", got)
	}
	if config.Secret("DISABLED_KEY") != "" {
		t.Fatal("a disabled secret resolved")
	}
	t.Setenv("OFF_KEY", "")
	t.Setenv("LOCKED_KEY", "")
	if config.Secret("OFF_KEY") != "" || config.Secret("LOCKED_KEY") != "" {
		t.Fatal("a disabled or forbidden secret resolved")
	}
	classes := map[string]string{}
	for _, e := range config.SecretManagerState().Entries {
		classes[e.Name] = e.Error
	}
	if classes["OFF_KEY"] != "not_found" || classes["LOCKED_KEY"] != "denied" {
		t.Fatalf("azure classes %v", classes)
	}
	if azureSecretName("", "A_B.C") != "A-B-C" {
		t.Fatal("azure name mapping")
	}
}
