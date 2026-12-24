package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Watsonx.ai, SAP AI Core orchestration and Triton's generate
// extension, each against a stand-in that checks the wire contract.

func TestWatsonxChatEmbeddingsAndIAMToken(t *testing.T) {
	var tokens atomic.Int32
	var bodies []map[string]any
	var paths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		if r.URL.Path == "/identity/token" {
			if form.Get("grant_type") != "urn:ibm:params:oauth:grant-type:apikey" || form.Get("apikey") != "ibm-cloud-key" {
				w.WriteHeader(400)
				return
			}
			tokens.Add(1)
			io.WriteString(w, `{"access_token":"iam-token","refresh_token":"not_supported","token_type":"Bearer","expires_in":3600,"expiration":4102444800}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer iam-token" || r.URL.Query().Get("version") != watsonxAPIVersion {
			w.WriteHeader(401)
			io.WriteString(w, `{"errors":[{"code":"authentication_token_not_valid","message":"Failed to authenticate"}],"status_code":401}`)
			return
		}
		var body map[string]any
		json.Unmarshal(raw, &body)
		bodies, paths = append(bodies, body), append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/ml/v1/text/chat":
			io.WriteString(w, `{"id":"chat-1","model_id":"ibm/granite-3-8b-instruct","created":1,"created_at":"x","choices":[{"index":0,"message":{"role":"assistant","content":"Lima."},"finish_reason":"stop"}],"usage":{"completion_tokens":3,"prompt_tokens":20,"total_tokens":23},"system":{"warnings":[]}}`)
		case "/ml/v1/text/chat_stream":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "id: 1\nevent: message\ndata: {\"id\":\"chat-2\",\"model_id\":\"m\",\"choices\":[{\"index\":0,\"finish_reason\":null,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n")
			io.WriteString(w, "id: 2\nevent: message\ndata: {\"id\":\"chat-2\",\"model_id\":\"m\",\"choices\":[{\"index\":0,\"finish_reason\":null,\"delta\":{\"content\":\"Li\"}}]}\n\n")
			io.WriteString(w, "id: 3\nevent: message\ndata: {\"id\":\"chat-2\",\"model_id\":\"m\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\",\"delta\":{\"content\":\"ma\"}}],\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":18,\"total_tokens\":20}}\n\n")
		case "/ml/v1/text/embeddings":
			io.WriteString(w, `{"model_id":"ibm/slate-30m-english-rtrvr","results":[{"embedding":[0.5,-0.25]},{"embedding":[1,0]}],"created_at":"x","input_token_count":7}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	s.cloudAuth.env.IBMIAM = upstream.URL + "/identity/token"
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv, p.APIKey = "watsonx", "", "ibm-cloud-key"
	p.Auth = &config.ProviderAuth{Type: "ibm_iam", Project: "12345678-90ab-cdef-1234-567890abcdef"}
	c.Models[0].Targets[0].Model = "ibm/granite-3-8b-instruct"
	addTestTextPrices(c, "a", "ibm/granite-3-8b-instruct", "ibm/slate-30m-english-rtrvr")

	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","max_tokens":12,"stop":"END","user":"u","tool_choice":"auto","tools":[{"type":"function","function":{"name":"f","strict":true,"parameters":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"object","additionalProperties":false}}}}}],"messages":[{"role":"user","content":"Capital of Peru?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Lima."`) || !strings.Contains(got.Body.String(), `"model":"public"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":20`) || strings.Contains(got.Body.String(), "model_id") {
		t.Fatal(got.Code, got.Body.String())
	}
	if len(bodies) != 1 {
		t.Fatalf("recorded %d upstream requests, want one", len(bodies))
	}
	b, _ := json.Marshal(bodies[0])
	for _, want := range []string{`"model_id":"ibm/granite-3-8b-instruct"`, `"project_id":"12345678-90ab-cdef-1234-567890abcdef"`, `"max_tokens":12`, `"stop":["END"]`, `"tool_choice_option":"auto"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	for _, absent := range []string{`"model":`, `"user":"u"`, `"strict"`, `additionalProperties`, `"tool_choice":`} {
		if strings.Contains(string(b), absent) {
			t.Fatalf("%s sent in %s", absent, b)
		}
	}

	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}]}`)
	body := got.Body.String()
	if got.Code != 200 || !strings.Contains(body, `"content":"Li"`) || !strings.Contains(body, `"content":"ma"`) || !strings.Contains(body, `"finish_reason":"stop"`) || strings.Count(body, `"prompt_tokens":18`) != 1 || strings.Count(body, "[DONE]") != 1 || strings.Contains(body, "event: message") || !strings.Contains(body, `"model":"public"`) {
		t.Fatal("stream", got.Code, body)
	}
	if len(paths) != 2 || paths[1] != "/ml/v1/text/chat_stream" {
		t.Fatal(paths)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`); strings.Contains(got.Body.String(), "prompt_tokens") {
		t.Fatal("usage without include_usage", got.Body.String())
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","audio":{},"messages":[{"role":"user","content":"x"}]}`); got.Code != 422 || !strings.Contains(got.Body.String(), "watsonx.ai") {
		t.Fatal("unsupported field", got.Code, got.Body.String())
	}

	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Targets[0].Model = "ibm/slate-30m-english-rtrvr"
	got = callEmbeddings(s, `{"model":"public","input":["a","b"]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"embedding":[0.5,-0.25]`) || !strings.Contains(got.Body.String(), `"prompt_tokens":7`) {
		t.Fatal("embeddings", got.Code, got.Body.String())
	}
	if len(bodies) != 4 {
		t.Fatalf("recorded %d upstream requests, want four", len(bodies))
	}
	if b, _ := json.Marshal(bodies[3]); !strings.Contains(string(b), `"inputs":["a","b"]`) || !strings.Contains(string(b), `"project_id":"12345678-90ab-cdef-1234-567890abcdef"`) {
		t.Fatal("embeddings request", string(b))
	}
	if got := callEmbeddings(s, `{"model":"public","input":"a","dimensions":8}`); got.Code != 422 {
		t.Fatal("dimensions", got.Code, got.Body.String())
	}
	// One IAM token served every call.
	if tokens.Load() != 1 {
		t.Fatal("iam tokens", tokens.Load())
	}
	// A rejected key sends nothing to watsonx.ai.
	p.APIKey = "wrong"
	sent := len(bodies)
	if got := callEmbeddings(s, `{"model":"public","input":"a"}`); got.Code < 400 || len(bodies) != sent {
		t.Fatal("bad key", got.Code, got.Body.String())
	}
}

func TestSAPAICoreOrchestrationChat(t *testing.T) {
	var bodies []map[string]any
	var groups []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		if r.URL.Path == "/oauth/token" {
			if form.Get("grant_type") != "client_credentials" || form.Get("client_id") != "sb-client!b1|aicore!b5" || form.Get("client_secret") != "upstream-secret" {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, `{"access_token":"xsuaa-token","token_type":"bearer","expires_in":43199}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer xsuaa-token" || r.URL.Path != "/v2/inference/deployments/d1234/v2/completion" {
			w.WriteHeader(401)
			return
		}
		var body map[string]any
		json.Unmarshal(raw, &body)
		bodies, groups = append(bodies, body), append(groups, r.Header.Get("AI-Resource-Group"))
		if cfg, _ := body["config"].(map[string]any); cfg["stream"] != nil {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"request_id\":\"r\",\"intermediate_results\":{},\"final_result\":{\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Li\"},\"finish_reason\":null}]}}\n\n")
			io.WriteString(w, "data: {\"request_id\":\"r\",\"final_result\":{\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ma\"},\"finish_reason\":\"stop\"}],\"usage\":{\"completion_tokens\":2,\"prompt_tokens\":11,\"total_tokens\":13}}}\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		io.WriteString(w, `{"request_id":"r","intermediate_results":{"templating":[]},"final_result":{"id":"c1","object":"chat.completion","created":1,"model":"gpt-4o-2024-08-06","choices":[{"index":0,"message":{"role":"assistant","content":"Lima."},"finish_reason":"stop"}],"usage":{"completion_tokens":3,"prompt_tokens":12,"total_tokens":15}}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v2/inference/deployments/d1234")
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol = "sap_ai_core"
	p.Auth = &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "sb-client!b1|aicore!b5", TokenURL: upstream.URL + "/oauth/token"}
	c.Models[0].Targets[0].Model = "gpt-4o"
	addTestTextPrices(c, "a", "gpt-4o")

	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","max_tokens":8,"temperature":0,"messages":[{"role":"system","content":"One word."},{"role":"user","content":"Capital of Peru?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Lima."`) || !strings.Contains(got.Body.String(), `"model":"public"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":12`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if len(bodies) != 1 {
		t.Fatalf("recorded %d upstream requests, want one", len(bodies))
	}
	b, _ := json.Marshal(bodies[0])
	for _, want := range []string{`"model":{"name":"gpt-4o","params":{"max_tokens":8,"temperature":0},"version":"latest"}`, `"template":[{"content":"One word.","role":"system"},{"content":"Capital of Peru?","role":"user"}]`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	if len(groups) != 1 || groups[0] != "default" {
		t.Fatal("resource group", groups)
	}
	p.Headers = map[string]string{"AI-Resource-Group": "team-a"}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}]}`)
	body := got.Body.String()
	if got.Code != 200 || !strings.Contains(body, `"content":"Li"`) || !strings.Contains(body, `"content":"ma"`) || strings.Count(body, `"prompt_tokens":11`) != 1 || strings.Count(body, "[DONE]") != 1 || strings.Contains(body, "intermediate_results") || len(groups) != 2 || groups[1] != "team-a" {
		t.Fatal("stream", got.Code, body, groups)
	}
	if len(bodies) != 2 {
		t.Fatalf("recorded %d upstream requests, want two", len(bodies))
	}
	if b, _ := json.Marshal(bodies[1]); !strings.Contains(string(b), `"stream":{"enabled":true}`) {
		t.Fatal("stream request", string(b))
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","tool_choice":"required","messages":[{"role":"user","content":"x"}]}`); got.Code != 422 || !strings.Contains(got.Body.String(), "tool_choice") {
		t.Fatal("tool_choice", got.Code, got.Body.String())
	}
}

func TestTritonGenerateChat(t *testing.T) {
	var metadata atomic.Int32
	var bodies []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(400)
			return
		}
		switch r.URL.Path {
		case "/v2/models/tiny":
			metadata.Add(1)
			io.WriteString(w, `{"name":"tiny","versions":["1"],"platform":"python","inputs":[{"name":"text_input","datatype":"BYTES","shape":[1]},{"name":"stream","datatype":"BOOL","shape":[1]},{"name":"max_tokens","datatype":"INT32","shape":[1]},{"name":"exclude_input_in_output","datatype":"BOOL","shape":[1]},{"name":"return_num_input_tokens","datatype":"BOOL","shape":[1]},{"name":"return_num_output_tokens","datatype":"BOOL","shape":[1]}],"outputs":[{"name":"text_output","datatype":"BYTES","shape":[-1]}]}`)
			return
		case "/v2/models/tiny/generate":
			var body map[string]any
			json.Unmarshal(raw, &body)
			bodies = append(bodies, body)
			io.WriteString(w, `{"model_name":"tiny","model_version":"1","text_output":"Lima.","num_input_tokens":[6],"num_output_tokens":2}`)
		case "/v2/models/tiny/generate_stream":
			var body map[string]any
			json.Unmarshal(raw, &body)
			bodies = append(bodies, body)
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"model_name\":\"tiny\",\"model_version\":\"1\",\"text_output\":\"Li\"}\n\n")
			io.WriteString(w, "data: {\"model_name\":\"tiny\",\"model_version\":\"1\",\"text_output\":\"ma\",\"num_input_tokens\":6,\"num_output_tokens\":2}\n\n")
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"Request for unknown model"}`)
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv = "triton", ""
	p.Auth = &config.ProviderAuth{Type: "none"}
	c.Models[0].Targets[0].Model = "tiny"
	addTestTextPrices(c, "a", "tiny", "missing")

	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","max_tokens":5,"temperature":0.1,"messages":[{"role":"system","content":"One word."},{"role":"user","content":[{"type":"text","text":"Capital of Peru?"}]}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Lima."`) || !strings.Contains(got.Body.String(), `"model":"public"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":6`) || !strings.Contains(got.Body.String(), `"completion_tokens":2`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if len(bodies) != 1 {
		t.Fatalf("recorded %d upstream requests, want one", len(bodies))
	}
	b, _ := json.Marshal(bodies[0])
	for _, want := range []string{`"text_input":"One word.\n\nCapital of Peru?"`, `"max_tokens":5`, `"parameters":{"temperature":0.1}`, `"exclude_input_in_output":true`, `"stream":false`, `"return_num_input_tokens":true`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}]}`)
	body := got.Body.String()
	if got.Code != 200 || !strings.Contains(body, `"content":"Li"`) || !strings.Contains(body, `"content":"ma"`) || !strings.Contains(body, `"finish_reason":"stop"`) || strings.Count(body, `"prompt_tokens":6`) != 1 || strings.Count(body, "[DONE]") != 1 {
		t.Fatal("stream", got.Code, body)
	}
	if len(bodies) != 2 {
		t.Fatalf("recorded %d upstream requests, want two", len(bodies))
	}
	if b, _ := json.Marshal(bodies[1]); !strings.Contains(string(b), `"stream":true`) {
		t.Fatal("stream request", string(b))
	}
	// The metadata is read once for both calls.
	if metadata.Load() != 1 {
		t.Fatal("metadata reads", metadata.Load())
	}
	for body, want := range map[string]string{
		`{"model":"public","tools":[{"type":"function","function":{"name":"x"}}],"messages":[{"role":"user","content":"x"}]}`: "tools",
		`{"model":"public","messages":[{"role":"tool","content":"x"}]}`:                                                       "role tool",
		`{"model":"public","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x"}}]}]}`:    "image_url",
	} {
		if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 422 || !strings.Contains(got.Body.String(), want) {
			t.Errorf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "missing"
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 422 || !strings.Contains(got.Body.String(), "missing") {
		t.Fatal("unknown model", got.Code, got.Body.String())
	}
}

func TestProviderValidation(t *testing.T) {
	t.Setenv("PROVIDERS_KEY", "x")
	base := func(protocol, url string, auth *config.ProviderAuth, caps ...string) *config.Config {
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "app", Kind: "service_account", SHA256: strings.Repeat("ab", 32), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}), Providers: []config.Provider{{ID: "p", Protocol: protocol, BaseURL: url, APIKeyEnv: "PROVIDERS_KEY", Auth: auth}}, Models: []config.Model{{ID: "m", Capabilities: caps, Targets: []config.Target{{Provider: "p", Model: "x"}}}}}
	}
	project := "12345678-90ab-cdef-1234-567890abcdef"
	wx := "https://us-south.ml.cloud.ibm.com"
	sap := "https://api.ai.prod.eu-central-1.aws.ml.hana.ondemand.com/v2/inference/deployments/d0a1b2c3"
	token := "https://acme.authentication.eu10.hana.ondemand.com/oauth/token"
	triton := func(auth *config.ProviderAuth) *config.Config {
		c := base("triton", "http://localhost:8000", auth)
		c.Providers[0].APIKeyEnv = ""
		return c
	}
	for name, c := range map[string]*config.Config{
		"watsonx":            base("watsonx", wx, &config.ProviderAuth{Type: "ibm_iam", Project: project}),
		"watsonx private":    base("watsonx", "https://private.eu-de.ml.cloud.ibm.com", &config.ProviderAuth{Type: "ibm_iam", Project: project}),
		"watsonx embeddings": base("watsonx", wx, &config.ProviderAuth{Type: "ibm_iam", Project: project}, "embeddings"),
		"sap":                base("sap_ai_core", sap, &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "sb-x!b1|aicore!b5", TokenURL: token}),
		"triton":             triton(&config.ProviderAuth{Type: "none"}),
	} {
		if err := c.Validate(); err != nil {
			t.Errorf("%s rejected: %v", name, err)
		}
	}
	for name, c := range map[string]*config.Config{
		"watsonx bearer":      base("watsonx", wx, nil),
		"watsonx no project":  base("watsonx", wx, &config.ProviderAuth{Type: "ibm_iam"}),
		"watsonx bad project": base("watsonx", wx, &config.ProviderAuth{Type: "ibm_iam", Project: "proj"}),
		"watsonx other host":  base("watsonx", "https://us-south.ml.cloud.ibm.com.evil.example", &config.ProviderAuth{Type: "ibm_iam", Project: project}),
		"watsonx http":        base("watsonx", "http://us-south.ml.cloud.ibm.com", &config.ProviderAuth{Type: "ibm_iam", Project: project}),
		"ibm_iam elsewhere":   base("openai", "https://api.openai.com/v1", &config.ProviderAuth{Type: "ibm_iam", Project: project}),
		"watsonx images":      base("watsonx", wx, &config.ProviderAuth{Type: "ibm_iam", Project: project}, "images"),
		"sap bearer":          base("sap_ai_core", sap, nil),
		"sap no client":       base("sap_ai_core", sap, &config.ProviderAuth{Type: "oauth_client_credentials", TokenURL: token}),
		"sap token host":      base("sap_ai_core", sap, &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "c", TokenURL: "https://evil.example/oauth/token"}),
		"sap token path":      base("sap_ai_core", sap, &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "c", TokenURL: "https://acme.authentication.eu10.hana.ondemand.com/other"}),
		"sap api host":        base("sap_ai_core", "https://evil.example/v2/inference/deployments/d1", &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "c", TokenURL: token}),
		"sap no deployment":   base("sap_ai_core", "https://api.ai.prod.eu-central-1.aws.ml.hana.ondemand.com", &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "c", TokenURL: token}),
		"sap embeddings":      base("sap_ai_core", sap, &config.ProviderAuth{Type: "oauth_client_credentials", ClientID: "c", TokenURL: token}, "embeddings"),
		"project elsewhere":   triton(&config.ProviderAuth{Type: "none", Project: project}),
		"client_id elsewhere": triton(&config.ProviderAuth{Type: "none", ClientID: "c"}),
		"triton embeddings":   func() *config.Config { c := triton(nil); c.Models[0].Capabilities = []string{"embeddings"}; return c }(),
		"triton path override": func() *config.Config {
			c := triton(nil)
			c.Models[0].Targets[0].Paths = map[string]string{"chat": "/x"}
			return c
		}(),
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func callEmbeddings(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
