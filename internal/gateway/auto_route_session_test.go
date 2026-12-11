package gateway

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

const (
	simplePrompt    = "hello there"
	reasoningPrompt = "Think step by step and evaluate the pros and cons of each option, then deduce the answer"
)

// sessionHoldFixture is the auto-route fixture with the alias "auto" as a
// complexity router that holds sessions: simple is served by public
// (upstream-model), complex by coder and reasoning by weather.
func sessionHoldFixture(t *testing.T, mode string) (*Server, *config.Config, *config.Model) {
	t.Helper()
	s, _, _ := autoRouteFixture(t)
	c := s.config.Load()
	c.Features["auto_route_session_hold"] = true
	auto := &c.Models[len(c.Models)-1]
	auto.AutoRoute = &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public", "complex": "coder", "reasoning": "weather"}, Session: &config.AutoRouteSession{Mode: mode}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return s, c, auto
}

func sessionChat(s *Server, token, session, prompt string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]any{"model": "auto", "messages": []map[string]any{{"role": "user", "content": prompt}}})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	if session != "" {
		r.Header.Set("X-Gateway-Session-Id", session)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// routedTo is the tier or route, the reason header and the upstream model of
// an answered request.
func routedTo(t *testing.T, got *httptest.ResponseRecorder) [3]string {
	t.Helper()
	if got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	var body struct {
		Choices []struct {
			Message struct{ Content string }
		}
	}
	json.Unmarshal(got.Body.Bytes(), &body)
	upstream := ""
	if len(body.Choices) == 1 {
		upstream = strings.TrimPrefix(body.Choices[0].Message.Content, "served by ")
	}
	return [3]string{got.Header().Get("X-Gateway-Auto-Route"), got.Header().Get("X-Gateway-Auto-Route-Reason"), upstream}
}

// A session that reached a higher tier is served by it on a request that
// alone would go lower, and only that session: another session, another key
// and a request without the header are judged alone.
func TestSessionHoldKeepsTheHighestTier(t *testing.T) {
	s, c, _ := sessionHoldFixture(t, "")
	held := [3]string{"reasoning", "session_hold", "weather-upstream"}
	alone := [3]string{"simple", "", "upstream-model"}
	for i, tc := range []struct {
		session, prompt string
		want            [3]string
	}{
		{"a", simplePrompt, alone},
		{"a", reasoningPrompt, [3]string{"reasoning", "", "weather-upstream"}},
		{"a", simplePrompt, held},
		{"b", simplePrompt, alone},
		{"", simplePrompt, alone},
		{"a", simplePrompt, held},
	} {
		if got := routedTo(t, sessionChat(s, testToken, tc.session, tc.prompt)); got != tc.want {
			t.Fatalf("request %d: %v, want %v", i, got, tc.want)
		}
	}
	c.Keys = append(c.Keys, c.Keys[0])
	c.Keys[1].ID = "second"
	second := "gw_second_key_with_enough_entropy_0002"
	c.Keys[1].SHA256 = sha256Hex(second)
	if got := routedTo(t, sessionChat(s, second, "a", simplePrompt)); got != alone {
		t.Fatal("another key inherited the hold", got)
	}
	status := s.sessionHoldStatuses(c)
	if len(status) != 1 || status[0].Alias != "auto" || status[0].Mode != "hold_highest" || status[0].Strategy != "complexity" || status[0].Sessions != 3 || status[0].StatelessRequests != 1 || status[0].Header != "X-Gateway-Session-Id" || status[0].TTLSeconds != 3600 || status[0].MaxEntries != 10000 {
		t.Fatalf("%+v", status)
	}
	// A hold never widens access: a held alias the key may no longer call
	// is not served, and the hold is back when it may.
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder"}
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != alone {
		t.Fatal("the hold served an alias the key may not call", got)
	}
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder", "weather"}
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != held {
		t.Fatal("the hold was lost", got)
	}
	// The hold lives for the TTL after the session's last request.
	now := time.Now()
	s.trajectory.now = func() time.Time { return now.Add(59 * time.Minute) }
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != held {
		t.Fatal("the hold expired early", got)
	}
	s.trajectory.now = func() time.Time { return now.Add(118 * time.Minute) }
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != held {
		t.Fatal("a request did not renew the hold", got)
	}
	s.trajectory.now = func() time.Time { return now.Add(179 * time.Minute) }
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != alone {
		t.Fatal("the hold outlived its TTL", got)
	}
	// With the flag off the block does nothing.
	routedTo(t, sessionChat(s, testToken, "c", reasoningPrompt))
	c.Features["auto_route_session_hold"] = false
	if got := routedTo(t, sessionChat(s, testToken, "c", simplePrompt)); got != alone {
		t.Fatal("held with the flag off", got)
	}
}

// pin_first keeps a session on the first tier decided for it: a later
// request is not moved up either.
func TestSessionHoldPinFirst(t *testing.T) {
	s, c, auto := sessionHoldFixture(t, config.SessionHoldPinFirst)
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != [3]string{"simple", "", "upstream-model"} {
		t.Fatal(got)
	}
	if got := routedTo(t, sessionChat(s, testToken, "a", reasoningPrompt)); got != [3]string{"simple", "session_hold", "upstream-model"} {
		t.Fatal("pin_first moved the session", got)
	}
	// A pin on a tier the router no longer has is dropped: the request
	// decides again and pins what it decided.
	auto.AutoRoute.Tiers = map[string]string{"complex": "coder", "reasoning": "weather"}
	if got := routedTo(t, sessionChat(s, testToken, "a", reasoningPrompt)); got != [3]string{"reasoning", "", "weather-upstream"} {
		t.Fatal("a stale pin was served", got)
	}
	if got := routedTo(t, sessionChat(s, testToken, "a", simplePrompt)); got != [3]string{"reasoning", "session_hold", "weather-upstream"} {
		t.Fatal("the new pin was not kept", got)
	}
	if status := s.sessionHoldStatuses(c); status[0].Mode != "pin_first" || status[0].Sessions != 1 {
		t.Fatalf("%+v", status)
	}
}

// On a semantic router the session is pinned by the first request that
// matches a route, and a pinned request costs no embedding call.
func TestSessionHoldPinsASemanticRoute(t *testing.T) {
	s, embeddings, embeddingsDown := autoRouteFixture(t)
	c := s.config.Load()
	c.Features["auto_route_session_hold"] = true
	auto := &c.Models[len(c.Models)-1]
	auto.AutoRoute.Session = &config.AutoRouteSession{Header: "X-Gateway-Session-Id", TTL: "10m", MaxEntries: 100}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	// A request no route matches pins nothing.
	if got := routedTo(t, sessionChat(s, testToken, "a", "Tell me a joke")); got != [3]string{"default", "", "upstream-model"} {
		t.Fatal(got)
	}
	if got := routedTo(t, sessionChat(s, testToken, "a", "Write a Python function that sorts")); got != [3]string{"code", "", "coder-upstream"} {
		t.Fatal(got)
	}
	before := embeddings.Load()
	for _, prompt := range []string{"Tell me a joke", "Is rain expected at the weekend?"} {
		if got := routedTo(t, sessionChat(s, testToken, "a", prompt)); got != [3]string{"code", "session_hold", "coder-upstream"} {
			t.Fatalf("%q left the pinned route: %v", prompt, got)
		}
	}
	if embeddings.Load() != before {
		t.Fatal("a pinned request called the embedding model", embeddings.Load()-before)
	}
	// The pin holds when the embedding model is down; a session without
	// one degrades to the default as before.
	embeddingsDown.Store(true)
	if got := routedTo(t, sessionChat(s, testToken, "a", "Is rain expected at the weekend?")); got[0] != "code" {
		t.Fatal(got)
	}
	if got := routedTo(t, sessionChat(s, testToken, "b", "Is rain expected at the weekend?")); got != [3]string{"default", "", "upstream-model"} {
		t.Fatal(got)
	}
}

// What a session holds only moves up under hold_highest and never moves
// under pin_first, whatever the order two requests or two replicas write in.
func TestSessionHoldRecordMerge(t *testing.T) {
	tier := func(i int) sessionHoldState { return sessionHoldState{valid: true, tier: i} }
	route := func(name string) sessionHoldState {
		return sessionHoldState{valid: true, tier: -1, route: aliasHash(name)}
	}
	for _, tc := range []struct {
		mode          string
		current, next sessionHoldState
		want          sessionHoldState
	}{
		{config.SessionHoldHighest, sessionHoldState{}, tier(1), tier(1)},
		{config.SessionHoldHighest, tier(1), tier(3), tier(3)},
		{config.SessionHoldHighest, tier(3), tier(0), tier(3)},
		{config.SessionHoldHighest, tier(2), sessionHoldState{}, tier(2)},
		{config.SessionHoldPinFirst, tier(1), tier(3), tier(1)},
		{config.SessionHoldPinFirst, route("code"), route("forecast"), route("code")},
		{config.SessionHoldPinFirst, sessionHoldState{}, route("forecast"), route("forecast")},
	} {
		if got := mergeSessionHold(tc.mode, tc.current, tc.next, false); got != tc.want {
			t.Fatalf("%s %+v + %+v = %+v", tc.mode, tc.current, tc.next, got)
		}
		// The highest tier is the highest tier wherever it was reached.
		if got := mergeSessionHold(tc.mode, tc.current, tc.next, true); tc.mode == config.SessionHoldHighest && got != tc.want {
			t.Fatalf("%s from another replica: %+v + %+v = %+v", tc.mode, tc.current, tc.next, got)
		}
	}
	// Two replicas that each pinned a session before they heard of each
	// other end on the same pin, whichever record reaches the other first.
	for _, pair := range [][2]sessionHoldState{{route("code"), route("forecast")}, {tier(0), tier(3)}, {tier(2), tier(1)}} {
		here := mergeSessionHold(config.SessionHoldPinFirst, pair[0], pair[1], true)
		there := mergeSessionHold(config.SessionHoldPinFirst, pair[1], pair[0], true)
		if here != there || here != pair[0] && here != pair[1] {
			t.Fatalf("replicas disagree on a pin: %+v and %+v", here, there)
		}
	}
	for _, state := range []sessionHoldState{tier(0), tier(3), route("code")} {
		if got := decodeSessionHold(state.encode()); got != state {
			t.Fatalf("%+v read back as %+v", state, got)
		}
	}
	// A record of another kind, of an unknown tier or naming nothing is no
	// hold.
	for name, raw := range map[string]affinityTarget{
		"zero":         {},
		"trajectory":   trajectoryState{valid: true, position: 2, hold: 1}.encode(),
		"tier 5":       {sessionHoldVersion, 5},
		"no route":     {sessionHoldVersion, 0},
		"tier + route": {sessionHoldVersion, 2, 0, 0, 0, 0, 0, 1},
	} {
		if decodeSessionHold(raw).valid {
			t.Fatalf("%s decoded as a hold", name)
		}
	}
}

// Two requests of one session that arrive together both find no hold. The
// record is merged before it is read, so the second is served as the first
// left the session: on the higher tier under hold_highest, on the first
// pin under pin_first.
func TestSessionHoldRequestsThatArriveTogether(t *testing.T) {
	for mode, want := range map[string]string{config.SessionHoldHighest: "reasoning", config.SessionHoldPinFirst: "simple"} {
		s, c, auto := sessionHoldFixture(t, mode)
		key := affinityKey{1}
		in := autoRouteInput{session: &key}
		permitted := func(string) bool { return true }
		first, second, third := s.sessionHoldTurn(c, auto, in, permitted), s.sessionHoldTurn(c, auto, in, permitted), s.sessionHoldTurn(c, auto, in, permitted)
		easy := autoRouteDecision{Route: "simple", Target: "public", Reason: "complexity"}
		hard := autoRouteDecision{Route: "reasoning", Target: "weather", Reason: "complexity"}
		late := autoRouteDecision{Route: "simple", Target: "public", Reason: "complexity"}
		first.apply(&easy)
		second.apply(&hard)
		third.apply(&late)
		if easy.Route != "simple" || hard.Route != want || late.Route != want {
			t.Fatalf("%s: served %s, %s, %s; the session holds %s", mode, easy.Route, hard.Route, late.Route, want)
		}
		if moved := hard; want == "simple" && (moved.Target != "public" || moved.Reason != "session_hold" || !moved.Hold.Applied) {
			t.Fatalf("%s: the pin did not serve the second request: %+v", mode, moved)
		}
		if held := late; want == "reasoning" && (held.Target != "weather" || held.Reason != "session_hold" || !held.Hold.Applied) {
			t.Fatalf("%s: the higher tier did not serve the third request: %+v", mode, held)
		}
	}
}

// A hold written on one replica holds on another, a record from another
// replica never lowers a session, and a malformed row is ignored.
func TestSessionHoldSharedAcrossReplicas(t *testing.T) {
	shared := &memoryRoutingStore{pins: map[string]store.RoutingPin{}, at: map[string]time.Time{}}
	replica := func() *Server {
		s, _, _ := sessionHoldFixture(t, "")
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["shared_routing_state"] = true })
		s.routingState.override = shared
		s.routingSecretState.once.Do(func() {
			s.routingSecretState.key, s.routingSecretState.source = []byte("session-hold-shared-deployment-pin-key"), "provider_encryption_key"
		})
		return s
	}
	one, two := replica(), replica()
	routedTo(t, sessionChat(one, testToken, "moving", reasoningPrompt))
	one.syncRoutingState(context.Background())
	two.syncRoutingState(context.Background())
	if got := routedTo(t, sessionChat(two, testToken, "moving", simplePrompt)); got != [3]string{"reasoning", "session_hold", "weather-upstream"} {
		t.Fatal("the second replica did not hold", got)
	}
	// The stored row is a keyed digest and an opaque record: it names no
	// session, key or alias target.
	for id, pin := range shared.pins {
		if len(id) != 64 || len(pin.Target) != 64 || strings.Contains(id+pin.Target, "moving") || pin.Alias != "auto" {
			t.Fatalf("%s %+v", id, pin)
		}
	}
	c := two.config.Load()
	var id string
	for key := range shared.pins {
		id = key
	}
	lower := sessionHoldState{valid: true, tier: 0}.encode()
	rest := two.applyRemoteTrajectory(c, []store.RoutingPin{
		{ID: id, Alias: "auto", Target: hex.EncodeToString(lower[:]), TTL: time.Hour},
		{ID: strings.Repeat("ab", 32), Alias: "auto", Target: strings.Repeat("ff", 32), TTL: time.Minute},
		{ID: "zz", Alias: "auto", Target: "zz", TTL: time.Minute},
		{ID: strings.Repeat("cd", 32), Alias: "public", Target: strings.Repeat("01", 32), TTL: time.Minute},
	})
	if len(rest) != 1 || rest[0].Alias != "public" {
		t.Fatalf("%+v", rest)
	}
	if got := routedTo(t, sessionChat(two, testToken, "moving", simplePrompt)); got[0] != "reasoning" {
		t.Fatal("a record from another replica lowered the session", got)
	}
	if status := two.sessionHoldStatuses(c); status[0].Sessions != 1 {
		t.Fatalf("a malformed row became a session: %+v", status)
	}
}

// The session block is refused where it cannot work.
func TestSessionHoldValidation(t *testing.T) {
	for name, change := range map[string]func(*config.Config, *config.AutoRoute){
		"flag off":             func(c *config.Config, _ *config.AutoRoute) { c.Features["auto_route_session_hold"] = false },
		"flag without routing": func(c *config.Config, _ *config.AutoRoute) { c.Features["auto_routing"] = false },
		"unknown mode":         func(_ *config.Config, a *config.AutoRoute) { a.Session.Mode = "hold_lowest" },
		"credential header":    func(_ *config.Config, a *config.AutoRoute) { a.Session.Header = "Authorization" },
		"ttl below a minute":   func(_ *config.Config, a *config.AutoRoute) { a.Session.TTL = "30s" },
		"ttl above a day":      func(_ *config.Config, a *config.AutoRoute) { a.Session.TTL = "25h" },
		"ttl not a duration":   func(_ *config.Config, a *config.AutoRoute) { a.Session.TTL = "soon" },
		"too few entries":      func(_ *config.Config, a *config.AutoRoute) { a.Session.MaxEntries = 99 },
		"too many entries":     func(_ *config.Config, a *config.AutoRoute) { a.Session.MaxEntries = 100001 },
		"hold_highest on routes": func(c *config.Config, a *config.AutoRoute) {
			*a = config.AutoRoute{EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{{Name: "code", Target: "coder", Utterances: []string{"fix this function"}}}, Session: &config.AutoRouteSession{Mode: config.SessionHoldHighest}}
		},
		"trajectory": func(c *config.Config, a *config.AutoRoute) {
			c.Features["tool_aware_routing"] = true
			a.Strategy = config.AutoRouteTrajectory
		},
	} {
		_, c, auto := sessionHoldFixture(t, "")
		change(c, auto.AutoRoute)
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	_, c, auto := sessionHoldFixture(t, config.SessionHoldPinFirst)
	auto.AutoRoute.Session = &config.AutoRouteSession{Mode: config.SessionHoldHighest, Header: "X-Conversation", TTL: "24h", MaxEntries: 100000}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := auto.AutoRoute.Session; got.HeaderName() != "X-Conversation" || got.TTLDuration() != 24*time.Hour || got.Capacity() != 100000 {
		t.Fatalf("%+v", got)
	}
}

// Test routing shows what a held session would get, and writes no state.
func TestSessionHoldInTheRoutingTest(t *testing.T) {
	s, _, _ := sessionHoldFixture(t, "")
	admin, csrf := semanticAdmin(t, s)
	var d autoRouteDecision
	got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"hello there","session_hold":"complex"}`)
	json.Unmarshal(got.Body.Bytes(), &d)
	if got.Code != 200 || d.Route != "complex" || d.Target != "coder" || d.Reason != "session_hold" || d.Tier != "simple" || d.Hold == nil || !d.Hold.Applied || d.Hold.Held != "complex" || d.Hold.Mode != "hold_highest" {
		t.Fatal(got.Code, got.Body.String())
	}
	d = autoRouteDecision{}
	got = adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, `{"model":"auto","text":"`+reasoningPrompt+`","session_hold":"complex"}`)
	json.Unmarshal(got.Body.Bytes(), &d)
	if got.Code != 200 || d.Route != "reasoning" || d.Reason == "session_hold" || d.Hold == nil || d.Hold.Applied || d.Hold.Held != "complex" {
		t.Fatal(got.Code, got.Body.String())
	}
	for _, body := range []string{
		`{"model":"auto","text":"hello there","session_hold":"medium"}`,
		`{"model":"auto","text":"hello there","session_hold":"code"}`,
	} {
		if got := adminWrite(s, "/api/admin/auto-routes/test", admin, csrf, body); got.Code != 400 {
			t.Fatal(body, got.Code)
		}
	}
	if status := s.sessionHoldStatuses(s.config.Load()); status[0].Sessions != 0 || status[0].StatelessRequests != 0 {
		t.Fatalf("the test wrote state: %+v", status)
	}
}
