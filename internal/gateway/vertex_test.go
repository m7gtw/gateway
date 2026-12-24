package gateway

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

const vertexTestBase = "/v1/projects/lab-project/locations/global/publishers/google"

// vertexOpenAITestBase is Vertex AI's OpenAI-compatible endpoint in a
// region, where partner model batches run.
const vertexOpenAITestBase = "/v1/projects/lab-project/locations/us-central1/endpoints/openapi"

// googleADC points Application Default Credentials at a fake token
// endpoint that issues "vertex-token" for a service account.
func googleADC(t *testing.T) {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("assertion") == "" {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "vertex-token", "expires_in": 3600, "token_type": "Bearer"})
	}))
	t.Cleanup(tokens.Close)
	file := filepath.Join(t.TempDir(), "sa.json")
	sa, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "gw@lab.iam.gserviceaccount.com", "private_key": string(pemKey), "private_key_id": "k1", "token_uri": tokens.URL, "project_id": "lab-project"})
	os.WriteFile(file, sa, 0o600)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
}

type vertexCall struct {
	path string
	body map[string]any
}

// fakeVertex answers like Vertex AI: only the Google token, only under the
// publisher path; generateContent like Gemini and :predict for embeddings.
func fakeVertex(t *testing.T, predictStatus int) (*httptest.Server, func() []vertexCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []vertexCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer vertex-token" || r.Header.Get("x-goog-api-key") != "" || !strings.HasPrefix(r.URL.Path, vertexTestBase+"/models/") {
			w.WriteHeader(401)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(raw, &body)
		mu.Lock()
		calls = append(calls, vertexCall{r.URL.RequestURI(), body})
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, ":predict"):
			if predictStatus != 200 {
				w.WriteHeader(predictStatus)
				io.WriteString(w, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`)
				return
			}
			var preds []any
			for _, in := range body["instances"].([]any) {
				text := in.(map[string]any)["content"].(string)
				preds = append(preds, map[string]any{"embeddings": map[string]any{"values": []float64{float64(len(text)), 0.5}, "statistics": map[string]any{"token_count": 2, "truncated": false}}})
			}
			json.NewEncoder(w).Encode(map[string]any{"predictions": preds})
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			for _, chunk := range []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"Re"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"cife"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":2}}`,
			} {
				io.WriteString(w, "data: "+chunk+"\r\n\r\n")
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(string(raw), "functionResponse") {
				io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"Ensolarado."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3}}`)
				return
			}
			if strings.Contains(string(raw), "functionDeclarations") {
				io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"weather","args":{"city":"Recife"}},"thoughtSignature":"VSIG"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`)
				return
			}
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"Oi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []vertexCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]vertexCall(nil), calls...)
	}
}

func vertexServer(t *testing.T, upstream, capability, model string) *Server {
	t.Helper()
	googleADC(t)
	s := fixture(t, upstream+vertexTestBase)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv, p.Auth = "gemini", "", &config.ProviderAuth{Type: "gcp_adc"}
	c.Models[0].Targets[0].Model = model
	addTestTextPrices(c, c.Providers[0].ID, model)
	if capability != "" {
		c.Models[0].Capabilities = []string{capability}
	}
	return s
}

func TestVertexChatUsesGoogleTokenAndPublisherPath(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "", "gemini-3.5-flash-lite")
	got := chatJSON(s, `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"oi"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Oi"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":4`) {
		t.Fatalf("chat %d %s", got.Code, got.Body.String())
	}
	// The version lives in the publisher path: no /v1beta is appended, and
	// the key of the client never reaches Google.
	if c := calls(); len(c) != 1 || c[0].path != vertexTestBase+"/models/gemini-3.5-flash-lite:generateContent" {
		t.Fatalf("calls %+v", c)
	}
	stream := chatJSON(s, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"capital?"}]}`)
	out := stream.Body.String()
	if stream.Code != 200 || !strings.Contains(out, `"content":"Re"`) || !strings.Contains(out, `"content":"cife"`) || !strings.Contains(out, `"completion_tokens":2`) || !strings.HasSuffix(strings.TrimSpace(out), "data: [DONE]") {
		t.Fatalf("stream %d %s", stream.Code, out)
	}
	if c := calls(); c[1].path != vertexTestBase+"/models/gemini-3.5-flash-lite:streamGenerateContent?alt=sse" {
		t.Fatalf("stream path %s", c[1].path)
	}
}

func TestVertexChatToolRoundTrip(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "", "gemini-3.5-flash-lite")
	tools := `[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
	first := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"user","content":"Tempo em Recife?"}]}`)
	var out struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	json.Unmarshal(first.Body.Bytes(), &out)
	if first.Code != 200 || out.Choices[0].Finish != "tool_calls" || out.Choices[0].Message.ToolCalls[0].Function.Arguments != `{"city":"Recife"}` {
		t.Fatalf("first %d %s", first.Code, first.Body.String())
	}
	id := out.Choices[0].Message.ToolCalls[0].ID
	second := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"user","content":"Tempo em Recife?"},{"role":"assistant","content":null,"tool_calls":[{"id":"`+id+`","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]},{"role":"tool","tool_call_id":"`+id+`","content":"{\"temp\":29}"}]}`)
	if second.Code != 200 || !strings.Contains(second.Body.String(), "Ensolarado.") {
		t.Fatalf("second %d %s", second.Code, second.Body.String())
	}
	if req, _ := json.Marshal(calls()[1].body); !strings.Contains(string(req), `"thoughtSignature":"VSIG"`) {
		t.Fatalf("signature not replayed %s", req)
	}
}

func TestVertexNativeGenerateContentRoute(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "generate_content", "gemini-3.5-flash-lite")
	c := s.config.Load()
	c.Models[0].ID = "gemini-3.5-flash-lite"
	c.Keys[0].AllowedModels = []string{"gemini-3.5-flash-lite"}
	c.Features["gemini_generate_content"] = true
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-3.5-flash-lite:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"oi"}]}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	got := httptest.NewRecorder()
	s.Handler().ServeHTTP(got, r)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"text":"Oi"`) {
		t.Fatalf("native %d %s", got.Code, got.Body.String())
	}
	if cs := calls(); len(cs) != 1 || cs[0].path != vertexTestBase+"/models/gemini-3.5-flash-lite:generateContent" {
		t.Fatalf("calls %+v", cs)
	}
}

func TestVertexEmbeddingsBatchOrderUsageAndOptions(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "embeddings", "gemini-embedding-001")
	inputs := make([]string, 251)
	for i := range inputs {
		inputs[i] = strings.Repeat("x", i+1)
	}
	raw, _ := json.Marshal(map[string]any{"model": "public", "input": inputs, "dimensions": 8, "input_type": "RETRIEVAL_DOCUMENT"})
	got := embed(s, string(raw))
	var resp embeddingsResponse
	json.Unmarshal(got.Body.Bytes(), &resp)
	if got.Code != 200 || len(resp.Data) != 251 || resp.Model != "public" || resp.Usage.Prompt != 502 {
		t.Fatalf("embeddings %d %+v", got.Code, resp.Usage)
	}
	for i, d := range resp.Data {
		var v []float64
		json.Unmarshal(d.Embedding, &v)
		if d.Index != i || v[0] != float64(i+1) {
			t.Fatalf("order broken at %d: %+v", i, d)
		}
	}
	// Vertex takes a single input text per gemini-embedding request.
	cs := calls()
	if len(cs) != 251 || cs[0].path != vertexTestBase+"/models/gemini-embedding-001:predict" {
		t.Fatalf("batches %d", len(cs))
	}
	for _, c := range cs {
		if len(c.body["instances"].([]any)) != 1 {
			t.Fatalf("a gemini-embedding call carried %d instances", len(c.body["instances"].([]any)))
		}
	}
	params := cs[0].body["parameters"].(map[string]any)
	instance := cs[0].body["instances"].([]any)[0].(map[string]any)
	if params["outputDimensionality"] != float64(8) || params["autoTruncate"] != false || instance["task_type"] != "RETRIEVAL_DOCUMENT" {
		t.Fatalf("predict body %+v", cs[0].body)
	}
	// base64 is little-endian float32, as the OpenAI SDKs decode it.
	got = embed(s, `{"model":"public","input":"abc","encoding_format":"base64"}`)
	json.Unmarshal(got.Body.Bytes(), &resp)
	var encoded string
	json.Unmarshal(resp.Data[0].Embedding, &encoded)
	buf, _ := base64.StdEncoding.DecodeString(encoded)
	if got.Code != 200 || len(buf) != 8 || math.Float32frombits(binary.LittleEndian.Uint32(buf)) != 3 {
		t.Fatalf("base64 %d %s", got.Code, got.Body.String())
	}
}

func TestVertexEmbeddingsRefuseBeforePayingAndPassErrors(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "embeddings", "text-embedding-005")
	for _, body := range []string{
		`{"model":"public","input":[[1,2,3]]}`,
		`{"model":"public","input":[]}`,
		`{"model":"public","input":["ok",""]}`,
		`{"model":"public","input":"x","dimensions":0}`,
		`{"model":"public","input":"x","encoding_format":"int8"}`,
		`{"model":"public","input":"x","input_type":"search_query"}`,
		`{"model":"public","input":"x","truncate":"END"}`,
	} {
		if got := embed(s, body); got.Code != 422 {
			t.Fatalf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	// The refusal names the reason, not a generic size error.
	if got := embed(s, `{"model":"public","input":[[1,2,3]]}`); !strings.Contains(got.Body.String(), "token arrays") {
		t.Fatalf("token array refusal %s", got.Body.String())
	}
	if len(calls()) != 0 {
		t.Fatal("refused requests reached Vertex")
	}
	throttled, throttledCalls := fakeVertex(t, 429)
	s = vertexServer(t, throttled.URL, "embeddings", "text-embedding-005")
	if got := embed(s, `{"model":"public","input":"x"}`); got.Code != 429 || !strings.Contains(got.Body.String(), "RESOURCE_EXHAUSTED") {
		t.Fatalf("throttle %d %s", got.Code, got.Body.String())
	}
	if len(throttledCalls()) != 1 {
		t.Fatal("throttled batch retried")
	}
}

func TestVertexHasNoModelListing(t *testing.T) {
	p := &config.Provider{ID: "v", Protocol: "gemini", BaseURL: "https://aiplatform.googleapis.com" + vertexTestBase, Auth: &config.ProviderAuth{Type: "gcp_adc"}}
	if _, _, err := discoveryTarget(p); err != errDiscoveryUnsupported {
		t.Fatal("vertex gemini discovery", err)
	}
}

func TestVertexPresetTemplateMatchesRegionalAndGlobalHosts(t *testing.T) {
	preset, _ := config.LookupProviderPreset("vertex_ai")
	for _, base := range []string{"https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/publishers/google", "https://aiplatform.googleapis.com/v1/projects/p/locations/global/publishers/google"} {
		if !templateHost(preset.BaseURL).MatchString(base) {
			t.Fatal("template host", base)
		}
	}
	if templateHost(preset.BaseURL).MatchString("https://aiplatform.googleapis.com.evil.example/v1") {
		t.Fatal("lookalike matched")
	}
	// The global host is priced with or without the preset named (it was
	// rate_unavailable without it on the real API, 2026-11-29), and the
	// embedding models are read where the cost map files them.
	cfg := &config.Config{Features: map[string]bool{"price_source_cost_map": true}}
	global := "https://aiplatform.googleapis.com/v1/projects/p/locations/global/publishers/google"
	for _, named := range []string{"vertex_ai", ""} {
		refs := pricingSources(cfg, config.Provider{ID: "v", Preset: named, Protocol: "gemini", BaseURL: global, Auth: &config.ProviderAuth{Type: "gcp_adc"}})
		if len(refs) != 2 || refs[0].Provider != "vertex_ai-language-models" || refs[1].Provider != vertexEmbeddingCostMap {
			t.Fatalf("preset %q: pricing refs %+v", named, refs)
		}
	}
	for _, base := range []string{
		"https://aiplatform.googleapis.com/v1/projects/p/locations/us-central1/publishers/google",
		"https://aiplatform.googleapis.com.evil.example/v1/projects/p/locations/global/publishers/google",
		"https://aiplatform.googleapis.com/v1/projects/p/locations/global/publishers/google/extra",
	} {
		if refs := pricingSources(cfg, config.Provider{ID: "v", Protocol: "gemini", BaseURL: base}); len(refs) != 0 {
			t.Errorf("%s priced as Vertex AI: %+v", base, refs)
		}
	}
	// Only the token-billed gemini-embedding models are read under the
	// embedding key: text-embedding-* bill per character.
	snapshot := catalogSnapshot{Models: []catalogModel{
		{ID: "gemini-embedding-001", Provider: vertexEmbeddingCostMap},
		{ID: "text-embedding-005", Provider: vertexEmbeddingCostMap},
	}}
	ref := priceRef{Source: "cost_map", Provider: vertexEmbeddingCostMap}
	if _, ok := findCatalogModel(snapshot, ref, "gemini-embedding-001"); !ok {
		t.Fatal("gemini-embedding-001 not found under the embedding key")
	}
	if _, ok := findCatalogModel(snapshot, ref, "text-embedding-005"); ok {
		t.Fatal("a character-billed model was read at a token price")
	}
}

// Other Vertex embedding models still take batches of up to 250 inputs.
func TestVertexTextEmbeddingsBatch(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "embeddings", "text-embedding-005")
	inputs := make([]string, 251)
	for i := range inputs {
		inputs[i] = "x"
	}
	raw, _ := json.Marshal(map[string]any{"model": "public", "input": inputs})
	if got := embed(s, string(raw)); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	cs := calls()
	if len(cs) != 2 || len(cs[0].body["instances"].([]any)) != 250 || len(cs[1].body["instances"].([]any)) != 1 {
		t.Fatalf("batches %d", len(cs))
	}
}
