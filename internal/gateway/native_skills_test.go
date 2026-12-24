package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Container.skills names provider-native skills; the gateway only
// decides, before any send, whether they may reach a native Anthropic target.
func TestNativeSkillsAdmission(t *testing.T) {
	var calls atomic.Int64
	var lastContainer atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastContainer.Store(string(body["container"]))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	native := c.Providers[0]
	native.ID, native.Protocol, native.APIVersion = "native", "anthropic", "2023-06-01"
	other := c.Providers[0]
	other.ID, other.Protocol = "other", "openai"
	c.Providers = append(c.Providers, native, other)
	model := c.Models[0]
	model.Capabilities = []string{"messages"}
	model.Targets = []config.Target{{Provider: "native", Model: "claude-test"}}
	c.Models[0] = model
	translated := model
	translated.ID = "mixed"
	translated.Targets = []config.Target{{Provider: "native", Model: "claude-test"}, {Provider: "other", Model: "gpt-test"}}
	c.Models = append(c.Models, translated)
	addTestTextPrices(c, "native", "claude-test")
	addTestTextPrices(c, "other", "gpt-test")
	c.Keys[0].AllowedModels = []string{"public", "mixed"}
	send := func(model, container string) *httptest.ResponseRecorder {
		body := `{"model":"` + model + `","max_tokens":5,"messages":[{"role":"user","content":"x"}]`
		if container != "" {
			body += `,"container":` + container
		}
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body+"}"))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	skills := `{"skills":[{"type":"anthropic","skill_id":"xlsx","version":"latest"},{"type":"custom","skill_id":"skill_01AbC","version":"1759178010641129"}]}`

	// Requests without skills keep their behavior: a container ID string or an
	// object without skills reaches the provider whatever the flag says.
	for _, container := range []string{"", `"container_abc"`, `{"id":"container_abc"}`, `{"skills":null}`} {
		if got := send("public", container); got.Code != 200 {
			t.Fatalf("container %s: %d %s", container, got.Code, got.Body.String())
		}
	}
	before := calls.Load()
	if got := send("public", skills); got.Code != 422 || !strings.Contains(got.Body.String(), "native_skills_disabled") {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	c.Features["native_skills"] = true
	for _, bad := range []string{
		`{"skills":[]}`,
		`{"skills":{}}`,
		`{"skills":[{"type":"other","skill_id":"x"}]}`,
		`{"skills":[{"type":"anthropic"}]}`,
		`{"skills":[{"type":"anthropic","skill_id":"../x"}]}`,
		`{"skills":[{"type":"anthropic","skill_id":"xlsx","version":"v1"}]}`,
		`{"skills":[{"type":"anthropic","skill_id":"xlsx","extra":true}]}`,
		`{"skills":[{"type":"anthropic","skill_id":"xlsx"},{"type":"anthropic","skill_id":"xlsx"}]}`,
		`{"skills":[{"type":"anthropic","skill_id":"xlsx"}],"skills":[{"type":"custom","skill_id":"y"}]}`,
		nineNativeSkills(),
	} {
		if got := send("public", bad); got.Code != 400 || !strings.Contains(got.Body.String(), "invalid_native_skills") {
			t.Fatalf("malformed %s: %d %s", bad, got.Code, got.Body.String())
		}
	}
	if got := send("mixed", skills); got.Code != 422 || !strings.Contains(got.Body.String(), "native_skills_unsupported") {
		t.Fatalf("translated alias: %d %s", got.Code, got.Body.String())
	}
	if calls.Load() != before {
		t.Fatalf("a refused request reached the provider: %d calls", calls.Load()-before)
	}
	if got := send("public", skills); got.Code != 200 {
		t.Fatalf("native skills: %d %s", got.Code, got.Body.String())
	}
	if got, _ := lastContainer.Load().(string); got != skills {
		t.Fatalf("container changed on the wire: %s", got)
	}
}

func TestNativeSkillsRequestedShape(t *testing.T) {
	for raw, want := range map[string][2]bool{
		``:                         {false, true},
		`null`:                     {false, true},
		`"id"`:                     {false, true},
		`7`:                        {false, true},
		`{"id":"c","skills":null}`: {false, true},
		`{"skills":[{"type":"custom","skill_id":"a_b-1"}]}`: {true, true},
		`{"skills":"xlsx"}`:                      {true, false},
		`{"skills":[null]}`:                      {true, false},
		`{"skills":[{"type":7,"skill_id":"a"}]}`: {true, false},
	} {
		body := map[string]json.RawMessage{}
		if raw != "" {
			body["container"] = json.RawMessage(raw)
		}
		requested, valid := nativeSkillsRequested(body)
		if requested != want[0] || valid != want[1] {
			t.Fatalf("%s = %v %v, want %v", raw, requested, valid, want)
		}
	}
}

func nineNativeSkills() string {
	items := []string{}
	for i := 0; i < 9; i++ {
		items = append(items, `{"type":"custom","skill_id":"s`+string(rune('0'+i))+`"}`)
	}
	return `{"skills":[` + strings.Join(items, ",") + `]}`
}

// A provider runs code for a native-skill request: a failed send is not
// repeated at the next target of the alias.
func TestNativeSkillsNoFallback(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(529)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["anthropic_messages"], c.Features["native_skills"] = true, true
	one, two := c.Providers[0], c.Providers[0]
	one.ID, one.Protocol, one.APIVersion = "one", "anthropic", "2023-06-01"
	two.ID, two.Protocol, two.APIVersion = "two", "anthropic", "2023-06-01"
	c.Providers = append(c.Providers, one, two)
	c.Models[0].Capabilities = []string{"messages"}
	c.Models[0].Targets = []config.Target{{Provider: "one", Model: "claude-test"}, {Provider: "two", Model: "claude-test"}}
	addTestTextPrices(c, "one", "claude-test")
	addTestTextPrices(c, "two", "claude-test")
	send := func(container string) int {
		body := `{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]` + container + `}`
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	send("")
	plain := calls.Load()
	calls.Store(0)
	send(`,"container":{"skills":[{"type":"anthropic","skill_id":"pdf"}]}`)
	if got := calls.Load(); got != 1 || plain < 2 {
		t.Fatalf("native skill sends = %d (plain request sends = %d)", got, plain)
	}
}
