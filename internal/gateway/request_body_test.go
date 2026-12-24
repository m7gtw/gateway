package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// bodyRecorder is an OpenAI upstream that keeps the last request body it
// received, byte for byte.
type bodyRecorder struct {
	mu   sync.Mutex
	last []byte
	n    int
}

func (b *bodyRecorder) server(t *testing.T, status int) string {
	u := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.last, b.n = raw, b.n+1
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(u.Close)
	return u.URL
}

func (b *bodyRecorder) body() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

func decodedMembers(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("upstream body %q: %v", raw, err)
	}
	return m
}

// samePublicModel enables optional byte preservation and makes the
// target model the public alias, so nothing has to change on the call.
func samePublicModel(s *Server) {
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["preserve_chat_body"] = true })
	s.config.Load().Models[0].Targets[0].Model = "public"
	addTestTextPrices(s.config.Load(), "a", "public")
}

// A body nothing in the gateway changed reaches a same-protocol provider
// exactly as the client wrote it: spacing, member order, escapes and
// number spelling included.
func TestUntouchedChatBodyIsForwardedByteIdentical(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	samePublicModel(s)
	for _, raw := range []string{
		`{"model":"public","messages":[{"role":"user","content":"x"}]}`,
		"{ \"messages\" : [ {\"role\":\"user\",\"content\":\"<b> & \\u00e9 \\\"q\\\" , { }\"} ],\n\t\"temperature\": 0.50, \"model\" : \"public\", \"metadata\":{\"model\":\"other\"} }",
	} {
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d %s", got.Code, got.Body.String())
		}
		if string(rec.body()) != raw {
			t.Fatalf("upstream got\n%s\nwant\n%s", rec.body(), raw)
		}
	}
}

// Every step that changes the body still changes what the provider gets:
// the client's bytes go out only when the proof holds.
func TestChangedChatBodyIsEncodedAgain(t *testing.T) {
	t.Run("alias rewritten to the target model", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["preserve_chat_body"] = true })
		raw := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
		call(s, "POST", "/v1/chat/completions", testToken, raw)
		if m := decodedMembers(t, rec.body()); string(m["model"]) != `"upstream-model"` || string(m["messages"]) != `[{"role":"user","content":"x"}]` {
			t.Fatalf("upstream got %s", rec.body())
		}
	})
	t.Run("repeated member", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		// The gateway decided on the last model; a provider reading the
		// first must never see the bytes.
		raw := `{"model":"other","model":"public","messages":[{"role":"user","content":"x"}]}`
		call(s, "POST", "/v1/chat/completions", testToken, raw)
		if got := string(rec.body()); got == raw || strings.Count(got, `"model"`) != 1 || !strings.Contains(got, `"model":"public"`) {
			t.Fatalf("upstream got %s", got)
		}
	})
	t.Run("model spelled with an escape", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		raw := `{"model":"pub\u006cic","messages":[{"role":"user","content":"x"}]}`
		call(s, "POST", "/v1/chat/completions", testToken, raw)
		if got := string(rec.body()); got == raw || !strings.Contains(got, `"model":"public"`) {
			t.Fatalf("upstream got %s", got)
		}
	})
	t.Run("guardrail mask", func(t *testing.T) {
		var rec bodyRecorder
		s := fixture(t, rec.server(t, 200))
		samePublicModel(s)
		c := s.config.Load()
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
		raw := `{"model":"public","messages":[{"role":"user","content":"write to ana@example.com"}]}`
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d %s", got.Code, got.Body.String())
		}
		if got := string(rec.body()); got == raw || strings.Contains(got, "ana@example.com") {
			t.Fatalf("masked body not sent: %s", got)
		}
		// The same body with nothing to mask goes out untouched.
		clean := `{"model":"public","messages":[{"role":"user","content":"write to ana"}]}`
		call(s, "POST", "/v1/chat/completions", testToken, clean)
		if string(rec.body()) != clean {
			t.Fatalf("unmasked body changed: %s", rec.body())
		}
	})
	t.Run("cache option the gateway consumes", func(t *testing.T) {
		f := semanticCacheFixture(t, semanticPolicy())
		samePublicModel(f.s)
		raw := `{"model":"public","cache":{"no-cache":true},"messages":[{"role":"user","content":"write a python function"}]}`
		if got := call(f.s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d %s", got.Code, got.Body.String())
		}
		f.mu.Lock()
		_, leaked := f.last["cache"]
		f.mu.Unlock()
		if leaked {
			t.Fatal("the cache option reached the provider")
		}
	})
	t.Run("fallback to a target with another model", func(t *testing.T) {
		var first, second bodyRecorder
		s := fixture(t, first.server(t, 429), second.server(t, 200))
		samePublicModel(s)
		s.config.Load().Models[0].Targets[1].Model = "backup"
		addTestTextPrices(s.config.Load(), "b", "backup")
		raw := `{"model":"public","messages":[{"role":"user","content":"x"}]}`
		if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
			t.Fatalf("status %d %s", got.Code, got.Body.String())
		}
		if string(first.body()) != raw {
			t.Fatalf("first target got %s", first.body())
		}
		if m := decodedMembers(t, second.body()); string(m["model"]) != `"backup"` {
			t.Fatalf("second target got %s", second.body())
		}
	})
}

// A body over the limit, or with something after the object, is refused as
// before reading it whole: the same status the streaming decoder gave.
func TestChatBodyRefusalsUnchanged(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{`{"model":"public"} {}`, 400, "Expected a single JSON object"},
		{`{"model":"public"} x`, 400, "Expected a single JSON object"},
		{`null`, 400, "JSON object required"},
		{`[1]`, 400, "Invalid JSON"},
		{`{"model":`, 400, "Invalid JSON"},
		// Invalid early and too large: the decoder stops at the syntax
		// error before the limit.
		{`{"model":x` + strings.Repeat(" ", 1<<20), 400, "Invalid JSON"},
		{`{"model":"public","pad":"` + strings.Repeat("a", 1<<20) + `"}`, 413, "limited to 1 MiB"},
	} {
		got := call(s, "POST", "/v1/chat/completions", testToken, tc.body)
		if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.want) {
			t.Fatalf("%.40q: %d %s", tc.body, got.Code, got.Body.String())
		}
	}
	if rec.n != 0 {
		t.Fatal("a refused body reached the provider")
	}
}

func TestTopLevelMembers(t *testing.T) {
	for raw, want := range map[string]int{
		`{}`:                                    0,
		` { } `:                                 0,
		`{"a":1}`:                               1,
		`{"a":"x,\"y{","b":[1,{"c":2}],"d":{}}`: 3,
		`{"a\\":"}","b":"\\"}`:                  2,
		`{"a":[",",{"b":","}],"c":null}`:        2,
		"{\n\"a\" : 1 ,\n\"a\":2}":              2,
	} {
		if got := topLevelMembers([]byte(raw)); got != want {
			t.Fatalf("%s: %d members, want %d", raw, got, want)
		}
	}
}

// A body that is not valid UTF-8 never goes out as the client's bytes: it
// is encoded again, which writes an invalid member name as U+FFFD, and a
// strict provider might refuse the raw form.
func TestInvalidUTF8BodyIsEncodedAgain(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	samePublicModel(s)
	raw := "{\"model\":\"public\",\"note\xff\":1,\"messages\":[{\"role\":\"user\",\"content\":\"x\"}]}"
	if got := call(s, "POST", "/v1/chat/completions", testToken, raw); got.Code != 200 {
		t.Fatalf("status %d %s", got.Code, got.Body.String())
	}
	if body := string(rec.body()); body == raw || !strings.Contains(body, "note\ufffd") {
		t.Fatalf("invalid UTF-8 forwarded as sent: %q", body)
	}
}

// RawMessage values keep the legacy encoder's byte handling: invalid
// UTF-8 disables the fast path, but a fallback does not add normalization
// inside those values. Compare with the pre-optimization encoder itself.
func TestInvalidUTF8RawValueUsesLegacyEncoding(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	samePublicModel(s)
	raw := []byte("{ \"model\" : \"public\", \"note\":\"x\xff\", \"messages\":[{\"role\":\"user\",\"content\":\"x\"}] }")
	body := decodedMembers(t, raw)
	if newClientBody(raw, body).forward(body, body["model"]) != nil {
		t.Fatal("invalid UTF-8 allowed on the raw forwarding path")
	}
	want, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, string(raw))
	if got.Code != 200 || !bytes.Equal(rec.body(), want) {
		t.Fatalf("legacy invalid UTF-8 value fallback: status %d, upstream %q, want %q", got.Code, rec.body(), want)
	}
}

// The snapshot must catch a mutation even when a step reuses a RawMessage
// allocation. The decoder's values and the original client bytes have
// different backing arrays, so pointer and length alone are insufficient.
func TestClientBodyForwardMutationProof(t *testing.T) {
	const raw = `{ "model" : "public", "metadata":{"n":1}, "messages":[{"role":"user","content":"x"}] }`
	for _, tc := range []struct {
		name     string
		mutate   func(map[string]json.RawMessage)
		sendable bool
	}{
		{"unchanged", func(map[string]json.RawMessage) {}, true},
		{"replacement", func(body map[string]json.RawMessage) {
			body["metadata"] = json.RawMessage(`{"n":2}`)
		}, false},
		{"equal replacement", func(body map[string]json.RawMessage) {
			body["metadata"] = bytes.Clone(body["metadata"])
		}, false},
		{"in-place same length", func(body map[string]json.RawMessage) {
			body["metadata"][5] = '2'
		}, false},
		{"in-place restored", func(body map[string]json.RawMessage) {
			body["metadata"][5] = '2'
			body["metadata"][5] = '1'
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := decodedMembers(t, []byte(raw))
			original := newClientBody([]byte(raw), body)
			tc.mutate(body)
			got := original.forward(body, json.RawMessage(`"public"`))
			if (got != nil) != tc.sendable {
				t.Fatalf("forward allowed=%v, want %v, current metadata %s", got != nil, tc.sendable, body["metadata"])
			}
			if got != nil && string(got) != raw {
				t.Fatal("forward changed the original client bytes")
			}
		})
	}
}

// A provider decoding into a struct matches case-folded field names and
// keeps the last value. The legacy encoder sorted map keys, so retaining
// a client's different member order must not change the selected model.
func TestCaseFoldedTopLevelMembersUseLegacyEncoding(t *testing.T) {
	var rec bodyRecorder
	s := fixture(t, rec.server(t, 200))
	samePublicModel(s)
	raw := `{"model":"public","MODEL":"other","messages":[{"role":"user","content":"x"}]}`
	body := decodedMembers(t, []byte(raw))
	want, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, raw)
	var selected struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(rec.body(), &selected); err != nil {
		t.Fatal(err)
	}
	if got.Code != 200 || selected.Model != "public" || !bytes.Equal(rec.body(), want) {
		t.Fatalf("case-folded keys changed legacy interpretation: status %d, provider model %q, upstream %s, want %s", got.Code, selected.Model, rec.body(), want)
	}
}

func TestPreserveChatBodyDefaultAndExplicitFlag(t *testing.T) {
	for _, mode := range []struct {
		name         string
		set, enabled bool
	}{
		{"omitted", false, false}, {"disabled", true, false}, {"enabled", true, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			var rec bodyRecorder
			s := fixture(t, rec.server(t, 200))
			s.config.Load().Models[0].Targets[0].Model = "public"
			addTestTextPrices(s.config.Load(), "a", "public")
			if mode.set {
				editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["preserve_chat_body"] = mode.enabled })
			}
			raw := `{ "messages" : [{"role":"user","content":"x"}], "model" : "public", "temperature":0.50 }`
			want := []byte(raw)
			if !mode.enabled {
				var err error
				want, err = json.Marshal(decodedMembers(t, []byte(raw)))
				if err != nil {
					t.Fatal(err)
				}
			}
			got := call(s, "POST", "/v1/chat/completions", testToken, raw)
			if got.Code != 200 || !bytes.Equal(rec.body(), want) {
				t.Fatalf("flag behavior: status %d, body %s, want %s", got.Code, rec.body(), want)
			}
		})
	}
}

func TestCaseFoldedTopLevelMemberNamesDeopt(t *testing.T) {
	for _, raw := range []string{
		`{"model":"public","MODEL":"other"}`,
		`{"model":"public","model":"public"}`,
		`{"model":"public","metaK":1,"metaK":2}`,
	} {
		body := decodedMembers(t, []byte(raw))
		if got := newClientBody([]byte(raw), body).forward(body, body["model"]); got != nil {
			t.Fatalf("case-fold ambiguous top-level names remained eligible: %s", raw)
		}
	}
}
