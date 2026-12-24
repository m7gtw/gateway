package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// guardFor builds the stream guard of one request on alias public with the
// given guardrails and window settings.
func guardFor(t *testing.T, dialect string, rails []config.Guardrail, settings config.GuardrailStreaming) *streamGuard {
	t.Helper()
	s := fixture(t, "http://127.0.0.1:1/v1")
	c := s.config.Load()
	c.Features["guardrails"], c.Features["guardrail_streaming"], c.Features["stream_usage"] = true, true, true
	c.GuardrailStreaming = settings
	c.Guardrails = rails
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	g := s.newStreamGuard(httptest.NewRequest("POST", "/v1/chat/completions", nil), "public", dialect)
	if g == nil {
		t.Fatal("no guard")
	}
	return g
}

// run feeds the stream in reads of step bytes and returns every byte the
// client would get, checking after each read that only complete events
// went out.
func run(t *testing.T, g *streamGuard, data []byte, step int) []byte {
	t.Helper()
	var out []byte
	for len(data) > 0 {
		n := min(step, len(data))
		out = append(out, g.feed(data[:n])...)
		data = data[n:]
		if g.enforcing && len(out) > 0 && !bytes.HasSuffix(out, []byte("\n\n")) {
			t.Fatalf("a partial event was released: %q", out[max(0, len(out)-40):])
		}
	}
	return append(out, g.flush()...)
}

func chatChunk(text string) string {
	b, _ := json.Marshal(text)
	return "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":" + string(b) + "},\"finish_reason\":null}]}\n\n"
}

func chatStream(parts ...string) []byte {
	var b strings.Builder
	b.WriteString("data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n")
	for _, p := range parts {
		b.WriteString(chatChunk(p))
	}
	b.WriteString("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	b.WriteString("data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":9,\"total_tokens\":13}}\n\n")
	b.WriteString("data: [DONE]\n\n")
	return []byte(b.String())
}

// runeChunks cuts text into pieces of up to n characters, as a provider
// cuts its deltas (never inside a character).
func runeChunks(text string, n int) []string {
	var out []string
	runes := []rune(text)
	for len(runes) > 0 {
		k := min(n, len(runes))
		out = append(out, string(runes[:k]))
		runes = runes[k:]
	}
	return out
}

// streamedText is the visible text a client assembles from a chat,
// Messages or Responses stream.
func streamedText(body string) string {
	var b strings.Builder
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type    string          `json:"type"`
			Delta   json.RawMessage `json:"delta"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &event) != nil {
			continue
		}
		for _, c := range event.Choices {
			b.WriteString(c.Delta.Content)
		}
		var text string
		var delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		switch {
		case event.Type == "response.output_text.delta" && json.Unmarshal(event.Delta, &text) == nil:
			b.WriteString(text)
		case event.Type == "content_block_delta" && json.Unmarshal(event.Delta, &delta) == nil && delta.Type == "text_delta":
			b.WriteString(delta.Text)
		}
	}
	return b.String()
}

// chatText is the visible text a client assembles from chat chunks.
func chatText(t *testing.T, stream []byte) string {
	t.Helper()
	var b strings.Builder
	for _, line := range strings.Split(string(stream), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			t.Fatalf("event is not JSON: %q", data)
		}
		for _, c := range chunk.Choices {
			b.WriteString(c.Delta.Content)
		}
	}
	return b.String()
}

// sentences is a long multi-byte answer cut into small deltas.
func sentences(n int, marker string, at int) []string {
	var parts []string
	for i := range n {
		text := "Frase número " + strconv.Itoa(i) + " com acentuação, emoji ☀️ e ç. "
		if i == at {
			text = "Here comes " + marker + " in sentence " + strconv.Itoa(i) + ". "
		}
		parts = append(parts, runeChunks(text, 5)...)
	}
	return parts
}

var emailMask = config.Guardrail{ID: "pii-out", Name: "PII out", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"output"}}
var streamSecretRail = config.Guardrail{ID: "secret-out", Name: "Secret out", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "secret", Regex: `SECRET-ALPHA-OMEGA`}}, Stages: []string{"output"}}

// Without findings every dialect's stream reaches the client byte for byte,
// whatever the read boundaries, split characters and events included.
func TestStreamGuardKeepsCleanStreamsByteIdentical(t *testing.T) {
	long := chatStream(sentences(80, "", -1)...)
	for _, c := range []struct {
		dialect string
		data    []byte
	}{{"chat", streamFixture(t, "chat")}, {"messages", streamFixture(t, "messages")}, {"responses", streamFixture(t, "responses")}, {"chat", long}} {
		for _, step := range []int{1, 2, 3, 7, 64, 4096} {
			for _, rails := range [][]config.Guardrail{{emailMask}, {streamSecretRail}} {
				g := guardFor(t, c.dialect, rails, config.GuardrailStreaming{WindowBytes: 64})
				if out := run(t, g, c.data, step); !bytes.Equal(out, c.data) {
					t.Fatalf("%s step %d changed the stream:\n%q\n%q", c.dialect, step, out, c.data)
				}
			}
		}
	}
}

// A masked value split over many deltas and reads is masked in the text the
// client assembles; no part of it goes out.
func TestStreamGuardMasksAValueSplitAcrossDeltas(t *testing.T) {
	parts := append(sentences(6, "", -1), "Write to jo", "hn.doe@exa", "mple.org", " today. ")
	parts = append(parts, sentences(6, "", -1)...)
	data := chatStream(parts...)
	want := strings.ReplaceAll(strings.Join(parts, ""), "john.doe@example.org", "[REDACTED:email]")
	for _, step := range []int{1, 5, 4096} {
		g := guardFor(t, "chat", []config.Guardrail{emailMask}, config.GuardrailStreaming{WindowBytes: 64})
		out := run(t, g, data, step)
		if strings.Contains(string(out), "john.doe") || strings.Contains(string(out), "hn.doe") {
			t.Fatalf("step %d leaked the address: %q", step, out)
		}
		if got := chatText(t, out); got != want {
			t.Fatalf("step %d text:\n%q\nwant\n%q", step, got, want)
		}
		if !bytes.HasSuffix(out, []byte("data: [DONE]\n\n")) || g.total["pii-out"] != 1 {
			t.Fatalf("step %d: stream end or findings changed: %d", step, g.total["pii-out"])
		}
	}
}

// A blocked value that straddles a window is caught before any of it goes
// out (the held-back tail); the stream ends with one error event after the
// provider's end and nothing of what followed.
func TestStreamGuardBlocksBeforeReleaseAcrossWindows(t *testing.T) {
	for _, split := range []int{1, 6, 9, 17} {
		marker := "SECRET-ALPHA-OMEGA"
		parts := append(sentences(4, "", -1), "lead "+marker[:split], marker[split:]+" tail. ")
		parts = append(parts, sentences(20, "", -1)...)
		data := chatStream(parts...)
		for _, step := range []int{1, 3, 4096} {
			g := guardFor(t, "chat", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{WindowBytes: 64})
			out := string(run(t, g, data, step))
			if strings.Contains(out, "SECRET") || strings.Contains(out, "OMEGA") || strings.Contains(out, "tail.") || strings.Contains(out, "[DONE]") {
				t.Fatalf("split %d step %d leaked: %q", split, step, out)
			}
			if !strings.HasSuffix(out, `data: {"error":{"code":"guardrail_blocked_output","message":"The answer was blocked by guardrail secret-out","param":null,"type":"content_filter"}}`+"\n\n") {
				t.Fatalf("split %d step %d end: %q", split, step, out[max(0, len(out)-200):])
			}
			if g.blocked != "secret-out" {
				t.Fatal("block not recorded")
			}
		}
	}
}

// Without a held-back tail a finding can start in released text; it cannot
// be withdrawn, so the stream ends there instead of sending the rest.
func TestStreamGuardEndsWhenAFindingStartsInReleasedText(t *testing.T) {
	zero := 0
	settings := config.GuardrailStreaming{WindowBytes: 64, HoldbackBytes: &zero, Boundary: "bytes"}
	lead := strings.Repeat("a", 60)
	for _, c := range []struct {
		rail        config.Guardrail
		first, rest string
	}{{streamSecretRail, lead + " SECRET-AL", "PHA-OMEGA tail. "}, {emailMask, lead + " john.doe@exa", "mple.org end. "}} {
		g := guardFor(t, "chat", []config.Guardrail{c.rail}, settings)
		out := string(run(t, g, chatStream(c.first, c.rest), 4096))
		if !strings.Contains(out, c.first[len(lead):]) || strings.Contains(streamedText(out), c.rest[:4]) || !strings.HasSuffix(out, "\"code\":\"guardrail_blocked_output\",\"message\":\"The answer was blocked by guardrail "+c.rail.ID+"\",\"param\":null,\"type\":\"content_filter\"}}\n\n") {
			t.Fatalf("%s: stream went on: %q", c.rail.ID, out)
		}
	}
}

// An event larger than max_held_bytes is never forwarded: the stream ends
// with guardrail_output_unavailable. Many small events are checked and
// released early instead.
func TestStreamGuardFailsClosedOnBufferLimit(t *testing.T) {
	huge := strings.Repeat("a", 70000)
	g := guardFor(t, "chat", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{MaxHeldBytes: 65536})
	out := string(run(t, g, chatStream("before. ", huge, "after. "), 1000))
	if strings.Contains(out, "aaaa") || strings.Contains(out, "after") || !strings.HasSuffix(out, "\"code\":\"guardrail_output_unavailable\",\"message\":\"The answer could not be inspected by output guardrails\",\"param\":null,\"type\":\"server_error\"}}\n\n") {
		t.Fatalf("oversized event: %q", out[:min(300, len(out))])
	}
	// No sentence end for a long time: the held events stay bounded.
	var parts []string
	for range 3000 {
		parts = append(parts, "word ")
	}
	g = guardFor(t, "chat", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{WindowBytes: 4096, MaxHeldBytes: 65536})
	data := chatStream(parts...)
	peak := 0
	var got []byte
	for i := 0; i < len(data); i += 100 {
		got = append(got, g.feed(data[i:min(i+100, len(data))])...)
		peak = max(peak, g.heldBytes)
	}
	got = append(got, g.flush()...)
	if !bytes.Equal(got, data) || peak > 65536+1024 {
		t.Fatalf("bounded release changed the stream or held %d bytes", peak)
	}
}

// Messages: a mask rewrites the text_delta events; a block ends with the
// Messages error event. Responses: a mask cannot rewrite the repeated done
// events, so a finding ends the stream there too.
func TestStreamGuardMessagesAndResponsesDialects(t *testing.T) {
	delta := func(text string) string {
		b, _ := json.Marshal(text)
		return "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":" + string(b) + "}}\n\n"
	}
	head := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	tail := "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	messages := head + delta("Mail jo") + delta("hn.doe@example.org now. ") + tail
	g := guardFor(t, "messages", []config.Guardrail{emailMask}, config.GuardrailStreaming{})
	out := string(run(t, g, []byte(messages), 3))
	if strings.Contains(out, "john.doe") || !strings.Contains(out, `"text":"Mail [REDACTED:email] now. "`) || !strings.HasSuffix(out, tail) {
		t.Fatalf("messages mask: %q", out)
	}
	g = guardFor(t, "messages", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{})
	out = string(run(t, g, []byte(head+delta("ok SECRET-ALPHA-OMEGA")+tail), 3))
	if strings.Contains(out, "SECRET") || !strings.HasSuffix(out, "event: error\ndata: {\"error\":{\"message\":\"The answer was blocked by guardrail secret-out\",\"type\":\"api_error\"},\"type\":\"error\"}\n\n") {
		t.Fatalf("messages block: %q", out)
	}
	responses := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"Mail john.doe@example.org\"}\n\n" +
		"event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"output_index\":0,\"content_index\":0,\"text\":\"Mail john.doe@example.org\"}\n\n"
	g = guardFor(t, "responses", []config.Guardrail{emailMask}, config.GuardrailStreaming{})
	out = string(run(t, g, []byte(responses), 5))
	if strings.Contains(out, "john.doe") || !strings.HasSuffix(out, "event: error\ndata: {\"code\":\"guardrail_blocked_output\",\"message\":\"The answer was blocked by guardrail pii-out\",\"param\":null,\"type\":\"error\"}\n\n") {
		t.Fatalf("responses mask: %q", out)
	}
	// A done event whose text differs from its deltas is checked itself.
	forged := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"content_index\":0,\"delta\":\"fine\"}\n\n" +
		"event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"output_index\":0,\"content_index\":0,\"text\":\"SECRET-ALPHA-OMEGA\"}\n\n"
	g = guardFor(t, "responses", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{})
	if seg := g.extract(g.parse([]byte(strings.SplitAfter(forged, "\n\n")[0]))); len(seg) != 1 || seg[0].channel == "" {
		t.Fatal("delta not taken as visible text")
	}
	if seg := g.extract(g.parse([]byte(strings.SplitAfter(forged, "\n\n")[1]))); len(seg) != 1 || seg[0].text != "SECRET-ALPHA-OMEGA" {
		t.Fatalf("a differing done text was not checked: %+v", seg)
	}
}

// streamLab is an upstream that streams chat, Messages and Responses
// answers of a configurable text, with a moderation endpoint that flags
// flaggedWord and fails on MODERATION-DOWN.
type streamLab struct {
	s       *Server
	logs    *bytes.Buffer
	mu      sync.Mutex
	text    string
	modIDs  []string
	modText []string
}

func newStreamLab(t *testing.T) *streamLab {
	t.Helper()
	lab := &streamLab{logs: &bytes.Buffer{}, text: "a calm answer. "}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lab.mu.Lock()
		text := lab.text
		lab.mu.Unlock()
		if r.URL.Path == "/v1/moderations" {
			var in struct{ Input []string }
			_ = json.Unmarshal(body, &in)
			lab.mu.Lock()
			lab.modIDs = append(lab.modIDs, r.Header.Get("X-Request-Id"))
			lab.modText = append(lab.modText, strings.Join(in.Input, "|"))
			lab.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(string(body), "MODERATION-DOWN") {
				w.WriteHeader(500)
				return
			}
			results := []map[string]any{}
			for _, s := range in.Input {
				bad := strings.Contains(s, flaggedWord)
				results = append(results, map[string]any{"flagged": bad, "categories": map[string]bool{"violence": bad}, "category_scores": map[string]float64{"violence": 0.5}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "modr", "model": "omni", "results": results})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		pieces := runeChunks(text, 7)
		write := func(s string) {
			_, _ = io.WriteString(w, s)
			http.NewResponseController(w).Flush()
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			for i := 0; i < len(chatStream(pieces...)); i += 11 {
				data := chatStream(pieces...)
				write(string(data[i:min(i+11, len(data))]))
			}
		case "/v1/messages":
			write("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-test\",\"content\":[],\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n")
			write("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			for _, p := range pieces {
				b, _ := json.Marshal(p)
				write("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":" + string(b) + "}}\n\n")
			}
			write("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			write("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":9}}\n\n")
			write("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case "/v1/responses":
			write("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[],\"usage\":null}}\n\n")
			for _, p := range pieces {
				b, _ := json.Marshal(p)
				write("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":" + string(b) + "}\n\n")
			}
			full, _ := json.Marshal(lab.text)
			write("event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"text\":" + string(full) + "}\n\n")
			write("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":" + string(full) + "}]}],\"usage\":{\"input_tokens\":4,\"output_tokens\":9,\"total_tokens\":13}}}\n\n")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t, upstream.URL+"/v1")
	lab.s.log = slog.New(slog.NewJSONHandler(lab.logs, nil))
	c := lab.s.config.Load()
	for _, f := range []string{"guardrails", "anthropic_messages", "openai_responses", "stream_usage", "guardrail_streaming"} {
		c.Features[f] = true
	}
	c.Providers = append(c.Providers, config.Provider{ID: "claude", Protocol: "anthropic", BaseURL: upstream.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models[0].Capabilities = []string{"chat", "responses", "messages"}
	c.Models = append(c.Models,
		config.Model{ID: "claude", Capabilities: []string{"messages"}, Targets: []config.Target{{Provider: "claude", Model: "claude-test"}}},
		config.Model{ID: "mod", Capabilities: []string{"moderations"}, Targets: []config.Target{{Provider: "a", Model: "omni-moderation-latest"}}})
	c.Keys[0].AllowedModels = []string{"public", "claude"}
	addTestTextPrices(c, "claude", "claude-test")
	addTestTextPrices(c, "a", "omni-moderation-latest")
	c.Guardrails = []config.Guardrail{{ID: "mod-out", Name: "Moderation out", Mode: "block", Stages: []string{"output"}, Provider: &config.GuardrailProvider{Type: "moderation", Model: "mod"}}}
	c.GuardrailStreaming = config.GuardrailStreaming{WindowBytes: 128}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (lab *streamLab) say(text string) {
	lab.mu.Lock()
	lab.text, lab.modIDs, lab.modText = text, nil, nil
	lab.mu.Unlock()
}

func (lab *streamLab) send(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", "guard-stream-request")
	w := httptest.NewRecorder()
	lab.s.Handler().ServeHTTP(w, r)
	return w
}

func longAnswer(marker string) string {
	return strings.Join(sentences(40, marker, 20), "")
}

var streamRoutes = []struct{ name, path, body, end string }{
	{"chat native", "/v1/chat/completions", `{"model":"public","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`, `"code":"guardrail_blocked_output","message":"` + config.DefaultOutputRefusal + `"`},
	{"messages native", "/v1/messages", `{"model":"claude","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, "event: error\ndata: {\"error\":{\"message\":\"" + config.DefaultOutputRefusal + "\",\"type\":\"api_error\"},\"type\":\"error\"}"},
	{"messages translated", "/v1/messages", `{"model":"public","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, config.DefaultOutputRefusal},
	{"responses native", "/v1/responses", `{"model":"public","input":"hi","stream":true,"store":false}`, "event: error\ndata: {\"code\":\"guardrail_blocked_output\",\"message\":\"" + config.DefaultOutputRefusal + "\",\"param\":null,\"type\":\"error\"}"},
}

// With the flag, a moderation guardrail inspects every streamed route: a
// clean answer passes unchanged after per-window checks with their own
// request IDs, a flagged one ends with the refusal as an error event in the
// route's dialect, without the flagged text, and the provider's usage is
// still measured from its own terminal event.
func TestStreamGuardModerationOnEveryStreamedRoute(t *testing.T) {
	lab := newStreamLab(t)
	for _, route := range streamRoutes {
		t.Run(route.name, func(t *testing.T) {
			lab.say(longAnswer(""))
			w := lab.send(route.path, route.body)
			if w.Code != 200 || strings.Contains(w.Body.String(), "guardrail_") || !strings.Contains(w.Body.String(), "Frase") {
				t.Fatalf("clean stream: %d %s", w.Code, w.Body.String()[:min(300, w.Body.Len())])
			}
			lab.mu.Lock()
			ids := append([]string(nil), lab.modIDs...)
			lab.mu.Unlock()
			if len(ids) < 3 || ids[0] == ids[1] || !strings.HasPrefix(ids[0], "guard-stream-request.w1") {
				t.Fatalf("windows were not checked separately: %v", ids)
			}
			lab.logs.Reset()
			lab.say(longAnswer(flaggedWord))
			w = lab.send(route.path, route.body)
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(streamedText(body), flaggedWord) || strings.Contains(streamedText(body), "SYNTHETIC") || !strings.Contains(body, route.end) || strings.Contains(body, "[DONE]") || strings.Contains(body, "message_stop") || strings.Contains(body, "response.completed") {
				t.Fatalf("flagged stream: %d %s", w.Code, body[max(0, len(body)-600):])
			}
			if !strings.Contains(streamedText(body), "Frase número 1 ") {
				t.Fatalf("inspected windows before the finding were not released: %q", body[:min(len(body), 1500)])
			}
			logs := lab.logs.String()
			if !strings.Contains(logs, `"measurement":"reported"`) || !strings.Contains(logs, `"guardrail_blocked_output"`) || strings.Contains(logs, flaggedWord) {
				t.Fatalf("usage not measured or text logged: %s", logs)
			}
		})
	}
}

// A required check that fails ends the stream with guardrail_unavailable;
// on_error allow lets the windows through. Without the flag streams keep
// their 400, and stream: refuse keeps it with the flag.
func TestStreamGuardFailuresAndRefusals(t *testing.T) {
	lab := newStreamLab(t)
	chat := streamRoutes[0]
	lab.say(longAnswer("MODERATION-DOWN"))
	if body := lab.send(chat.path, chat.body).Body.String(); !strings.Contains(body, `"code":"guardrail_unavailable"`) || strings.Contains(streamedText(body), "MODERATION") {
		t.Fatalf("failed check: %s", body[max(0, len(body)-300):])
	}
	c := lab.s.config.Load()
	c.Guardrails[0].Provider.OnError = "allow"
	if body := lab.send(chat.path, chat.body).Body.String(); strings.Contains(body, "guardrail_") || !strings.Contains(streamedText(body), "MODERATION-DOWN") || !strings.Contains(body, "[DONE]") {
		t.Fatalf("on_error allow: %s", body[max(0, len(body)-300):])
	}
	c.Guardrails[0].Provider.OnError = ""
	c.Guardrails[0].Stream = "refuse"
	if w := lab.send(chat.path, chat.body); w.Code != 400 || !strings.Contains(w.Body.String(), "stream: refuse") {
		t.Fatalf("stream refuse: %d %s", w.Code, w.Body.String())
	}
	c.Guardrails[0].Stream = ""
	c.Features["guardrail_streaming"] = false
	for _, route := range streamRoutes {
		if w := lab.send(route.path, route.body); w.Code != 400 || !strings.Contains(w.Body.String(), "guardrail_output_unsupported") {
			t.Fatalf("%s without the flag: %d", route.name, w.Code)
		}
	}
	c.Features["guardrail_streaming"] = true
	if w := lab.send("/v1/responses", `{"model":"public","input":"hi","stream":true,"background":true}`); w.Code < 400 || !strings.Contains(w.Body.String(), "background") {
		t.Fatalf("background stream: %d %s", w.Code, w.Body.String())
	}
}

// A monitor never holds the stream: the answer goes out unchanged
// and one check of the whole text records would_block afterwards.
func TestStreamGuardMonitorEvaluatesAfterTheEnd(t *testing.T) {
	lab := newStreamLab(t)
	c := lab.s.config.Load()
	c.Guardrails[0].Mode = "monitor"
	lab.say(longAnswer(flaggedWord))
	w := lab.send(streamRoutes[0].path, streamRoutes[0].body)
	lab.mu.Lock()
	calls := len(lab.modIDs)
	lab.mu.Unlock()
	if !strings.Contains(streamedText(w.Body.String()), flaggedWord) || !strings.Contains(w.Body.String(), "[DONE]") || calls != 1 || !strings.Contains(lab.logs.String(), `"outcome":"would_block"`) {
		t.Fatalf("monitor changed the stream or did not run: calls %d", calls)
	}
}

// A client that leaves gets nothing more, not even the error event, and the
// guardrail outcome is incomplete.
func TestStreamGuardClientCancellation(t *testing.T) {
	g := guardFor(t, "chat", []config.Guardrail{streamSecretRail}, config.GuardrailStreaming{WindowBytes: 64})
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(ctx)
	g.r = r
	data := chatStream(sentences(30, "SECRET-ALPHA-OMEGA", 25)...)
	w := httptest.NewRecorder()
	g.s.copyInferenceStreamGuarded(w, r, &cancelAfterReader{data: data[:len(data)/2], cancel: cancel}, "chat", nil, g)
	out := w.Body.String()
	if strings.Contains(out, "guardrail_") || strings.Contains(out, "SECRET") || !strings.HasSuffix(out, "\n\n") || g.flushed {
		t.Fatalf("cancelled stream: %q", out[max(0, len(out)-200):])
	}
}
