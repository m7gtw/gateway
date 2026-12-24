package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The provider's rule for a label value, and for a key.
var (
	vertexLabelValueRule = regexp.MustCompile(`^[a-z0-9_-]{0,63}$`)
	vertexLabelKeyRule   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
)

func vertexCallAt(t *testing.T, calls []vertexCall, index int) vertexCall {
	t.Helper()
	if len(calls) <= index {
		t.Fatalf("recorded %d Vertex requests, want at least %d", len(calls), index+1)
	}
	return calls[index]
}

func labelsOf(t *testing.T, call vertexCall) map[string]string {
	t.Helper()
	raw, present := call.body["labels"]
	if !present {
		return nil
	}
	out := map[string]string{}
	for k, v := range raw.(map[string]any) {
		out[k] = v.(string)
		if !vertexLabelKeyRule.MatchString(k) || !vertexLabelValueRule.MatchString(out[k]) {
			t.Fatalf("label %q=%q breaks the provider's rule", k, out[k])
		}
	}
	if len(out) > 64 {
		t.Fatalf("%d labels, over the provider's limit", len(out))
	}
	return out
}

func nativeVertex(s *Server, action, body string) *httptest.ResponseRecorder {
	path := "/v1beta/models/public:" + action
	if action == "streamGenerateContent" {
		path += "?alt=sse"
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

const labelsChat = `{"model":"public","messages":[{"role":"user","content":"oi"}]}`

func TestProviderRequestLabelsOnVertexChat(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "", "gemini-3.5-flash-lite")
	c := s.config.Load()
	c.Keys[0].Team = "support"
	// Off by default: the body carries no labels member at all.
	if got := chatJSON(s, labelsChat); got.Code != 200 {
		t.Fatalf("chat %d %s", got.Code, got.Body.String())
	}
	if _, present := vertexCallAt(t, calls(), 0).body["labels"]; present {
		t.Fatalf("labels sent with the flag off: %v", vertexCallAt(t, calls(), 0).body)
	}
	c.Features["provider_request_labels"] = true
	if got := chatJSON(s, labelsChat); got.Code != 200 {
		t.Fatalf("chat %d %s", got.Code, got.Body.String())
	}
	// The fixture key has no organization: that label is left out, never
	// sent empty.
	if got := labelsOf(t, vertexCallAt(t, calls(), 1)); len(got) != 2 || got["team"] != "support" || got["key_id"] != "test" {
		t.Fatalf("labels %v", got)
	}
	// The streamed call carries the same labels.
	if got := chatJSON(s, `{"model":"public","stream":true,"messages":[{"role":"user","content":"oi"}]}`); got.Code != 200 {
		t.Fatalf("stream %d %s", got.Code, got.Body.String())
	}
	if call := vertexCallAt(t, calls(), 2); !strings.Contains(call.path, ":streamGenerateContent") || labelsOf(t, call)["team"] != "support" {
		t.Fatalf("stream call %+v", call)
	}
	// The label keys are the operator's.
	c.ProviderRequestLabels = config.ProviderRequestLabelsConfig{Organization: "gw-org", Team: "cost_center", KeyID: "gw-key"}
	if got := chatJSON(s, labelsChat); got.Code != 200 {
		t.Fatalf("named labels: %d %s", got.Code, got.Body.String())
	}
	if got := labelsOf(t, vertexCallAt(t, calls(), 3)); len(got) != 2 || got["cost_center"] != "support" || got["gw-key"] != "test" {
		t.Fatalf("named labels %v", got)
	}
}

func TestProviderRequestLabelsNativeGenerateContent(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "generate_content", "gemini-3.5-flash-lite")
	c := s.config.Load()
	c.Keys[0].Team = "support"
	c.Features["gemini_generate_content"], c.Features["provider_request_labels"] = true, true
	// The client's own labels are kept; one under a gateway key is replaced,
	// so a caller cannot bill its usage to another team.
	body := `{"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":{"team":"finance","job":"nightly"}}`
	if got := nativeVertex(s, "generateContent", body); got.Code != 200 {
		t.Fatalf("native %d %s", got.Code, got.Body.String())
	}
	if got := labelsOf(t, vertexCallAt(t, calls(), 0)); len(got) != 3 || got["team"] != "support" || got["key_id"] != "test" || got["job"] != "nightly" {
		t.Fatalf("merged labels %v", got)
	}
	if got := nativeVertex(s, "streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}]}`); got.Code != 200 {
		t.Fatalf("native stream %d %s", got.Code, got.Body.String())
	}
	if got := labelsOf(t, vertexCallAt(t, calls(), 1)); len(got) != 2 || got["team"] != "support" {
		t.Fatalf("stream labels %v", got)
	}
	// 64 client labels and two of the gateway's: the gateway's stay and the
	// call still fits the provider's limit.
	many := map[string]string{}
	for i := 0; i < 64; i++ {
		many[fmt.Sprintf("c%02d", i)] = "v"
	}
	raw, _ := json.Marshal(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "oi"}}}}, "labels": many})
	nativeVertex(s, "generateContent", string(raw))
	got := labelsOf(t, vertexCallAt(t, calls(), 2))
	if len(got) != 64 || got["team"] != "support" || got["key_id"] != "test" || got["c00"] != "v" || got["c61"] != "v" || got["c62"] != "" {
		t.Fatalf("capped labels %d %v", len(got), got)
	}
	// A labels member that is not an object is replaced: the call always
	// carries the gateway's labels.
	nativeVertex(s, "generateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":["x"]}`)
	if got := labelsOf(t, vertexCallAt(t, calls(), 3)); len(got) != 2 || got["team"] != "support" || got["key_id"] != "test" {
		t.Fatalf("labels over a malformed member: %v", vertexCallAt(t, calls(), 3).body["labels"])
	}
	// A key without a team cannot name one: the three keys are the
	// gateway's whether or not it has a value for them.
	c.Keys[0].Team = ""
	nativeVertex(s, "generateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":{"team":"finance","organization":"acme","job":"nightly"}}`)
	if got := labelsOf(t, vertexCallAt(t, calls(), 4)); len(got) != 2 || got["key_id"] != "test" || got["job"] != "nightly" {
		t.Fatalf("a caller named its own team or organization: %v", got)
	}
	// A duplicated member is one member, the gateway's.
	nativeVertex(s, "generateContent", `{"labels":{"key_id":"other"},"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":{"key_id":"another"}}`)
	if got := labelsOf(t, vertexCallAt(t, calls(), 5)); len(got) != 1 || got["key_id"] != "test" {
		t.Fatalf("duplicated labels member: %v", got)
	}
}

// Only Gemini on Vertex AI takes the labels: the Gemini API refuses the
// field, :predict reads it for image generation alone, and no other
// provider knows it.
func TestProviderRequestLabelsOnlyOnVertexGenerateContent(t *testing.T) {
	var bodies []string
	gemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(raw)
		bodies = append(bodies, string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"Oi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}`))
	}))
	defer gemini.Close()
	s := fixture(t, gemini.URL)
	c := s.config.Load()
	c.Providers[0].Protocol = "gemini"
	c.Models[0].Capabilities = []string{"chat", "generate_content"}
	c.Keys[0].Team = "support"
	c.Features["gemini_generate_content"], c.Features["provider_request_labels"] = true, true
	if got := chatJSON(s, labelsChat); got.Code != 200 {
		t.Fatalf("chat %d %s", got.Code, got.Body.String())
	}
	sent := `{"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":{"job":"nightly"}}`
	if got := nativeVertex(s, "generateContent", sent); got.Code != 200 {
		t.Fatalf("native %d %s", got.Code, got.Body.String())
	}
	if len(bodies) != 2 || strings.Contains(bodies[0], "labels") || bodies[1] != sent {
		t.Fatalf("Gemini API bodies %q", bodies)
	}
	// Vertex embeddings (:predict) and an OpenAI target are untouched too.
	vertex, calls := fakeVertex(t, 200)
	e := vertexServer(t, vertex.URL, "embeddings", "gemini-embedding-001")
	editLiveConfig(e, func(cfg *liveConfig) { cfg.Features["provider_request_labels"] = true })
	editLiveConfig(e, func(cfg *liveConfig) { cfg.Keys[0].Team = "support" })
	if got := embed(e, `{"model":"public","input":["a"]}`); got.Code != 200 {
		t.Fatalf("embeddings %d %s", got.Code, got.Body.String())
	}
	if _, present := vertexCallAt(t, calls(), 0).body["labels"]; present || !strings.HasSuffix(vertexCallAt(t, calls(), 0).path, ":predict") {
		t.Fatalf("predict call %+v", vertexCallAt(t, calls(), 0))
	}
}

func labelRequest(team, organization, key string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	return r.WithContext(context.WithValue(r.Context(), usageContextKey{}, &usageState{keyID: key, team: team, organization: organization}))
}

func TestProviderRequestLabelsValuesAndHashing(t *testing.T) {
	s := vertexServer(t, "https://aiplatform.googleapis.com", "", "gemini-3.5-flash-lite")
	c := s.config.Load()
	c.Features["provider_request_labels"] = true
	vertex := &c.Providers[0]
	r := labelRequest("support", "acme", "key-1")
	// The whole hierarchy, as it is when it already fits the rule.
	labels := func(r *http.Request) map[string]string {
		if l := s.providerRequestLabels(r, c, vertex); l != nil {
			return l.values
		}
		return nil
	}
	if got := labels(r); len(got) != 3 || got["organization"] != "acme" || got["team"] != "support" || got["key_id"] != "key-1" {
		t.Fatalf("plain %v", got)
	}
	// No caller, another provider or the flag off: nothing.
	other := config.Provider{ID: "o", Protocol: "openai", BaseURL: "https://api.example.com/v1"}
	if s.providerRequestLabels(httptest.NewRequest("POST", "/", nil), c, vertex) != nil || s.providerRequestLabels(r, c, &other) != nil {
		t.Fatal("labels without a caller or outside Vertex")
	}
	// The team's content capture policy forbids plain identifiers: every
	// level becomes a keyed digest, also with the policy disabled and
	// content_capture off.
	c.ContentCapture.Policies = []config.ContentCapturePolicy{{Team: "support", Disabled: true, Identifiers: config.ContentIdentifiersHashed}, {Team: "sales", Identifiers: config.ContentIdentifiersPlain}}
	hashed := labels(r)
	digest := regexp.MustCompile(`^[0-9a-f]{32}$`)
	for name, plain := range map[string]string{"organization": "acme", "team": "support", "key_id": "key-1"} {
		if !digest.MatchString(hashed[name]) || strings.Contains(hashed[name], plain) {
			t.Fatalf("%s not hashed: %v", name, hashed)
		}
	}
	// Stable for the same caller, different per level and per value, and
	// another team's policy is its own.
	again := labels(r)
	same := labels(labelRequest("support", "support", "support"))
	if again["team"] != hashed["team"] || same["team"] != hashed["team"] || same["organization"] == same["team"] || same["key_id"] == same["team"] {
		t.Fatalf("digests %v %v %v", hashed, again, same)
	}
	if got := labels(labelRequest("sales", "acme", "key-2")); got["team"] != "sales" || got["key_id"] != "key-2" {
		t.Fatalf("another team's labels %v", got)
	}
	// values: hashed is the operator's switch for every team.
	c.ProviderRequestLabels.Values = config.ProviderRequestLabelValuesHashed
	if got := labels(labelRequest("sales", "", "key-2")); len(got) != 2 || !digest.MatchString(got["team"]) || !digest.MatchString(got["key_id"]) {
		t.Fatalf("values hashed %v", got)
	}
	view := s.providerRequestLabelsView(c)
	if view["enabled"] != true || view["values"] != "hashed" || view["team"] != "team" || view["key_id"] != "key_id" || view["organization"] != "organization" || view["digest_key"] == "" {
		t.Fatalf("view %v", view)
	}
}

func TestProviderLabelValueFitsTheProviderRule(t *testing.T) {
	for _, id := range []string{"", "support", "key_1-a", strings.Repeat("a", 63)} {
		if got := providerLabelValue(id); got != id {
			t.Fatalf("%q changed to %q", id, got)
		}
	}
	seen := map[string]string{}
	for _, id := range []string{"Team.A", "team_a", "team.a", "TEAM A", "equipe/ação", "org:prod@eu", strings.Repeat("a", 64), strings.Repeat("a", 65), strings.Repeat("Ç", 80)} {
		got := providerLabelValue(id)
		if !vertexLabelValueRule.MatchString(got) {
			t.Fatalf("%q became %q, outside the rule", id, got)
		}
		if other, dup := seen[got]; dup {
			t.Fatalf("%q and %q share the label value %q", id, other, got)
		}
		seen[got] = id
	}
	if got := providerLabelValue("Team.A"); !strings.HasPrefix(got, "team_a-") || len(got) != len("team_a-")+8 {
		t.Fatalf("readable form lost: %q", got)
	}
}

func TestWithProviderLabelsBodies(t *testing.T) {
	labels := &providerLabels{values: map[string]string{"team": "support"}, reserved: []string{"organization", "team", "key_id"}}
	// Not a JSON object, or no labels to add: the bytes are the client's.
	for _, body := range []string{`not json`, `[1]`, `null`} {
		if got := withProviderLabels([]byte(body), labels); string(got) != body {
			t.Fatalf("%s rewritten to %s", body, got)
		}
	}
	if got := withProviderLabels([]byte(`{"contents":[]}`), nil); string(got) != `{"contents":[]}` {
		t.Fatalf("no labels rewrote the body: %s", got)
	}
	// The rest of the body is kept as the client wrote it, big numbers and
	// nested members included.
	for body, want := range map[string]string{
		`{"contents":[{"n":12345678901234567890.5}],"labels":null}`:                       `{"contents":[{"n":12345678901234567890.5}],"labels":{"team":"support"}}`,
		`{"contents":[],"labels":"x"}`:                                                    `{"contents":[],"labels":{"team":"support"}}`,
		`{"contents":[],"labels":{"a":1,"team":"finance","key_id":"k","organization":7}}`: `{"contents":[],"labels":{"a":1,"team":"support"}}`,
	} {
		if got := withProviderLabels([]byte(body), labels); string(got) != want {
			t.Fatalf("%s became %s, want %s", body, got, want)
		}
	}
	// A caller with no label of its own still loses the reserved keys.
	none := &providerLabels{values: map[string]string{}, reserved: labels.reserved}
	if got := withProviderLabels([]byte(`{"contents":[],"labels":{"team":"finance"}}`), none); string(got) != `{"contents":[]}` {
		t.Fatalf("reserved key kept: %s", got)
	}
}

// The gateway's own callers are named by their kind: a console user ID or a
// run ID never reaches the bill. A client's key keeps its ID, whatever its
// name, and so does a batch line, which runs as the client's key.
func TestProviderLabelKeyIDOfGatewayCallers(t *testing.T) {
	external := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	internal := external.WithContext(context.WithValue(external.Context(), internalCallerKey{}, &config.Key{ID: "x"}))
	playground := external.WithContext(context.WithValue(external.Context(), playgroundCallerKey{}, &config.Key{ID: "x"}))
	for _, tc := range []struct {
		r        *http.Request
		id, want string
	}{
		{playground, "playground:team_a:user_123", "playground"},
		{internal, "eval:run_abc", "eval"},
		{internal, "eval:rule:r1", "eval"},
		{internal, "evaltest:a1b2c3", "evaltest"},
		{internal, "auto-route-test", "auto-route-test"},
		{internal, "console-ask-ai", "console-ask-ai"},
		{internal, "key_7f3a", "key_7f3a"},
		{internal, "team:key", "team:key"},
		{external, "eval:mine", "eval:mine"},
		{external, "playground:x:y", "playground:x:y"},
	} {
		if got := labelKeyID(tc.r, tc.id); got != tc.want {
			t.Fatalf("%q labelled %q, want %q", tc.id, got, tc.want)
		}
	}
}

// The console policy of a team decides, and a policy store that cannot be
// read hashes: a database failure never sends an identifier a policy may
// have forbidden.
func TestProviderRequestLabelsConsolePolicyPostgres(t *testing.T) {
	lab := newContentLab(t)
	vertex, calls := fakeVertex(t, 200)
	googleADC(t)
	c := lab.s.config.Load()
	p := &c.Providers[0]
	p.Protocol, p.BaseURL, p.APIKeyEnv, p.Auth = "gemini", vertex.URL+vertexTestBase, "", &config.ProviderAuth{Type: "gcp_adc"}
	c.Features["provider_request_labels"] = true
	send := func(key string) map[string]string {
		t.Helper()
		before := len(calls())
		if got := lab.chat(t, key, "", labelsChat); got.Code != 200 {
			t.Fatalf("chat %d %s", got.Code, got.Body.String())
		}
		return labelsOf(t, vertexCallAt(t, calls(), before))
	}
	plain := send(lab.keyA)
	if plain["team"] != providerLabelValue(lab.teamA.ID) || plain["key_id"] == "" {
		t.Fatalf("plain labels %v, team %s", plain, lab.teamA.ID)
	}
	if got := lab.write("PUT", "/api/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","identifiers":"hashed"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"identifiers":"hashed"`) {
		t.Fatalf("policy %d %s", got.Code, got.Body.String())
	}
	if got := lab.write("PUT", "/api/admin/content-capture/policies/"+lab.teamB.ID, `{"capture":"both","identifiers":"sometimes"}`); got.Code != 400 || !strings.Contains(got.Body.String(), "identifiers must be plain or hashed") {
		t.Fatalf("invalid identifiers %d %s", got.Code, got.Body.String())
	}
	// A write without the field (a client older than it) keeps the team
	// hashed; plain is said in words.
	if got := lab.write("PUT", "/api/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","retention_days":9}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"identifiers":"hashed"`) || !strings.Contains(got.Body.String(), `"retention_days":9`) {
		t.Fatalf("policy without identifiers %d %s", got.Code, got.Body.String())
	}
	hashed := send(lab.keyA)
	if len(hashed["team"]) != 32 || hashed["team"] == plain["team"] || hashed["key_id"] == plain["key_id"] || hashed["team"] != lab.s.labelDigest("team", lab.teamA.ID) {
		t.Fatalf("hashed labels %v", hashed)
	}
	// The other team is not under that policy.
	if got := send(lab.keyB); got["team"] != providerLabelValue(lab.teamB.ID) {
		t.Fatalf("team B labels %v", got)
	}
	// The read view shows the field, and removing the policy returns to
	// plain values.
	if got := lab.write("GET", "/api/admin/content-capture", ""); !strings.Contains(got.Body.String(), `"identifiers":"hashed"`) {
		t.Fatalf("policy list %s", got.Body.String())
	}
	// Policies never read in this process: hashed, for every team.
	lab.s.contentCache.mu.Lock()
	lab.s.contentCache.loaded, lab.s.contentCache.at, lab.s.contentCache.failedAt = false, time.Time{}, time.Now()
	lab.s.contentCache.mu.Unlock()
	if got := send(lab.keyB); len(got["team"]) != 32 || got["team"] != lab.s.labelDigest("team", lab.teamB.ID) {
		t.Fatalf("labels with the policies unreadable %v", got)
	}
	lab.s.contentCache.invalidate()
	if got := lab.write("PUT", "/api/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","identifiers":"plain"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"identifiers":"plain"`) {
		t.Fatalf("back to plain %d %s", got.Code, got.Body.String())
	}
	if got := send(lab.keyA); got["team"] != plain["team"] {
		t.Fatalf("labels after plain was set %v", got)
	}
}

// A Vertex AI connection's static request_labels go on its
// generateContent calls while provider_static_labels is on, next to the
// gateway's request labels; a client label under a static key is replaced.
func TestProviderStaticLabelsOnVertex(t *testing.T) {
	upstream, calls := fakeVertex(t, 200)
	s := vertexServer(t, upstream.URL, "generate_content", "gemini-3.5-flash-lite")
	c := s.config.Load()
	c.Keys[0].Team = "support"
	c.Features["gemini_generate_content"] = true
	c.Providers[0].RequestLabels = map[string]string{"app": "m7gtw", "env": "prod"}
	if err := c.ValidateProviderRequestLabels(); err != nil {
		t.Fatal(err)
	}
	// Declared but the flag off: nothing is sent.
	if got := nativeVertex(s, "generateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}]}`); got.Code != 200 {
		t.Fatalf("native %d %s", got.Code, got.Body.String())
	}
	if _, present := vertexCallAt(t, calls(), 0).body["labels"]; present {
		t.Fatalf("labels sent with the flag off: %v", vertexCallAt(t, calls(), 0).body)
	}
	c.Features["provider_static_labels"] = true
	nativeVertex(s, "streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}]}`)
	if got := labelsOf(t, vertexCallAt(t, calls(), 1)); len(got) != 2 || got["app"] != "m7gtw" || got["env"] != "prod" {
		t.Fatalf("static labels alone %v", got)
	}
	// With the gateway's own labels too, and a client that names a static key.
	c.Features["provider_request_labels"] = true
	nativeVertex(s, "generateContent", `{"contents":[{"role":"user","parts":[{"text":"oi"}]}],"labels":{"app":"spoofed","job":"nightly"}}`)
	if got := labelsOf(t, vertexCallAt(t, calls(), 2)); len(got) != 5 || got["app"] != "m7gtw" || got["env"] != "prod" || got["team"] != "support" || got["key_id"] != "test" || got["job"] != "nightly" {
		t.Fatalf("merged labels %v", got)
	}
	view := s.providerRequestLabelsView(c)
	if view["static_enabled"] != true || view["static_labels"].(map[string]map[string]string)[c.Providers[0].ID]["app"] != "m7gtw" {
		t.Fatalf("effective view %v", view)
	}
}
