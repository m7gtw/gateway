package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// toolStep is one tool call and its result, surface-neutral.
type toolStep struct {
	tool, args, output string
	failed             bool
}

var (
	stepRead  = toolStep{tool: "Read", args: `{"file_path":"calc.py"}`, output: "def add(a, b):\n    return a - b\n"}
	stepFail  = toolStep{tool: "Bash", args: `{"command":"pytest -q"}`, output: "F\n1 failed in 0.03s\nexit code 1", failed: true}
	stepEdit  = toolStep{tool: "Edit", args: `{"file_path":"calc.py","old_string":"a - b","new_string":"a + b"}`, output: "The file calc.py has been updated."}
	stepPass  = toolStep{tool: "Bash", args: `{"command":"pytest -q"}`, output: "1 passed in 0.02s"}
	stepStock = toolStep{tool: "update_inventory", args: `{"sku":"A1","delta":3}`, output: "ok"}
)

// edits and fails are n steps of one kind: each turn of a session is a
// longer conversation than the one before, as a real run is.
func edits(n int) []toolStep {
	out := make([]toolStep, n)
	for i := range out {
		out[i] = stepEdit
	}
	return out
}

func fails(n int) []toolStep {
	out := make([]toolStep, n)
	for i := range out {
		out[i] = stepFail
	}
	return out
}

// conversation renders the steps as the body field of one surface.
func trajectoryConversation(surface string, steps []toolStep) (string, any) {
	switch surface {
	case "messages":
		messages := []map[string]any{{"role": "user", "content": "make the tests pass"}}
		for i, st := range steps {
			id := fmt.Sprintf("toolu_%d", i)
			messages = append(messages,
				map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": id, "name": st.tool, "input": json.RawMessage(st.args)}}},
				map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": st.output, "is_error": st.failed}}})
		}
		return "messages", messages
	case "responses":
		items := []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": "make the tests pass"}}}}
		for i, st := range steps {
			id := fmt.Sprintf("call_%d", i)
			items = append(items,
				map[string]any{"type": "function_call", "call_id": id, "name": st.tool, "arguments": st.args},
				map[string]any{"type": "function_call_output", "call_id": id, "output": st.output})
		}
		return "input", items
	}
	messages := []map[string]any{{"role": "user", "content": "make the tests pass"}}
	for i, st := range steps {
		id := fmt.Sprintf("call_%d", i)
		messages = append(messages,
			map[string]any{"role": "assistant", "tool_calls": []map[string]any{{"id": id, "type": "function", "function": map[string]any{"name": st.tool, "arguments": st.args}}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": st.output})
	}
	return "messages", messages
}

var surfacePaths = map[string]string{"chat": "/v1/chat/completions", "messages": "/v1/messages", "responses": "/v1/responses"}

// trajectoryUpstream answers the three dialects an openai-protocol provider
// is sent and remembers which upstream model served the last request.
type trajectoryUpstream struct {
	mu     sync.Mutex
	served []string
	calls  atomic.Int64
	// judge is the tier the classifier alias answers, or "" for an error.
	judge  atomic.Value
	cached atomic.Int64
}

func (u *trajectoryUpstream) last() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.served) == 0 {
		return ""
	}
	return u.served[len(u.served)-1]
}

func (u *trajectoryUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	u.calls.Add(1)
	if body.Model == "judge-upstream" {
		tier, _ := u.judge.Load().(string)
		if tier == "" {
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": `{"tier":"` + tier + `"}`}}}, "usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1}})
		return
	}
	u.mu.Lock()
	u.served = append(u.served, body.Model)
	u.mu.Unlock()
	cached := u.cached.Load()
	if strings.HasSuffix(r.URL.Path, "/responses") {
		response := map[string]any{"id": "resp_1", "object": "response", "status": "completed", "model": body.Model, "output": []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "served by " + body.Model}}}}, "usage": map[string]any{"input_tokens": 100, "output_tokens": 5, "total_tokens": 105, "input_tokens_details": map[string]int64{"cached_tokens": cached}}}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			done, _ := json.Marshal(map[string]any{"type": "response.completed", "response": response})
			fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", done)
			return
		}
		_ = json.NewEncoder(w).Encode(response)
		return
	}
	usage := map[string]any{"prompt_tokens": 100, "completion_tokens": 5, "total_tokens": 105, "prompt_tokens_details": map[string]int64{"cached_tokens": cached}}
	if body.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		first, _ := json.Marshal(map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": body.Model, "choices": []map[string]any{{"index": 0, "delta": map[string]string{"role": "assistant", "content": "served by " + body.Model}}}})
		last, _ := json.Marshal(map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": body.Model, "choices": []map[string]any{{"index": 0, "delta": map[string]string{}, "finish_reason": "stop"}}, "usage": usage})
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", first, last)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": body.Model, "choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": "served by " + body.Model}}}, "usage": usage})
}

var agentSurfaces = []string{"chat", "messages", "responses"}

// trajectoryFixture is a router "agent" over small (simple, the default),
// mid (medium) and big (complex), each serving the three surfaces.
func trajectoryFixture(t *testing.T, mutate func(a *config.AutoRoute)) (*Server, *trajectoryUpstream) {
	t.Helper()
	up := &trajectoryUpstream{}
	server := httptest.NewServer(up)
	t.Cleanup(server.Close)
	s := fixture(t, server.URL+"/v1")
	c := s.config.Load()
	for _, flag := range []string{"auto_routing", "tool_aware_routing", "anthropic_messages", "openai_responses", "stream_usage"} {
		c.Features[flag] = true
	}
	a := &config.AutoRoute{Strategy: "trajectory", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}}
	if mutate != nil {
		mutate(a)
	}
	c.Models = append(c.Models,
		config.Model{ID: "small", Capabilities: agentSurfaces, Targets: []config.Target{{Provider: "a", Model: "small-upstream"}}},
		config.Model{ID: "mid", Capabilities: agentSurfaces, Targets: []config.Target{{Provider: "a", Model: "mid-upstream"}}},
		config.Model{ID: "big", Capabilities: agentSurfaces, Targets: []config.Target{{Provider: "a", Model: "big-upstream"}}},
		config.Model{ID: "judge", Targets: []config.Target{{Provider: "a", Model: "judge-upstream"}}},
		config.Model{ID: "agent", Capabilities: agentSurfaces, AutoRoute: a},
	)
	addTestTextPrices(c, "a", "small-upstream", "mid-upstream", "big-upstream", "judge-upstream")
	c.Keys[0].AllowedModels = []string{"agent", "small", "mid", "big", "judge"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, up
}

// agentCall sends the steps to the router on one surface.
func agentSend(s *Server, token, surface, session string, stream bool, steps []toolStep) *httptest.ResponseRecorder {
	field, value := trajectoryConversation(surface, steps)
	body := map[string]any{"model": "agent", field: value}
	if surface == "messages" {
		body["max_tokens"] = 64
	}
	if stream {
		body["stream"] = true
	}
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", surfacePaths[surface], strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+token)
	if surface == "messages" {
		r.Header.Set("anthropic-version", "2023-06-01")
	}
	if session != "" {
		r.Header.Set("X-Gateway-Session-Id", session)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// The trajectory of a coding run gives the same tiers on the three
// surfaces, streamed or not, with and without a session: one failure stays
// on the default, the same failure twice escalates, and a write followed by
// passing tests comes back down.
func TestTrajectoryRoutesTheSameOnEverySurface(t *testing.T) {
	run := []toolStep{stepRead, stepFail, stepFail, stepFail, stepEdit, stepPass, stepEdit, stepEdit, stepEdit}
	want := []string{"small", "small", "big", "big", "big", "small", "small", "small", "small"}
	for _, surface := range agentSurfaces {
		for _, stream := range []bool{false, true} {
			for _, session := range []string{"", "run-1"} {
				name := fmt.Sprintf("%s stream=%v session=%q", surface, stream, session)
				s, up := trajectoryFixture(t, nil)
				for turn := range run {
					got := agentSend(s, testToken, surface, session, stream, run[:turn+1])
					if got.Code != 200 {
						t.Fatalf("%s turn %d: %d %s", name, turn+1, got.Code, got.Body.String())
					}
					if served := strings.TrimSuffix(up.last(), "-upstream"); served != want[turn] {
						t.Fatalf("%s turn %d: served %s, want %s (route %s, reason %s)", name, turn+1, served, want[turn], got.Header().Get("X-Gateway-Auto-Route"), got.Header().Get("X-Gateway-Auto-Route-Reason"))
					}
					if !strings.Contains(got.Body.String(), "served by "+want[turn]+"-upstream") {
						t.Fatalf("%s turn %d: body %s", name, turn+1, got.Body.String())
					}
				}
			}
		}
	}
}

func TestTrajectoryReasonsAndTransitions(t *testing.T) {
	s, _ := trajectoryFixture(t, nil)
	run := []toolStep{stepRead, stepFail, stepFail, stepFail, stepEdit, stepPass}
	type row struct{ route, reason, transition string }
	want := []row{
		{"default", "default", "first"},
		{"default", "default", "kept"},
		{"complex", "override", "switched"},
		{"complex", "hold", "kept"},
		{"complex", "hold", "kept"},
		{"simple", "signals", "back"},
	}
	for turn := range run {
		got := agentSend(s, testToken, "messages", "run-2", false, run[:turn+1])
		h := got.Header()
		if (row{h.Get("X-Gateway-Auto-Route"), h.Get("X-Gateway-Auto-Route-Reason"), h.Get("X-Gateway-Auto-Route-Transition")}) != want[turn] {
			t.Fatalf("turn %d: %s %s %s", turn+1, h.Get("X-Gateway-Auto-Route"), h.Get("X-Gateway-Auto-Route-Reason"), h.Get("X-Gateway-Auto-Route-Transition"))
		}
	}
	// Without a session there is no transition to name.
	got := agentSend(s, testToken, "chat", "", false, run[:3])
	if got.Header().Get("X-Gateway-Auto-Route") != "complex" || got.Header().Get("X-Gateway-Auto-Route-Transition") != "" {
		t.Fatal(got.Header())
	}
}

// After an escalation the session stays on the tier for escalation_turns
// requests, whatever their history says, and the one after is scored
// again; without the header nothing is held.
func TestTrajectoryHoldAfterEscalation(t *testing.T) {
	s, up := trajectoryFixture(t, nil)
	served := func(session string, steps []toolStep) string {
		t.Helper()
		if got := agentSend(s, testToken, "chat", session, false, steps); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		return strings.TrimSuffix(up.last(), "-upstream")
	}
	if got := served("held", []toolStep{stepFail, stepFail}); got != "big" {
		t.Fatal("escalation", got)
	}
	for i, want := range []string{"big", "big", "small"} {
		if got := served("held", edits(3+i)); got != want {
			t.Fatalf("held turn %d served %s, want %s", i+1, got, want)
		}
	}
	if got := served("", []toolStep{stepFail, stepFail}); got != "big" {
		t.Fatal("stateless escalation", got)
	}
	if got := served("", edits(3)); got != "small" {
		t.Fatal("a request without the header was held", got)
	}
	rows := s.trajectoryStatuses(s.config.Load())
	if len(rows) != 1 || rows[0].Sessions != 1 || rows[0].StatelessRequests != 2 || rows[0].HoldsActive != 0 {
		t.Fatalf("status %+v", rows)
	}
	// escalation_turns 0 turns the hold off.
	zero := 0
	s, up = trajectoryFixture(t, func(a *config.AutoRoute) {
		a.Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{EscalationTurns: &zero}}
	})
	if got := served("off", []toolStep{stepFail, stepFail}); got != "big" {
		t.Fatal(got)
	}
	if got := served("off", edits(3)); got != "small" {
		t.Fatal("hold of zero turns held", got)
	}
}

// min_cheaper_turns keeps a session that came down on the cheaper tier
// before a signal may take it up again.
func TestTrajectoryMinimumTurnsOnACheaperTier(t *testing.T) {
	zero := 0
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) {
		a.Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{EscalationTurns: &zero, MinCheaperTurns: 2}}
	})
	served := func(steps []toolStep) string {
		t.Helper()
		if got := agentSend(s, testToken, "chat", "cheap", false, steps); got.Code != 200 {
			t.Fatal(got.Code, got.Body.String())
		}
		return strings.TrimSuffix(up.last(), "-upstream")
	}
	for i, tc := range []struct {
		steps []toolStep
		want  string
	}{
		{fails(2), "big"},
		{[]toolStep{stepEdit, stepPass}, "small"}, // down: two turns on small start
		{fails(3), "small"},
		{fails(4), "small"},
		{fails(5), "big"},
	} {
		if got := served(tc.steps); got != tc.want {
			t.Fatalf("turn %d served %s, want %s", i+1, got, tc.want)
		}
	}
}

// The same session value under another key, team or organization is another
// session: it neither reads nor changes the hold.
func TestTrajectoryHoldIsolation(t *testing.T) {
	s, _ := trajectoryFixture(t, nil)
	c := s.config.Load()
	model := &c.Models[len(c.Models)-1]
	scope := func(k *config.Key, organization, session string) *affinityKey {
		r := httptest.NewRequest("POST", "/v1/messages", nil)
		if session != "" {
			r.Header.Set("X-Gateway-Session-Id", session)
		}
		r = r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{organization: organization}))
		return s.trajectorySession(r, k, model)
	}
	base := scope(&config.Key{ID: "k1", Team: "team-a"}, "org-a", "shared")
	if base == nil {
		t.Fatal("no scope for a session")
	}
	s.trajectory.save(c, model, *base, trajectoryState{valid: true, position: 2, hold: 2})
	for level, other := range map[string]*affinityKey{
		"key":          scope(&config.Key{ID: "k2", Team: "team-a"}, "org-a", "shared"),
		"team":         scope(&config.Key{ID: "k1", Team: "team-b"}, "org-a", "shared"),
		"organization": scope(&config.Key{ID: "k1", Team: "team-a"}, "org-b", "shared"),
		"session":      scope(&config.Key{ID: "k1", Team: "team-a"}, "org-a", "other"),
	} {
		if other == nil || *other == *base {
			t.Fatalf("%s shares the scope", level)
		}
		if got := s.trajectory.load(c, model.ID, *other); got.valid {
			t.Fatalf("%s reads the hold: %+v", level, got)
		}
		s.trajectory.save(c, model, *other, trajectoryState{valid: true, position: 0})
	}
	if got := s.trajectory.load(c, model.ID, *base); !got.valid || got.position != 2 || got.hold != 2 {
		t.Fatalf("another scope changed the hold: %+v", got)
	}
	for name, k := range map[string]*affinityKey{
		"no header":     scope(&config.Key{ID: "k1", Team: "team-a"}, "org-a", ""),
		"no key":        scope(&config.Key{}, "org-a", "shared"),
		"control bytes": scope(&config.Key{ID: "k1"}, "org-a", "a b"),
	} {
		if k != nil {
			t.Fatalf("%s has a scope", name)
		}
	}
	// End to end: a second key sending the first key's session value starts
	// on the default while the first is held.
	c.Keys = append(c.Keys, c.Keys[0])
	c.Keys[1].ID = "second"
	c.Keys[1].SHA256 = sha256Hex("gw_second_key_with_enough_entropy_0001")
	if got := agentSend(s, testToken, "chat", "collide", false, []toolStep{stepFail, stepFail}); got.Header().Get("X-Gateway-Auto-Route") != "complex" {
		t.Fatal(got.Header())
	}
	if got := agentSend(s, "gw_second_key_with_enough_entropy_0001", "chat", "collide", false, edits(3)); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route-Reason") == "hold" || got.Header().Get("X-Gateway-Auto-Route") != "simple" {
		t.Fatal("the second key inherited the hold", got.Code, got.Header(), got.Body.String())
	}
	if got := agentSend(s, testToken, "chat", "collide", false, edits(3)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "hold" {
		t.Fatal("the first key lost its hold", got.Header())
	}
}

// Every turn nothing decides lands on the default, never on a more capable
// tier, and a surface the router does not declare answers 422.
func TestTrajectoryMissesLandOnTheDefault(t *testing.T) {
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) {
		// The default sits in the middle, so a miss is told apart from both
		// directions.
		a.Default, a.Tiers = "mid", map[string]string{"simple": "small", "medium": "mid", "complex": "big"}
	})
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	image := `{"model":"agent","max_tokens":8,"messages":[{"role":"user","content":"look"},{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"pytest"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGk="}}]}]}]}`
	for name, tc := range map[string]struct {
		send   func() *httptest.ResponseRecorder
		detail string
	}{
		"no tool history": {func() *httptest.ResponseRecorder { return agentSend(s, testToken, "chat", "", false, nil) }, "no_tool_history"},
		"one failure": {func() *httptest.ResponseRecorder {
			return agentSend(s, testToken, "messages", "", false, []toolStep{stepRead, stepFail})
		}, "ambiguous"},
		"unknown tools": {func() *httptest.ResponseRecorder {
			return agentSend(s, testToken, "responses", "", false, []toolStep{stepStock, stepStock, stepStock})
		}, "unknown_tools"},
		"image result": {func() *httptest.ResponseRecorder { return post("/v1/messages", image) }, "unreadable"},
	} {
		got := tc.send()
		before := up.calls.Load()
		if name == "image result" {
			// The decision is the default; the openai-protocol target then
			// refuses the image itself, which no tier would change.
			if got.Code != 422 || got.Header().Get("X-Gateway-Auto-Route") != "default" || up.calls.Load() != before {
				t.Fatalf("%s: %d %v", name, got.Code, got.Header())
			}
			continue
		}
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "default" || up.last() != "mid-upstream" {
			t.Fatalf("%s: %d route %s reason %s served %s %s", name, got.Code, got.Header().Get("X-Gateway-Auto-Route"), got.Header().Get("X-Gateway-Auto-Route-Reason"), up.last(), got.Body.String())
		}
	}
	// The judge's answer cannot be read: the default.
	c := s.config.Load()
	agent := &c.Models[len(c.Models)-1]
	agent.AutoRoute.Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "judge"}
	up.judge.Store("gigantic")
	if got := agentSend(s, testToken, "chat", "", false, []toolStep{stepRead, stepFail}); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" || up.last() != "mid-upstream" {
		t.Fatal("unreadable judge", got.Code, got.Header(), up.last())
	}
	agent.AutoRoute.Classifier = nil
	// A capability that is not chat, messages or responses, and a surface
	// the router does not declare.
	if got := post("/v1/embeddings", `{"model":"agent","input":"x"}`); got.Code != 422 {
		t.Fatal("embeddings on a router", got.Code, got.Body.String())
	}
	agent.Capabilities = []string{"chat"}
	before := up.calls.Load()
	if got := agentSend(s, testToken, "messages", "", false, []toolStep{stepFail, stepFail}); got.Code != 422 || !strings.Contains(got.Body.String(), "capability_unsupported") || up.calls.Load() != before {
		t.Fatal("undeclared surface", got.Code, got.Body.String())
	}
	agent.Capabilities = agentSurfaces
	// Stored Responses state cannot be routed.
	if got := post("/v1/responses", `{"model":"agent","input":"go on","previous_response_id":"resp_abc"}`); got.Code != 422 || !strings.Contains(got.Body.String(), "stateful_route_unsupported") {
		t.Fatal("stateful responses", got.Code, got.Body.String())
	}
}

// A key without access to the tier a signal, an override or a hold points
// at is served by the default, never by that tier or another one.
func TestTrajectoryNeverWidensAccess(t *testing.T) {
	s, up := trajectoryFixture(t, nil)
	c := s.config.Load()
	if got := agentSend(s, testToken, "chat", "narrow", false, []toolStep{stepFail, stepFail}); up.last() != "big-upstream" || got.Header().Get("X-Gateway-Auto-Route") != "complex" {
		t.Fatal("setup", got.Header())
	}
	c.Keys[0].AllowedModels = []string{"agent", "small"}
	for name, steps := range map[string][]toolStep{
		"hold":     {stepEdit, stepEdit, stepEdit},
		"override": {stepFail, stepFail},
		"signals":  {stepFail, {tool: "Bash", args: `{"command":"go test ./..."}`, output: "FAIL\nexit status 1", failed: true}},
	} {
		got := agentSend(s, testToken, "messages", "narrow", false, steps)
		if got.Code != 200 || up.last() != "small-upstream" || got.Header().Get("X-Gateway-Auto-Route") != "default" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "tier_not_permitted" {
			t.Fatalf("%s: %d served %s %v", name, got.Code, up.last(), got.Header())
		}
	}
	c.Keys[0].AllowedModels = []string{"agent", "big"}
	if got := agentSend(s, testToken, "chat", "", false, nil); got.Code != 403 {
		t.Fatal("a default the key may not call", got.Code)
	}
}

// Declared tool classes decide for a tool set the built-in coding list
// does not know.
func TestTrajectoryToolClasses(t *testing.T) {
	tiers := func(a *config.AutoRoute) {
		a.Default, a.Tiers = "mid", map[string]string{"simple": "small", "medium": "mid", "complex": "big"}
	}
	stock := []toolStep{stepStock, stepStock, stepStock}
	s, up := trajectoryFixture(t, tiers)
	if got := agentSend(s, testToken, "chat", "", false, stock); got.Header().Get("X-Gateway-Auto-Route") != "default" || up.last() != "mid-upstream" {
		t.Fatal("undeclared tools decided", got.Header())
	}
	s, up = trajectoryFixture(t, func(a *config.AutoRoute) {
		tiers(a)
		a.Trajectory = &config.TrajectoryRouting{ToolClasses: &config.TrajectoryToolClasses{Mutate: []string{"Update_Inventory"}, Observe: []string{"kb_search"}}}
	})
	for _, surface := range agentSurfaces {
		if got := agentSend(s, testToken, surface, "", false, stock); got.Header().Get("X-Gateway-Auto-Route") != "simple" || up.last() != "small-upstream" {
			t.Fatalf("%s: declared writes did not move the tier down: %v", surface, got.Header())
		}
	}
	// The MCP prefix is optional.
	prefixed := toolStep{tool: "mcp__warehouse__update_inventory", args: `{}`, output: "ok"}
	if got := agentSend(s, testToken, "messages", "", false, []toolStep{prefixed, prefixed, prefixed}); got.Header().Get("X-Gateway-Auto-Route") != "simple" {
		t.Fatal("mcp prefix", got.Header())
	}
	// A neutral declaration silences a built-in class.
	s, up = trajectoryFixture(t, func(a *config.AutoRoute) {
		tiers(a)
		a.Trajectory = &config.TrajectoryRouting{ToolClasses: &config.TrajectoryToolClasses{Neutral: []string{"edit"}}}
	})
	if got := agentSend(s, testToken, "chat", "", false, []toolStep{stepEdit, stepEdit, stepEdit}); got.Header().Get("X-Gateway-Auto-Route") != "default" || up.last() != "mid-upstream" {
		t.Fatal("neutral tool decided", got.Header())
	}
}

func TestTrajectoryConfigIsRefused(t *testing.T) {
	base := func() *config.Config {
		s, _ := trajectoryFixture(t, nil)
		c, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	agent := func(c *config.Config) *config.AutoRoute { return c.Models[len(c.Models)-1].AutoRoute }
	one, sixty := 1, 60
	for name, mutate := range map[string]func(c *config.Config){
		"flag off":              func(c *config.Config) { c.Features["tool_aware_routing"] = false },
		"flag without auto":     func(c *config.Config) { c.Features["auto_routing"] = false },
		"one tier":              func(c *config.Config) { agent(c).Tiers = map[string]string{"simple": "small"} },
		"default outside tiers": func(c *config.Config) { agent(c).Default = "mid" },
		"routes": func(c *config.Config) {
			agent(c).Routes = []config.AutoRouteRoute{{Name: "x", Target: "big", Utterances: []string{"a"}}}
		},
		"boundaries": func(c *config.Config) {
			agent(c).Boundaries = &config.ComplexityBoundaries{SimpleMedium: 0.1, MediumComplex: 0.2, ComplexReasoning: 0.3}
		},
		"window":    func(c *config.Config) { agent(c).Trajectory = &config.TrajectoryRouting{Window: 21} },
		"threshold": func(c *config.Config) { agent(c).Trajectory = &config.TrajectoryRouting{ConfidenceThreshold: 1.5} },
		"duplicate across classes": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{ToolClasses: &config.TrajectoryToolClasses{Observe: []string{"kb_search"}, Mutate: []string{"mcp__kb__KB_Search"}}}
		},
		"duplicate in one class": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{ToolClasses: &config.TrajectoryToolClasses{Plan: []string{"a", "A"}}}
		},
		"empty tool name": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{ToolClasses: &config.TrajectoryToolClasses{Neutral: []string{" "}}}
		},
		"hold turns": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{EscalationTurns: &sixty}}
		},
		"cheaper turns": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{MinCheaperTurns: -1}}
		},
		"credential header": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{Header: "Authorization"}}
		},
		"ttl": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{TTL: "30s"}}
		},
		"max entries": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{MaxEntries: 5}}
		},
		"short marker": func(c *config.Config) {
			agent(c).Trajectory = &config.TrajectoryRouting{Overrides: &config.TrajectoryOverrides{CompactionMarkers: []string{"sum"}}}
		},
		"complexity judge mode": func(c *config.Config) {
			agent(c).Classifier = &config.ComplexityClassifier{Mode: "model", Model: "judge"}
		},
		"judge fallback local": func(c *config.Config) {
			agent(c).Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "judge", Fallback: "local"}
		},
		"judge is the router": func(c *config.Config) {
			agent(c).Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "agent"}
		},
		"tier without the surface": func(c *config.Config) { c.Models[len(c.Models)-3].Capabilities = []string{"chat"} },
		"router of embeddings":     func(c *config.Config) { c.Models[len(c.Models)-1].Capabilities = []string{"chat", "embeddings"} },
		"trajectory on complexity": func(c *config.Config) {
			agent(c).Strategy = "complexity"
			agent(c).Trajectory = &config.TrajectoryRouting{Window: one}
		},
		"ambiguous on complexity": func(c *config.Config) {
			agent(c).Strategy = "complexity"
			agent(c).Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "judge"}
		},
	} {
		c := base()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// What the defaults are, and that the bounds themselves pass.
	c := base()
	zero, fifty := 0, 50
	agent(c).Trajectory = &config.TrajectoryRouting{Window: 20, ConfidenceThreshold: 1, Hold: &config.TrajectoryHold{EscalationTurns: &fifty, MinCheaperTurns: 50, Header: "X-Run-Id", TTL: "24h", MaxEntries: 100000}, Overrides: &config.TrajectoryOverrides{CompactionMarkers: []string{"This session is being continued"}}}
	agent(c).Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "judge"}
	agent(c).StallEscalation = &config.StallEscalation{}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	d := config.TrajectoryRouting{}
	if d.EffectiveWindow() != 3 || d.EffectiveConfidenceThreshold() != 0.5 || !d.RepeatedFailureOverride() || !d.CriticalErrorOverride() || d.EffectiveHold().EffectiveEscalationTurns() != 2 || d.EffectiveHold().MinCheaperTurns != 0 || d.EffectiveHold().HeaderName() != "X-Gateway-Session-Id" || d.EffectiveHold().TTLDuration() != time.Hour || d.EffectiveHold().Capacity() != 10000 {
		t.Fatal("defaults changed")
	}
	if (config.TrajectoryHold{EscalationTurns: &zero}).EffectiveEscalationTurns() != 0 {
		t.Fatal("an explicit zero is not the default")
	}
}

// With the flag off nothing else changes: the other strategies route, the
// catalog flag is off by default and the admin API refuses the strategy.
func TestTrajectoryFlagOffChangesNothingElse(t *testing.T) {
	s, _ := classifierFixture(t)
	c := s.config.Load()
	if c.Features["tool_aware_routing"] {
		t.Fatal("flag on by default in a fixture")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if got := call(s, "POST", "/v1/chat/completions", testToken, string(body)); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route-Reason") != "" {
		t.Fatal(got.Code, got.Header())
	}
	// A request that reaches a trajectory alias after the flag went off in
	// a live snapshot is served by the default, with no state.
	s, up := trajectoryFixture(t, nil)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["tool_aware_routing"] = false })
	if got := agentSend(s, testToken, "chat", "x", false, []toolStep{stepFail, stepFail}); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" || up.last() != "small-upstream" || len(s.trajectoryStatuses(s.config.Load())) != 0 {
		t.Fatal(got.Code, got.Header(), up.last())
	}
}

func TestTrajectoryOverridesAndScore(t *testing.T) {
	marker := "This session is being continued from a previous conversation"
	a := &config.AutoRoute{Strategy: "trajectory", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}, Trajectory: &config.TrajectoryRouting{Overrides: &config.TrajectoryOverrides{CompactionMarkers: []string{marker}}}}
	history := func(steps ...toolStep) agentHistory {
		_, value := trajectoryConversation("messages", steps)
		raw, _ := json.Marshal(value)
		return messagesHistory(raw, 2000)
	}
	panicked := toolStep{tool: "Bash", args: `{"command":"go run ."}`, output: "panic: runtime error: index out of range\nexit status 2", failed: true}
	otherFail := toolStep{tool: "Bash", args: `{"command":"go vet ./..."}`, output: "vet: undefined: x\nexit status 1", failed: true}
	warn := toolStep{tool: "Bash", args: `{"command":"npm test"}`, output: "12 passing\nnpm warn deprecated left-pad"}
	for name, tc := range map[string]struct {
		h         agentHistory
		direction int
		override  string
		miss      string
	}{
		"one failure":                    {history(stepRead, stepFail), 0, "", "ambiguous"},
		"same failure twice":             {history(stepRead, stepFail, stepFail), 1, "repeated_failure", ""},
		"same failure around a fix":      {history(stepFail, stepEdit, stepFail), 1, "repeated_failure", ""},
		"two different failures":         {history(stepRead, stepFail, otherFail), 1, "", ""},
		"critical":                       {history(stepRead, panicked), 1, "critical_error", ""},
		"critical then fixed":            {history(panicked, stepEdit, stepPass), 0, "", "ambiguous"},
		"write and pass":                 {history(stepFail, stepEdit, stepPass), -1, "", ""},
		"writes":                         {history(stepEdit, stepEdit, stepEdit), -1, "", ""},
		"one write":                      {history(stepRead, stepEdit), 0, "", "ambiguous"},
		"pass with a warning":            {history(stepEdit, warn), -1, "", ""},
		"reading only":                   {history(stepRead, stepRead, stepRead), 0, "", "ambiguous"},
		"reading a log of errors":        {history(toolStep{tool: "Read", args: `{}`, output: "Traceback (most recent call last)\nexit code 1"}, stepRead, stepRead), 0, "", "ambiguous"},
		"a missing file while exploring": {history(stepRead, stepRead, toolStep{tool: "Read", args: `{"file_path":"nope"}`, output: "File does not exist.", failed: true}), 0, "", "ambiguous"},
		"failure changed":                {history(stepFail, stepEdit, toolStep{tool: "Bash", args: `{"command":"pytest -q"}`, output: "E   TypeError: unsupported operand\n1 failed in 0.04s\nexit code 1", failed: true}), 1, "", ""},
		"same failure, other timing":     {history(stepRead, stepFail, toolStep{tool: "Bash", args: `{"command":"pytest -q"}`, output: "F\n1 failed in 0.11s\nexit code 1", failed: true}), 1, "repeated_failure", ""},
		"nothing":                        {history(), 0, "", "no_tool_history"},
		"unknown":                        {history(stepStock), 0, "", "unknown_tools"},
	} {
		got := scoreTrajectory(tc.h, a.EffectiveTrajectory(), false)
		if got.direction != tc.direction || got.override != tc.override || got.miss != tc.miss {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// A failing result with neither a call nor a message has no identity
	// to repeat.
	if got := classifyResult(agentToolResult{flagged: true}, nil); got.severity != severityHard || got.failure != "" {
		t.Fatalf("%+v", got)
	}
	// With the overrides off the same histories fall back to the score.
	off := false
	quiet := config.TrajectoryRouting{Overrides: &config.TrajectoryOverrides{RepeatedFailure: &off, CriticalError: &off}}
	if got := scoreTrajectory(history(stepRead, panicked), quiet, false); got.override != "" || got.direction != 1 {
		t.Fatalf("critical without its override: %+v", got)
	}
	if got := scoreTrajectory(history(stepRead, stepFail, stepFail), quiet, false); got.override != "" || got.direction != 1 {
		t.Fatalf("repeat without its override: %+v", got)
	}
	// A compaction marker counts on the turn right after it only.
	compacted := func(after ...toolStep) agentHistory {
		_, value := trajectoryConversation("messages", after)
		messages := value.([]map[string]any)
		messages[0]["content"] = marker + ". Summary: fixing calc.py."
		raw, _ := json.Marshal(messages)
		return messagesHistory(raw, 2000)
	}
	if got := scoreTrajectory(compacted(), a.EffectiveTrajectory(), false); got.override != "compaction" || got.direction != 1 {
		t.Fatalf("compaction: %+v", got)
	}
	if got := scoreTrajectory(compacted(stepRead), a.EffectiveTrajectory(), false); got.override != "" {
		t.Fatalf("an old marker still escalates: %+v", got)
	}
	if got := scoreTrajectory(history(stepRead), a.EffectiveTrajectory(), true); got.override != "stalled_loop" {
		t.Fatalf("stall: %+v", got)
	}
	if got := scoreTrajectory(agentHistory{}, a.EffectiveTrajectory(), false); got.miss != "unreadable" {
		t.Fatalf("unparsed: %+v", got)
	}
}

func TestTrajectoryMovesOneTierPerTurn(t *testing.T) {
	zero := 0
	a := &config.AutoRoute{Strategy: "trajectory", Default: "b", Tiers: map[string]string{"simple": "a", "medium": "b", "complex": "c", "reasoning": "d"}, Trajectory: &config.TrajectoryRouting{Hold: &config.TrajectoryHold{EscalationTurns: &zero}}}
	up, down, none := trajectorySignal{direction: 1, source: "override"}, trajectorySignal{direction: -1, source: "signals"}, trajectorySignal{miss: "ambiguous"}
	state := trajectoryState{}
	for i, tc := range []struct {
		sig      trajectorySignal
		position int
		reason   string
		moved    int
	}{
		{up, 2, "override", 1},
		{up, 3, "override", 1},
		{up, 3, "override", 0}, // the top: nothing above
		{down, 2, "signals", -1},
		{none, -1, "default", -1}, // back to the default tier
		{down, 0, "signals", -1},
		{down, 0, "signals", 0},  // the bottom
		{none, -1, "default", 1}, // back up to the default tier
	} {
		step := advanceTrajectory(a, state, tc.sig)
		if step.position != tc.position || step.reason != tc.reason || step.moved != tc.moved {
			t.Fatalf("turn %d: %+v", i+1, step)
		}
		state = step.next
	}
	// A tier that is not configured is stepped over, and a stored tier that
	// was removed starts again on the default.
	sparse := &config.AutoRoute{Default: "a", Tiers: map[string]string{"simple": "a", "reasoning": "d"}}
	if step := advanceTrajectory(sparse, trajectoryState{}, up); step.position != 3 || step.holdRemaining != 2 {
		t.Fatalf("%+v", step)
	}
	if step := advanceTrajectory(sparse, trajectoryState{valid: true, position: 1, hold: 2}, none); step.position != -1 || step.next.position != 0 {
		t.Fatalf("%+v", step)
	}
	// State survives its 32 bytes.
	st := trajectoryState{valid: true, position: 3, hold: 7}
	st.visit(trajectoryState{}, "small")
	back := decodeTrajectoryState(st.encode())
	back.transition = st.transition
	if back != st {
		t.Fatalf("round trip %+v %+v", st, back)
	}
	var garbage affinityTarget
	garbage[0], garbage[1] = trajectoryStateVersion, 9
	if decodeTrajectoryState(garbage).valid || decodeTrajectoryState(affinityTarget{}).valid {
		t.Fatal("out-of-bounds record accepted")
	}
}

// A turn sent again (a client retry, a parallel request) is served as it
// was: it does not escalate again and uses no turn of a hold.
func TestTrajectoryRepeatedTurnIsIdempotent(t *testing.T) {
	zero := 0
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) {
		a.Default, a.Tiers = "small", map[string]string{"simple": "small", "medium": "mid", "complex": "big"}
		a.Trajectory = &config.TrajectoryRouting{Hold: &config.TrajectoryHold{EscalationTurns: &zero}}
	})
	for i, want := range []string{"override", "repeat", "repeat"} {
		got := agentSend(s, testToken, "messages", "retry", false, fails(2))
		if got.Header().Get("X-Gateway-Auto-Route") != "medium" || got.Header().Get("X-Gateway-Auto-Route-Reason") != want || up.last() != "mid-upstream" {
			t.Fatalf("send %d: %v served %s", i+1, got.Header(), up.last())
		}
	}
	// The next turn moves one more tier, once.
	if got := agentSend(s, testToken, "messages", "retry", false, fails(3)); got.Header().Get("X-Gateway-Auto-Route") != "complex" {
		t.Fatal(got.Header())
	}
	// A repeat of a turn the default served is served by the default, and a
	// repeat under a hold leaves the hold as it was.
	s, up = trajectoryFixture(t, nil)
	for range 2 {
		if got := agentSend(s, testToken, "chat", "r2", false, []toolStep{stepRead}); got.Header().Get("X-Gateway-Auto-Route") != "default" {
			t.Fatal(got.Header())
		}
	}
	agentSend(s, testToken, "chat", "r2", false, fails(2))
	for range 3 {
		if got := agentSend(s, testToken, "chat", "r2", false, edits(3)); got.Header().Get("X-Gateway-Auto-Route") != "complex" || up.last() != "big-upstream" {
			t.Fatal("a repeated held turn", got.Header())
		}
	}
	if rows := s.trajectoryStatuses(s.config.Load()); rows[0].HoldsActive != 1 {
		t.Fatalf("repeats used the hold: %+v", rows)
	}
	// Without a session there is nothing to repeat against.
	for range 2 {
		if got := agentSend(s, testToken, "chat", "", false, fails(2)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "override" {
			t.Fatal(got.Header())
		}
	}
}

func TestClassifyShell(t *testing.T) {
	for line, want := range map[string]toolClass{
		"ls 2>&1":                           classObserve,
		"cat a.txt 2>&1 | head":             classObserve,
		`grep 'a\|b' src`:                   classObserve,
		"go test ./... > /dev/null 2>&1":    classVerify,
		"cat > main.go <<EOF":               classMutate,
		"ls > out.txt":                      classMutate,
		"make":                              classVerify,
		"make test":                         classVerify,
		"make clean":                        classUnknown,
		"npm run dev":                       classUnknown,
		"npm run test:unit":                 classVerify,
		"pnpm run lint":                     classVerify,
		"sleep 5 &":                         classUnknown,
		"pytest -q":                         classVerify,
		"cd src && go test ./... 2>&1":      classVerify,
		"FOO=1 npm run lint":                classVerify,
		"python3 -m pytest tests/":          classVerify,
		"ls -la":                            classObserve,
		"git status && git diff | head -20": classObserve,
		"sed -n '1,20p' main.go":            classObserve,
		"sed -i 's/a/b/' main.go":           classMutate,
		"git add -A && git commit -m x":     classMutate,
		"mkdir -p out && cp a out/":         classMutate,
		"ls && rm -rf build":                classMutate,
		"./run.sh":                          classUnknown,
		"":                                  classUnknown,
	} {
		if got := classifyShell(line); got != want {
			t.Errorf("%q: %d, want %d", line, got, want)
		}
	}
	// Shell forms of the three surfaces reach the same command.
	for name, args := range map[string]string{
		"string":      `{"command":"pytest -q"}`,
		"argv":        `{"command":["bash","-lc","pytest -q"]}`,
		"cmd":         `{"cmd":"pytest -q"}`,
		"as a string": `"{\"command\":\"pytest -q\"}"`,
	} {
		if command, _ := toolCommand("shell", json.RawMessage(args)); command != "pytest -q" {
			t.Errorf("%s: %q", name, command)
		}
	}
	if text, failed := unwrapToolOutput(`{"output":"boom","metadata":{"exit_code":2,"duration_seconds":0.1}}`); text != "boom" || !failed {
		t.Fatal(text, failed)
	}
	if text, failed := unwrapToolOutput(`{"rows": 3}`); text != `{"rows": 3}` || failed {
		t.Fatal(text, failed)
	}
}

// The three surfaces give one view: same results, same call signatures,
// same last user text.
func TestAgentHistoryIsTheSameOnEverySurface(t *testing.T) {
	steps := []toolStep{stepRead, stepFail, stepEdit, stepPass}
	var views []agentHistory
	for _, surface := range agentSurfaces {
		field, value := trajectoryConversation(surface, steps)
		body := map[string]json.RawMessage{}
		body[field], _ = json.Marshal(value)
		h := requestHistory(surface, body, 2000)
		if !h.parsed || len(h.results) != 4 || len(h.calls) != 4 || h.lastUserText != "make the tests pass" {
			t.Fatalf("%s: %+v", surface, h)
		}
		views = append(views, h)
	}
	for i := range steps {
		for _, h := range views[1:] {
			a, b := views[0].results[i], h.results[i]
			if a.name != b.name || a.command != b.command || a.signature != b.signature || a.text != b.text {
				t.Fatalf("result %d differs: %+v %+v", i, a, b)
			}
		}
	}
	// Only Messages carries an error flag of its own.
	if !views[1].results[1].flagged || views[0].results[1].flagged {
		t.Fatal("error flag")
	}
	// A Responses string input, a codex shell envelope and the hosted
	// shell item.
	if h := responsesHistory(json.RawMessage(`"hello"`), 100); !h.parsed || h.lastUserText != "hello" {
		t.Fatalf("%+v", h)
	}
	codex := `[{"role":"user","content":"fix"},{"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"cargo test\"]}"},{"type":"function_call_output","call_id":"c1","output":"{\"output\":\"test result: FAILED\",\"metadata\":{\"exit_code\":101}}"},{"type":"local_shell_call","call_id":"c2","action":{"type":"exec","command":["ls"]}},{"type":"local_shell_call_output","call_id":"c2","output":"a.rs"},{"type":"reasoning","summary":[]}]`
	h := responsesHistory(json.RawMessage(codex), 100)
	if len(h.results) != 2 || h.results[0].command != "cargo test" || !h.results[0].flagged || h.results[0].text != "test result: FAILED" || h.results[1].command != "ls" {
		t.Fatalf("%+v", h.results)
	}
	// Anything that is not the documented shape is not a view.
	for _, bad := range []string{`{"role":"user"}`, `[{"role":"user","content":42}]`} {
		if messagesHistory(json.RawMessage(bad), 100).parsed {
			t.Errorf("%s parsed", bad)
		}
	}
	// A long output keeps its head and its tail, where the verdict is.
	long := strings.Repeat("x", 3*agentTextLimit) + "\nexit code 1"
	if got := boundResultText(long); len(got) > agentTextLimit+1 || !strings.HasSuffix(got, "exit code 1") {
		t.Fatal(len(got))
	}
}

// The judge runs only on a turn the score leaves undecided, moves the
// session one tier towards its answer and never sees tool output.
func TestTrajectoryJudgeDecidesAmbiguousTurns(t *testing.T) {
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) {
		a.Default, a.Tiers = "mid", map[string]string{"simple": "small", "medium": "mid", "complex": "big"}
		a.Classifier = &config.ComplexityClassifier{Mode: "ambiguous", Model: "judge"}
	})
	ambiguous := []toolStep{stepRead, stepFail}
	for _, tc := range []struct{ verdict, route, reason, served string }{
		{"reasoning", "complex", "judge", "big"},
		{"simple", "simple", "judge", "small"},
		{"medium", "medium", "judge", "mid"},
	} {
		up.judge.Store(tc.verdict)
		got := agentSend(s, testToken, "messages", "", false, ambiguous)
		if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != tc.route || got.Header().Get("X-Gateway-Auto-Route-Reason") != tc.reason || up.last() != tc.served+"-upstream" {
			t.Fatalf("%s: %d %v served %s", tc.verdict, got.Code, got.Header(), up.last())
		}
	}
	// A decided turn and a turn without tools do not call it.
	before := up.calls.Load()
	agentSend(s, testToken, "chat", "", false, []toolStep{stepFail, stepFail})
	agentSend(s, testToken, "chat", "", false, nil)
	if up.calls.Load() != before+2 {
		t.Fatal("the judge ran on a decided turn", up.calls.Load()-before)
	}
	// A failing judge is a miss, and the request still answers.
	up.judge.Store("")
	if got := agentSend(s, testToken, "chat", "", false, ambiguous); got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "default" {
		t.Fatal(got.Code, got.Header())
	}
	text := trajectoryJudgeText(chatHistory(json.RawMessage(`[{"role":"user","content":"fix it"},{"role":"assistant","tool_calls":[{"id":"1","function":{"name":"Bash","arguments":"{\"command\":\"pytest\"}"}}]},{"role":"tool","tool_call_id":"1","content":"SECRET_TOKEN=abc exit code 1"}]`), 100), config.TrajectoryRouting{})
	if !strings.Contains(text, "fix it") || !strings.Contains(text, "1. check: error") || strings.Contains(text, "SECRET") || strings.Contains(text, "pytest") {
		t.Fatal(text)
	}
}

// memoryRoutingStore is the shared routing state's store, in memory: what
// one replica writes the others read.
type memoryRoutingStore struct {
	mu   sync.Mutex
	pins map[string]store.RoutingPin
	at   map[string]time.Time
}

func (m *memoryRoutingStore) SyncRoutingState(_ context.Context, in store.RoutingStateSync) (store.RoutingStateView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	written := map[string]bool{}
	for _, p := range in.Pins {
		m.pins[p.ID], m.at[p.ID] = p, now
		written[p.ID] = true
	}
	out := store.RoutingStateView{PinsCursor: now}
	for id, p := range m.pins {
		if !written[id] && m.at[id].After(in.PinsAfter) {
			out.Pins = append(out.Pins, p)
		}
	}
	return out, nil
}

func (m *memoryRoutingStore) DeleteRoutingReplica(context.Context, string) error { return nil }

// A hold written on one replica holds on another, and on a process that
// started after it was written.
func TestTrajectoryHoldSurvivesRestartAndReplicas(t *testing.T) {
	shared := &memoryRoutingStore{pins: map[string]store.RoutingPin{}, at: map[string]time.Time{}}
	replica := func() (*Server, *trajectoryUpstream) {
		s, up := trajectoryFixture(t, nil)
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["shared_routing_state"] = true })
		s.routingState.override = shared
		s.routingSecretState.once.Do(func() {
			s.routingSecretState.key, s.routingSecretState.source = []byte("trajectory-shared-deployment-pin-key-0"), "provider_encryption_key"
		})
		return s, up
	}
	one, _ := replica()
	two, upTwo := replica()
	if got := agentSend(one, testToken, "chat", "moving", false, []toolStep{stepFail, stepFail}); got.Header().Get("X-Gateway-Auto-Route") != "complex" {
		t.Fatal(got.Header())
	}
	one.syncRoutingState(context.Background())
	two.syncRoutingState(context.Background())
	if got := agentSend(two, testToken, "chat", "moving", false, edits(3)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "hold" || upTwo.last() != "big-upstream" {
		t.Fatal("the second replica did not hold", got.Header(), upTwo.last())
	}
	two.syncRoutingState(context.Background())
	// A third process starts later and reads the state on its first cycle.
	three, upThree := replica()
	three.syncRoutingState(context.Background())
	if got := agentSend(three, testToken, "chat", "moving", false, edits(4)); got.Header().Get("X-Gateway-Auto-Route-Reason") != "hold" || upThree.last() != "big-upstream" {
		t.Fatal("the restarted process did not hold", got.Header(), upThree.last())
	}
	three.syncRoutingState(context.Background())
	// The hold is spent across the three: the next turn is scored again.
	one.syncRoutingState(context.Background())
	if got := agentSend(one, testToken, "chat", "moving", false, edits(5)); got.Header().Get("X-Gateway-Auto-Route") != "simple" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "signals" {
		t.Fatal("the hold outlived its turns", got.Header())
	}
	// A row that is not a session record is ignored, and an affinity pin is
	// left for the affinity table.
	c := three.config.Load()
	rest := three.applyRemoteTrajectory(c, []store.RoutingPin{
		{ID: strings.Repeat("ab", 32), Alias: "agent", Target: strings.Repeat("ff", 32), TTL: time.Minute},
		{ID: "zz", Alias: "agent", Target: "zz", TTL: time.Minute},
		{ID: strings.Repeat("cd", 32), Alias: "public", Target: strings.Repeat("01", 32), TTL: time.Minute},
	})
	if len(rest) != 1 || rest[0].Alias != "public" {
		t.Fatalf("%+v", rest)
	}
	var poisoned affinityKey
	for i := range poisoned {
		poisoned[i] = 0xab
	}
	if three.trajectory.load(c, "agent", poisoned).valid {
		t.Fatal("a malformed row became a session")
	}
}

// The decision is on the response headers, the metrics, the request span
// and the usage event, and none of them carries tool output, a tool
// argument or the session value.
func TestTrajectorySignalsCarryNoContent(t *testing.T) {
	s, up := trajectoryFixture(t, nil)
	up.cached.Store(40)
	secretSession, secretOutput := "sess-PRIVATE-7781", "TOKEN-IN-OUTPUT-9917"
	leaky := toolStep{tool: "Bash", args: `{"command":"pytest -k PRIVATE_ARG_5512"}`, output: secretOutput + "\n1 failed\nexit code 1", failed: true}
	for _, steps := range [][]toolStep{{stepRead}, {leaky, leaky}, {stepEdit, stepEdit, stepEdit}} {
		field, value := trajectoryConversation("messages", steps)
		raw, _ := json.Marshal(map[string]any{"model": "agent", "max_tokens": 8, field: value})
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Session-Id", secretSession)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		for name, values := range w.Header() {
			if joined := name + strings.Join(values, ","); strings.Contains(joined, "PRIVATE") || strings.Contains(joined, secretOutput) {
				t.Fatal("a header carries content", name, values)
			}
		}
	}
	metrics := call(s, "GET", "/metrics", "", "").Body.String()
	for _, want := range []string{
		`gateway_auto_route_decisions_total{alias="agent",strategy="trajectory",route="default",reason="default"} 1`,
		`gateway_auto_route_decisions_total{alias="agent",strategy="trajectory",route="complex",reason="override"} 1`,
		`gateway_auto_route_decisions_total{alias="agent",strategy="trajectory",route="complex",reason="hold"} 1`,
		`gateway_auto_route_switches_total{alias="agent",direction="up"} 1`,
		`gateway_auto_route_decision_duration_seconds_count{strategy="trajectory"} 3`,
		`gateway_auto_route_cache_turns_total{alias="agent",transition="first",cache="hit"} 1`,
		`gateway_auto_route_cache_turns_total{alias="agent",transition="switched",cache="hit"} 1`,
		`gateway_auto_route_cache_turns_total{alias="agent",transition="kept",cache="hit"} 1`,
		`gateway_auto_route_tokens_total{alias="agent",transition="switched",kind="cached_input"} 40`,
		`gateway_auto_route_tokens_total{alias="agent",transition="switched",kind="input"} 100`,
		`gateway_auto_route_sessions{alias="agent"} 1`,
		`gateway_auto_route_holds_active{alias="agent"} 1`,
		`gateway_auto_route_stateless_total{alias="agent"} 0`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	for _, leak := range []string{"PRIVATE", secretOutput, "pytest", "Bash"} {
		if strings.Contains(metrics, leak) {
			t.Errorf("metrics carry %s", leak)
		}
	}
	// The span attributes and the usage event, from the facts of a held
	// turn.
	facts := &autoRouteFacts{alias: "agent", strategy: "trajectory", route: "complex", reason: "hold", transition: "kept", baseline: "big", target: "big", confidence: -0.8337, holdRemaining: 1, windowResults: 3, scored: true}
	attrs := map[string]any{}
	setAutoRouteAttrs(attrs, facts)
	for key, want := range map[string]any{"gateway.auto_route.strategy": "trajectory", "gateway.auto_route.tier": "complex", "gateway.auto_route.reason": "hold", "gateway.auto_route.transition": "kept", "gateway.auto_route.baseline": "big", "gateway.auto_route.confidence": -0.8337, "gateway.auto_route.hold_remaining": 1, "gateway.auto_route.window_results": 3, "gateway.auto_route.stateless": false} {
		if attrs[key] != want {
			t.Errorf("span attribute %s = %v", key, attrs[key])
		}
	}
	// The exported server span carries the same attributes.
	if exported := serverSpanAttributes(&usageState{routeFacts: facts}); exported["gateway.auto_route.reason"] != "hold" || exported["gateway.auto_route.transition"] != "kept" {
		t.Fatalf("exported span attributes %v", exported)
	}
	if serverSpanAttributes(&usageState{}) != nil {
		t.Fatal("a request that was not routed allocates span attributes")
	}
	in, out := int64(100), int64(5)
	event := store.UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out}
	s.applyAutoRoute(&event, s.config.Load(), &usageState{autoRoute: "agent", routeFacts: facts})
	if event.AutoRouteChoice != "complex" || event.AutoRouteReason != "hold" || event.AutoRouteTransition != "kept" {
		t.Fatalf("%+v", event)
	}
	raw, _ := json.Marshal(event)
	if !strings.Contains(string(raw), `"auto_route_choice":"complex"`) || !strings.Contains(string(raw), `"auto_route_transition":"kept"`) {
		t.Fatal(string(raw))
	}
	// An event of a request that was not routed stays as it was.
	plain, _ := json.Marshal(store.UsageEvent{Status: 200})
	if strings.Contains(string(plain), "auto_route") {
		t.Fatal(string(plain))
	}
}

// The routing test takes a conversation and shows the score, the signals,
// the override and the tier, without writing session state.
func TestTrajectoryRoutingTestTakesAConversation(t *testing.T) {
	s, _ := trajectoryFixture(t, nil)
	c := s.config.Load()
	model := &c.Models[len(c.Models)-1]
	tester := &config.Key{ID: "auto-route-test", AllowedModels: []string{"*"}}
	_, value := trajectoryConversation("chat", []toolStep{stepRead, stepFail, stepFail})
	raw, _ := json.Marshal(value)
	in := autoRouteInput{history: chatHistory(raw, 2000), dryRun: true}
	d := s.decideAutoRoute(t.Context(), c, tester, model, in)
	if d.Strategy != "trajectory" || d.Tier != "complex" || d.Target != "big" || d.Reason != "override" || d.Override != "repeated_failure" || d.Direction != "up" || d.WindowResults != 3 || !d.Stateless || !strings.Contains(strings.Join(d.Signals, ","), "repeated failure") {
		t.Fatalf("%+v", d)
	}
	// From a held position, as the session would be.
	key := affinityKey{1}
	in.session, in.testState = &key, &trajectoryState{valid: true, position: 2, hold: 1}
	_, value = trajectoryConversation("chat", []toolStep{stepEdit, stepEdit, stepEdit})
	raw, _ = json.Marshal(value)
	in.history = chatHistory(raw, 2000)
	d = s.decideAutoRoute(t.Context(), c, tester, model, in)
	if d.Reason != "hold" || d.Tier != "complex" || d.HoldRemaining != 0 || d.Score >= 0 {
		t.Fatalf("%+v", d)
	}
	if rows := s.trajectoryStatuses(c); rows[0].Sessions != 0 {
		t.Fatal("the test wrote session state", rows)
	}
}

// The other strategies route Messages and Responses too: the last user
// text is read from each surface, also when the turn ends in tool results.
func TestComplexityRoutesMessagesAndResponses(t *testing.T) {
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) {
		a.Strategy, a.Trajectory = "complexity", nil
		a.KeywordRules = []config.ComplexityKeywordRule{{Keywords: []string{"tests pass"}, Tier: "complex"}}
	})
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["tool_aware_routing"] = false })
	for _, surface := range agentSurfaces {
		for _, steps := range [][]toolStep{nil, {stepRead, stepEdit}} {
			got := agentSend(s, testToken, surface, "", false, steps)
			if got.Code != 200 || got.Header().Get("X-Gateway-Auto-Route") != "complex" || up.last() != "big-upstream" || got.Header().Get("X-Gateway-Auto-Route-Reason") != "" {
				t.Fatalf("%s: %d %v %s", surface, got.Code, got.Header(), got.Body.String())
			}
		}
	}
}

// One request cannot make the view expensive: a user message of very many
// text blocks is read in linear time.
func TestAgentHistoryIsLinearInTextBlocks(t *testing.T) {
	var b strings.Builder
	b.WriteString(`[{"role":"user","content":[`)
	const blocks = 80000
	for i := range blocks {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"type":"text","text":"a"}`)
	}
	b.WriteString(`]}]`)
	started := time.Now()
	h := messagesHistory(json.RawMessage(b.String()), 2000)
	// Quadratic joining took seconds here; linear reading takes tens of
	// milliseconds, with a wide margin for a loaded machine.
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("%d text blocks took %s", blocks, elapsed)
	}
	if !h.parsed || len(h.lastUserText) != 2000 {
		t.Fatalf("parsed %v, %d characters", h.parsed, len(h.lastUserText))
	}
}

// What the semantic and complexity strategies read from a Chat Completions
// conversation is what they always read: the last user message alone, its
// text parts joined by a space, whatever the tool fields look like.
func TestChatLastUserTextKeepsItsRules(t *testing.T) {
	for name, tc := range map[string]struct{ messages, want string }{
		"string":                 {`[{"role":"user","content":"first"},{"role":"assistant","content":"ok"},{"role":"user","content":" second "}]`, "second"},
		"parts joined by space":  {`[{"role":"user","content":[{"type":"text","text":"Please do"},{"type":"text","text":"1. this"},{"type":"image_url","image_url":{"url":"x"}}]}]`, "Please do 1. this"},
		"last user has no text":  {`[{"role":"user","content":"design a distributed system"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]`, ""},
		"last user is null":      {`[{"role":"user","content":"first"},{"role":"user","content":null}]`, ""},
		"other part types":       {`[{"role":"user","content":[{"type":"input_text","text":"no"}]}]`, ""},
		"tool turn after prompt": {`[{"role":"user","content":"prompt"},{"role":"assistant","tool_calls":[{"id":"1","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"1","content":"r"}]`, "prompt"},
		"odd tool fields":        {`[{"role":"user","content":"prompt"},{"role":"assistant","tool_calls":"nope"},{"role":"tool","tool_call_id":7,"content":"r"}]`, "prompt"},
		"not a list":             {`{"role":"user"}`, ""},
	} {
		if got := lastUserText(json.RawMessage(tc.messages), 2000); got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := lastUserText(json.RawMessage(`[{"role":"user","content":"abcdef"}]`), 3); got != "abc" {
		t.Fatal(got)
	}
}

// A canary shadow copy of a routed request goes to the alias that served
// the original: it is not decided again, counts no turn and no decision.
func TestTrajectoryShadowCopyIsNotRoutedAgain(t *testing.T) {
	s, _ := trajectoryFixture(t, nil)
	c := s.config.Load()
	model := &c.Models[len(c.Models)-1]
	_, value := trajectoryConversation("chat", fails(2))
	raw, _ := json.Marshal(value)
	body := map[string]json.RawMessage{"messages": raw}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("X-Gateway-Session-Id", "shadowed")
	r = r.WithContext(context.WithValue(r.Context(), shadowRouteKey{}, shadowRoute{alias: "small"}))
	w := httptest.NewRecorder()
	alias, routed, ok := s.routeAutoModel(w, r, &c.Keys[0], model, "chat", body)
	if !ok || alias != "small" || routed.ID != "small" || w.Header().Get("X-Gateway-Auto-Route") != "" {
		t.Fatal(ok, alias, w.Header())
	}
	if rows := s.trajectoryStatuses(c); rows[0].Sessions != 0 || rows[0].StatelessRequests != 0 {
		t.Fatalf("the copy counted: %+v", rows)
	}
	if strings.Contains(call(s, "GET", "/metrics", "", "").Body.String(), `gateway_auto_route_decisions_total{`) {
		t.Fatal("the copy counted as a decision")
	}
	// A copy whose alias the key may not call, or that is gone, sends nothing.
	r = r.WithContext(context.WithValue(r.Context(), shadowRouteKey{}, shadowRoute{alias: "nowhere"}))
	if _, _, ok := s.routeAutoModel(httptest.NewRecorder(), r, &c.Keys[0], model, "chat", body); ok {
		t.Fatal("a copy to an unknown alias was routed")
	}
}

// A turn moved for its image input serves that turn only: the session's
// tier stays where the trajectory put it, and the cache transition names
// the alias that really served.
func TestTrajectoryModalityMoveIsNotHeld(t *testing.T) {
	s, up := trajectoryFixture(t, func(a *config.AutoRoute) { a.ModalityRouting = true })
	c := s.config.Load()
	c.Models[slices.IndexFunc(c.Models, func(m config.Model) bool { return m.ID == "small" })].InputModalities = []string{"text"}
	send := func(content any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]any{"model": "agent", "messages": []map[string]any{{"role": "user", "content": content}}})
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Session-Id", "with-image")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	got := send([]map[string]any{{"type": "text", "text": "what is in this picture?"}, {"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,iVBORw0KGgo="}}})
	h := got.Header()
	if got.Code != 200 || up.last() != "big-upstream" || h.Get("X-Gateway-Auto-Route") != "complex" || h.Get("X-Gateway-Auto-Route-Reason") != "modality_escalation" || h.Get("X-Gateway-Auto-Route-Transition") != "first" {
		t.Fatal(got.Code, up.last(), h)
	}
	got = send("and in words?")
	h = got.Header()
	if got.Code != 200 || up.last() != "small-upstream" || h.Get("X-Gateway-Auto-Route") != "default" || h.Get("X-Gateway-Auto-Route-Transition") != "switched" {
		t.Fatal("the move was held", got.Code, up.last(), h)
	}
}
