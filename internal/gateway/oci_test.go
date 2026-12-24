package gateway

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Chat to OCI Generative AI, signed with the OCI config identity
// (the upstream verifies the RSA signature), translated both ways.
func TestOCIChatEndToEndSigned(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	files := map[string][]byte{
		"/home/gw/.oci/config":  []byte("[DEFAULT]\nuser=ocid1.user.oc1..u\nfingerprint=aa:bb\ntenancy=ocid1.tenancy.oc1..root\nkey_file=/home/gw/.oci/key.pem\n"),
		"/home/gw/.oci/key.pem": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
	}
	var bodies []map[string]any
	sigRE := regexp.MustCompile(`keyId="([^"]+)",algorithm="rsa-sha256",headers="([^"]+)",signature="([^"]+)"`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m := sigRE.FindStringSubmatch(r.Header.Get("Authorization"))
		lines := []string{}
		for _, h := range strings.Split(m[2], " ") {
			switch h {
			case "(request-target)":
				lines = append(lines, h+": post "+r.URL.RequestURI())
			case "host":
				lines = append(lines, "host: "+r.Host)
			default:
				lines = append(lines, h+": "+r.Header.Get(h))
			}
		}
		sum, bodySum := sha256.Sum256([]byte(strings.Join(lines, "\n"))), sha256.Sum256(raw)
		sig, _ := base64.StdEncoding.DecodeString(m[3])
		if m[1] != "ocid1.tenancy.oc1..root/ocid1.user.oc1..u/aa:bb" || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil || r.Header.Get("x-content-sha256") != base64.StdEncoding.EncodeToString(bodySum[:]) || r.URL.Path != "/20231130/actions/chat" {
			w.WriteHeader(401)
			io.WriteString(w, `{"code":"NotAuthenticated"}`)
			return
		}
		var body map[string]any
		json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		if body["chatRequest"].(map[string]any)["isStream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"index\":0,\"message\":{\"role\":\"ASSISTANT\",\"content\":[{\"type\":\"TEXT\",\"text\":\"Li\"}]}}\n\n")
			io.WriteString(w, "event: x\ndata: not json\n\n")
			io.WriteString(w, "data: {\"index\":0,\"message\":{\"role\":\"ASSISTANT\",\"content\":[{\"type\":\"TEXT\",\"text\":\"ma\"}]}}\n\n")
			io.WriteString(w, "data: {\"finishReason\":\"stop\"}\n\n")
			io.WriteString(w, "data: {\"usage\":{\"promptTokens\":40,\"completionTokens\":2,\"totalTokens\":42}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"modelId":"meta.llama-3.3-70b-instruct","chatResponse":{"apiFormat":"GENERIC","choices":[{"index":0,"message":{"role":"ASSISTANT","content":[{"type":"TEXT","text":"Li"},{"type":"TEXT","text":"ma."}]},"finishReason":"stop"}],"usage":{"promptTokens":44,"completionTokens":4,"totalTokens":48}}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv = "oci", ""
	p.Auth = &config.ProviderAuth{Type: "oci_api_key"}
	c.Models[0].Targets[0].Model = "meta.llama-3.3-70b-instruct"
	addTestTextPrices(c, c.Providers[0].ID, "meta.llama-3.3-70b-instruct", "cohere.command-a-03-2025")
	s.cloudAuth.env = cloudauth.Env{
		Getenv: func(k string) string { return map[string]string{"HOME": "/home/gw"}[k] },
		ReadFile: func(path string) ([]byte, error) {
			if b, ok := files[path]; ok {
				return b, nil
			}
			return nil, errors.New("no such file")
		},
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","max_tokens":12,"temperature":0.2,"stop":"END","messages":[{"role":"system","content":"One word."},{"role":"user","content":[{"type":"text","text":"Capital of Peru?"},{"type":"image_url","image_url":{"url":"https://x.example/a.png"}}]}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Lima."`) || !strings.Contains(got.Body.String(), `"model":"public"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":44`) || !strings.Contains(got.Body.String(), `"finish_reason":"stop"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if len(bodies) != 1 {
		t.Fatalf("recorded %d OCI requests, want one", len(bodies))
	}
	b, _ := json.Marshal(bodies[0])
	for _, want := range []string{`"compartmentId":"ocid1.tenancy.oc1..root"`, `"servingMode":{"modelId":"meta.llama-3.3-70b-instruct","servingType":"ON_DEMAND"}`, `"apiFormat":"GENERIC"`, `"role":"SYSTEM"`, `"maxTokens":12`, `"temperature":0.2`, `"stop":["END"]`, `{"imageUrl":{"url":"https://x.example/a.png"},"type":"IMAGE"}`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}]}`)
	body := got.Body.String()
	if got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(body, `"content":"Li"`) || !strings.Contains(body, `"content":"ma"`) || !strings.Contains(body, `"finish_reason":"stop"`) || !strings.Contains(body, `"prompt_tokens":40`) || strings.Count(body, "[DONE]") != 1 || !strings.Contains(body, `"model":"public"`) {
		t.Fatal("stream", got.Code, body)
	}
	if len(bodies) != 2 {
		t.Fatalf("recorded %d OCI requests, want two", len(bodies))
	}
	b, _ = json.Marshal(bodies[1])
	if !strings.Contains(string(b), `"isStream":true`) || !strings.Contains(string(b), `"streamOptions":{"isIncludeUsage":true}`) {
		t.Fatal("stream request", string(b))
	}
	// Usage chunks only when asked.
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`); got.Code != 200 || strings.Contains(got.Body.String(), "prompt_tokens") {
		t.Fatal("usage without include_usage", got.Body.String())
	}
	if len(bodies) != 3 {
		t.Fatalf("recorded %d OCI requests, want three", len(bodies))
	}
	if b, _ := json.Marshal(bodies[2]); strings.Contains(string(b), "streamOptions") {
		t.Fatal("stream options without include_usage", string(b))
	}
	// A configured compartment replaces the tenancy.
	p.Auth.Compartment = "ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaa"
	call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if bodies[len(bodies)-1]["compartmentId"] != "ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatal("compartment", bodies[len(bodies)-1]["compartmentId"])
	}
	for body, want := range map[string]string{
		`{"model":"public","tools":[{"type":"function","function":{"name":"x"}}],"messages":[{"role":"user","content":"x"}]}`: "tools is not supported",
		`{"model":"public","messages":[{"role":"tool","content":"x"}]}`:                                                       "role tool",
		`{"model":"public","messages":[{"role":"user","content":[{"type":"input_audio"}]}]}`:                                  "input_audio",
	} {
		if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 422 || !strings.Contains(got.Body.String(), want) {
			t.Errorf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "cohere.command-a-03-2025"
	addTestTextPrices(c, c.Providers[0].ID, c.Models[0].Targets[0].Model)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 422 || !strings.Contains(got.Body.String(), "COHERE") {
		t.Fatal("cohere", got.Code, got.Body.String())
	}
	// Without a readable identity nothing is sent.
	c.Models[0].Targets[0].Model = "meta.llama-3.3-70b-instruct"
	p.Auth = &config.ProviderAuth{Type: "oci_api_key", Profile: "MISSING"}
	sent := len(bodies)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code < 400 || len(bodies) != sent {
		t.Fatal("missing profile", got.Code, got.Body.String())
	}
}

func TestOCIProviderValidation(t *testing.T) {
	base := func(url string, auth *config.ProviderAuth) *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "app", Kind: "service_account", SHA256: strings.Repeat("ab", 32), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}), Providers: []config.Provider{{ID: "p", Protocol: "oci", BaseURL: url, Auth: auth}}, Models: []config.Model{{ID: "m", Targets: []config.Target{{Provider: "p", Model: "meta.llama-3.3-70b-instruct"}}}}}
	}
	host := "https://inference.generativeai.sa-saopaulo-1.oci.oraclecloud.com"
	if err := base(host, &config.ProviderAuth{Type: "oci_api_key", Profile: "DEFAULT", Region: "sa-saopaulo-1", Compartment: "ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaa"}).Validate(); err != nil {
		t.Fatal("valid oci rejected", err)
	}
	t.Setenv("OCI_KEY", "x")
	for name, c := range map[string]*config.Config{
		"no auth":         base(host, nil),
		"other host":      base("https://api.openai.com/v1", &config.ProviderAuth{Type: "oci_api_key"}),
		"lookalike":       base(host+".evil.example", &config.ProviderAuth{Type: "oci_api_key"}),
		"http":            base(strings.Replace(host, "https", "http", 1), &config.ProviderAuth{Type: "oci_api_key"}),
		"region mismatch": base(host, &config.ProviderAuth{Type: "oci_api_key", Region: "us-chicago-1"}),
		"bad profile":     base(host, &config.ProviderAuth{Type: "oci_api_key", Profile: "a/b"}),
		"bad compartment": base(host, &config.ProviderAuth{Type: "oci_api_key", Compartment: "ocid1.user.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaa"}),
		"credential":      base(host, &config.ProviderAuth{Type: "oci_api_key", Credential: "cli"}),
		"static key": func() *config.Config {
			c := base(host, &config.ProviderAuth{Type: "oci_api_key"})
			c.Providers[0].APIKeyEnv = "OCI_KEY"
			return c
		}(),
		"oci auth elsewhere": func() *config.Config {
			c := base(host, &config.ProviderAuth{Type: "oci_api_key"})
			c.Providers[0].Protocol = "openai"
			return c
		}(),
		"compartment elsewhere": func() *config.Config {
			c := base("https://api.openai.com/v1", &config.ProviderAuth{Type: "bearer", Compartment: "ocid1.compartment.oc1..aaaaaaaaaaaaaaaaaaaaaaaaaa"})
			c.Providers[0].Protocol = "openai"
			return c
		}(),
		"embeddings": func() *config.Config {
			c := base(host, &config.ProviderAuth{Type: "oci_api_key"})
			c.Models[0].Capabilities = []string{"embeddings"}
			return c
		}(),
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
