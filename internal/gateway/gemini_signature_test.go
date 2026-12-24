package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// captureUpstream records each request body and answers with reply.
func captureUpstream(t *testing.T, status int, reply string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}
}

// A conversation that started on Gemini carries its thought signature inside
// the tool call ID. Any other provider gets the bare ID (OpenAI caps the
// length, Anthropic forbids '~'), on a fallback attempt and on a model switch,
// while Gemini still receives the signature.
func TestGeminiSignatureStaysWithGemini(t *testing.T) {
	gemini, geminiBodies, _ := fakeGemini(t)
	openai, openaiBodies := captureUpstream(t, 200, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	anthropic, anthropicBodies := captureUpstream(t, 200, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	down, _ := captureUpstream(t, 503, `{"error":{"message":"busy"}}`)
	s := fixture(t, gemini.URL, openai.URL, anthropic.URL, down.URL)
	c := s.config.Load()
	c.Providers[0].Protocol = "gemini"
	c.Providers[2].Protocol = "anthropic"
	c.Providers[3].Protocol = "gemini"
	targets := func(ids ...string) {
		c.Models[0].Targets = nil
		for _, id := range ids {
			c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: id, Model: "m-" + id})
			addTestTextPrices(c, id, "m-"+id)
		}
	}
	tools := `[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
	targets("a")
	first := chatJSON(s, `{"model":"public","tools":`+tools+`,"messages":[{"role":"user","content":"Weather in Recife?"}]}`)
	var answer struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					ID string `json:"id"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(first.Body.Bytes(), &answer) != nil || first.Code != 200 || len(answer.Choices) == 0 || len(answer.Choices[0].Message.ToolCalls) == 0 {
		t.Fatalf("first turn %d %s", first.Code, first.Body.String())
	}
	id := answer.Choices[0].Message.ToolCalls[0].ID
	bare, _, signed := strings.Cut(id, geminiSigSep)
	if !signed {
		t.Fatalf("expected a signed ID, got %q", id)
	}
	history := `{"model":"public","tools":` + tools + `,"messages":[{"role":"user","content":"Weather in Recife?"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Recife\"}"}}]},` +
		`{"role":"tool","tool_call_id":"` + id + `","content":"29C"}]}`

	// Gemini down, fallback to OpenAI: the attempt carries the bare ID.
	targets("d", "b")
	if got := chatJSON(s, history); got.Code != 200 {
		t.Fatalf("fallback %d %s", got.Code, got.Body.String())
	}
	sent := openaiBodies()
	if len(sent) != 1 || strings.Contains(sent[0], geminiSigSep) || strings.Count(sent[0], `"`+bare+`"`) != 2 {
		t.Fatalf("openai request %v", sent)
	}

	// Client switched to an Anthropic model: tool_use and tool_result pair
	// up with an ID inside Anthropic's alphabet.
	targets("c")
	if got := chatJSON(s, history); got.Code != 200 {
		t.Fatalf("anthropic %d %s", got.Code, got.Body.String())
	}
	sent = anthropicBodies()
	ids := regexp.MustCompile(`"(?:id|tool_use_id)":"([^"]*)"`).FindAllStringSubmatch(sent[0], -1)
	if len(ids) != 2 {
		t.Fatalf("anthropic IDs %v in %s", ids, sent[0])
	}
	for _, m := range ids {
		if m[1] != bare || !regexp.MustCompile(`^[a-zA-Z0-9_-]+$`).MatchString(m[1]) {
			t.Fatalf("anthropic ID %q", m[1])
		}
	}

	// Back on Gemini, the signature is still there.
	targets("a")
	if got := chatJSON(s, history); got.Code != 200 {
		t.Fatalf("gemini %d %s", got.Code, got.Body.String())
	}
	last, _ := json.Marshal((*geminiBodies)[len(*geminiBodies)-1])
	if !strings.Contains(string(last), `"thoughtSignature":"SIG-abc/+=="`) {
		t.Fatalf("gemini request %s", last)
	}
}

func TestWithoutGeminiSignaturesLeavesOtherBodiesAlone(t *testing.T) {
	body := map[string]json.RawMessage{"model": json.RawMessage(`"x"`), "messages": json.RawMessage(`[{"role":"user","content":"a ~sig~ b"}]`)}
	if out, changed := withoutGeminiSignatures(body); changed || string(out["messages"]) != string(body["messages"]) {
		t.Fatal("text that merely contains the separator changed")
	}
	plain := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"tool","tool_call_id":"call_1","content":"x"}]`)}
	if _, changed := withoutGeminiSignatures(plain); changed {
		t.Fatal("unsigned ID changed")
	}
	signed := map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"tool","tool_call_id":"call_1~sig~U0lH","content":"x"}]`), "n": json.RawMessage(`1`)}
	out, changed := withoutGeminiSignatures(signed)
	if !changed || !strings.Contains(string(out["messages"]), `"tool_call_id":"call_1"`) || string(out["n"]) != "1" {
		t.Fatalf("signed %s", out["messages"])
	}
	if !strings.Contains(string(signed["messages"]), "~sig~") {
		t.Fatal("client body modified")
	}
}

// The native Messages and Responses paths (every target speaks the dialect)
// strip the signature too: the client switched from a Gemini alias to one
// that is all Anthropic, or all OpenAI Responses.
func TestGeminiSignatureNativeIngress(t *testing.T) {
	id := "call_0123456789abcdef01234567~sig~U0lHLWFiYy8rPT0"
	bare := "call_0123456789abcdef01234567"
	post := func(s *Server, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	t.Run("messages", func(t *testing.T) {
		up, bodies := captureUpstream(t, 200, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
		s := fixture(t, up.URL)
		c := s.config.Load()
		c.Features["anthropic_messages"] = true
		c.Providers[0].Protocol, c.Providers[0].APIVersion = "anthropic", "2023-06-01"
		c.Models[0].Capabilities = []string{"messages"}
		got := post(s, "/v1/messages", `{"model":"public","max_tokens":5,"tools":[{"name":"weather","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"Weather? ~sig~ stays"},{"role":"assistant","content":[{"type":"tool_use","id":"`+id+`","name":"weather","input":{"order":9007199254740993,"price":1.10}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"`+id+`","content":"29C"}]}]}`)
		sent := bodies()
		if got.Code != 200 || len(sent) != 1 || strings.Count(sent[0], `"`+bare+`"`) != 2 || strings.Count(sent[0], geminiSigSep) != 1 {
			t.Fatalf("%d %v", got.Code, sent)
		}
		// Numbers in tool arguments survive exactly (no float64 round trip).
		if !strings.Contains(sent[0], `"order":9007199254740993`) || !strings.Contains(sent[0], `"price":1.10`) {
			t.Fatalf("numbers changed: %s", sent[0])
		}
		// Token counting sends the same conversation natively.
		history := `{"model":"public","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"weather","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"29C"}]}]}`
		if got := post(s, "/v1/messages/count_tokens", history); got.Code != 200 {
			t.Fatalf("count_tokens %d %s", got.Code, got.Body.String())
		}
		if sent = bodies(); len(sent) != 2 || strings.Contains(sent[1], geminiSigSep) || strings.Count(sent[1], `"`+bare+`"`) != 2 {
			t.Fatalf("count_tokens request %v", sent)
		}
	})
	t.Run("responses", func(t *testing.T) {
		up, bodies := captureUpstream(t, 200, `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)
		s := fixture(t, up.URL)
		c := s.config.Load()
		c.Features["openai_responses"] = true
		c.Models[0].Capabilities = []string{"responses"}
		c.Models[0].Targets[0].API = config.TargetAPIResponses
		got := post(s, "/v1/responses", `{"model":"public","input":[{"role":"user","content":"Weather?"},{"type":"function_call","call_id":"`+id+`","name":"weather","arguments":"{}"},{"type":"function_call_output","call_id":"`+id+`","output":"29C"}]}`)
		sent := bodies()
		if got.Code != 200 || len(sent) != 1 || strings.Count(sent[0], `"`+bare+`"`) != 2 || strings.Contains(sent[0], geminiSigSep) {
			t.Fatalf("%d %s %v", got.Code, got.Body.String(), sent)
		}
	})
}
