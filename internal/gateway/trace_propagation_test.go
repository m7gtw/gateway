package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Every outbound call carries the caller's trace so the downstream service
// can be joined to the request end to end.
func TestOutboundCallsCarryTheTrace(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	traceparent := "00-" + traceID + "-00f067aa0ba902b7-01"
	var agentTrace, agentRequestID string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentTrace, agentRequestID = r.Header.Get("traceparent"), r.Header.Get("X-Request-Id")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer agent.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["a2a_agents"] = true
	c.Features["guardrails"] = true
	c.Agents = []config.Agent{{ID: "echo", Name: "Echo", URL: agent.URL, Teams: []string{"platform"}}}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke")
	var safetyTrace string
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "lab.cognitiveservices.azure.com" {
			safetyTrace = r.Header.Get("traceparent")
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"categoriesAnalysis":[]}`)), Header: http.Header{}}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	t.Setenv("LAB_SAFETY_KEY", "k")
	c.Guardrails = []config.Guardrail{{ID: "safety", Name: "Safety", Mode: "block", Provider: &config.GuardrailProvider{Type: "azure_content_safety", Endpoint: "https://lab.cognitiveservices.azure.com", APIKeyEnv: "LAB_SAFETY_KEY", Categories: []string{"Hate"}}}}
	send := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("traceparent", traceparent)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	got := send("/a2a/echo", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`)
	if got.Code != 200 || !strings.Contains(agentTrace, traceID) || agentRequestID == "" || agentRequestID != got.Header().Get("X-Request-Id") {
		t.Fatalf("A2A trace %q request %q (response %q)", agentTrace, agentRequestID, got.Header().Get("X-Request-Id"))
	}
	if got := send("/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hello"}]}`); got.Code != 200 || !strings.Contains(safetyTrace, traceID) {
		t.Fatalf("guardrail trace %q (%d)", safetyTrace, got.Code)
	}
}

// Exercise the real helper routing and its recursively-entered root handler.
// Checking a copied context alone misses the HTTP header boundary in internalCall.
func TestInternalHelperPathsPreserveParentTrace(t *testing.T) {
	for _, kind := range []string{"classifier", "routing-embedding", "semantic-cache-embedding"} {
		t.Run(kind, func(t *testing.T) {
			var s *Server
			alias := "auto"
			expected := []string{".classify"}
			switch kind {
			case "classifier":
				s, _ = classifierFixture(t)
			case "routing-embedding":
				s, _, _ = autoRouteFixture(t)
				expected = []string{".route-index", ".route"}
			default:
				s = semanticCacheFixture(t, semanticPolicy()).s
				alias = "public"
				expected = []string{".cache"}
			}
			type observation struct {
				id, header, auth string
				span             telemetry.SpanContext
			}
			var mu sync.Mutex
			var outgoing []observation
			transport := s.client.Transport
			s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				mu.Lock()
				outgoing = append(outgoing, observation{r.Header.Get("X-Request-Id"), r.Header.Get("traceparent"), r.Header.Get("Authorization"), telemetry.FromContext(r.Context())})
				mu.Unlock()
				return transport.RoundTrip(r)
			})
			handler := s.Handler()
			helpers := map[string][2]string{}
			s.self.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r)
				mu.Lock()
				helpers[r.Header.Get("X-Request-Id")] = [2]string{r.Header.Get("traceparent"), w.Header().Get("traceparent")}
				mu.Unlock()
			}))
			const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
			const parent = "00f067aa0ba902b7"
			const id = "trace-helper-parent"
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+alias+`","messages":[{"role":"user","content":"write a python function"}]}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("X-Request-Id", id)
			req.Header.Set("traceparent", "00-"+trace+"-"+parent+"-00")
			got := httptest.NewRecorder()
			handler.ServeHTTP(got, req)
			if got.Code != 200 {
				t.Fatalf("real helper path status%d", got.Code)
			}
			_, rootID, flags, ok := telemetry.ParseTraceparent(got.Header().Get("traceparent"))
			if !ok || rootID == parent || flags != "00" {
				t.Fatal("root span/sampling")
			}
			mu.Lock()
			defer mu.Unlock()
			seen := map[string]bool{rootID: true, parent: true}
			for _, suffix := range expected {
				helperID := id + suffix
				ht, hs, hf, valid := telemetry.ParseTraceparent(helpers[helperID][1])
				if !valid || ht != trace || hf != "00" || seen[hs] {
					t.Errorf("%s helper root lost true parent trace or fresh span", suffix)
					continue
				}
				seen[hs] = true

				_, incomingParent, _, validParent := telemetry.ParseTraceparent(helpers[helperID][0])
				if !validParent || incomingParent != rootID {
					t.Error("helper server span is not a direct child of the outer request")
				}
				found := false
				for _, call := range outgoing {
					if call.id != helperID {
						continue
					}
					found = true
					tr, sp, fl, valid := telemetry.ParseTraceparent(call.header)
					if !valid || tr != trace || fl != "00" || seen[sp] || call.span.ParentID != hs {
						t.Error("helper attempt ancestry or distinct span lost")
					}
					seen[sp] = true
					if call.auth != "Bearer upstream-secret" {
						t.Error("provider authorization changed")
					}
				}
				if !found {
					t.Error("derived helper request ID not propagated")
				}
			}
			main := false
			for _, call := range outgoing {
				if call.id != id {
					continue
				}
				main = true
				tr, sp, _, valid := telemetry.ParseTraceparent(call.header)
				if !valid || tr != trace || seen[sp] || call.span.ParentID != rootID {
					t.Error("selected provider trace ancestry lost")
				}
				seen[sp] = true
			}
			if !main {
				t.Error("selected provider was not called")
			}
		})
	}
}

func TestInternalHelperTraceHeaderCannotOverrideTrustedContext(t *testing.T) {
	s := fixture(t)
	var got telemetry.SpanContext
	handler := s.Handler()
	s.self.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	// Observe the recursively-created server span through its response, rather
	// than bypassing the gateway's own handler with a context-only assertion.
	parent := telemetry.NewRoot("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	parent.RequestID = "parent"
	caller := &config.Key{ID: "helper", Principal: "helper", Kind: "service_account", AllowedModels: []string{"public"}, Scopes: []string{"route:models"}}
	rec := s.internalCall(telemetry.ContextWithSpan(context.Background(), parent), "GET", "/v1/models", nil, caller, "parent.helper", "traceparent", "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01")
	tr, sp, fl, ok := telemetry.ParseTraceparent(rec.Header().Get("traceparent"))
	got = telemetry.SpanContext{TraceID: tr, SpanID: sp, Flags: fl}
	if rec.Code != 200 || !ok || got.TraceID != parent.TraceID || got.SpanID == parent.SpanID || rec.Header().Get("X-Request-Id") != "parent.helper" {
		t.Fatal("optional headers replaced trusted internal parent")
	}
}
