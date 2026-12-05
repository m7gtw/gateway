package gateway

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Request ceilings inside a Realtime session.

// rtCeilingServer is a realtime test server with request ceilings on.
func rtCeilingServer(t *testing.T, provider *rtProvider, ceilings ...config.RequestCeiling) (*Server, string) {
	t.Helper()
	return rtTestServer(t, provider, func(s *Server) {
		c := s.config.Load()
		c.Features[config.RequestCeilingsFlag] = true
		c.Keys[0].Team = "support"
		c.RequestCeilings = ceilings
		s.realtimeState.capWait = 200 * time.Millisecond
	})
}

// rtSession is the session member of an event the provider received.
func rtMember(t *testing.T, e map[string]any, member string) map[string]any {
	t.Helper()
	m, ok := e[member].(map[string]any)
	if !ok {
		t.Fatalf("no %s in %v", member, e)
	}
	return m
}

func rtEffort(m map[string]any) any {
	if r, ok := m["reasoning"].(map[string]any); ok {
		return r["effort"]
	}
	return nil
}

// TestRealtimeCeilingsCapTheSession (GA dialect, OpenAI): the session the
// provider opens is capped before any client event, every session.update
// and every response.create is lowered ("inf" and per-response overrides
// included), a value under the cap is kept, an effort is only lowered, and
// a response without its own limit gets one until the provider confirms a
// session limit within the cap.
func TestRealtimeCeilingsCapTheSession(t *testing.T) {
	provider := newRTProvider(t)
	_, addr := rtCeilingServer(t, provider, config.RequestCeiling{Organization: "acme", MaxOutputTokens: 100}, config.RequestCeiling{Key: "test", MaxOutputTokens: 500}, config.RequestCeiling{Team: "support", ReasoningEffort: "low"})
	client, up, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	// The organization ceiling is not this key's (it has none): 500 and
	// low apply.
	up.send(map[string]any{"type": "session.created", "session": map[string]any{"type": "realtime", "max_output_tokens": "inf", "reasoning": map[string]any{"effort": "high"}}})
	update := up.expect("session.update")
	session := rtMember(t, update, "session")
	if session["type"] != "realtime" || session["max_output_tokens"] != 500.0 || rtEffort(session) != "low" || !strings.HasPrefix(update["event_id"].(string), "evt_gw_") {
		t.Fatalf("the gateway's session.update %v", update)
	}
	client.expect("session.created")

	// Before the provider confirms, a response without a limit gets one.
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_output_tokens"] != 500.0 {
		t.Fatalf("an unconfirmed session's response %v", got)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{"type": "realtime", "max_output_tokens": 9000, "reasoning": map[string]any{"effort": "xhigh"}, "instructions": "be brief"}})
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_output_tokens"] != 500.0 || rtEffort(got) != "low" || got["instructions"] != "be brief" {
		t.Fatalf("a session.update above the ceiling %v", got)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{"type": "realtime", "max_output_tokens": "inf"}})
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_output_tokens"] != 500.0 {
		t.Fatalf("inf %v", got)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{"type": "realtime", "max_output_tokens": 200, "reasoning": map[string]any{"effort": "minimal"}}})
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_output_tokens"] != 200.0 || rtEffort(got) != "minimal" {
		t.Fatalf("a lower limit and effort are kept %v", got)
	}
	// Still unconfirmed: the client's own lower limit is what is added.
	client.send(map[string]any{"type": "response.create", "response": map[string]any{"instructions": "x"}})
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_output_tokens"] != 200.0 || got["instructions"] != "x" {
		t.Fatalf("the client's lower session limit %v", got)
	}
	up.send(map[string]any{"type": "session.updated", "session": map[string]any{"type": "realtime", "max_output_tokens": 200}})
	client.expect("session.updated")
	// Confirmed within the cap: a response without a limit is left alone,
	// a per-response override is capped, "inf" included.
	client.send(map[string]any{"type": "response.create"})
	if got := up.expect("response.create"); got["response"] != nil {
		t.Fatalf("a confirmed session's response was changed %v", got)
	}
	client.send(map[string]any{"type": "response.create", "response": map[string]any{"max_output_tokens": 4000, "reasoning": map[string]any{"effort": "medium"}}})
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_output_tokens"] != 500.0 || rtEffort(got) != "low" {
		t.Fatalf("a per-response override %v", got)
	}
	client.send(map[string]any{"type": "response.create", "response": map[string]any{"max_output_tokens": "inf"}})
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_output_tokens"] != 500.0 {
		t.Fatalf("a per-response inf %v", got)
	}
	// Under a ceiling, an event the gateway cannot read is not sent.
	client.sendRaw(wsEncode(wsOpText, []byte("{not json"), true))
	if got := client.expect("error"); rtMember(t, got, "error")["code"] != "invalid_event" {
		t.Fatalf("unreadable event %v", got)
	}
	up.quiet(100 * time.Millisecond)
}

// TestRealtimeCeilingsBetaDialect (beta and Azure preview sessions): the
// limit is max_response_output_tokens, and the gateway's session.update
// carries no GA session type.
func TestRealtimeCeilingsBetaDialect(t *testing.T) {
	provider := newRTProvider(t)
	_, addr := rtCeilingServer(t, provider, config.RequestCeiling{Key: "test", MaxOutputTokens: 300})
	client, up, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	up.send(map[string]any{"type": "session.created", "session": map[string]any{"object": "realtime.session", "max_response_output_tokens": 4096}})
	session := rtMember(t, up.expect("session.update"), "session")
	if session["max_response_output_tokens"] != 300.0 || session["type"] != nil || session["max_output_tokens"] != nil {
		t.Fatalf("beta session.update %v", session)
	}
	client.expect("session.created")
	client.send(map[string]any{"type": "response.create", "response": map[string]any{"modalities": []string{"text"}}})
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_response_output_tokens"] != 300.0 {
		t.Fatalf("beta response %v", got)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{"max_response_output_tokens": "inf"}})
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_response_output_tokens"] != 300.0 {
		t.Fatalf("beta inf %v", got)
	}
}

// TestRealtimeCeilingsWithoutSessionCreated: client events wait for the
// session the provider opens; when none is announced in time, the gateway
// configures it before the first client event, and the model's own
// maximum bounds the limit it adds. A session already within the ceiling
// gets no session.update.
func TestRealtimeCeilingsWithoutSessionCreated(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtCeilingServer(t, provider, config.RequestCeiling{Key: "test", MaxOutputTokens: 800})
	c := s.config.Load()
	c.Quotas.Rates = append(c.Quotas.Rates, config.QuotaRate{ProviderID: "openai_rt", Model: "upstream-model", MaxOutputTokens: 600})
	client, up, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	client.send(map[string]any{"type": "session.update", "session": map[string]any{"type": "realtime", "instructions": "hi"}})
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_output_tokens"] != 600.0 || got["instructions"] != nil {
		t.Fatalf("the gateway configures the session first: %v", got)
	}
	if got := rtMember(t, up.expect("session.update"), "session"); got["instructions"] != "hi" || got["max_output_tokens"] != nil {
		t.Fatalf("then the client's event, unchanged: %v", got)
	}
	// A late session.created is not answered with a second session.update.
	up.send(map[string]any{"type": "session.created", "session": map[string]any{"type": "realtime", "max_output_tokens": "inf"}})
	client.expect("session.created")
	up.quiet(100 * time.Millisecond)

	client2, up2, status := rtConnect(t, addr, provider)
	if client2 == nil {
		t.Fatal(status)
	}
	up2.send(map[string]any{"type": "session.created", "session": map[string]any{"type": "realtime", "max_output_tokens": 100}})
	client2.expect("session.created")
	up2.quiet(100 * time.Millisecond)
}

// TestRealtimeCeilingsReservation: under an output ceiling the reservation
// of a response is never above the cap, for the session's limit, "inf"
// and a per-response override alike.
func TestRealtimeCeilingsReservation(t *testing.T) {
	c := &config.Config{}
	rs := &rtSession{cfg: c, capped: &requestCeiling{maxOutput: 300}, audioBytesPerSecond: realtimeDefaultAudioBytesPerSecond}
	big := int64(9000)
	if _, out := rs.estimate(nil, false); out != 300 {
		t.Fatalf("inf reserves %d", out)
	}
	if _, out := rs.estimate(&big, true); out != 300 {
		t.Fatalf("an override reserves %d", out)
	}
	small := int64(120)
	rs.maxOutput = &small
	if _, out := rs.estimate(nil, false); out != 120 {
		t.Fatalf("a lower session limit reserves %d", out)
	}
	rs.capped = nil
	if _, out := rs.estimate(&big, true); out != 9000 {
		t.Fatalf("without a ceiling %d", out)
	}
}

// rtUpgrade sends an upgrade to path and returns the status and headers.
func rtUpgrade(t *testing.T, addr, path string) (int, http.Header) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(rtWait))
	conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + testToken + "\r\n\r\n"))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header
}

// TestRealtimeCeilingsDefaultModel: a session that names no model takes
// the ceiling's default model, checked like a named one; without a
// default it is refused as before. The 101 says which ceiling applies.
func TestRealtimeCeilingsDefaultModel(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtCeilingServer(t, provider, config.RequestCeiling{Team: "support", DefaultModel: "public", MaxOutputTokens: 700})
	code, h := rtUpgrade(t, addr, "/v1/realtime")
	if code != 101 || h.Get("X-Gateway-Default-Model") != "public" || h.Get("X-Gateway-Request-Ceiling") != "max_output_tokens=700" {
		t.Fatal(code, h)
	}
	provider.accept(t)
	c := s.config.Load()
	// A browser token for a session that names no model is bound to the
	// default model.
	c.Features["realtime_client_secrets"] = true
	if got := callAs(s, testToken, "POST", "/v1/realtime/client_secrets", `{"session":{"type":"realtime"}}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"model":"public"`) || got.Header().Get("X-Gateway-Default-Model") != "public" {
		t.Fatal("client secret default model", got.Code, got.Body.String())
	}
	c.Models = append(c.Models, config.Model{ID: "other", Capabilities: []string{"realtime"}, Targets: c.Models[0].Targets})
	c.RequestCeilings = []config.RequestCeiling{{Team: "support", DefaultModel: "other"}}
	if code, _ := rtUpgrade(t, addr, "/v1/realtime"); code != 403 {
		t.Fatalf("a default model the key may not use: %d", code)
	}
	c.RequestCeilings = nil
	if code, _ := rtUpgrade(t, addr, "/v1/realtime"); code != 400 {
		t.Fatalf("no model and no default: %d", code)
	}
}

// TestRequestCeilingsPassthroughStillRefused: passthrough forwards raw
// bytes, so it keeps refusing under an output or effort ceiling, while a
// Realtime session is no longer refused for it.
func TestRequestCeilingsPassthroughStillRefused(t *testing.T) {
	lab := newCeilingLab(t, config.RequestCeiling{Key: "test", MaxOutputTokens: 100})
	c := lab.s.config.Load()
	c.Features["provider_passthrough"], c.Features["realtime"] = true, true
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/passthrough/public/x", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer "+testToken)
	lab.s.Handler().ServeHTTP(w, r)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "request_ceiling_unsupported") {
		t.Fatalf("passthrough %d %s", w.Code, w.Body.String())
	}
	r = httptest.NewRequest("GET", "/v1/realtime?model=public", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Connection", "Upgrade")
	w = httptest.NewRecorder()
	lab.s.Handler().ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "request_ceiling_unsupported") {
		t.Fatalf("realtime refused %d %s", w.Code, w.Body.String())
	}
}

// TestRealtimeCeilingsOrganizationIsolationPostgres: an organization's
// stored ceiling caps the sessions of its teams' keys and nothing of
// another organization's.
func TestRealtimeCeilingsOrganizationIsolationPostgres(t *testing.T) {
	provider := newRTProvider(t)
	l := newOrgAdminLabWith(t, provider.url+"/v1")
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["realtime"], c.Features[config.RequestCeilingsFlag] = true, true
		c.Models[0].Capabilities = []string{"chat", "realtime"}
		c.Keys[0].Team = l.acmeTeam
	})
	if got := l.asAdmin("PUT", "/api/admin/organizations/"+l.acme+"/request-ceiling", `{"version":0,"max_output_tokens":300,"reasoning_effort":"low"}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	gateway := httptest.NewServer(l.s.Handler())
	t.Cleanup(gateway.Close)
	addr := strings.TrimPrefix(gateway.URL, "http://")
	created := map[string]any{"type": "session.created", "session": map[string]any{"type": "realtime", "max_output_tokens": "inf", "reasoning": map[string]any{"effort": "high"}}}
	over := map[string]any{"type": "response.create", "response": map[string]any{"max_output_tokens": 9000, "reasoning": map[string]any{"effort": "high"}}}

	client, up, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	up.send(created)
	if got := rtMember(t, up.expect("session.update"), "session"); got["max_output_tokens"] != 300.0 || rtEffort(got) != "low" {
		t.Fatalf("acme session %v", got)
	}
	client.expect("session.created")
	client.send(over)
	if got := rtMember(t, up.expect("response.create"), "response"); got["max_output_tokens"] != 300.0 || rtEffort(got) != "low" {
		t.Fatalf("acme response %v", got)
	}

	editLiveConfig(l.s, func(c *config.Config) { c.Keys[0].Team = l.globTeam })
	client, up, status = rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	up.send(created)
	client.expect("session.created")
	client.send(over)
	got := rtMember(t, up.expect("response.create"), "response")
	if got["max_output_tokens"] != 9000.0 || rtEffort(got) != "high" {
		t.Fatalf("another organization's session was capped: %v", got)
	}
}
