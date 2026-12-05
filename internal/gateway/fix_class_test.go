package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The fix-class audit of the reference release. Each test pins one
// defect class in this tree, whether it was found here or ruled out.

// (a) A Responses fallback never replays tool calls the client already has.
//
// The first target streams a function_call item and breaks. The client has
// the call and may already be running the tool: a second target must not be
// asked for the same turn, or the client would receive the call twice.

const fixClassResponsesTool = `{"model":"public","input":"weather in Recife?","stream":true,"tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]}`

func fixClassAbort(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		_, _ = io.WriteString(w, e+"\n\n")
	}
	w.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func TestResponsesFallbackNeverReplaysDeliveredToolCall(t *testing.T) {
	second := func(_ int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_b\",\"call_id\":\"call_b\",\"name\":\"weather\",\"arguments\":\"\"}}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_b\",\"status\":\"completed\",\"output\":[]}}\n\n")
	}
	for _, retry := range []bool{false, true} {
		first, firstCalls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
			fixClassAbort(w,
				`event: response.created`+"\n"+`data: {"type":"response.created","response":{"id":"resp_a","object":"response","status":"in_progress","output":[]}}`,
				`event: response.output_item.added`+"\n"+`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_a","call_id":"call_a","name":"weather","arguments":"","status":"in_progress"}}`,
				`event: response.function_call_arguments.delta`+"\n"+`data: {"type":"response.function_call_arguments.delta","item_id":"fc_a","output_index":0,"delta":"{\"city\":"}`)
		})
		next, nextCalls := retryUpstream(t, second)
		s := fixture(t, first.URL+"/v1", next.URL+"/v1")
		c := s.config.Load()
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"responses"}
		if retry {
			retryConfig(c, "20ms")
		}
		got := retryCall(s, "/v1/responses", fixClassResponsesTool)
		out := got.Body.String()
		if firstCalls.Load() != 1 || nextCalls.Load() != 0 {
			t.Fatalf("retry=%v: a started Responses stream was sent again: calls %d/%d", retry, firstCalls.Load(), nextCalls.Load())
		}
		if got.Code != 200 || strings.Count(out, `"type":"response.output_item.added"`) != 1 || !strings.Contains(out, "call_a") || strings.Contains(out, "call_b") || strings.Contains(out, `"type":"response.completed"`) || !strings.Contains(out, "stream_interrupted") {
			t.Fatalf("retry=%v: status=%d %s", retry, got.Code, out)
		}
	}
}

// The same turn through translation: a Responses client on Chat Completions
// targets. The tool call reaches the client as a Responses function_call
// item; the second target is never asked.
func TestTranslatedResponsesFallbackNeverReplaysDeliveredToolCall(t *testing.T) {
	for _, retry := range []bool{false, true} {
		first, firstCalls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
			fixClassAbort(w,
				`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"weather","arguments":""}}]}}]}`,
				`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`)
		})
		next, nextCalls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"id":"c2","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_b","type":"function","function":{"name":"weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		})
		s := fixture(t, first.URL+"/v1", next.URL+"/v1")
		c := s.config.Load()
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"chat", "responses"}
		for i := range c.Models[0].Targets {
			c.Models[0].Targets[i].API = config.TargetAPIChatCompletions
		}
		if retry {
			retryConfig(c, "20ms")
		}
		got := retryCall(s, "/v1/responses", fixClassResponsesTool)
		out := got.Body.String()
		if firstCalls.Load() != 1 || nextCalls.Load() != 0 {
			t.Fatalf("retry=%v: a started translated stream was sent again: calls %d/%d\n%s", retry, firstCalls.Load(), nextCalls.Load(), out)
		}
		// One function_call item, of the first target, and the broken stream
		// ends as a failure the client can see, never as a completed answer.
		if got.Code != 200 || strings.Count(out, `"type":"response.output_item.added"`) != 1 || !strings.Contains(out, "call_a") || strings.Contains(out, "call_b") || strings.Contains(out, `"type":"response.completed"`) {
			t.Fatalf("retry=%v: status=%d %s", retry, got.Code, out)
		}
	}
}

// (c) System prompt blocks are present in logged messages.
//
// The gateway logs no content by default; what it keeps is the content
// capture record and the conversation judges read from it. A system prompt
// written as a list of blocks, and one that travels outside the message
// list, must be in both, whole and first.

const (
	fixClassBlockOne = "You are the billing assistant, marker-204-one."
	fixClassBlockTwo = "Never reveal account numbers, marker-204-two."
)

func TestSystemPromptBlocksInEvaluationInput(t *testing.T) {
	blocks := `[{"type":"text","text":"` + fixClassBlockOne + `","cache_control":{"type":"ephemeral"}},{"type":"text","text":"` + fixClassBlockTwo + `"}]`
	for name, tc := range map[string]struct{ dialect, body string }{
		"chat system blocks":        {"chat", `{"messages":[{"role":"system","content":` + blocks + `},{"role":"user","content":"hi"}]}`},
		"chat developer blocks":     {"chat", `{"messages":[{"role":"developer","content":` + blocks + `},{"role":"user","content":"hi"}]}`},
		"messages system blocks":    {"messages", `{"system":` + blocks + `,"messages":[{"role":"user","content":"hi"}]}`},
		"responses instructions":    {"responses", `{"instructions":"` + fixClassBlockOne + ` ` + fixClassBlockTwo + `","input":[{"role":"user","content":"hi"}]}`},
		"responses system item":     {"responses", `{"input":[{"role":"system","content":[{"type":"input_text","text":"` + fixClassBlockOne + `"},{"type":"input_text","text":"` + fixClassBlockTwo + `"}]},{"role":"user","content":"hi"}]}`},
		"gemini systemInstruction":  {"generate_content", `{"systemInstruction":{"parts":[{"text":"` + fixClassBlockOne + `"},{"text":"` + fixClassBlockTwo + `"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		"gemini system_instruction": {"generate_content", `{"system_instruction":{"parts":[{"text":"` + fixClassBlockOne + `"},{"text":"` + fixClassBlockTwo + `"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		raw, ok := evaluationInput(tc.dialect, []byte(tc.body))
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if !ok || json.Unmarshal(raw, &messages) != nil || len(messages) != 2 {
			t.Fatalf("%s: %s", name, raw)
		}
		first := string(messages[0].Content)
		if role := messages[0].Role; role != "system" && role != "developer" || !strings.Contains(first, "marker-204-one") || !strings.Contains(first, "marker-204-two") {
			t.Fatalf("%s: the system prompt is not whole and first: %s", name, raw)
		}
	}
}

// A request translated to another provider's format is captured in the
// canonical chat dialect: every block of the system prompt is in its first
// message.
func TestSystemPromptBlocksSurviveIngressTranslation(t *testing.T) {
	decode := map[string]func(map[string]json.RawMessage, lossNotes) (map[string]json.RawMessage, bool, error){
		"messages": decodeMessagesRequest, "responses": decodeResponsesRequest, "generate_content": decodeGeminiRequest,
	}
	for name, tc := range map[string]struct{ dialect, body string }{
		"messages system blocks":   {"messages", `{"model":"m","max_tokens":16,"system":[{"type":"text","text":"` + fixClassBlockOne + `","cache_control":{"type":"ephemeral"}},{"type":"text","text":"` + fixClassBlockTwo + `"}],"messages":[{"role":"user","content":"hi"}]}`},
		"messages system string":   {"messages", `{"model":"m","max_tokens":16,"system":"` + fixClassBlockOne + ` ` + fixClassBlockTwo + `","messages":[{"role":"user","content":"hi"}]}`},
		"responses instructions":   {"responses", `{"model":"m","instructions":"` + fixClassBlockOne + ` ` + fixClassBlockTwo + `","input":"hi"}`},
		"responses developer item": {"responses", `{"model":"m","input":[{"role":"developer","content":[{"type":"input_text","text":"` + fixClassBlockOne + `"},{"type":"input_text","text":"` + fixClassBlockTwo + `"}]},{"role":"user","content":"hi"}]}`},
		"gemini systemInstruction": {"generate_content", `{"systemInstruction":{"parts":[{"text":"` + fixClassBlockOne + `"},{"text":"` + fixClassBlockTwo + `"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(name, err)
		}
		canonical, _, err := decode[tc.dialect](body, lossNotes{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// The sent view is this body, and judges read it as chat.
		sent, _ := json.Marshal(canonical)
		raw, ok := evaluationInput("chat", sent)
		var messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if !ok || json.Unmarshal(raw, &messages) != nil || len(messages) != 2 {
			t.Fatalf("%s: %s", name, raw)
		}
		first := string(messages[0].Content)
		if role := messages[0].Role; role != "system" && role != "developer" || !strings.Contains(first, "marker-204-one") || !strings.Contains(first, "marker-204-two") {
			t.Fatalf("%s: the system prompt is not whole and first: %s", name, raw)
		}
	}
}

// End to end: the stored record of a chat request, as its reader sees it,
// holds every block of the system prompt.
func TestCapturedRequestKeepsSystemPromptBlocksPostgres(t *testing.T) {
	lab := newContentLab(t)
	s := lab.s
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","retention_days":7}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	prompt := `{"model":"public","messages":[{"role":"system","content":[{"type":"text","text":"` + fixClassBlockOne + `"},{"type":"text","text":"` + fixClassBlockTwo + `"}]},{"role":"developer","content":"marker-204-developer"},{"role":"user","content":"hi"}]}`
	if w := lab.chat(t, lab.keyA, "fix-class-system", prompt); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	readerID, reader := namedConsoleUser(t, s, lab.admin, lab.csrf, "admin")
	_, granter := namedConsoleUser(t, s, lab.admin, lab.csrf, "admin")
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/content-capture/readers/"+readerID, granter, strings.Split(granter, ".")[2], `{"teams":["`+lab.teamA.ID+`"]}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var list struct {
		Data []store.ContentCapture `json:"data"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/content-captures?request_id=fix-class-system", reader).Body.Bytes(), &list)
	if len(list.Data) != 1 {
		t.Fatalf("captures %+v", list.Data)
	}
	reveal := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+list.Data[0].ID+"/reveal", reader, strings.Split(reader, ".")[2], "")
	var content struct{ Request contentSide }
	json.Unmarshal(reveal.Body.Bytes(), &content)
	for _, marker := range []string{"marker-204-one", "marker-204-two", "marker-204-developer"} {
		if !strings.Contains(content.Request.Body, marker) {
			t.Fatalf("%s missing from the captured request: %d %s", marker, reveal.Code, reveal.Body.String())
		}
	}
	// What a judge would read from the same record starts with the prompt.
	raw, ok := evaluationInput("chat", []byte(content.Request.Body))
	if !ok || strings.Index(string(raw), "marker-204-one") > strings.Index(string(raw), `"hi"`) || !strings.Contains(string(raw), "marker-204-two") {
		t.Fatalf("judge input %s", raw)
	}
}

// (f) A wildcard alias lists only the models it really matches.
//
// "one/*" on provider a expands to the models provider a itself lists, under
// its own prefix, and nothing else: never another connection's catalog,
// never a name another alias serves, never a model outside the key's own
// allowlist.
func TestWildcardAliasListsOnlyWhatItMatches(t *testing.T) {
	catalog := func(ids ...string) *httptest.Server {
		var data []string
		for _, id := range ids {
			data = append(data, `{"id":"`+id+`"}`)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/models" {
				w.WriteHeader(404)
				return
			}
			_, _ = io.WriteString(w, `{"data":[`+strings.Join(data, ",")+`]}`)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	a, b := catalog("alpha-1", "alpha-2", "shared"), catalog("beta-1", "shared")
	s := fixture(t, a.URL+"/v1", b.URL+"/v1")
	c := s.config.Load()
	c.Features["provider_model_discovery"] = true
	c.Models = []config.Model{
		{ID: "public", Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}},
		{ID: "one/*", Targets: []config.Target{{Provider: "a", Model: "*"}}},
		{ID: "two/*", Targets: []config.Target{{Provider: "b", Model: "*"}}},
		// An exact alias under a wildcard prefix is its own route.
		{ID: "one/alpha-2", Targets: []config.Target{{Provider: "b", Model: "beta-1"}}},
		// A wildcard with a fallback on another connection lists what its
		// first target serves.
		{ID: "mix/*", Targets: []config.Target{{Provider: "b", Model: "*"}, {Provider: "a", Model: "*"}}},
	}
	list := func(models ...string) string {
		c.Keys[0].AllowedModels = models
		got := call(s, "GET", "/v1/models", testToken, "")
		var out struct {
			Data []struct{ ID string } `json:"data"`
		}
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &out) != nil {
			t.Fatalf("list %d %s", got.Code, got.Body.String())
		}
		ids := []string{}
		for _, m := range out.Data {
			ids = append(ids, m.ID)
		}
		sort.Strings(ids)
		return strings.Join(ids, ",")
	}
	for _, tc := range []struct {
		name    string
		allowed []string
		want    string
	}{
		{"one wildcard", []string{"one/*"}, "one/*,one/alpha-1,one/alpha-2,one/shared"},
		{"the other wildcard", []string{"two/*"}, "two/*,two/beta-1,two/shared"},
		{"first target of a mixed alias", []string{"mix/*"}, "mix/*,mix/beta-1,mix/shared"},
		{"one concrete model", []string{"one/alpha-1"}, "one/alpha-1"},
		{"a model of the other catalog under this prefix", []string{"one/beta-1"}, ""},
		{"two concrete models of two aliases", []string{"one/shared", "two/beta-1"}, "one/shared,two/beta-1"},
		{"an exact alias only", []string{"public"}, "public"},
		{"everything", []string{"*"}, "mix/*,mix/beta-1,mix/shared,one/*,one/alpha-1,one/alpha-2,one/shared,public,two/*,two/beta-1,two/shared"},
	} {
		if got := list(tc.allowed...); got != tc.want {
			t.Fatalf("%s: listed %q, want %q", tc.name, got, tc.want)
		}
	}
	// With discovery off the pattern is listed as a pattern, not expanded
	// from any catalog.
	c.Features["provider_model_discovery"] = false
	if got := list("*"); got != "mix/*,one/*,one/alpha-2,public,two/*" {
		t.Fatalf("discovery off: %q", got)
	}
	// With wildcard aliases off no pattern and no expansion is listed.
	c.Features["provider_model_discovery"], c.Features["wildcard_aliases"] = true, false
	if got := list("*"); got != "one/alpha-2,public" {
		t.Fatalf("wildcard aliases off: %q", got)
	}
}

// (d) Usage records keep the caller's metadata when a request is refused
// after the key was identified.
//
// A usage record is written once the route is admitted for the key; every
// one of them carries the caller. The request log line is written for every
// request: before this change a refusal between authentication and the end of the
// caller checks (an invalid attribution header, organization or team policy
// storage down) logged no key, no team and no organization although the key
// had authenticated.
func fixClassRequestLines(t *testing.T, logs *lockedBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.text()), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["msg"] == "request" {
			out = append(out, e)
		}
	}
	return out
}

func TestRefusedKnownCallerKeepsIdentity(t *testing.T) {
	s := fixture(t, "https://provider.example/v1")
	c := s.config.Load()
	c.Features["end_user_tracking"], c.Features["session_tracking"] = true, true
	c.Keys[0].Team, c.Keys[0].Scopes = "support", []string{"route:chat"}
	expired := time.Now().Add(-time.Hour)
	const oldToken = "gw_test_token_of_a_key_that_expired_long_ago"
	hash := sha256.Sum256([]byte(oldToken))
	c.Keys = append(c.Keys, config.Key{ID: "old", Principal: "app", Kind: "service_account", Team: "support", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}, ExpiresAt: &expired})
	logs := retryLogs(s)
	drain := attachEvents(t, s)
	for _, step := range []struct {
		name, path, token, model string
		headers                  []string
		status                   int
	}{
		{"invalid attribution header", "/v1/chat/completions", testToken, "public", []string{"X-Gateway-End-User", "a", "X-Gateway-End-User", "b"}, 400},
		{"invalid session header", "/v1/chat/completions", testToken, "public", []string{"X-Gateway-Session-Id", "a", "X-Gateway-Session-Id", "b"}, 400},
		{"route outside the key's scopes", "/v1/embeddings", testToken, "public", nil, 403},
		{"model outside the key's list", "/v1/chat/completions", testToken, "other", nil, 403},
		{"unknown key", "/v1/chat/completions", "gw_nobody_has_this_token_anywhere_at_all", "public", nil, 401},
		{"expired key", "/v1/chat/completions", oldToken, "public", nil, 401},
	} {
		r := httptest.NewRequest("POST", step.path, strings.NewReader(`{"model":"`+step.model+`","input":"x","messages":[{"role":"user","content":"x"}]}`))
		r.Header.Set("Authorization", "Bearer "+step.token)
		r.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(step.headers); i += 2 {
			r.Header.Add(step.headers[i], step.headers[i+1])
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != step.status {
			t.Fatalf("%s: status %d, want %d: %s", step.name, w.Code, step.status, w.Body.String())
		}
	}
	// Storage the caller checks need is not there: the refusal is the
	// gateway's, and still names the key that authenticated.
	for _, flag := range []string{"team_policy_enforcement", "organizations"} {
		c.Features[flag] = true
		if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[]}`); got.Code != 503 {
			t.Fatalf("%s without storage: %d %s", flag, got.Code, got.Body.String())
		}
		c.Features[flag] = false
	}
	lines := fixClassRequestLines(t, logs)
	if len(lines) != 8 {
		t.Fatalf("request lines: %v", lines)
	}
	// Every refusal of the identified key names it; the operation is set
	// once the route is admitted for the key.
	for i, want := range []struct{ key, team, operation string }{
		{"test", "support", ""},
		{"test", "support", ""},
		{"test", "support", ""},
		{"test", "support", "chat"},
		// A key nobody holds, and one that expired, authenticate nobody: the
		// gateway does not look a dead credential up to name its old owner.
		{"", "", ""},
		{"", "", ""},
		{"test", "support", ""},
		{"test", "support", ""},
	} {
		if lines[i]["key_id"] != want.key || lines[i]["team"] != want.team || lines[i]["operation"] != want.operation || want.key != "" && lines[i]["principal"] != "app" {
			t.Fatalf("request line %d: key_id=%v team=%v operation=%v principal=%v, want %+v", i, lines[i]["key_id"], lines[i]["team"], lines[i]["operation"], lines[i]["principal"], want)
		}
	}
	// The one usage record (here its request event) is the refusal on the
	// admitted route, with the caller on it; no failed sign-in writes one.
	e := oneEvent(t, drain())
	if e["key_id"] != "test" || e["team"] != "support" || e["principal"] != "app" || e["operation"] != "chat" || e["error_code"] != "model_forbidden" || e["status"] != float64(403) || e["provider"] != nil {
		t.Fatalf("event: %v", e)
	}
}

// The same on PostgreSQL, with the organization: the log line of a request
// refused after authentication names key, team and organization; the usage
// row of a refusal on an admitted route carries them; a failed sign-in, also
// with a revoked key, writes no row and names nobody.
func TestRefusedKnownCallerKeepsIdentityPostgres(t *testing.T) {
	l := newOrgAdminLab(t)
	editLiveConfig(l.s, func(c *config.Config) { c.Features["embeddings"], c.Features["end_user_tracking"] = true, true })
	logs := retryLogs(l.s)
	drain := attachEvents(t, l.s)
	created := l.asAdmin("POST", "/api/admin/keys", `{"alias":"narrow","kind":"service_account","principal":"svc","team":"`+l.acmeTeam+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	var k struct {
		Key    struct{ ID string } `json:"key"`
		Secret string              `json:"secret"`
	}
	if json.Unmarshal(created.Body.Bytes(), &k) != nil || k.Secret == "" {
		t.Fatal(created.Code, created.Body.String())
	}
	post := func(path, token, body string, headers ...string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Add(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	chat := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
	if got := post("/v1/chat/completions", k.Secret, chat, "X-Gateway-End-User", "a", "X-Gateway-End-User", "b"); got != 400 {
		t.Fatal("attribution header", got)
	}
	if got := post("/v1/embeddings", k.Secret, `{"model":"public","input":"x"}`); got != 403 {
		t.Fatal("scope", got)
	}
	if got := post("/v1/chat/completions", k.Secret, `{"model":"other","messages":[{"role":"user","content":"x"}]}`); got != 403 {
		t.Fatal("model", got)
	}
	if got := post("/v1/chat/completions", "gw_nobody_has_this_token_anywhere_at_all", chat); got != 401 {
		t.Fatal("unknown key", got)
	}
	if got := l.asAdmin("POST", "/api/admin/keys/"+k.Key.ID+"/revoke", `{}`); got.Code >= 300 {
		t.Fatal("revoke", got.Code, got.Body.String())
	}
	if got := post("/v1/chat/completions", k.Secret, chat); got != 401 {
		t.Fatal("revoked key", got)
	}
	var inference []map[string]any
	for _, line := range fixClassRequestLines(t, logs) {
		if route, _ := line["route"].(string); strings.Contains(route, "/v1/") && !strings.Contains(route, "/admin/") {
			inference = append(inference, line)
		}
	}
	if len(inference) != 5 {
		t.Fatalf("request lines: %v", inference)
	}
	for i, known := range []bool{true, true, true, false, false} {
		line := inference[i]
		if known && (line["key_id"] != k.Key.ID || line["team"] != l.acmeTeam || line["organization_id"] != l.acme || line["principal"] != "svc") || !known && (line["key_id"] != "" || line["team"] != "" || line["organization_id"] != "") {
			t.Fatalf("request line %d (caller known: %v): %v", i, known, line)
		}
	}
	rows, err := l.sql.Query(context.Background(), `SELECT operation,status,COALESCE(error_code,''),key_id,team,principal FROM gateway_usage_events ORDER BY occurred_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var operation, code, key, team, principal string
		var status int
		if err := rows.Scan(&operation, &status, &code, &key, &team, &principal); err != nil {
			t.Fatal(err)
		}
		if key != k.Key.ID || team != l.acmeTeam || principal != "svc" {
			t.Fatalf("usage row without its caller: %s %s %s", key, team, principal)
		}
		got = append(got, fmt.Sprintf("%s %d %s", operation, status, code))
	}
	if strings.Join(got, ", ") != "chat 403 model_forbidden" {
		t.Fatalf("usage rows: %v", got)
	}
	if e := oneEvent(t, drain()); e["organization"] != l.acme || e["key_id"] != k.Key.ID || e["team"] != l.acmeTeam {
		t.Fatalf("request event: %v", e)
	}
}
