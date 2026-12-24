package gateway

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// fakeBedrockEmbeddings checks the SigV4 signature like the real service and
// answers Titan (one text, vector derived from its length) and Cohere (a
// batch, vector derived from each text) with the token count header.
func fakeBedrockEmbeddings(t *testing.T, throttleTitanText string) (*httptest.Server, func() []string, *atomic.Int64) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		cloudauth.SignV4(check, body, cloudauth.AWSCredentials{AccessKeyID: "ASIA", SecretAccessKey: "s", SessionToken: "tok"}, "us-east-1", "bedrock", at)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") {
			w.WriteHeader(403)
			return
		}
		calls.Add(1)
		mu.Lock()
		bodies = append(bodies, r.URL.EscapedPath()+" "+string(body))
		mu.Unlock()
		var in struct {
			InputText string   `json:"inputText"`
			Texts     []string `json:"texts"`
		}
		json.Unmarshal(body, &in)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "titan") {
			if in.InputText == throttleTitanText {
				w.WriteHeader(429)
				w.Write([]byte(`{"message":"Too many requests"}`))
				return
			}
			w.Header().Set("X-Amzn-Bedrock-Input-Token-Count", "3")
			json.NewEncoder(w).Encode(map[string]any{"embedding": []float64{float64(len(in.InputText)), 0.5}, "inputTextTokenCount": 3})
			return
		}
		vectors := make([][]float64, len(in.Texts))
		for i, text := range in.Texts {
			vectors[i] = []float64{float64(len(text)), 0.25}
		}
		w.Header().Set("X-Amzn-Bedrock-Input-Token-Count", "10")
		json.NewEncoder(w).Encode(map[string]any{"id": "x", "response_type": "embeddings_by_type", "embeddings": map[string]any{"float": vectors}})
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}, &calls
}

func bedrockEmbeddingServer(t *testing.T, upstream, model string) *Server {
	t.Helper()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(agent.Close)
	s := fixture(t, upstream)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv = "bedrock", ""
	p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
	c.Models[0].Targets[0].Model = model
	addTestTextPrices(c, p.ID, model)
	c.Models[0].Capabilities = []string{"embeddings"}
	env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	return s
}

func embed(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

type embeddingsResponse struct {
	Data []struct {
		Index     int             `json:"index"`
		Embedding json.RawMessage `json:"embedding"`
	} `json:"data"`
	Model string `json:"model"`
	Usage struct {
		Prompt int `json:"prompt_tokens"`
	} `json:"usage"`
}

func TestBedrockTitanEmbeddingsKeepOrderAndUsage(t *testing.T) {
	upstream, recorded, _ := fakeBedrockEmbeddings(t, "")
	s := bedrockEmbeddingServer(t, upstream.URL, "amazon.titan-embed-text-v2:0")
	inputs := []string{"a", "bb", "ccc", "dddd", "eeeee", "ffffff", "ggggggg", "hhhhhhhh", "iiiiiiiii", "jjjjjjjjjj"}
	raw, _ := json.Marshal(map[string]any{"model": "public", "input": inputs, "dimensions": 512})
	got := embed(s, string(raw))
	bodies := recorded()
	if got.Code != 200 || len(bodies) != len(inputs) {
		t.Fatalf("status %d after %d calls, want %d: %s", got.Code, len(bodies), len(inputs), got.Body.String())
	}
	var out embeddingsResponse
	json.Unmarshal(got.Body.Bytes(), &out)
	if len(out.Data) != len(inputs) || out.Usage.Prompt != 3*len(inputs) || out.Model != "public" {
		t.Fatalf("response %s", got.Body.String())
	}
	// Calls run in parallel; each vector must still land at its input's index.
	for i, d := range out.Data {
		var v []float64
		json.Unmarshal(d.Embedding, &v)
		if d.Index != i || len(v) != 2 || v[0] != float64(len(inputs[i])) {
			t.Fatalf("item %d: index %d vector %v", i, d.Index, v)
		}
	}
	if !strings.Contains(bodies[0], "/model/amazon.titan-embed-text-v2:0/invoke") || !strings.Contains(bodies[0], `"dimensions":512`) {
		t.Fatalf("titan request %s", bodies[0])
	}
}

func TestBedrockCohereEmbeddingsBatchAndBase64(t *testing.T) {
	upstream, recorded, calls := fakeBedrockEmbeddings(t, "")
	s := bedrockEmbeddingServer(t, upstream.URL, "cohere.embed-multilingual-v3")
	inputs := make([]string, 100)
	for i := range inputs {
		inputs[i] = strings.Repeat("x", i+1)
	}
	raw, _ := json.Marshal(map[string]any{"model": "public", "input": inputs, "input_type": "search_query", "encoding_format": "base64"})
	got := embed(s, string(raw))
	bodies := recorded()
	if got.Code != 200 || calls.Load() != 2 || len(bodies) != 2 {
		t.Fatalf("status %d after %d calls: %s", got.Code, calls.Load(), got.Body.String())
	}
	if !strings.Contains(bodies[0], `"input_type":"search_query"`) || strings.Count(bodies[0], `"x`) != 96 {
		t.Fatalf("first batch must carry 96 texts and the input type: %.200s", bodies[0])
	}
	var out embeddingsResponse
	json.Unmarshal(got.Body.Bytes(), &out)
	if len(out.Data) != 100 || out.Usage.Prompt != 20 {
		t.Fatalf("items %d usage %d", len(out.Data), out.Usage.Prompt)
	}
	// base64 is little-endian float32, the OpenAI encoding.
	var encoded string
	json.Unmarshal(out.Data[99].Embedding, &encoded)
	buf, _ := base64.StdEncoding.DecodeString(encoded)
	if len(buf) != 8 || math.Float32frombits(binary.LittleEndian.Uint32(buf)) != 100 || math.Float32frombits(binary.LittleEndian.Uint32(buf[4:])) != 0.25 {
		t.Fatalf("base64 vector %v", buf)
	}
}

func TestBedrockCohereV4OutputDimension(t *testing.T) {
	upstream, recorded, _ := fakeBedrockEmbeddings(t, "")
	s := bedrockEmbeddingServer(t, upstream.URL, "cohere.embed-v4:0")
	got := embed(s, `{"model":"public","input":"x","dimensions":1536}`)
	bodies := recorded()
	if got.Code != 200 || len(bodies) != 1 {
		t.Fatalf("status %d after %d calls, want one: %s", got.Code, len(bodies), got.Body.String())
	}
	if !strings.Contains(bodies[0], `"output_dimension":1536`) {
		t.Fatalf("cohere request %s", bodies[0])
	}
	if got := embed(s, `{"model":"public","input":"x","dimensions":2048}`); got.Code != 422 || len(recorded()) != 1 {
		t.Fatalf("invalid v4 dimension returned %d after %d calls: %s", got.Code, len(recorded()), got.Body.String())
	}
}

func TestBedrockEmbeddingsRefuseBeforePayingAndPassThrottling(t *testing.T) {
	upstream, _, calls := fakeBedrockEmbeddings(t, "slow down")
	s := bedrockEmbeddingServer(t, upstream.URL, "cohere.embed-english-v3")
	for _, body := range []string{
		`{"model":"public","input":"x","dimensions":256}`,
		`{"model":"public","input":[1,2,3]}`,
		`{"model":"public","input":"x","encoding_format":"int8"}`,
		`{"model":"public","input":"x","input_type":"poetry"}`,
		`{"model":"public","input":""}`,
	} {
		if got := embed(s, body); got.Code != 422 {
			t.Fatalf("%s: status %d %s", body, got.Code, got.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("refused requests reached Bedrock %d times", calls.Load())
	}
	// One throttled text in a Titan batch: the client sees the 429, not a
	// list with a hole.
	s = bedrockEmbeddingServer(t, upstream.URL, "amazon.titan-embed-text-v2:0")
	got := embed(s, `{"model":"public","input":["ok","slow down","fine"]}`)
	if got.Code != 429 || strings.Contains(got.Body.String(), `"data"`) {
		t.Fatalf("throttling = %d %s", got.Code, got.Body.String())
	}
}

func TestBedrockEmbeddingModelsValidatedAtConfig(t *testing.T) {
	for model, ok := range map[string]bool{
		"amazon.titan-embed-text-v2:0":    true,
		"us.cohere.embed-multilingual-v3": true,
		"cohere.embed-v4:0":               true,
		"amazon.titan-embed-image-v1":     false,
		"anthropic.claude-haiku-4-5:0":    false,
	} {
		if (config.BedrockEmbeddingFamily(model) != "") != ok {
			t.Fatalf("%s: family %q", model, config.BedrockEmbeddingFamily(model))
		}
	}
}
