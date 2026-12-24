package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// Chat to a SageMaker endpoint, signed for the sagemaker service,
// with the body the container's Messages API expects and its own SSE relayed.
func TestSageMakerEndToEndSigned(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	defer agent.Close()
	var paths, bodies []string
	mode := "ok"
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
		at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		cloudauth.SignV4(check, body, cloudauth.AWSCredentials{AccessKeyID: "ASIA", SecretAccessKey: "s", SessionToken: "tok"}, "us-east-1", "sagemaker", at)
		if check.Header.Get("Authorization") != r.Header.Get("Authorization") {
			w.WriteHeader(403)
			w.Write([]byte(`{"message":"signature mismatch"}`))
			return
		}
		paths, bodies = append(paths, r.URL.EscapedPath()), append(bodies, string(body))
		if strings.HasSuffix(r.URL.Path, "/invocations-response-stream") {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			w.Write(eventFrame("PayloadPart", `data: {"model":"/opt/ml/model","choices":[{"index":0,"de`))
			w.Write(eventFrame("PayloadPart", `lta":{"content":"Li"}}]}`+"\n\n"))
			w.Write(eventFrame("PayloadPart", `{"Bytes":"`+base64.StdEncoding.EncodeToString([]byte(`data: {"choices":[{"index":0,"delta":{"content":"ma"}}]}`+"\n\n"))+`"}`))
			// Other events carry nothing to relay.
			w.Write(eventFrame("Metadata", `{"internal":"not for the client"}`))
			if mode == "done" {
				w.Write(eventFrame("PayloadPart", "data: [DO"))
				w.Write(eventFrame("PayloadPart", "NE]\n\n"))
			}
			if mode == "tail" {
				w.Write(eventFrame("PayloadPart", `data: {"choices":[{"index":0,"delta":{"content":"!"}}]}`))
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if mode == "raw" {
			w.Write([]byte(`[{"generated_text":"Lima"}]`))
			return
		}
		if mode == "empty" {
			w.Write([]byte(`{"choices":[]}`))
			return
		}
		w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"/opt/ml/model","choices":[{"index":0,"message":{"role":"assistant","content":"Lima"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`))
	}))
	defer endpoint.Close()
	s := fixture(t, endpoint.URL)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.APIKeyEnv = "sagemaker", ""
	p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
	c.Models[0].Targets[0].Model = "qwen-chat-01"
	addTestTextPrices(c, c.Providers[0].ID, c.Models[0].Targets[0].Model)
	s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string {
		return map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}[k]
	}}
	got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","max_tokens":20,"messages":[{"role":"user","content":"Capital of Peru?"}]}`)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"content":"Lima"`) || !strings.Contains(got.Body.String(), `"model":"public"`) || !strings.Contains(got.Body.String(), `"prompt_tokens":9`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if len(paths) != 1 || len(bodies) != 1 || paths[0] != "/endpoints/qwen-chat-01/invocations" || strings.Contains(bodies[0], `"model"`) || !strings.Contains(bodies[0], `"max_tokens":20`) {
		t.Fatal("request", paths, bodies)
	}
	got = call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"Capital of Peru?"}]}`)
	if strings.Contains(got.Body.String(), "not for the client") {
		t.Fatal("a non-payload event was relayed", got.Body.String())
	}
	if got.Code != 200 || got.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(got.Body.String(), `"content":"Li"`) || !strings.Contains(got.Body.String(), `"content":"ma"`) || strings.Count(got.Body.String(), "[DONE]") != 1 || strings.Contains(got.Body.String(), "/opt/ml/model") || strings.Count(got.Body.String(), `"model":"public"`) != 2 {
		t.Fatal("stream", got.Code, got.Body.String())
	}
	if paths[1] != "/endpoints/qwen-chat-01/invocations-response-stream" {
		t.Fatal("stream path", paths)
	}
	// A [DONE] split across two parts is not sent twice.
	mode = "done"
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`); strings.Count(got.Body.String(), "[DONE]") != 1 {
		t.Fatal("split done", got.Body.String())
	}
	// A last line without a newline still reaches the client.
	mode = "tail"
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`); !strings.Contains(got.Body.String(), `"content":"!"`) || strings.Count(got.Body.String(), "[DONE]") != 1 {
		t.Fatal("trailing line", got.Body.String())
	}
	// A container without the Messages API, or with no choice, is a bad
	// gateway, not a 200.
	for _, mode = range []string{"raw", "empty"} {
		if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 502 {
			t.Fatal(mode, got.Code, got.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "bad/name"
	addTestTextPrices(c, c.Providers[0].ID, c.Models[0].Targets[0].Model)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"x"}]}`); got.Code != 422 {
		t.Fatal("bad endpoint name", got.Code)
	}
}

func TestSageMakerStreamEndsAndReportsExceptions(t *testing.T) {
	var out strings.Builder
	if err := relaySageMakerStream(strings.NewReader(string(eventFrame("PayloadPart", "data: {}\n\n"))), &out, "alias"); err != nil || out.String() != "data: {\"model\":\"alias\"}\n\ndata: [DONE]\n\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	raw := exceptionFrame("ModelStreamError", "container crashed")
	out.Reset()
	if err := relaySageMakerStream(strings.NewReader(string(raw)), &out, "alias"); err != nil || !strings.Contains(out.String(), `"type":"ModelStreamError"`) || !strings.Contains(out.String(), "container crashed") || strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("%v %q", err, out.String())
	}
}

func TestSageMakerProviderValidation(t *testing.T) {
	base := func(url string, auth *config.ProviderAuth, capability string) *config.Config {
		m := config.Model{ID: "m", Targets: []config.Target{{Provider: "p", Model: "ep"}}}
		if capability != "" {
			m.Capabilities = []string{capability}
		}
		return &config.Config{Version: 1, Features: map[string]bool{}, Keys: gatewaytest.BootstrapKeys(config.Key{ID: "k", Principal: "app", Kind: "service_account", SHA256: strings.Repeat("ab", 32), AllowedModels: []string{"m"}, Scopes: []string{"route:*"}}), Providers: []config.Provider{{ID: "p", Protocol: "sagemaker", BaseURL: url, Auth: auth}}, Models: []config.Model{m}}
	}
	t.Setenv("SAGEMAKER_KEY", "not-a-sigv4-credential")
	sig := func(region, service string) *config.ProviderAuth {
		return &config.ProviderAuth{Type: "aws_sigv4", Region: region, Service: service, Credential: "cli"}
	}
	if err := base("https://runtime.sagemaker.us-east-1.amazonaws.com", sig("us-east-1", ""), "").Validate(); err != nil {
		t.Fatal("valid sagemaker rejected", err)
	}
	for name, c := range map[string]*config.Config{
		"bedrock host":    base("https://bedrock-runtime.us-east-1.amazonaws.com", sig("us-east-1", ""), ""),
		"region mismatch": base("https://runtime.sagemaker.us-east-1.amazonaws.com", sig("eu-west-1", ""), ""),
		"bedrock service": base("https://runtime.sagemaker.us-east-1.amazonaws.com", sig("us-east-1", "bedrock"), ""),
		"static key": func() *config.Config {
			c := base("https://runtime.sagemaker.us-east-1.amazonaws.com", nil, "")
			c.Providers[0].APIKeyEnv = "SAGEMAKER_KEY"
			return c
		}(),
		"lookalike host":   base("https://runtime.sagemaker.us-east-1.amazonaws.com.evil.example", sig("us-east-1", ""), ""),
		"embeddings":       base("https://runtime.sagemaker.us-east-1.amazonaws.com", sig("us-east-1", ""), "embeddings"),
		"path in base url": base("https://runtime.sagemaker.us-east-1.amazonaws.com/endpoints", sig("us-east-1", ""), ""),
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A Bedrock provider still cannot sign for SageMaker.
	b := base("https://runtime.sagemaker.us-east-1.amazonaws.com", sig("us-east-1", ""), "")
	b.Providers[0].Protocol = "bedrock"
	if b.Validate() == nil {
		t.Error("bedrock signing for sagemaker accepted")
	}
}

// exceptionFrame is eventFrame for an AWS event stream exception.
func exceptionFrame(exceptionType, payload string) []byte {
	var headers bytes.Buffer
	for _, kv := range [][2]string{{":exception-type", exceptionType}, {":content-type", "application/json"}, {":message-type", "exception"}} {
		headers.WriteByte(byte(len(kv[0])))
		headers.WriteString(kv[0])
		headers.WriteByte(7)
		binary.Write(&headers, binary.BigEndian, uint16(len(kv[1])))
		headers.WriteString(kv[1])
	}
	var msg bytes.Buffer
	binary.Write(&msg, binary.BigEndian, uint32(12+headers.Len()+len(payload)+4))
	binary.Write(&msg, binary.BigEndian, uint32(headers.Len()))
	binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	msg.Write(headers.Bytes())
	msg.WriteString(payload)
	binary.Write(&msg, binary.BigEndian, crc32.ChecksumIEEE(msg.Bytes()))
	return msg.Bytes()
}
