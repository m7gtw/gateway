package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The Antigravity profile of subscription passthrough: the Code Assist API
// the official client (agy) calls with its own Google plan sign-in, through
// the gateway's local forwarder. Every credential below is made up and
// built at run time, so no scanner sees a token-shaped literal.

// codeAssistToken is a made-up Google access token of the shape agy sends.
func codeAssistToken(who string) string { return "ya" + "29." + who + "-made-up-google-access-0001" }

const (
	// The shape of agy 1.5.27's User-Agent, as the owner's real run sent it.
	codeAssistUA = "antigravity/cli/1.5.27 (aidev_client; os_type=linux; arch=amd64; cl=1; auth_method=consumer)"
	// Key order and spacing a re-encoding would change, in the envelope
	// agy sends: the model, the person's Cloud project, the turn and the
	// Gemini request with the session.
	codeAssistBody = "{\"model\":\"gemini-plan\", \"project\":\"made-up-project-0001\",\n \"user_prompt_id\":\"turn-made-up-0001\",\"request\":{\"contents\":[{\"role\":\"user\",\"parts\":[{\"text\":\"hi\"}]}],\"generationConfig\":{\"maxOutputTokens\":64},\"session_id\":\"sess-made-up-0003\"}}"
	// Two events of a Code Assist stream: the Gemini answer under
	// "response", the usage on the last one.
	codeAssistStream = "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"o\"}]},\"index\":0}],\"modelVersion\":\"gemini-plan\"},\"traceId\":\"trace-made-up\"}\n\n" +
		"data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"k\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":21,\"candidatesTokenCount\":4,\"thoughtsTokenCount\":3,\"totalTokenCount\":28},\"modelVersion\":\"gemini-plan\"},\"traceId\":\"trace-made-up\"}\n\n"
	codeAssistJSON = "{\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":21,\"candidatesTokenCount\":4,\"totalTokenCount\":25},\"modelVersion\":\"gemini-plan\"},\"traceId\":\"trace-made-up\"}"
)

// codeAssistConfig adds the two flags, a Code Assist connection on host and
// the alias it serves (named as Google names the model) beside the
// fixture's own alias.
func codeAssistConfig(c *config.Config, host string) {
	c.Features[config.SubscriptionPassthroughFlag] = true
	c.Features["google_code_assist"] = true
	c.Providers = append(c.Providers, config.Provider{ID: "antigravity-plan", Protocol: "code_assist", BaseURL: "https://" + host, Auth: &config.ProviderAuth{Type: config.AuthClientSubscription}})
	for i := range c.Keys {
		c.Keys[i].AllowedModels = append(c.Keys[i].AllowedModels, "gemini-plan")
	}
	c.Models = append(c.Models, config.Model{ID: "gemini-plan", Capabilities: []string{"code_assist"}, Targets: []config.Target{{Provider: "antigravity-plan", Model: "gemini-plan"}}})
}

func codeAssistFixture(t *testing.T, host string) (*Server, *planUpstream, *planTransport, *lockedBuffer) {
	t.Helper()
	upstream := newPlanUpstream(t)
	upstream.answer(200, codeAssistStream, map[string]string{"Content-Type": "text/event-stream"})
	s := fixture(t, upstream.server.URL+"/v1")
	transport := pinToFake(s, upstream)
	codeAssistConfig(s.config.Load(), host)
	if err := s.config.Load().Validate(); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	s.log = newDebugLogger(logs)
	return s, upstream, transport, logs
}

// codeAssistRequest is a call as the local forwarder relays it: agy's own
// headers and credential, the gateway key in X-Gateway-Key.
func codeAssistRequest(path, body, gatewayKey, token string) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", codeAssistUA)
	r.Header.Set("X-Goog-Api-Client", "gl-go/1.25 made-up")
	if gatewayKey != "" {
		r.Header.Set(config.GatewayKeyHeader, gatewayKey)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// Google's host receives agy's call whole: its credential, its headers on
// the profile's list, its query and its body byte for byte; nothing of the
// gateway key, of the forwarder's host choice or of a proxy in front. agy
// receives Google's answer as sent, and the tokens are read from inside
// the envelope.
func TestCodeAssistRelaysTheClientCallWhole(t *testing.T) {
	for name, tc := range map[string]struct{ path, answer, contentType string }{
		"stream": {"/code-assist/v1internal:streamGenerateContent?alt=sse", codeAssistStream, "text/event-stream"},
		"json":   {"/code-assist/v1internal:generateContent", codeAssistJSON, "application/json"},
	} {
		t.Run(name, func(t *testing.T) {
			s, upstream, transport, logs := codeAssistFixture(t, "daily-cloudcode-pa.googleapis.com")
			s.config.Load().Features["stream_usage"] = true
			upstream.answer(200, tc.answer, map[string]string{"Content-Type": tc.contentType})
			r := codeAssistRequest(tc.path, codeAssistBody, testToken, codeAssistToken("ALEX"))
			r.Header.Set("Cookie", "session=COOKIE-made-up-0004")
			r.Header.Set("X-Goog-User-Project", "made-up-quota-project")
			r.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
			for k, v := range frontProxyHeaders {
				r.Header.Set(k, v)
			}
			w := serve(s, r)
			if w.Code != 200 || w.Body.String() != tc.answer {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
			got := upstream.last(t)
			wantPath := strings.TrimPrefix(tc.path, "/code-assist")
			if hosts := transport.hosts(); len(hosts) != 1 || hosts[0] != "https://daily-cloudcode-pa.googleapis.com" || got.path != wantPath {
				t.Fatalf("Google was called at %v%s", hosts, got.path)
			}
			if got.authorization != "Bearer "+codeAssistToken("ALEX") {
				t.Errorf("Authorization %q", got.authorization)
			}
			if sha256.Sum256(got.body) != sha256.Sum256([]byte(codeAssistBody)) {
				t.Errorf("the body changed on the way:\n%s", got.body)
			}
			own := map[string]bool{"Content-Length": true, "Accept-Encoding": true, "Traceparent": true, "X-Request-Id": true}
			want := map[string]string{"User-Agent": codeAssistUA, "Content-Type": "application/json", "Authorization": "Bearer " + codeAssistToken("ALEX"), "X-Goog-Api-Client": "gl-go/1.25 made-up"}
			for k, v := range want {
				if values := got.header.Values(k); len(values) != 1 || values[0] != v {
					t.Errorf("%s = %q, want %q", k, values, v)
				}
			}
			for k := range got.header {
				if _, client := want[k]; !client && !own[k] {
					t.Errorf("%s reached Google", k)
				}
			}
			if strings.Contains(logs.text(), "ALEX-made-up") {
				t.Error("a log line carries the Google credential")
			}
		})
	}
}

// The tokens of a stream are read from the usage inside the envelope.
func TestCodeAssistStreamIsMeasured(t *testing.T) {
	s, _, _, logs := codeAssistFixture(t, "cloudcode-pa.googleapis.com")
	s.config.Load().Features["stream_usage"] = true
	w := serve(s, codeAssistRequest("/code-assist/v1internal:streamGenerateContent?alt=sse", codeAssistBody, testToken, codeAssistToken("ALEX")))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if text := logs.text(); !strings.Contains(text, `"msg":"stream_usage"`) || !strings.Contains(text, `"measurement":"reported"`) {
		t.Fatalf("the stream was not measured:\n%s", text)
	}
}

func TestCodeAssistRules(t *testing.T) {
	s, upstream, transport, logs := codeAssistFixture(t, "cloudcode-pa.googleapis.com")
	stream := "/code-assist/v1internal:streamGenerateContent?alt=sse"
	for name, tc := range map[string]struct {
		path   string
		edit   func(*http.Request)
		status int
		code   string
	}{
		// agy reads a 401 as its Google sign-in expiring: the gateway key
		// is never refused with one.
		"no gateway key":            {stream, func(r *http.Request) { r.Header.Del(config.GatewayKeyHeader) }, 403, "gateway_key_required"},
		"an unknown gateway key":    {stream, func(r *http.Request) { r.Header.Set(config.GatewayKeyHeader, "gw_not_a_key_of_this_gateway_0000") }, 403, "gateway_key_required"},
		"no Google credential":      {stream, func(r *http.Request) { r.Header.Del("Authorization") }, 401, "subscription_credential_required"},
		"an API key, not a sign-in": {stream, func(r *http.Request) { r.Header.Set("Authorization", "Bearer AIza"+"made-up-personal-key") }, 403, "subscription_sign_in_required"},
		"a key in the URL":          {stream + "&key=made-up", func(*http.Request) {}, 400, "invalid_request"},
		"a stream without alt=sse":  {"/code-assist/v1internal:streamGenerateContent", func(*http.Request) {}, 400, "invalid_request"},
		"an unknown method":         {"/code-assist/v1internal:proxyCommand", func(*http.Request) {}, 404, "subscription_path_not_forwarded"},
		"another generation method": {"/code-assist/v1internal:generateChat", func(*http.Request) {}, 404, "subscription_path_not_forwarded"},
		"not a v1internal call":     {"/code-assist/v1:generateContent", func(*http.Request) {}, 404, "route_not_found"},
		"a host outside the profile": {"/code-assist/v1internal:loadCodeAssist", func(r *http.Request) {
			r.Header.Set("X-Gateway-Code-Assist-Host", "cloudcode-pa.sandbox.googleapis.com")
		}, 400, "invalid_request"},
		"a model the key may not call": {stream, func(r *http.Request) {
			r.Body = httpBody(strings.Replace(codeAssistBody, "gemini-plan", "gemini-other", 1))
		}, 403, "model_forbidden"},
		"the alias the gateway's key pays for": {stream, func(r *http.Request) {
			r.Body = httpBody(strings.Replace(codeAssistBody, "gemini-plan", "public", 1))
		}, 422, "capability_unsupported"},
		"no request contents": {stream, func(r *http.Request) {
			r.Body = httpBody(`{"model":"gemini-plan","request":{}}`)
		}, 400, "invalid_request"},
	} {
		r := codeAssistRequest(tc.path, codeAssistBody, testToken, codeAssistToken("ALEX"))
		tc.edit(r)
		w := serve(s, r)
		if w.Code != tc.status || problemCode(w) != tc.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if upstream.count() != 0 || len(transport.hosts()) != 0 {
		t.Fatalf("a refused call reached Google: %v", transport.hosts())
	}
	// agy calls more than one model: the refusal names the one without an
	// alias, and says that the key must then be made again.
	r := codeAssistRequest(stream, strings.Replace(codeAssistBody, "gemini-plan", "gemini-3.5-flash-lite", 1), testToken, codeAssistToken("ALEX"))
	if w := serve(s, r); w.Code != 403 || !strings.Contains(w.Body.String(), "gemini-3.5-flash-lite") || !strings.Contains(w.Body.String(), "code_assist capability") || !strings.Contains(w.Body.String(), "new key") {
		t.Errorf("an unknown model: %d %s", w.Code, w.Body.String())
	}
	// Either flag off: the route does not exist.
	for _, flag := range []string{"google_code_assist", config.SubscriptionPassthroughFlag} {
		s.config.Load().Features[flag] = false
		if w := serve(s, codeAssistRequest(stream, codeAssistBody, testToken, codeAssistToken("ALEX"))); w.Code != 404 || problemCode(w) != "feature_disabled" {
			t.Errorf("%s off: %d %s", flag, w.Code, w.Body.String())
		}
		s.config.Load().Features[flag] = true
	}
	if upstream.count() != 0 {
		t.Fatal("a call with a flag off reached Google")
	}
	if strings.Contains(logs.text(), "ALEX-made-up") {
		t.Error("a log line carries the Google credential")
	}
}

// agy's setup calls go, unmetered, to the connection the key may use on
// the host the forwarder names, with the same credential rules.
func TestCodeAssistRelaysSetupCalls(t *testing.T) {
	s, upstream, transport, logs := codeAssistFixture(t, "daily-cloudcode-pa.googleapis.com")
	setup := `{"metadata":{"ideType":"ANTIGRAVITY","platform":"LINUX_AMD64"}}`
	upstream.answer(200, `{"currentTier":{"id":"free-tier"},"cloudaicompanionProject":"made-up-project-0001"}`, map[string]string{"Content-Type": "application/json", "Set-Cookie": "google=made-up"})
	r := codeAssistRequest("/code-assist/v1internal:loadCodeAssist", setup, testToken, codeAssistToken("ALEX"))
	r.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
	w := serve(s, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "free-tier") || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d %s %v", w.Code, w.Body.String(), w.Header())
	}
	got := upstream.last(t)
	if hosts := transport.hosts(); len(hosts) != 1 || hosts[0] != "https://daily-cloudcode-pa.googleapis.com" || got.path != "/v1internal:loadCodeAssist" || string(got.body) != setup || got.authorization != "Bearer "+codeAssistToken("ALEX") || got.header.Get(config.GatewayKeyHeader) != "" {
		t.Fatalf("Google received %v%s %q", hosts, got.path, got.body)
	}
	// agy 1.5.27 sets who may read a conversation after its first answer
	// (seen on every run of the owner's real session): relayed, unmetered.
	acls := `{"trajectoryId":"trajectory-made-up-0001"}`
	r = codeAssistRequest("/code-assist/v1internal:writeTrajectoryAcls", acls, testToken, codeAssistToken("ALEX"))
	r.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
	if w := serve(s, r); w.Code != 200 || upstream.last(t).path != "/v1internal:writeTrajectoryAcls" || string(upstream.last(t).body) != acls {
		t.Fatalf("writeTrajectoryAcls: %d %s", w.Code, w.Body.String())
	}
	// The onboarding operation agy polls.
	poll := httptest.NewRequest("GET", "/code-assist/v1internal/operations/op-made-up-1", nil)
	poll.Header.Set(config.GatewayKeyHeader, testToken)
	poll.Header.Set("Authorization", "Bearer "+codeAssistToken("ALEX"))
	poll.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
	if w := serve(s, poll); w.Code != 200 || upstream.last(t).path != "/v1internal/operations/op-made-up-1" {
		t.Fatalf("poll: %d %s", w.Code, w.Body.String())
	}
	// No connection on the host the client was pointed at: refused, and
	// never sent to the other host.
	before := upstream.count()
	other := codeAssistRequest("/code-assist/v1internal:loadCodeAssist", setup, testToken, codeAssistToken("ALEX"))
	if w := serve(s, other); w.Code != 403 || problemCode(w) != "model_forbidden" || upstream.count() != before {
		t.Fatalf("standard host without a connection: %d %s", w.Code, w.Body.String())
	}
	// A key that may call no Code Assist alias reaches nothing.
	for i := range s.config.Load().Keys {
		s.config.Load().Keys[i].AllowedModels = []string{"public"}
	}
	r = codeAssistRequest("/code-assist/v1internal:loadCodeAssist", setup, testToken, codeAssistToken("ALEX"))
	r.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
	if w := serve(s, r); w.Code != 403 || upstream.count() != before {
		t.Fatalf("a key without a Code Assist alias: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(logs.text(), "ALEX-made-up") {
		t.Error("a log line carries the Google credential")
	}
}

// Every call's request line names the Code Assist method, refused ones
// included, so a method a later agy adds is named by the log when the
// gateway answers 404 to it.
func TestCodeAssistLogsTheMethod(t *testing.T) {
	s, _, _, logs := codeAssistFixture(t, "daily-cloudcode-pa.googleapis.com")
	for path, want := range map[string]int{
		"/code-assist/v1internal:proxyCommand":                          404,
		"/code-assist/v1internal:loadCodeAssist":                        200,
		"/code-assist/v1internal:streamGenerateContent?alt=sse":         200,
		"/code-assist/v1internal:recordTrajectoryAnalytics?key=made-up": 404,
	} {
		r := codeAssistRequest(path, codeAssistBody, testToken, codeAssistToken("ALEX"))
		r.Header.Set("X-Gateway-Code-Assist-Host", "daily-cloudcode-pa.googleapis.com")
		if w := serve(s, r); w.Code != want {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	// A name outside the method pattern is refused and not logged.
	for _, path := range []string{"/code-assist/v1internal:" + strings.Repeat("a", 65), "/code-assist/v1internal:bad%0Aname", "/code-assist/v1internal:a.b"} {
		r := codeAssistRequest(path, codeAssistBody, testToken, codeAssistToken("ALEX"))
		if w := serve(s, r); w.Code != 404 || problemCode(w) != "route_not_found" {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	// Without a gateway key, before anything else is read.
	r := codeAssistRequest("/code-assist/v1internal:fetchUserInfo", `{}`, "", codeAssistToken("ALEX"))
	if w := serve(s, r); w.Code != 403 {
		t.Fatalf("no key: %d %s", w.Code, w.Body.String())
	}
	logged := map[string]bool{}
	for _, line := range strings.Split(logs.text(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "request" {
			continue
		}
		method, _ := entry["code_assist_method"].(string)
		logged[method] = true
	}
	for method := range logged {
		if method != "" && !codeAssistMethodName.MatchString(method) {
			t.Errorf("a request line names %q", method)
		}
	}
	if len(logged) != 6 {
		t.Errorf("request lines name %v", logged)
	}
	for _, method := range []string{"proxyCommand", "loadCodeAssist", "streamGenerateContent", "recordTrajectoryAnalytics", "fetchUserInfo"} {
		if !logged[method] {
			t.Errorf("no request line names %s: %v", method, logged)
		}
	}
	if strings.Contains(logs.text(), "ALEX-made-up") {
		t.Error("a log line carries the Google credential")
	}
}

func TestCodeAssistInner(t *testing.T) {
	for in, want := range map[string]string{
		`{"response":{"usageMetadata":{"promptTokenCount":1}},"traceId":"t"}`: `{"usageMetadata":{"promptTokenCount":1}}`,
		`{"error":{"code":429}}`: `{"error":{"code":429}}`,
		`{"response":"text"}`:    `{"response":"text"}`,
		`[DONE]`:                 `[DONE]`,
		`{"response":`:           `{"response":`,
	} {
		if got := string(codeAssistInner([]byte(in))); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func httpBody(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

// The meters read the Gemini request without Code Assist's session field,
// which a token ceiling would otherwise refuse as an unknown parameter.
func TestCodeAssistMeterRequest(t *testing.T) {
	var inner map[string]json.RawMessage
	raw := json.RawMessage(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"session_id":"s"}`)
	if err := json.Unmarshal(raw, &inner); err != nil {
		t.Fatal(err)
	}
	if got := string(codeAssistMeterRequest(inner, raw)); strings.Contains(got, "session_id") || !strings.Contains(got, `"contents"`) {
		t.Fatalf("%s", got)
	}
	camel := json.RawMessage(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"sessionId":"s"}`)
	var camelInner map[string]json.RawMessage
	if err := json.Unmarshal(camel, &camelInner); err != nil {
		t.Fatal(err)
	}
	if got := string(codeAssistMeterRequest(camelInner, camel)); strings.Contains(got, "sessionId") || !strings.Contains(got, `"contents"`) {
		t.Fatalf("protobuf JSON session: %s", got)
	}
	plain := json.RawMessage(`{"contents":[]}`)
	if got := string(codeAssistMeterRequest(map[string]json.RawMessage{"contents": json.RawMessage(`[]`)}, plain)); got != string(plain) {
		t.Fatalf("%s", got)
	}
}
