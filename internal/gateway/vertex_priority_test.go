package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// priorityVertex answers generateContent, streamGenerateContent and
// :predict like Vertex AI and records the priority headers of each call.
// A call that asked for Priority PayGo reports ON_DEMAND_PRIORITY, as the
// real service did on 2026-11-29 (global, us and eu).
func priorityVertex(t *testing.T) (*httptest.Server, func() []http.Header) {
	t.Helper()
	var mu sync.Mutex
	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		h := http.Header{}
		for _, name := range []string{vertexRequestTypeHeader, vertexSharedRequestTypeHeader} {
			if v := r.Header.Values(name); len(v) > 0 {
				h[http.CanonicalHeaderKey(name)] = v
			}
		}
		h.Set("X-Test-Path", r.URL.Path)
		mu.Lock()
		seen = append(seen, h)
		mu.Unlock()
		traffic := "ON_DEMAND"
		if r.Header.Get(vertexSharedRequestTypeHeader) == "priority" {
			traffic = "ON_DEMAND_PRIORITY"
		}
		usage := `{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5,"trafficType":"` + traffic + `"}`
		switch {
		case strings.HasSuffix(r.URL.Path, ":predict"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"predictions":[{"embeddings":{"values":[0.1,0.2],"statistics":{"token_count":2,"truncated":false}}}]}`)
		case strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]}}],"usageMetadata":{"trafficType":"`+traffic+`"},"modelVersion":"gemini-3.5-flash-lite"}`+"\r\n\r\n")
			_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"."}]},"finishReason":"STOP"}],"usageMetadata":`+usage+`,"modelVersion":"gemini-3.5-flash-lite"}`+"\r\n\r\n")
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"usageMetadata":`+usage+`,"modelVersion":"gemini-3.5-flash-lite"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
}

func setPriority(s *Server, flag bool, mode string, fixed map[string]string) {
	editLiveConfig(s, func(c *config.Config) {
		c.Features["vertex_priority_paygo"] = flag
		c.Providers[0].PriorityPayGo = mode
		c.Providers[0].Headers = fixed
	})
}

// The priority headers go on generateContent calls of a
// connection that sets priority_paygo, only with the flag on, never on
// :predict; provisioned_first sends the shared request type alone, and the
// gateway's names win over a fixed header of the connection.
func TestVertexPriorityPayGoHeaders(t *testing.T) {
	upstream, calls := priorityVertex(t)
	s := vertexServer(t, upstream.URL, "", "gemini-3.5-flash-lite")
	chat := func() {
		t.Helper()
		if got := chatJSON(s, `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"Reply OK."}]}`); got.Code != 200 {
			t.Fatalf("chat %d %s", got.Code, got.Body.String())
		}
	}
	want := func(name, requestType, shared string) {
		t.Helper()
		c := calls()
		if len(c) != 1 {
			t.Fatalf("%s: %d calls", name, len(c))
		}
		if got := c[0].Get(vertexRequestTypeHeader); got != requestType {
			t.Errorf("%s: %s %q", name, vertexRequestTypeHeader, got)
		}
		if got := c[0].Get(vertexSharedRequestTypeHeader); got != shared {
			t.Errorf("%s: %s %q", name, vertexSharedRequestTypeHeader, got)
		}
		if len(c[0].Values(vertexSharedRequestTypeHeader)) > 1 {
			t.Errorf("%s: header sent twice", name)
		}
	}

	setPriority(s, false, config.PriorityPayGoOn, nil)
	chat()
	want("flag off", "", "")

	setPriority(s, true, "", nil)
	chat()
	want("no mode", "", "")

	setPriority(s, true, config.PriorityPayGoOn, nil)
	chat()
	want("on", "shared", "priority")

	stream := chatJSON(s, `{"model":"public","stream":true,"stream_options":{"include_usage":true},"max_tokens":8,"messages":[{"role":"user","content":"Reply OK."}]}`)
	if stream.Code != 200 || !strings.HasSuffix(strings.TrimSpace(stream.Body.String()), "data: [DONE]") {
		t.Fatalf("stream %d %s", stream.Code, stream.Body.String())
	}
	want("on, stream", "shared", "priority")

	setPriority(s, true, config.PriorityPayGoProvisionedFirst, map[string]string{vertexRequestTypeHeader: "dedicated", vertexSharedRequestTypeHeader: "flex"})
	chat()
	want("provisioned first over fixed headers", "", "priority")

	setPriority(s, true, config.PriorityPayGoOn, map[string]string{vertexSharedRequestTypeHeader: "flex"})
	chat()
	want("on over a fixed header", "shared", "priority")
}

func TestVertexPriorityPayGoSkipsEmbeddings(t *testing.T) {
	upstream, calls := priorityVertex(t)
	s := vertexServer(t, upstream.URL, "embeddings", "gemini-embedding-001")
	setPriority(s, true, config.PriorityPayGoOn, nil)
	got := embed(s, `{"model":"public","input":"hello"}`)
	if got.Code != 200 {
		t.Fatalf("embeddings %d %s", got.Code, got.Body.String())
	}
	c := calls()
	if len(c) != 1 || !strings.HasSuffix(c[0].Get("X-Test-Path"), ":predict") || c[0].Get(vertexSharedRequestTypeHeader) != "" || c[0].Get(vertexRequestTypeHeader) != "" {
		t.Fatalf("calls %v", c)
	}
}

func TestVertexGenerationPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/models/gemini-3.5-flash-lite:generateContent":               true,
		"/models/gemini-3.5-flash-lite:streamGenerateContent?alt=sse": true,
		"/models/gemini-embedding-001:predict":                        false,
		"/models/gemini-3.5-flash-lite:countTokens":                   false,
		"/models/gemini-3.5-flash-lite:generateContent/../x:predict":  false,
	} {
		if got := vertexGenerationPath(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	for _, p := range []config.Provider{
		{Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta", PriorityPayGo: config.PriorityPayGoOn},
		{Protocol: "openai", BaseURL: "https://aiplatform.googleapis.com/v1/projects/p1-lab/locations/global/endpoints/openapi", PriorityPayGo: config.PriorityPayGoOn, Auth: &config.ProviderAuth{Type: "gcp_adc"}},
	} {
		if mode := vertexPriorityMode(&config.Config{Features: map[string]bool{"vertex_priority_paygo": true}}, &p); mode != config.PriorityPayGoOff {
			t.Errorf("%s: %s", p.BaseURL, mode)
		}
	}
}

// A us or eu connection is priced like any other Vertex AI
// location: its base URL fills the vertex_ai preset's template.
func TestVertexMultiRegionConnectionPreset(t *testing.T) {
	for _, base := range []string{
		"https://aiplatform.us.rep.googleapis.com/v1/projects/lab-project/locations/us/publishers/google",
		"https://aiplatform.eu.rep.googleapis.com/v1/projects/lab-project/locations/eu/publishers/google",
	} {
		for _, named := range []string{"vertex_ai", ""} {
			preset, ok := connectionPreset(config.Provider{Protocol: "gemini", Preset: named, BaseURL: base, Auth: &config.ProviderAuth{Type: "gcp_adc"}})
			if !ok || preset.ID != "vertex_ai" {
				t.Errorf("%s (preset %q): %q %v", base, named, preset.ID, ok)
			}
		}
	}
	if got := templateMatchURL("https://aiplatform.us.rep.googleapis.com.evil.example/v1"); got != "https://aiplatform.us.rep.googleapis.com.evil.example/v1" {
		t.Errorf("lookalike rewritten: %s", got)
	}
}
