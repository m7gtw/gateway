package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/testwait"
	"go.yaml.in/yaml/v3"
)

// countingRateRepository admits every RPM request and counts them.
type countingRateRepository struct {
	quotarepo.Repository
	rpm atomic.Int32
}

func (q *countingRateRepository) AdmitRPM(context.Context, []config.RatePolicy) error {
	q.rpm.Add(1)
	return nil
}

// uncountedRoutes are the routes of the contract that count in no key
// limit, each for the reason given. A route is matched by "METHOD path" or
// by a path prefix ending in "/".
var uncountedRoutes = map[string]string{
	"GET /v1/models":                        "route:models is exempt (exemptScopes)",
	"GET /v1/models/{id}":                   "route:models is exempt (exemptScopes)",
	"GET /v1/models/{id...}":                "route:models is exempt (exemptScopes)",
	"GET /v1/model/info":                    "route:models is exempt (exemptScopes)",
	"GET /v1/mcp/servers":                   "mcp:read is exempt (exemptScopes)",
	"GET /metrics":                          "metrics:read is exempt (exemptScopes)",
	"GET /v1/customer-view":                 "a customer view token, not a key; it has its own limiter",
	"GET /customer-view":                    "the customer view page; it authenticates no key",
	"POST /v1/eval-remote/runs/{run}/items": "a run token minted for one experiment run, not a key",
	"GET /mcp/oauth/client-metadata.json":   "anonymous OAuth metadata",
	"GET /openapi.yaml":                     "the anonymous contract",
	"GET /llms.txt":                         "anonymous documentation",
	"GET /llms-full.txt":                    "anonymous documentation",
	"GET /favicon.ico":                      "anonymous asset",
	"GET /ui":                               "the console page; its API uses a session",
	"GET /hub":                              "anonymous catalog",
	"GET /registry":                         "anonymous catalog",
	"GET /docs":                             "anonymous documentation",
	"/.well-known/":                         "anonymous OAuth and protocol metadata",
	"/health/":                              "anonymous probes",
	"/api/":                                 "the console and admin API authenticate a session or an admin credential, not a client key",
	"/scim/":                                "the provisioning token, not a client key",
	"/artifacts/":                           "the artifact viewer: a console session, or a public link with its own per-address limiter, not a client key",
	"/v1/registry/":                         "anonymous catalog",
	"/registry/":                            "anonymous catalog",
	"/v1/hub/":                              "anonymous catalog",
	"/hub/":                                 "anonymous catalog",
	"/docs/":                                "anonymous documentation",
	"/ui/":                                  "the console's assets; its API uses a session",
}

// slotFreeRoutes count in RPM and take no concurrency slot, each for the
// reason given.
var slotFreeRoutes = map[string]string{
	"GET /v1/mcp":                           "answers 405 and does no work; MCP clients send it beside their first request when they connect",
	"GET /v1/mcp/servers/{id}/mcp":          "answers 405 and does no work; MCP clients send it beside their first request when they connect",
	"DELETE /v1/mcp":                        "ends an MCP session: stopping the key's own work is never refused by the slot that work holds",
	"DELETE /v1/mcp/servers/{id}/mcp":       "ends an MCP session: stopping the key's own work is never refused by the slot that work holds",
	"POST /v1/responses/{id}/cancel":        "stops a background response, which may hold the key's slot while it streams",
	"POST /v1/interactions/{id}/cancel":     "stops a background interaction, which may hold the key's slot while it streams",
	"POST /v1beta/interactions/{id}/cancel": "stops a background interaction, which may hold the key's slot while it streams",
}

func uncountedRoute(method, path string) (string, bool) {
	if why := uncountedRoutes[method+" "+path]; why != "" {
		return method + " " + path, true
	}
	for key, why := range uncountedRoutes {
		if why != "" && strings.HasPrefix(key, "/") && strings.HasPrefix(path+"/", key) {
			return key, true
		}
	}
	return "", false
}

// keyRoutes are the routes the walk requests: every operation of the
// OpenAPI contract and every literal route pattern in the gateway's and the
// Enterprise modules' source.
func keyRoutes(t *testing.T) [][2]string {
	t.Helper()
	seen := map[[2]string]bool{}
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, ops := range doc.Paths {
		for method := range ops {
			switch method {
			case "get", "post", "put", "delete", "patch":
				seen[[2]string{strings.ToUpper(method), path}] = true
			}
		}
	}
	contract := len(seen)
	pattern := regexp.MustCompile(`Handle(?:Func)?\("([A-Z]+) (/[^"]*)"`)
	sources, _ := filepath.Glob("*.go")
	modules, _ := filepath.Glob("../../ee/*/*.go")
	for _, name := range append(sources, modules...) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pattern.FindAllStringSubmatch(string(src), -1) {
			seen[[2]string{m[1], m[2]}] = true
		}
	}
	if contract < 300 || len(seen) <= contract {
		t.Fatalf("route sources look empty: %d contract operations, %d routes in all", contract, len(seen))
	}
	out := make([][2]string, 0, len(seen))
	for route := range seen {
		out = append(out, route)
	}
	sort.Slice(out, func(i, j int) bool { return out[i][1]+out[i][0] < out[j][1]+out[j][0] })
	return out
}

var routeWildcard = regexp.MustCompile(`\{[^}]*\}`)

// TestEveryKeyRouteCountsOrIsExemptPostgres walks every route of the
// contract and of the source with a key that holds every scope, once with
// the key's minute spent and once with its only concurrency slot held.
// Each route must answer 429 for that reason, or be listed in
// uncountedRoutes with why it does not count. A route added later that
// authenticates a key around the limits, or under a scope nobody
// classified, fails here.
func TestEveryKeyRouteCountsOrIsExemptPostgres(t *testing.T) {
	routes := keyRoutes(t)
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	for _, f := range config.FeatureCatalog {
		c.Features[f.ID] = true
	}
	// These put a database-backed ceiling in front of the scope check; the
	// walk is about what comes after it.
	for _, off := range []string{"team_policy_enforcement", "organizations", "feature_plan_entitlements", "plan_entitlements"} {
		c.Features[off] = false
	}
	db, _ := isolatedPostgresStore(t)
	s.SetStore(db, 1)
	c.Keys[0].Team = "t1"
	c.Keys[0].Scopes = []string{"*"}
	c.RatePolicies = []config.RatePolicy{{ID: "one", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 1, MaxConcurrent: 1}}
	// The A2A route counts a call once it has read its method, after it
	// has found the agent: the walk's agent ID names one.
	c.Agents = []config.Agent{{ID: "x", Name: "X", URL: "http://127.0.0.1:1/rpc", Teams: []string{"t1"}}}
	h := s.Handler()
	walk := func(t *testing.T, code string) {
		used := map[string]bool{}
		for _, route := range routes {
			method, path := route[0], route[1]
			// The Code Assist route is RPC-style: {call} is v1internal:{method}.
			target := strings.ReplaceAll(routeWildcard.ReplaceAllString(strings.Replace(path, "/code-assist/{call}", "/code-assist/v1internal:loadCodeAssist", 1), "x"), "//", "/")
			r := httptest.NewRequest(method, target, strings.NewReader("{}"))
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			refused := w.Code == 429 && strings.Contains(w.Body.String(), code)
			entry, exempt := uncountedRoute(method, path)
			used[entry] = true
			if slotFreeRoutes[method+" "+path] != "" {
				used[method+" "+path] = true
				// Counted in the minute, never refused for a slot.
				if want := code == "rate_limit_exceeded"; refused != want {
					t.Errorf("%s %s takes no concurrency slot and counts in RPM: with %s it answered %d %s", method, path, code, w.Code, w.Body.String())
				}
				continue
			}
			switch {
			case exempt && w.Code == 429:
				t.Errorf("%s %s is listed as uncounted (%s) and was refused: %s", method, path, entry, w.Body.String())
			case !exempt && !refused:
				body := w.Body.String()
				t.Errorf("%s %s: want 429 %s, got %d %s; count it (callerFor) or list it in uncountedRoutes with the reason", method, path, code, w.Code, body[:min(len(body), 160)])
			}
		}
		for entry, why := range uncountedRoutes {
			if why != "" && !used[entry] {
				t.Errorf("uncountedRoutes lists %q, which matches no route any more", entry)
			}
		}
		for entry := range slotFreeRoutes {
			if !used[entry] {
				t.Errorf("slotFreeRoutes lists %q, which matches no route any more", entry)
			}
		}
	}
	t.Run("rpm", func(t *testing.T) {
		s.SetQuotaRepository(&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "one", RetryAfter: 1, Limit: 1, Window: "1m"}})
		walk(t, "rate_limit_exceeded")
	})
	t.Run("concurrency", func(t *testing.T) {
		q := &countingRateRepository{}
		s.SetQuotaRepository(q)
		// Another request of the key holds its only slot.
		cfg, network := s.providerNetworkSnapshot()
		holder := &usageState{}
		base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		if !s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &c.Keys[0]) {
			t.Fatal("the holder was refused")
		}
		defer holder.releaseConcurrency()
		walk(t, "concurrency_limit_exceeded")
		// Refused before the minute counter: no route spent a request,
		// the A2A and MCP endpoints included, except the routes that take
		// no slot.
		if got, want := q.rpm.Load(), int32(len(slotFreeRoutes)); got != want {
			t.Errorf("%d requests were counted in RPM in a walk refused for concurrency; want %d (the routes that take no slot)", got, want)
		}
	})
}

// heldAgent is a remote agent that starts an event stream, signals entered
// and sends its one event when released.
type heldAgent struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
	cancels atomic.Int32
	url     string
}

func (a *heldAgent) unblock() { a.once.Do(func() { close(a.release) }) }

func newHeldAgent(t *testing.T, event string) *heldAgent {
	t.Helper()
	a := &heldAgent{entered: make(chan struct{}, 8), release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"tasks/cancel"`) {
			a.cancels.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"id":"t1","status":{"state":"canceled"}}}`)
			return
		}
		a.calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_ = http.NewResponseController(w).Flush()
		a.entered <- struct{}{}
		if !testwait.Hold(t, r, a.release, "the held agent call") {
			return
		}
		_, _ = io.WriteString(w, event)
	}))
	t.Cleanup(func() { a.unblock(); srv.Close() })
	a.url = srv.URL
	return a
}

const (
	a2aStreamCall = `{"jsonrpc":"2.0","id":1,"method":"message/stream","params":{}}`
	a2aEvent      = "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"kind\":\"status-update\",\"final\":true}}\n\n"
	aguiRunCall   = `{"threadId":"t1","runId":"r1","messages":[{"id":"u1","role":"user","content":"hi"}],"tools":[],"context":[]}`
	aguiEvent     = "data: {\"type\":\"RUN_FINISHED\",\"threadId\":\"t1\",\"runId\":\"r1\"}\n\n"
)

// agentLimitsFixture is a gateway with one A2A and one AG-UI agent, each a
// held agent, and a key allowed to call both.
func agentLimitsFixture(t *testing.T) (*Server, *config.Config, map[string]*heldAgent) {
	t.Helper()
	agents := map[string]*heldAgent{"/a2a/echo": newHeldAgent(t, a2aEvent), "/ag-ui/chat": newHeldAgent(t, aguiEvent)}
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["a2a_agents"], c.Features["ag_ui_agents"] = true, true
	c.Agents = []config.Agent{
		{ID: "echo", Name: "Echo", URL: agents["/a2a/echo"].url + "/rpc", Teams: []string{"platform"}},
		{ID: "chat", Name: "Chat", Protocol: "ag_ui", URL: agents["/ag-ui/chat"].url + "/run", Teams: []string{"platform"}},
	}
	c.Keys[0].Team = "platform"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "agents:invoke", "mcp:read")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, c, agents
}

var agentCalls = map[string]string{"/a2a/echo": a2aStreamCall, "/ag-ui/chat": aguiRunCall}

// heldAgentStream starts one streaming agent call through the gateway and
// returns a function that waits for its end and returns its status and body.
// Without keepalive the gateway sends the answer's status with its first
// byte, so the call is read on its own goroutine.
func heldAgentStream(t *testing.T, base, path string) func() (int, string) {
	t.Helper()
	type answer struct {
		status int
		body   string
	}
	done := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest("POST", base+path, strings.NewReader(agentCalls[path]))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			done <- answer{0, err.Error()}
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		done <- answer{resp.StatusCode, string(body)}
	}()
	return func() (int, string) {
		a := <-done
		return a.status, a.body
	}
}

// TestAgentCallsCountInKeyLimits: an A2A or AG-UI call is one request in
// the key's RPM counters and holds one of its concurrency slots until its
// stream ends; over either limit it is refused before the agent is called.
// The exempt lists are not.
func TestAgentCallsCountInKeyLimits(t *testing.T) {
	for _, path := range []string{"/a2a/echo", "/ag-ui/chat"} {
		t.Run(path, func(t *testing.T) {
			s, c, agents := agentLimitsFixture(t)
			agent := agents[path]
			c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
			c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
			q := &countingRateRepository{}
			s.SetQuotaRepository(q)
			gateway := httptest.NewServer(s.Handler())
			defer gateway.Close()

			finish := heldAgentStream(t, gateway.URL, path)
			select {
			case <-agent.entered:
			case <-time.After(20 * time.Second):
				t.Fatal("the agent call never reached the agent")
			}
			if got := q.rpm.Load(); got != 1 {
				t.Fatalf("one agent call counted %d requests", got)
			}
			waitInFlight(t, s, c, "key", 1)
			// The slot is the key's: another agent call and a chat request
			// meet the same cap, and neither spends a minute slot.
			for _, other := range []struct{ path, body string }{{path, agentCalls[path]}, {"/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`}} {
				got := call(s, "POST", other.path, testToken, other.body)
				assertConcurrencyRefused(t, other.path, got.Code, got.Header(), got.Body.String(), "key")
			}
			// Refused for concurrency before the minute counter, the A2A
			// call too: it is counted once its method is read.
			if agent.calls.Load() != 1 || q.rpm.Load() != 1 {
				t.Fatalf("a refused call reached the agent or the counter: %d calls, %d counted", agent.calls.Load(), q.rpm.Load())
			}
			// Cancelling a task is never refused by the slot the task
			// holds; it is a request in the minute like any other.
			if path == "/a2a/echo" {
				got := call(s, "POST", path, testToken, `{"jsonrpc":"2.0","id":2,"method":"tasks/cancel","params":{"id":"t1"}}`)
				if got.Code != 200 || !strings.Contains(got.Body.String(), "canceled") || agent.cancels.Load() != 1 || q.rpm.Load() != 2 {
					t.Fatalf("tasks/cancel at the cap: %d %s (%d cancels at the agent, %d counted)", got.Code, got.Body.String(), agent.cancels.Load(), q.rpm.Load())
				}
				// A body the agent might read as another method takes its
				// slot: a second member in another spelling, or a repeat.
				for _, body := range []string{
					`{"jsonrpc":"2.0","id":3,"method":"tasks/cancel","Method":"message/stream","params":{}}`,
					`{"jsonrpc":"2.0","id":3,"method":"message/stream","method":"tasks/cancel","params":{}}`,
				} {
					got := call(s, "POST", path, testToken, body)
					assertConcurrencyRefused(t, "an ambiguous cancellation", got.Code, got.Header(), got.Body.String(), "key")
				}
				if agent.calls.Load() != 1 || agent.cancels.Load() != 1 {
					t.Fatalf("an ambiguous cancellation reached the agent: %d calls, %d cancels", agent.calls.Load(), agent.cancels.Load())
				}
			}
			// The model and MCP server lists are exempt by name.
			for _, list := range []string{"/v1/models", "/v1/mcp/servers"} {
				if got := call(s, "GET", list, testToken, ""); got.Code == 429 {
					t.Fatalf("%s is exempt and was refused: %s", list, got.Body.String())
				}
			}
			agent.unblock()
			if status, body := finish(); status != 200 || !strings.HasSuffix(body, "\n\n") {
				t.Fatalf("the held call ended with %d %q", status, body)
			}
			waitInFlight(t, s, c, "key", 0)

			// Over the minute: refused with the policy named, agent untouched.
			s.SetQuotaRepository(&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "key", RetryAfter: 7, Limit: 100, Window: "1m"}})
			got := call(s, "POST", path, testToken, agentCalls[path])
			if got.Code != 429 || got.Header().Get("Retry-After") != "7" || !strings.Contains(got.Body.String(), "rate_limit_exceeded") || !strings.Contains(got.Body.String(), "policy key") {
				t.Fatalf("over RPM: %d %q %s", got.Code, got.Header().Get("Retry-After"), got.Body.String())
			}
			if agent.calls.Load() != 1 || inFlight(s, c, "key") != 0 {
				t.Fatalf("a call refused for RPM reached the agent or kept a slot: %d calls, %d in flight", agent.calls.Load(), inFlight(s, c, "key"))
			}
			// A call to an agent the key cannot reach is a request of the
			// key too, refused over the minute like any other.
			missing := path[:strings.LastIndex(path, "/")] + "/missing"
			if got := call(s, "POST", missing, testToken, agentCalls[path]); got.Code != 429 || !strings.Contains(got.Body.String(), "rate_limit_exceeded") {
				t.Fatalf("an unknown agent over RPM: %d %s", got.Code, got.Body.String())
			}
		})
	}
}

// TestAgentStreamsGetKeepalive: with network.client_keepalive_interval set,
// a silent A2A or AG-UI stream carries SSE comments, written only between
// events, and the agent's events arrive unchanged.
func TestAgentStreamsGetKeepalive(t *testing.T) {
	for path, event := range map[string]string{"/a2a/echo": a2aEvent, "/ag-ui/chat": aguiEvent} {
		t.Run(path, func(t *testing.T) {
			s, c, agents := agentLimitsFixture(t)
			c.Network.ClientKeepaliveInterval = "1s"
			gateway := httptest.NewServer(s.Handler())
			defer gateway.Close()
			req, _ := http.NewRequest("POST", gateway.URL+path, strings.NewReader(agentCalls[path]))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "text/event-stream")
			resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(resp.StatusCode)
			}
			reader := bufio.NewReader(resp.Body)
			var block strings.Builder
			for !strings.HasSuffix(block.String(), "\n\n") {
				line, err := reader.ReadString('\n')
				block.WriteString(line)
				if err != nil {
					t.Fatalf("read: %v after %q", err, block.String())
				}
			}
			if block.String() != ": keepalive\n\n" {
				t.Fatalf("a silent agent stream started with %q, want a keepalive comment", block.String())
			}
			agents[path].unblock()
			rest, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.ReplaceAll(string(rest), ": keepalive\n\n", ""); got != event {
				t.Fatalf("the agent's events changed:\n got %q\nwant %q", got, event)
			}
		})
	}
	// Off by default: the same stream carries no comment.
	s, _, agents := agentLimitsFixture(t)
	agents["/a2a/echo"].unblock()
	if got := call(s, "POST", "/a2a/echo", testToken, a2aStreamCall); got.Code != 200 || got.Body.String() != a2aEvent {
		t.Fatalf("keepalive off: %d %q", got.Code, got.Body.String())
	}
	for path, want := range map[string]bool{"/a2a/x": true, "/ag-ui/x": true, "/v1/chat/completions": true, "/v1beta/models/m:streamGenerateContent": true, "/v1/passthrough/alias/x": false, "/api/admin/config": false, "/a2a": false} {
		if keepalivePath(path) != want {
			t.Errorf("keepalivePath(%q) = %v", path, !want)
		}
	}
}

// TestMCPToolCallsCountInKeyLimits: a tool listing or call is one request
// of the key. Its limits apply before the process-wide MCP slots, so a key
// at its cap is told so (429) even while those slots are all taken.
func TestMCPToolCallsCountInKeyLimits(t *testing.T) {
	s, upstream, _ := mcpExecutionFixture(t)
	c := s.config.Load()
	c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	toolCall := `{"name":"lookup","arguments":{"city":"x"}}`
	if got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, toolCall); got.Code != 200 || q.rpm.Load() != 1 {
		t.Fatalf("a tool call: %d, counted %d: %s", got.Code, q.rpm.Load(), got.Body.String())
	}
	if got := mcpExecutionCall(s, "GET", "/v1/mcp/servers/internal/tools", testToken, ""); got.Code != 200 || q.rpm.Load() != 2 {
		t.Fatalf("a tool listing: %d, counted %d", got.Code, q.rpm.Load())
	}
	waitInFlight(t, s, c, "key", 0)
	before := upstream.Load()

	// Every process-wide slot taken and the key at its own cap.
	for range cap(s.heavyLimit) {
		s.heavyLimit <- struct{}{}
	}
	defer func() {
		for range cap(s.heavyLimit) {
			<-s.heavyLimit
		}
	}()
	cfg, network := s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if !s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &c.Keys[0]) {
		t.Fatal("the holder was refused")
	}
	got := mcpExecutionCall(s, "POST", "/v1/mcp/servers/internal/tools/call", testToken, toolCall)
	assertConcurrencyRefused(t, "tool call at the key's cap", got.Code, got.Header(), got.Body.String(), "key")
	holder.releaseConcurrency()

	s.SetQuotaRepository(&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "key", RetryAfter: 3, Limit: 100, Window: "1m"}})
	for _, route := range [][2]string{{"POST", "/v1/mcp/servers/internal/tools/call"}, {"GET", "/v1/mcp/servers/internal/tools"}} {
		got := mcpExecutionCall(s, route[0], route[1], testToken, toolCall)
		if got.Code != 429 || got.Header().Get("Retry-After") != "3" || !strings.Contains(got.Body.String(), "rate_limit_exceeded") {
			t.Fatalf("%s %s over RPM: %d %s", route[0], route[1], got.Code, got.Body.String())
		}
	}
	if upstream.Load() != before || inFlight(s, c, "key") != 0 {
		t.Fatalf("a refused tool call reached the MCP server or kept a slot: %d upstream calls, %d in flight", upstream.Load()-before, inFlight(s, c, "key"))
	}
}

// TestMCPIngressCountsOneRequestPostgres: a tools/call through the MCP
// ingress is admitted twice (the ingress, then the tool call inside it) and
// counted once.
func TestMCPIngressCountsOneRequestPostgres(t *testing.T) {
	s := ingressFixture(t)
	c := s.config.Load()
	session := initSession(t, s, testToken)
	c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	reply := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"city":"x"}}}`)
	if got := decodeRPC(t, reply); reply.Code != 200 || got.Error != nil {
		t.Fatalf("tools/call under a cap of one: %d %s", reply.Code, reply.Body.String())
	}
	if got := q.rpm.Load(); got != 1 {
		t.Fatalf("one ingress tool call counted %d requests", got)
	}
	waitInFlight(t, s, c, "key", 0)

	// With the key at its cap (a tool call in flight), a request is
	// refused, and the messages that stop the key's own work are not: the
	// cancellation, the session's end and the stream probe.
	cfg, network := s.providerNetworkSnapshot()
	holder := &usageState{}
	base := httptest.NewRequest("POST", ingressPath, nil)
	if !s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &c.Keys[0]) {
		t.Fatal("the holder was refused")
	}
	if got := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`); got.Code != 429 || !strings.Contains(got.Body.String(), "concurrency_limit_exceeded") {
		t.Fatalf("tools/list at the cap: %d %s", got.Code, got.Body.String())
	}
	if got := rpcCall(s, context.Background(), "POST", ingressPath, testToken, session, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`); got.Code != 202 {
		t.Fatalf("a cancellation at the cap: %d %s", got.Code, got.Body.String())
	}
	if got := rpcCall(s, context.Background(), "GET", ingressPath, testToken, session, ""); got.Code != 405 {
		t.Fatalf("the stream probe at the cap: %d %s", got.Code, got.Body.String())
	}
	if got := rpcCall(s, context.Background(), "DELETE", ingressPath, testToken, session, ""); got.Code >= 400 {
		t.Fatalf("ending the session at the cap: %d %s", got.Code, got.Body.String())
	}
	holder.releaseConcurrency()
	// The minute counts every message, a cancellation included: only the
	// slot is held by the work it stops.
	before := q.rpm.Load()
	fresh := initSession(t, s, testToken)
	if got := rpcCall(s, context.Background(), "POST", ingressPath, testToken, fresh, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`); got.Code != 202 || q.rpm.Load() != before+2 {
		t.Fatalf("a cancellation: %d, %d requests counted for initialize and the cancellation", got.Code, q.rpm.Load()-before)
	}
	s.SetQuotaRepository(&rateRefusalRepository{rpm: &quotarepo.RateLimitExceeded{PolicyID: "key", RetryAfter: 3, Limit: 100, Window: "1m"}})
	for _, body := range []string{`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}`, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`} {
		if got := rpcCall(s, context.Background(), "POST", ingressPath, testToken, fresh, body); got.Code != 429 || !strings.Contains(got.Body.String(), "rate_limit_exceeded") {
			t.Fatalf("ingress over RPM: %d %s", got.Code, got.Body.String())
		}
	}
}

// TestToolSearchCountsOneRequest: a tool search in embedding mode is one
// request of the key; its embeddings call, made with the same key while the
// search waits, is not a second one and is not refused by the search's slot.
func TestToolSearchCountsOneRequest(t *testing.T) {
	embeddings := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		data := []map[string]any{}
		for i, text := range body.Input {
			data = append(data, map[string]any{"index": i, "embedding": keywordVector(text)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3}})
	})
	s, _ := toolSearchFixture(t, embeddings)
	c := s.config.Load()
	c.MCPExecution.ToolSearch = config.MCPToolSearchConfig{Mode: "embedding", EmbeddingModel: "embed"}
	c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 100, MaxConcurrent: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	got, reply := searchTools(t, s, testToken, `{"query":"will it rain"}`)
	if got.Code != 200 || len(reply.Data) == 0 || !reply.Data[0].Embedded {
		t.Fatalf("an embedding search under a cap of one: %d %s", got.Code, got.Body.String())
	}
	if n := q.rpm.Load(); n != 1 {
		t.Fatalf("one tool search counted %d requests", n)
	}
	// The embeddings route called directly is a request of its own.
	if direct := mcpExecutionCall(s, "POST", "/v1/embeddings", testToken, `{"model":"embed","input":"x"}`); direct.Code != 200 || q.rpm.Load() != 2 {
		t.Fatalf("a direct embeddings call: %d, counted %d", direct.Code, q.rpm.Load())
	}
}

// TestOrganizationConcurrencyCeilingPostgres drives the ceiling through
// real authentication: the organization is the one read with the key's
// team, and a key of another organization is not counted.
func TestOrganizationConcurrencyCeilingPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	key := func(team string) string {
		got := l.asAdmin("POST", "/api/admin/keys", `{"alias":"k-`+team+`","kind":"service_account","principal":"svc","team":"`+team+`","allowed_models":["public"],"scopes":["route:chat"]}`)
		var v struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		if got.Code != 201 {
			t.Fatal("key", got.Code, got.Body.String())
		}
		return v.Secret
	}
	acmeTwo, globexKey := key(l.team("Acme second", l.acme)), key(l.globTeam)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["concurrency_limits"], c.Features["rate_policy_management"] = true, true
		c.RatePolicies = append(c.RatePolicies, config.RatePolicy{ID: "acme-parallel", Subject: config.TenantSubject, SubjectID: l.acme, MaxConcurrent: 1})
	})
	// The global administrator saves the same ceiling through the API.
	if got := l.asAdmin("PUT", "/api/admin/rate-policies/acme-parallel-api", `{"version":`+jsonInt(l.s.version.Load())+`,"policy":{"id":"acme-parallel-api","subject":"tenant","subject_id":"`+l.acme+`","rpm":0,"max_concurrent":50,"disabled":false}}`); got.Code != 200 {
		t.Fatal("a tenant max_concurrent through the API", got.Code, got.Body.String())
	}
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(l.s, "POST", "/v1/chat/completions", acmeTwo, chat); got.Code != 200 {
		t.Fatal("under the ceiling", got.Code, got.Body.String())
	}
	// A request of the organization's first team is in flight.
	c := l.s.config.Load()
	cfg, network := l.s.providerNetworkSnapshot()
	holder := &usageState{organization: l.acme}
	base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if !l.s.admitConcurrency(httptest.NewRecorder(), base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: holder}), &config.Key{ID: "held", Team: l.acmeTeam}) {
		t.Fatal("the holder was refused")
	}
	got := call(l.s, "POST", "/v1/chat/completions", acmeTwo, chat)
	assertConcurrencyRefused(t, "another team of the organization", got.Code, got.Header(), got.Body.String(), "organization")
	if got := call(l.s, "POST", "/v1/chat/completions", globexKey, chat); got.Code != 200 {
		t.Fatal("another organization met the ceiling", got.Code, got.Body.String())
	}
	holder.releaseConcurrency()
	if got := call(l.s, "POST", "/v1/chat/completions", acmeTwo, chat); got.Code != 200 {
		t.Fatal("after the slot was freed", got.Code, got.Body.String())
	}
	if n := inFlight(l.s, c, "acme-parallel"); n != 0 {
		t.Fatalf("%d slots left held", n)
	}
}

// TestOrganizationConcurrencyCeiling: a tenant policy's max_concurrent is
// one cap for every key of the organization's teams together.
func TestOrganizationConcurrencyCeiling(t *testing.T) {
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["concurrency_limits"], c.Features["organizations"] = true, true
	c.RatePolicies = []config.RatePolicy{{ID: "acme", Subject: config.TenantSubject, SubjectID: "org_acme", MaxConcurrent: 1}}
	if err := c.ValidateRatePolicies(); err != nil {
		t.Fatal("a tenant max_concurrent policy:", err)
	}
	cfg, network := s.providerNetworkSnapshot()
	admit := func(key *config.Key, organization string) (*usageState, *httptest.ResponseRecorder, bool) {
		u := &usageState{organization: organization}
		base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		w := httptest.NewRecorder()
		return u, w, s.admitConcurrency(w, base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u}), key)
	}
	first, _, ok := admit(&config.Key{ID: "a", Team: "team-one"}, "org_acme")
	if !ok {
		t.Fatal("the first request of the organization was refused")
	}
	// A key of another team of the same organization shares the cap.
	_, w, ok := admit(&config.Key{ID: "b", Team: "team-two"}, "org_acme")
	if ok {
		t.Fatal("a second team of the organization passed its ceiling")
	}
	assertConcurrencyRefused(t, "organization ceiling", w.Code, w.Header(), w.Body.String(), "organization")
	// Another organization, and a key outside any, are not counted.
	for _, organization := range []string{"org_globex", ""} {
		u, _, ok := admit(&config.Key{ID: "c", Team: "team-three"}, organization)
		if !ok {
			t.Fatalf("organization %q met another organization's ceiling", organization)
		}
		u.releaseConcurrency()
	}
	metrics := &strings.Builder{}
	s.writeConcurrencyMetrics(metrics, c)
	if !strings.Contains(metrics.String(), `gateway_caller_concurrency_in_flight{subject="organization"} 1`) {
		t.Fatalf("metrics: %s", metrics.String())
	}
	first.releaseConcurrency()
	if u, _, ok := admit(&config.Key{ID: "b", Team: "team-two"}, "org_acme"); !ok {
		t.Fatal("the ceiling did not free its slot")
	} else {
		u.releaseConcurrency()
	}
	// With organizations off, or the policy disabled, there is no ceiling.
	c.Features["organizations"] = false
	held, _, _ := admit(&config.Key{ID: "a", Team: "team-one"}, "org_acme")
	if _, _, ok := admit(&config.Key{ID: "b", Team: "team-two"}, "org_acme"); !ok {
		t.Fatal("the ceiling applied with organizations off")
	}
	held.releaseConcurrency()
}

// TestVectorStoreRequestCountsOncePostgres: a vector store request is one
// request of the key. The embeddings call the gateway makes inside it with
// the same key is part of it: under a cap of one it is not refused by the
// slot its own request holds, and it is not a second request in RPM.
func TestVectorStoreRequestCountsOncePostgres(t *testing.T) {
	var calls, dims atomic.Int32
	dims.Store(64)
	embed := fakeEmbeddings(t, &calls, &dims)
	s, db, admin := ownershipFixture(t, embed.URL)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "bow-64"}}})
	addTestTextPrices(c, "a", "bow-64")
	var team struct{ ID string }
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Docs"}`).Body.Bytes(), &team)
	var key struct{ Secret string }
	_ = json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"docs","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":["embed"],"scopes":["vector_store:read","vector_store:write","route:embeddings"]}`).Body.Bytes(), &key)
	if team.ID == "" || key.Secret == "" {
		t.Fatal("team or key not created")
	}
	q := &countingRateRepository{Repository: db}
	editLiveConfig(s, func(c *config.Config) {
		c.Features["vector_stores"], c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true, true
		c.RatePolicies = []config.RatePolicy{{ID: "team", Subject: "team", SubjectID: team.ID, RPM: 100, MaxConcurrent: 1}}
	})
	s.SetQuotaRepository(q)
	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key.Secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	created := req("POST", "/v1/vector_stores", `{"name":"Runbooks","embedding_model":"embed"}`)
	var vs struct{ ID string }
	_ = json.Unmarshal(created.Body.Bytes(), &vs)
	if created.Code != 200 || vs.ID == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	if got := req("POST", "/v1/vector_stores/"+vs.ID+"/documents", `{"title":"Pods","text":"Kubernetes schedules pods on nodes with free cpu and memory."}`); got.Code != 200 {
		t.Fatalf("a document under a cap of one: %d %s", got.Code, got.Body.String())
	}
	if got := req("POST", "/v1/vector_stores/"+vs.ID+"/search", `{"query":"where do pods run"}`); got.Code != 200 {
		t.Fatalf("a search under a cap of one: %d %s", got.Code, got.Body.String())
	}
	if calls.Load() < 2 {
		t.Fatalf("the embeddings route was called %d times", calls.Load())
	}
	if got := q.rpm.Load(); got != 3 {
		t.Fatalf("three vector store requests counted %d requests in RPM", got)
	}
	if got := inFlight(s, s.config.Load(), "team"); got != 0 {
		t.Fatalf("%d slots left held", got)
	}
}

// TestContextSummaryCountsOneRequest: the summary a context overflow policy
// asks for runs with the client's own key while the client's request waits:
// it is part of that request, not a second one in the key's RPM counters.
// Under rpm: 1 a second count would refuse the summary and turn the policy
// off without a word.
func TestContextSummaryCountsOneRequest(t *testing.T) {
	lab := newOverflowLab(t, &config.ContextOverflowPolicy{SummarizeModel: "summ", SummaryMaxTokens: 64}, 250)
	c := lab.s.config.Load()
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 1}}
	q := &countingRateRepository{}
	lab.s.SetQuotaRepository(q)
	w := lab.chat(t, "/v1/chat/completions", map[string]any{"model": "public", "messages": fruitConversation(6)})
	if header := w.Header().Get(contextOverflowHeader); w.Code != 200 || !strings.HasPrefix(header, "summarized;dropped=") {
		t.Fatalf("%d %q %s", w.Code, header, w.Body)
	}
	if n := q.rpm.Load(); n != 1 {
		t.Fatalf("one request with a context summary counted %d requests", n)
	}
}

// countEveryRequest gives the test key an RPM policy and counts what it
// spends.
func countEveryRequest(s *Server) *countingRateRepository {
	c := s.config.Load()
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "key", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 1}}
	q := &countingRateRepository{}
	s.SetQuotaRepository(q)
	return q
}

// The calls the gateway makes with the client's own key for the client's
// request (a semantic cache lookup's embedding, an auto-route model's
// embeddings, its complexity classifier) are part of that request: one
// request in the key's RPM counters each time, under rpm: 1 as well.
func TestHelperCallsCountOneRequest(t *testing.T) {
	t.Run("semantic cache", func(t *testing.T) {
		f := semanticCacheFixture(t, semanticPolicy())
		q := countEveryRequest(f.s)
		got := call(f.s, "POST", "/v1/chat/completions", testToken, chatBody(user("write a python function")))
		if got.Code != 200 || got.Header().Get("X-Gateway-Cache") != "miss" || f.embeddings.Load() != 1 {
			t.Fatalf("a lookup that embeds: %d %q, %d embeddings", got.Code, got.Header().Get("X-Gateway-Cache"), f.embeddings.Load())
		}
		if n := q.rpm.Load(); n != 1 {
			t.Fatalf("one request with a cache embedding counted %d requests", n)
		}
	})
	t.Run("auto route", func(t *testing.T) {
		s, embeddings, _ := autoRouteFixture(t)
		q := countEveryRequest(s)
		got := autoChat(s, "Write a Python function that sorts")
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "code" || embeddings.Load() == 0 {
			t.Fatalf("auto route: %d %q, %d embeddings", got.Code, got.Header().Get("X-Gateway-Auto-Route"), embeddings.Load())
		}
		if n := q.rpm.Load(); n != 1 {
			t.Fatalf("one auto-routed request counted %d requests", n)
		}
	})
	t.Run("complexity classifier", func(t *testing.T) {
		s, up := classifierFixture(t)
		q := countEveryRequest(s)
		got := autoChat(s, "hi")
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "complex" || up.calls.Load() != 1 {
			t.Fatalf("classified: %d %q, %d classifier calls", got.Code, got.Header().Get("X-Gateway-Auto-Route"), up.calls.Load())
		}
		if n := q.rpm.Load(); n != 1 {
			t.Fatalf("one classified request counted %d requests", n)
		}
	})
}
