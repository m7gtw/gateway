package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Work a request without a consumer no longer does. Each skip has a
// regression for both sides: skipped with no consumer, and the same output
// as before with one.

const genAIAnswer = `{"id":"chatcmpl-9","model":"upstream-model-2026","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":3}},"service_tier":"default"}`

// finishedUsage runs one buffered chat request and returns the usage state
// the root handler finished with.
func finishedUsage(t *testing.T, s *Server) *usageState {
	t.Helper()
	got := make(chan *usageState, 1)
	s.finishedUsageHook = func(u *usageState) { got <- u }
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	return <-got
}

type usageView struct {
	operation, model, provider, serviceTier string
	input, output                           *int64
	cached                                  int64
	attempts                                int
}

func viewOf(u *usageState) usageView {
	v := usageView{operation: u.operation, model: u.model, provider: u.provider, serviceTier: u.serviceTier, input: u.inputTokens, output: u.outputTokens, attempts: u.attempts}
	if u.cachedInput != nil {
		v.cached = *u.cachedInput
	}
	return v
}

func TestGenAIAnswerDecodedOnlyWithAConsumer(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	host := strings.TrimPrefix(upstream.URL, "http://")
	host = host[:strings.LastIndex(host, ":")]
	collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer collector.Close()

	var reference usageView
	for _, tc := range []struct {
		name     string
		setup    func(*Server)
		consumed bool
	}{
		{"no consumer", func(*Server) {}, false},
		{"trace exporter", func(s *Server) {
			tracer, err := telemetry.NewTracer(collector.URL+"/v1/traces", telemetry.ProtocolJSON)
			if err != nil {
				t.Fatal(err)
			}
			s.SetTelemetry(nil, tracer)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = tracer.Shutdown(ctx)
			})
		}, true},
		{"request events", func(s *Server) { attachEvents(t, s) }, true},
		{"agent sessions", func(s *Server) {
			c := s.config.Load()
			c.Features["session_tracking"], c.Features["agent_sessions"] = true, true
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, upstream.URL)
			tc.setup(s)
			u := finishedUsage(t, s)
			if u.skipGenAI == tc.consumed {
				t.Fatalf("skipGenAI = %v with consumer %v", u.skipGenAI, tc.consumed)
			}
			want := genAIResponse{}
			if tc.consumed {
				want = genAIResponse{model: "upstream-model-2026", id: "chatcmpl-9", reasons: []string{"stop"}}
			}
			if !reflect.DeepEqual(u.genai, want) {
				t.Fatalf("genai = %+v, want %+v", u.genai, want)
			}
			// The attempt's provider and server feed the request event only.
			attempt := s.attemptGenAIConsumed()
			if (u.genaiProvider == "openai" && u.serverAddress == host) != attempt || attempt && u.serverPort == 0 {
				t.Fatalf("attempt attributes %q %q %d with reader %v", u.genaiProvider, u.serverAddress, u.serverPort, attempt)
			}
			// Usage accounting is the same with or without the decode.
			v := viewOf(u)
			if v.input == nil || *v.input != 11 || v.output == nil || *v.output != 7 || v.cached != 3 || v.serviceTier != "default" || v.attempts != 1 {
				t.Fatalf("usage %+v", v)
			}
			if tc.name == "no consumer" {
				reference = v
			} else if !reflect.DeepEqual(v, reference) {
				t.Fatalf("usage %+v differs from %+v", v, reference)
			}
		})
	}
}

func TestGenAIConsumedDecision(t *testing.T) {
	s := fixture(t)
	c := s.config.Load()
	if s.genAIConsumed(c) || s.attemptGenAIConsumed() {
		t.Fatal("consumer without one")
	}
	c.Features["agent_sessions"] = true
	if !s.genAIConsumed(c) || s.attemptGenAIConsumed() {
		t.Fatal("agent sessions read finish reasons, not attempt attributes")
	}
	c.Features["agent_sessions"] = false
	s.requestEvents = &RequestEventWriter{}
	if !s.genAIConsumed(c) || !s.attemptGenAIConsumed() {
		t.Fatal("request events")
	}
	s.requestEvents = nil
	s.tracer = &telemetry.Tracer{}
	if !s.genAIConsumed(c) || !s.attemptGenAIConsumed() {
		t.Fatal("trace exporter")
	}
}

// The skip only drops the GenAI members: every usage member, the quota and
// valuation observations included, is read the same way, for both decoders.
func TestUsageParseSkipsOnlyGenAI(t *testing.T) {
	gemini := `{"responseId":"r-1","modelVersion":"gemini-x","candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"cachedContentTokenCount":1,"thoughtsTokenCount":1,"serviceTier":"standard"}}`
	for _, tc := range []struct {
		body  string
		parse func(*usageCapture, *usageState)
	}{
		{genAIAnswer, (*usageCapture).parse},
		{gemini, (*usageCapture).parseGemini},
	} {
		full, skipped := &usageState{}, &usageState{skipGenAI: true}
		tc.parse(&usageCapture{body: []byte(tc.body)}, full)
		tc.parse(&usageCapture{body: []byte(tc.body)}, skipped)
		if len(full.genai.reasons) == 0 || full.genai.id == "" || !reflect.DeepEqual(skipped.genai, genAIResponse{}) {
			t.Fatalf("genai full %+v skipped %+v", full.genai, skipped.genai)
		}
		full.genai, skipped.skipGenAI = genAIResponse{}, false
		if !reflect.DeepEqual(full, skipped) {
			t.Fatalf("usage differs:\n%+v\n%+v", full, skipped)
		}
	}
}

// The canary guard answers exactly what the alias mapping answers, and does
// not run the mapping (which encodes every target) when no policy exists.
func TestCanaryGuardMatchesTheAliasMapping(t *testing.T) {
	s := fixture(t, "http://a.invalid", "http://b.invalid")
	policy := &config.CanaryPolicy{Target: 1, Percent: 50}
	base := s.config.Load()
	targets := base.Models[0].Targets
	key := &base.Keys[0]
	for _, tc := range []struct {
		name   string
		models []config.Model
		model  config.Model // the request's (maybe narrowed) model
		want   bool
	}{
		{"no policy", []config.Model{{ID: "public", Targets: targets}}, config.Model{ID: "public", Targets: targets}, false},
		{"policy on the alias", []config.Model{{ID: "public", Targets: targets, Canary: policy}}, config.Model{ID: "public", Targets: targets[:1]}, true},
		{"policy on the request model only", []config.Model{{ID: "public", Targets: targets}}, config.Model{ID: "public", Targets: targets, Canary: policy}, false},
		{"policy on a disabled duplicate", []config.Model{{ID: "public", Targets: targets, Canary: policy, Disabled: true}, {ID: "public", Targets: targets}}, config.Model{ID: "public", Targets: targets}, false},
		{"policy on the enabled duplicate", []config.Model{{ID: "public", Targets: targets, Disabled: true}, {ID: "public", Targets: targets, Canary: policy}}, config.Model{ID: "public", Targets: targets}, true},
		{"policy on another alias", []config.Model{{ID: "public", Targets: targets}, {ID: "other", Targets: targets, Canary: policy}}, config.Model{ID: "public", Targets: targets}, false},
		{"unmapped request model keeps its own policy", []config.Model{{ID: "public", Targets: targets[:1]}}, config.Model{ID: "public", Targets: targets, Canary: policy}, true},
	} {
		c := *base
		c.Models = tc.models
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		model := tc.model
		got := s.canaryFor(r, key, &c, &model, false)
		// The reference: what the mapping alone decides.
		alias, _ := latencyAlias(&c, &model)
		p := alias.Canary
		reference := !(p == nil || alias.Disabled || p.Target >= len(alias.Targets))
		if (got != nil) != reference || reference != tc.want {
			t.Fatalf("%s: canaryFor %v, mapping %v, want %v", tc.name, got != nil, reference, tc.want)
		}
		if got != nil && got.alias != alias {
			t.Fatalf("%s: alias %p, mapping %p", tc.name, got.alias, alias)
		}
		if !tc.want && model.Canary == nil {
			if n := testing.AllocsPerRun(50, func() { s.canaryFor(r, key, &c, &model, false) }); n != 0 {
				t.Fatalf("%s: the mapping still ran (%v allocations)", tc.name, n)
			}
		}
	}
}

type otherKey struct{}

// requestRoot answers every key the five layers it replaced answered, with
// the same dynamic types, and passes the rest, cancellation included, to
// its parent; a value attached later still shadows it.
func TestRequestRootAnswersLikeTheValueChain(t *testing.T) {
	parent, cancel := context.WithCancelCause(context.WithValue(context.Background(), otherKey{}, "parent"))
	parent = context.WithValue(parent, configContextKey{}, &config.Config{Version: 99})
	cfg, network, usage := &config.Config{Version: 1}, &providerNetworkBundle{}, &usageState{}
	chain := context.WithValue(parent, configContextKey{}, cfg)
	chain = context.WithValue(chain, providerNetworkContextKey{}, network)
	chain = context.WithValue(chain, featureAdmissionKey{}, (*featureAdmission)(nil))
	chain = context.WithValue(chain, scopedFeatureKey{}, (*scopedFeatureRights)(nil))
	chain = context.WithValue(chain, usageContextKey{}, usage)
	root := context.Context(&requestRoot{Context: parent, config: cfg, network: network, usage: usage})
	for _, key := range []any{configContextKey{}, providerNetworkContextKey{}, featureAdmissionKey{}, scopedFeatureKey{}, usageContextKey{}, otherKey{}, internalCallerKey{}} {
		if a, b := chain.Value(key), root.Value(key); a != b || reflect.TypeOf(a) != reflect.TypeOf(b) {
			t.Fatalf("%T: chain %#v, root %#v", key, a, b)
		}
	}
	// Typed nil values keep their type, as WithValue kept it.
	nilRoot := &requestRoot{Context: context.Background()}
	if c, ok := nilRoot.Value(configContextKey{}).(*config.Config); !ok || c != nil {
		t.Fatal("nil configuration lost its type")
	}
	if u, ok := nilRoot.Value(usageContextKey{}).(*usageState); !ok || u != nil {
		t.Fatal("nil usage lost its type")
	}
	// Readers through the request helpers.
	r := httptest.NewRequest("GET", "/", nil).WithContext(root)
	s := &Server{}
	if s.current(r) != cfg || usageFor(r) != usage {
		t.Fatal("helpers")
	}
	// A later value shadows the root's, as with the chain.
	derived := &config.Config{Version: 2}
	shadowed := r.WithContext(context.WithValue(r.Context(), configContextKey{}, derived))
	if s.current(shadowed) != derived || usageFor(shadowed) != usage {
		t.Fatal("shadowing")
	}
	// Cancellation, cause and derived contexts work through the node.
	child, stop := context.WithCancel(root)
	defer stop()
	fired := make(chan struct{})
	context.AfterFunc(root, func() { close(fired) })
	cancel(context.DeadlineExceeded)
	<-child.Done()
	<-fired
	if context.Cause(root) != context.DeadlineExceeded || context.Cause(child) != context.DeadlineExceeded || root.Err() != context.Canceled {
		t.Fatal("cancellation through the root node")
	}
}

// The root handler attaches the node with the snapshot it served: a request
// sees the configuration and usage state that the root handler records.
func TestRootHandlerAttachesOneNode(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(genAIAnswer))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	u := finishedUsage(t, s)
	if u.operation != "chat" || u.keyID != "test" || u.model != "public" {
		t.Fatalf("usage state not shared with the handlers: %+v", viewOf(u))
	}
}
