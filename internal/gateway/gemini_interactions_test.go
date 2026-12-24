package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The answers below are the Interactions API's own, captured on 2026-11-25
// (gemini-3.5-flash-lite): a sliced two-page document at low resolution,
// JSON and streamed, and a stored text interaction.

const (
	interactionUsage    = `{"total_tokens":550,"total_input_tokens":545,"input_tokens_by_modality":[{"modality":"image","tokens":532},{"modality":"text","tokens":13}],"total_cached_tokens":0,"total_output_tokens":5,"total_tool_use_tokens":0,"total_thought_tokens":0,"initial_input_tokens":545}`
	interactionUpstream = "v1_ChdxV1lHYTRxR09JNllpTE1QdFBuY2lRTRIX"
	interactionAnswer   = `{"id":"` + interactionUpstream + `","status":"completed","usage":` + interactionUsage + `,"created":"2026-11-25T04:40:07Z","updated":"2026-11-25T04:40:07Z","service_tier":"standard","steps":[{"signature":"EpYB","type":"thought"},{"content":[{"text":"CHARLIE, DELTA","type":"text"}],"type":"model_output"}],"object":"interaction","model":"gemini-3.5-flash-lite"}`
)

func interactionStream(id string) string {
	named, status := "", ""
	if id != "" {
		named, status = `"id":"`+id+`",`, `"interaction_id":"`+id+`",`
	}
	return "event: interaction.created\ndata: {\"interaction\":{" + named + "\"object\":\"interaction\",\"model\":\"gemini-3.5-flash-lite\"},\"event_type\":\"interaction.created\"}\n\n" +
		"event: interaction.status_update\ndata: {" + status + "\"status\":\"in_progress\",\"event_type\":\"interaction.status_update\"}\n\n" +
		"event: step.start\ndata: {\"index\":0,\"step\":{\"type\":\"thought\"},\"event_type\":\"step.start\"}\n\n" +
		"event: step.delta\ndata: {\"index\":0,\"delta\":{\"signature\":\"EpYB\",\"type\":\"thought_signature\"},\"event_type\":\"step.delta\"}\n\n" +
		"event: step.stop\ndata: {\"index\":0,\"event_type\":\"step.stop\"}\n\n" +
		"event: step.start\ndata: {\"index\":1,\"step\":{\"type\":\"model_output\"},\"event_type\":\"step.start\"}\n\n" +
		"event: step.delta\ndata: {\"index\":1,\"delta\":{\"text\":\"CHARLIE\",\"type\":\"text\"},\"event_type\":\"step.delta\"}\n\n" +
		"event: step.delta\ndata: {\"index\":1,\"delta\":{\"text\":\", DELTA\",\"type\":\"text\"},\"event_type\":\"step.delta\"}\n\n" +
		"event: step.stop\ndata: {\"index\":1,\"event_type\":\"step.stop\"}\n\n" +
		"event: interaction.completed\ndata: {\"interaction\":{" + named + "\"status\":\"completed\",\"usage\":" + interactionUsage + ",\"created\":\"2026-11-25T04:40:08Z\",\"updated\":\"2026-11-25T04:40:08Z\",\"service_tier\":\"standard\",\"object\":\"interaction\",\"model\":\"gemini-3.5-flash-lite\"},\"event_type\":\"interaction.completed\"}\n\n" +
		"event: done\ndata: [DONE]\n\n"
}

type interactionCall struct {
	method, uri, key string
	body             map[string]any
}

type interactionLab struct {
	s     *Server
	c     *config.Config
	mu    sync.Mutex
	calls []interactionCall
}

func newInteractionLab(t *testing.T) *interactionLab {
	t.Helper()
	lab := &interactionLab{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		lab.mu.Lock()
		lab.calls = append(lab.calls, interactionCall{r.Method, r.URL.RequestURI(), r.Header.Get("x-goog-api-key"), body})
		lab.mu.Unlock()
		switch {
		case r.Method == http.MethodDelete:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		case body["stream"] == true:
			w.Header().Set("Content-Type", "text/event-stream")
			id := interactionUpstream
			if body["store"] == false {
				id = ""
			}
			_, _ = io.WriteString(w, interactionStream(id))
		default:
			w.Header().Set("Content-Type", "application/json")
			answer := interactionAnswer
			if body["store"] == false {
				// Nothing is stored, so the provider returns no ID.
				answer = strings.Replace(answer, `"id":"`+interactionUpstream+`",`, "", 1)
			}
			_, _ = io.WriteString(w, answer)
		}
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t)
	lab.c = lab.s.config.Load()
	lab.c.Providers = append(lab.c.Providers, config.Provider{ID: "g", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	lab.c.Models[0].Targets = []config.Target{{Provider: "g", Model: "gemini-3.5-flash-lite"}}
	lab.c.Models[0].Capabilities = []string{"interactions"}
	addTestTextPrices(lab.c, "g", "gemini-3.5-flash-lite")
	lab.c.Features["gemini_interactions"] = true
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (l *interactionLab) do(method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("x-goog-api-key", token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

func (l *interactionLab) last(t *testing.T) interactionCall {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.calls) == 0 {
		t.Fatal("the provider was not called")
	}
	return l.calls[len(l.calls)-1]
}

func (l *interactionLab) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

const interactionSliced = `{"model":"public","input":[{"type":"text","text":"List the markers."},{"type":"document","uri":"` + fileAPIRef + `","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":3,"end_page":4}}}],"generation_config":{"max_output_tokens":40}}`

func TestInteractionsPassthroughAndSignedIDs(t *testing.T) {
	lab := newInteractionLab(t)
	// Flag off: the route does not exist.
	lab.c.Features["gemini_interactions"] = false
	if w := lab.do("POST", "/v1beta/interactions", testToken, interactionSliced); w.Code != 404 || lab.count() != 0 {
		t.Fatalf("flag off: %d %s", w.Code, w.Body.String())
	}
	lab.c.Features["gemini_interactions"] = true
	// The key never travels in the URL.
	if w := lab.do("POST", "/v1beta/interactions?key="+testToken, "", interactionSliced); w.Code != 400 {
		t.Fatalf("key in URL: %d", w.Code)
	}
	for _, path := range []string{"/v1beta/interactions", "/v1/interactions"} {
		w := lab.do("POST", path, testToken, interactionSliced)
		if w.Code != 200 || w.Header().Get("X-Gateway-Provider") != "g" {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		call := lab.last(t)
		if call.uri != "/v1beta/interactions" || call.key != "upstream-secret" || call.body["model"] != "gemini-3.5-flash-lite" {
			t.Fatalf("%s: upstream %s model %v", path, call.uri, call.body["model"])
		}
		// The slice reaches the provider untouched.
		input, ok := call.body["input"].([]any)
		if !ok || len(input) != 2 {
			t.Fatalf("%s: expected two input members, got %v", path, call.body["input"])
		}
		wantJSON(t, path, input[1], `{"type":"document","uri":"`+fileAPIRef+`","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":3,"end_page":4}}}`)
		var answer map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		id, _ := answer["id"].(string)
		if !strings.HasPrefix(id, wrappedInteractionPrefix) || strings.Contains(w.Body.String(), interactionUpstream) {
			t.Fatalf("%s: the provider's ID reached the client: %s", path, w.Body.String())
		}
		if answer["usage"].(map[string]any)["total_input_tokens"] != float64(545) {
			t.Fatalf("%s: usage changed: %v", path, answer["usage"])
		}
	}
	w := lab.do("POST", "/v1beta/interactions", testToken, interactionSliced)
	var answer struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &answer)

	// The signed ID reads, cancels and deletes the interaction, for its key.
	for _, tc := range []struct{ method, suffix, upstream string }{
		{"GET", "", "/v1beta/interactions/" + interactionUpstream},
		{"POST", "/cancel", "/v1beta/interactions/" + interactionUpstream + "/cancel"},
		{"DELETE", "", "/v1beta/interactions/" + interactionUpstream},
	} {
		for _, version := range []string{"/v1beta", "/v1"} {
			w := lab.do(tc.method, version+"/interactions/"+answer.ID+tc.suffix, testToken, "")
			if call := lab.last(t); w.Code != 200 || call.method != tc.method || call.uri != tc.upstream {
				t.Fatalf("%s %s%s: %d, upstream %s %s", tc.method, version, tc.suffix, w.Code, call.method, call.uri)
			}
			if strings.Contains(w.Body.String(), interactionUpstream) {
				t.Fatalf("%s: the provider's ID reached the client", tc.method)
			}
		}
	}
	// A raw or forged ID, or another key's, is unknown: no provider call.
	before := lab.count()
	other := lab.s.wrapInteractionID("g", interactionUpstream, "another-key")
	for _, id := range []string{interactionUpstream, wrappedInteractionPrefix + "e30.AAAA", other, answer.ID + "x"} {
		for _, method := range []string{"GET", "DELETE"} {
			if w := lab.do(method, "/v1beta/interactions/"+id, testToken, ""); w.Code != 404 || !strings.Contains(w.Body.String(), "interaction_not_found") {
				t.Fatalf("%s %s: %d %s", method, id, w.Code, w.Body.String())
			}
		}
	}
	if lab.count() != before {
		t.Fatal("an unknown ID reached the provider")
	}
	if w := lab.do("GET", "/v1beta/interactions/"+answer.ID, "", ""); w.Code != 401 {
		t.Fatalf("no key: %d", w.Code)
	}

	// Continuing: the signed ID becomes the provider's own, at its provider.
	cont := `{"model":"public","input":"And again.","previous_interaction_id":"` + answer.ID + `"}`
	if w := lab.do("POST", "/v1beta/interactions", testToken, cont); w.Code != 200 {
		t.Fatalf("continue: %d %s", w.Code, w.Body.String())
	}
	if got := lab.last(t).body["previous_interaction_id"]; got != interactionUpstream {
		t.Fatalf("continue sent %v", got)
	}
	before = lab.count()
	for _, id := range []string{other, answer.ID + "x"} {
		body := `{"model":"public","input":"x","previous_interaction_id":"` + id + `"}`
		if w := lab.do("POST", "/v1beta/interactions", testToken, body); w.Code != 404 {
			t.Fatalf("continue %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	if lab.count() != before {
		t.Fatal("a foreign continuation reached the provider")
	}
	// One tenant: the account is the caller's own, a raw ID passes.
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"x","previous_interaction_id":"`+interactionUpstream+`"}`); w.Code != 200 {
		t.Fatalf("raw continuation, one tenant: %d %s", w.Code, w.Body.String())
	}
}

func TestInteractionsStream(t *testing.T) {
	lab := newInteractionLab(t)
	lab.c.Features["stream_usage"] = true
	body := strings.Replace(interactionSliced, `{"model"`, `{"stream":true,"model"`, 1)
	w := lab.do("POST", "/v1beta/interactions", testToken, body)
	out := w.Body.String()
	if w.Code != 200 || !strings.Contains(out, `"text":", DELTA"`) || !strings.Contains(out, "event: done") {
		t.Fatalf("stream: %d %s", w.Code, out)
	}
	if strings.Contains(out, interactionUpstream) || strings.Count(out, wrappedInteractionPrefix) != 3 {
		t.Fatalf("stream IDs were not all signed:\n%s", out)
	}
	// The observer reads the same stream to its end and values it.
	v := &valuationAttempt{rate: &store.RateSnapshot{ModelID: "gemini-3.5-flash-lite", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.3", OutputPerMillion: "2.5"}, profile: "interactions", images: true}
	result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(interactionStream("")), "interactions", v)
	if result.Status != "reported" || result.Termination != "interaction.completed" || *result.InputTokens != 545 || *result.OutputTokens != 5 {
		t.Fatalf("observer: %+v", result)
	}
	if v.reason != "" || v.tokens == nil || v.tokens.Input != 545 || v.tokens.Output != 5 || v.tokens.Media.Any() {
		t.Fatalf("stream valuation: %q %+v", v.reason, v.tokens)
	}
	// Cut before its terminal event, a stream proves nothing.
	cut := interactionStream("")
	cut = cut[:strings.Index(cut, "event: interaction.completed")]
	v = &valuationAttempt{profile: "interactions"}
	if result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(cut), "interactions", v); result.Status != "incomplete" || v.tokens != nil {
		t.Fatalf("cut stream: %+v tokens %+v", result, v.tokens)
	}
}

func TestInteractionsRefusals(t *testing.T) {
	lab := newInteractionLab(t)
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"no input", `{"model":"public"}`, 400, "invalid_interaction"},
		{"stream type", `{"model":"public","input":"x","stream":"yes"}`, 400, "invalid_interaction"},
		{"object input", `{"model":"public","input":{"type":"text"}}`, 400, "invalid_interaction"},
		{"agent", `{"model":"public","agent":"deep-research","input":"x"}`, 422, "agents_disabled"},
		{"agent alone", `{"agent":"public","input":"x"}`, 422, "agents_disabled"},
		{"background unstored", `{"model":"public","input":"x","background":true,"store":false}`, 422, "background_unsupported"},
		{"background stream", `{"model":"public","input":"x","background":true,"stream":true}`, 422, "background_unsupported"},
		{"webhook", `{"model":"public","input":"x","webhook_config":{"uri":"https://example.com"}}`, 422, "webhook_unsupported"},
		{"environment", `{"model":"public","input":"x","environment_id":"env_1"}`, 422, "agents_disabled"},
		{"repeated member", `{"model":"public","input":"x","input":"y"}`, 400, "invalid_request"},
		{"camel twin", `{"model":"public","input":"x","store":false,"previousInteractionId":"v1_raw"}`, 400, "member_spelling"},
		{"camel agent", `{"model":"public","input":"x","agentConfig":{}}`, 400, "member_spelling"},
		{"no model", `{"input":"x"}`, 400, "invalid_model"},
	} {
		if w := lab.do("POST", "/v1beta/interactions", testToken, tc.body); w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
	}
	if lab.count() != 0 {
		t.Fatal("a refused interaction reached the provider")
	}
	// An alias that does not serve the route.
	lab.c.Models[0].Capabilities = nil
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"x"}`); w.Code != 422 {
		t.Fatalf("capability: %d %s", w.Code, w.Body.String())
	}
	// Config: only the Gemini API serves it, one capability per alias.
	c := newInteractionLab(t).c
	c.Providers[0].Protocol = "openai"
	if err := c.Validate(); err == nil {
		t.Fatal("an interactions alias on another protocol was accepted")
	}
	if got := interactionProblems[validInteraction(map[string]json.RawMessage{"input": json.RawMessage(`"x"`)}, 2)]; !strings.Contains(got, "store false") {
		t.Fatalf("two targets, stored: %q", got)
	}
	if reason := validInteraction(map[string]json.RawMessage{"input": json.RawMessage(`"x"`), "store": json.RawMessage(`false`)}, 2); reason != "" {
		t.Fatalf("two targets, stateless: %q", reason)
	}
}

// Organizations share the provider project: a Files API uri is refused,
// and so is a raw previous_interaction_id; inline data and signed IDs work.
func TestInteractionsOrganizationIsolation(t *testing.T) {
	state := func(body string) string {
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &decoded); err != nil {
			t.Fatal(err)
		}
		return interactionNamesProviderState(decoded)
	}
	for name, body := range map[string]string{
		"function result":   `{"input":[{"type":"function_result","call_id":"c","result":[{"type":"document","uri":"` + fileV1Ref + `","mime_type":"application/pdf"}]}]}`,
		"step":              `{"input":[{"type":"user_input","content":[{"type":"image","uri":"` + fileAPIRef + `"}]}]}`,
		"single object":     `{"input":[{"type":"user_input","content":{"type":"image","uri":"` + fileAPIRef + `"}}]}`,
		"no scheme":         `{"input":[{"type":"image","uri":"generativelanguage.googleapis.com/v1beta/files/abc"}]}`,
		"resource name":     `{"input":[{"type":"image","uri":"files/abc"}]}`,
		"host case":         `{"input":[{"type":"image","uri":"https://GenerativeLanguage.GoogleApis.com/v1beta/files/abc"}]}`,
		"other member":      `{"input":[{"type":"image","file_uri":"` + fileAPIRef + `"}]}`,
		"deep":              `{"input":[{"content":[{"content":[{"content":[{"content":[{"uri":"` + fileAPIRef + `"}]}]}]}]}]}`,
		"file search":       `{"input":"x","tools":[{"type":"file_search","file_search_store_names":["fileSearchStores/other"]}]}`,
		"store by name":     `{"input":"x","tools":[{"type":"function","name":"f","stores":["fileSearchStores/other"]}]}`,
		"continuation":      `{"input":"x","continuation_token":"abc"}`,
		"uninspected input": `{"input":{"type":"text"}}`,
	} {
		if name != "uninspected input" && state(body) == "" {
			t.Fatalf("%s: provider state was not seen", name)
		}
	}
	for _, body := range []string{`{"input":"read https://generativelanguage.googleapis.com/v1beta/files/abc"}`, `{"input":[{"type":"text","text":"files/abc is mentioned"}]}`, `{"input":[{"type":"document","data":"AAAA","mime_type":"application/pdf"}]}`, `{"input":[{"type":"image","uri":"gs://bucket/a.png","mime_type":"image/png"}]}`, `{"input":"x","tools":[{"type":"function","name":"f"}]}`} {
		if reason := state(body); reason != "" {
			t.Fatalf("%s was taken for provider state: %s", body, reason)
		}
	}
	lab := newInteractionLab(t)
	model := &lab.c.Models[0]
	raw := map[string]json.RawMessage{"previous_interaction_id": json.RawMessage(`"` + interactionUpstream + `"`)}
	if _, found, ok := lab.s.interactionContinuation(raw, "test", model, false); !found || ok {
		t.Fatal("a raw previous_interaction_id passed with organizations sharing the project")
	}
	signed := map[string]json.RawMessage{"previous_interaction_id": json.RawMessage(`"` + lab.s.wrapInteractionID("g", interactionUpstream, "test") + `"`)}
	if provider, found, ok := lab.s.interactionContinuation(signed, "test", model, false); !found || !ok || provider != "g" || string(signed["previous_interaction_id"]) != `"`+interactionUpstream+`"` {
		t.Fatalf("signed continuation: %q %v %v %s", provider, found, ok, signed["previous_interaction_id"])
	}
	elsewhere := map[string]json.RawMessage{"previous_interaction_id": json.RawMessage(`"` + lab.s.wrapInteractionID("gone", interactionUpstream, "test") + `"`)}
	if _, _, ok := lab.s.interactionContinuation(elsewhere, "test", model, true); ok {
		t.Fatal("a continuation at a provider outside the alias was accepted")
	}
}

func TestInteractionsFileDefaultsAndValuation(t *testing.T) {
	lab := newInteractionLab(t)
	lab.c.Models[0].FileDefaults = &config.FileDefaults{Resolution: "low", StartPage: 1, EndPage: 10, DocumentLayers: []string{"page_image"}, SheetIndex: 2}
	lab.c.Features["gemini_file_defaults"] = true
	whole := `{"model":"public","store":false,"input":[{"type":"text","text":"List."},{"type":"document","data":"AAAA","mime_type":"application/pdf"},{"type":"image","data":"AAAA","mime_type":"image/png","resolution":"high"},{"type":"document","data":"AAAA","mime_type":"application/vnd.ms-excel"},{"type":"audio","data":"AAAA","mime_type":"audio/wav"},{"type":"function_result","call_id":"c","name":"f","result":[{"type":"document","data":"AAAA","mime_type":"application/pdf","processing":{"type":"static","page_options":{"start_page":7}}}]}]}`
	w := lab.do("POST", "/v1beta/interactions", testToken, whole)
	if w.Code != 200 || w.Header().Get(fileDefaultsHeader) != "applied" {
		t.Fatalf("defaults: %d %s %q", w.Code, w.Body.String(), w.Header().Get(fileDefaultsHeader))
	}
	input, ok := lab.last(t).body["input"].([]any)
	if !ok || len(input) != 6 {
		t.Fatalf("expected six input members, got %v", input)
	}
	wantJSON(t, "pdf", input[1], `{"type":"document","data":"AAAA","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":1,"end_page":10,"content_layers":["page_image"]}}}`)
	wantJSON(t, "image", input[2], `{"type":"image","data":"AAAA","mime_type":"image/png","resolution":"high"}`)
	wantJSON(t, "sheet", input[3], `{"type":"document","data":"AAAA","mime_type":"application/vnd.ms-excel","resolution":"low","processing":{"type":"static","spreadsheet_options":{"sheet_index":2}}}`)
	wantJSON(t, "audio", input[4], `{"type":"audio","data":"AAAA","mime_type":"audio/wav"}`)
	toolResult, _ := input[5].(map[string]any)
	documents, _ := toolResult["result"].([]any)
	if len(documents) != 1 {
		t.Fatalf("expected one tool result document, got %v", toolResult)
	}
	wantJSON(t, "tool result", documents[0], `{"type":"document","data":"AAAA","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":7}}}`)

	wantJSON(t, "text document", func() any {
		got := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","store":false,"input":[{"type":"document","data":"AAAA","mime_type":"text/plain"}]}`)
		if got.Code != 200 {
			t.Fatalf("text document: %d %s", got.Code, got.Body)
		}
		items, _ := lab.last(t).body["input"].([]any)
		if len(items) != 1 {
			t.Fatalf("expected one text document, got %v", items)
		}
		return items[0]
	}(), `{"type":"document","data":"AAAA","mime_type":"text/plain"}`)
	before := lab.count()
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","store":false,"input":[{"type":"document","uri":"gs://b/o"}]}`); w.Code != 422 || !strings.Contains(w.Body.String(), "file_type_required") || lab.count() != before {
		t.Fatalf("untyped block: %d %s", w.Code, w.Body.String())
	}
	// Valuation, from the usage the provider reported for the real call.
	rate := &store.RateSnapshot{ModelID: "gemini-3.5-flash-lite", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.3", OutputPerMillion: "2.5", ImageInputPerMillion: "0.3"}
	for _, images := range []bool{true, false} {
		reason, media := valuationInteractionProfile([]byte(interactionSliced), images)
		if reason != "" || media.fileImages != images || media.imageIn == images {
			t.Fatalf("images=%v: %q %+v", images, reason, media)
		}
		state := &usageState{valuation: &valuationAttempt{rate: rate, attempts: 1, profile: "interactions", media: media, images: images && media.fileImages}}
		markValuationResponse(state, []byte(interactionAnswer))
		r, why, tokens := state.valuationInputs()
		value := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, r, why)
		if value.State != "known" || tokens.Input != 545 || tokens.Output != 5 || (tokens.Media.InputImage == 532) == images {
			t.Fatalf("images=%v: %+v (%q) %+v", images, value, why, tokens)
		}
	}
	for name, body := range map[string]string{
		"hosted tool":  `{"model":"m","input":"x","tools":[{"type":"google_search"}]}`,
		"untyped file": `{"model":"m","input":[{"type":"document","uri":"gs://b/o"}]}`,
		"video output": `{"model":"m","input":"x","generation_config":{"video_config":{}}}`,
	} {
		if reason, _ := valuationInteractionProfile([]byte(body), true); reason == "" {
			t.Fatalf("%s was valued", name)
		}
	}
	if reason, _ := valuationInteractionProfile([]byte(`{"model":"m","input":"x","tools":[{"type":"function","name":"f"}]}`), true); reason != "" {
		t.Fatalf("function tools: %q", reason)
	}
	for name, usage := range map[string]string{
		"total does not add up": `{"total_tokens":551,"total_input_tokens":545,"total_output_tokens":5}`,
		"modalities exceed":     `{"total_tokens":550,"total_input_tokens":545,"total_output_tokens":5,"input_tokens_by_modality":[{"modality":"text","tokens":13},{"modality":"image","tokens":600}]}`,
		"tool use":              `{"total_tokens":550,"total_input_tokens":545,"total_output_tokens":5,"total_tool_use_tokens":9}`,
		"unknown modality":      `{"total_tokens":550,"total_input_tokens":545,"total_output_tokens":5,"input_tokens_by_modality":[{"modality":"smell","tokens":1}]}`,
		"unknown member":        `{"total_tokens":550,"total_input_tokens":545,"total_output_tokens":5,"surcharge":1}`,
		"cached beside media":   `{"total_tokens":550,"total_input_tokens":545,"total_output_tokens":5,"total_cached_tokens":100,"input_tokens_by_modality":[{"modality":"text","tokens":13},{"modality":"audio","tokens":532}]}`,
	} {
		value, _ := quotaJSONObject([]byte(usage))
		if _, ok := interactionUsageTokens(value, false); ok {
			t.Fatalf("%s was accepted", name)
		}
	}
	thoughts, _ := quotaJSONObject([]byte(`{"total_tokens":20,"total_input_tokens":13,"total_output_tokens":1,"total_thought_tokens":6,"total_cached_tokens":4}`))
	if tokens, ok := interactionUsageTokens(thoughts, false); !ok || tokens.Input != 13 || tokens.Output != 7 || tokens.CacheRead != 4 {
		t.Fatalf("thoughts bill as output: %+v %v", tokens, ok)
	}
}

// The rewrite never lets an answer it cannot read through, and reads every
// spelling of an SSE data line.
func TestInteractionsRewriteFailsClosed(t *testing.T) {
	lab := newInteractionLab(t)
	for _, body := range []string{`[{"id":"` + interactionUpstream + `"}]`, `{"id":"` + interactionUpstream + `"`, `not json`} {
		resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
		lab.s.wrapInteractionBody(resp, "g", "test")
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 502 || strings.Contains(string(out), interactionUpstream) {
			t.Fatalf("%s: %d %s", body, resp.StatusCode, out)
		}
	}
	bare := `{"id":"` + interactionUpstream + `","previous_interaction_id":"` + interactionUpstream + `"}`
	if out := string(lab.s.rewriteInteractionObject([]byte(bare), "g", "test")); strings.Contains(out, `"`+interactionUpstream+`"`) || strings.Count(out, wrappedInteractionPrefix) != 2 {
		t.Fatalf("an object without interaction members kept the provider's ID: %s", out)
	}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data:{\"interaction_id\":\"" + interactionUpstream + "\",\"event_type\":\"interaction.status_update\"}\r\n\r\n"))}
	lab.s.wrapInteractionBody(resp, "g", "test")
	if out, _ := io.ReadAll(resp.Body); strings.Contains(string(out), `"`+interactionUpstream+`"`) || !strings.Contains(string(out), wrappedInteractionPrefix) {
		t.Fatalf("a data line without the space kept the provider's ID: %s", out)
	}
}

// An answer the ID rewrite withholds is a 502 for the client, not a 200
// with an error body; a function-call turn ends requires_action and is
// measured; shape limits see the request.
func TestInteractionsRegressions(t *testing.T) {
	lab := &interactionLab{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"id":"`+interactionUpstream+`"}]`)
	}))
	defer upstream.Close()
	lab.s = fixture(t)
	lab.c = lab.s.config.Load()
	lab.c.Providers = append(lab.c.Providers, config.Provider{ID: "g", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	lab.c.Models[0].Targets = []config.Target{{Provider: "g", Model: "gemini-3.5-flash-lite"}}
	lab.c.Models[0].Capabilities = []string{"interactions"}
	addTestTextPrices(lab.c, "g", "gemini-3.5-flash-lite")
	lab.c.Features["gemini_interactions"] = true
	w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"x"}`)
	if w.Code != 502 || strings.Contains(w.Body.String(), interactionUpstream) || !strings.Contains(w.Body.String(), "invalid_provider_response") {
		t.Fatalf("unreadable answer: %d %s", w.Code, w.Body.String())
	}

	// Real answer of 2026-11-25 for a turn that ended in a function call.
	call := `{"status":"requires_action","usage":{"total_tokens":70,"total_input_tokens":53,"input_tokens_by_modality":[{"modality":"text","tokens":53}],"total_cached_tokens":0,"total_output_tokens":17,"total_tool_use_tokens":0,"total_thought_tokens":0,"initial_input_tokens":53},"service_tier":"standard","steps":[{"signature":"x","type":"thought"},{"id":"call_1","type":"function_call","name":"get_weather","arguments":{"city":"Recife"}}],"object":"interaction","model":"gemini-3.5-flash-lite"}`
	body, _ := quotaJSONObject([]byte(call))
	if tokens, ok := quotaJSONResponse("interactions", "gemini-3.5-flash-lite", body, nil, false); !ok || tokens.Input != 53 || tokens.Output != 17 {
		t.Fatalf("function-call turn: %+v %v", tokens, ok)
	}
	stream := "event: interaction.created\ndata: {\"interaction\":{\"object\":\"interaction\",\"model\":\"gemini-3.5-flash-lite\"},\"event_type\":\"interaction.created\"}\n\n" +
		"event: step.start\ndata: {\"index\":1,\"step\":{\"id\":\"call_1\",\"type\":\"function_call\",\"name\":\"get_weather\",\"arguments\":{}},\"event_type\":\"step.start\"}\n\n" +
		"event: step.delta\ndata: {\"index\":1,\"delta\":{\"arguments\":\"{}\",\"type\":\"arguments_delta\"},\"event_type\":\"step.delta\"}\n\n" +
		"event: step.stop\ndata: {\"index\":1,\"event_type\":\"step.stop\"}\n\n" +
		"event: interaction.completed\ndata: {\"interaction\":" + strings.Replace(call, `"steps":[{"signature":"x","type":"thought"},{"id":"call_1","type":"function_call","name":"get_weather","arguments":{"city":"Recife"}}],`, "", 1) + ",\"event_type\":\"interaction.completed\"}\n\n" +
		"event: done\ndata: [DONE]\n\n"
	q := &quotaRequest{profile: "interactions", reservation: &store.QuotaReservation{UpstreamModel: "gemini-3.5-flash-lite"}}
	result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(stream), "interactions", nil, q)
	if result.Status != "reported" || !q.responseValid || q.tokens().Output != 17 {
		t.Fatalf("function-call stream: %+v valid=%v", result, q.responseValid)
	}
	// A second terminal event proves neither.
	twice := strings.Replace(stream, "event: done", stream[strings.Index(stream, "event: interaction.completed"):strings.Index(stream, "event: done")]+"event: done", 1)
	q = &quotaRequest{profile: "interactions", reservation: &store.QuotaReservation{UpstreamModel: "gemini-3.5-flash-lite"}}
	copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(twice), "interactions", nil, q)
	if q.responseValid {
		t.Fatal("a stream with two terminal events settled")
	}
	shaped, _ := quotaJSONObject([]byte(`{"input":[{"type":"text","text":"a"},{"type":"user_input","content":[{"type":"text","text":"b"},{"type":"text","text":"c"}]}],"tools":[{"type":"function","name":"f"}]}`))
	if items, tools, parts := quotaShape("interactions", shaped); items != 2 || tools != 1 || parts != 2 {
		t.Fatalf("shape %d %d %d", items, tools, parts)
	}
	// Remote runs are never valued as plain text.
	for _, body := range []string{`{"model":"m","input":"x","environment":{"id":"e"}}`, `{"model":"m","input":"x","agent_config":{}}`} {
		if reason, _ := valuationInteractionProfile([]byte(body), true); reason == "" {
			t.Fatalf("%s was valued", body)
		}
	}
	// Shapes the isolation scan does not know are refused, and a function
	// that only mentions a store is not.
	state := func(body string) string {
		var decoded map[string]json.RawMessage
		_ = json.Unmarshal([]byte(body), &decoded)
		return interactionNamesProviderState(decoded)
	}
	for _, body := range []string{`{"input":"x","tools":{"type":"file_search","file_search_store_names":["fileSearchStores/x"]}}`, `{"input":"x","environment":{"id":"env_1"}}`, `{"input":"x","environment":"env_1"}`, `{"input":"x","agent_config":{"stores":["fileSearchStores/x"]}}`} {
		if state(body) == "" {
			t.Fatalf("%s passed with organizations sharing the project", body)
		}
	}
	if reason := state(`{"input":"x","tools":[{"type":"function","name":"f","description":"Looks in fileSearchStores/ for the user"}]}`); reason != "" {
		t.Fatalf("a function description was taken for provider state: %s", reason)
	}
	if !geminiReadsProviderState(map[string]json.RawMessage{"contents": json.RawMessage(`[{"parts":[{"text":"x"}]}]`), "tools": json.RawMessage(`{"fileSearch":{}}`)}) {
		t.Fatal("tools given as an object passed uninspected")
	}
	if geminiReadsProviderState(map[string]json.RawMessage{"contents": json.RawMessage(`[{"parts":[{"text":"x"}]}]`), "tools": json.RawMessage(`[{"functionDeclarations":[{"name":"f","description":"Reads fileSearchStores/ names"}]}]`)}) {
		t.Fatal("a function description was taken for a file search store")
	}
}

// An agent interaction names an agent instead of a model: the alias is
// looked up by that name and the provider receives its own agent ID. It
// needs its own flag, and a remote environment stays refused when
// organizations share the project.
func TestInteractionsAgentsBehindTheirFlag(t *testing.T) {
	lab := newInteractionLab(t)
	lab.c.Features["gemini_interactions_agents"] = true
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	lab.c.Models[0].Targets[0].Model = "deep-research-pro"
	addTestTextPrices(lab.c, "g", "deep-research-pro")
	w := lab.do("POST", "/v1beta/interactions", testToken, `{"agent":"public","input":"Research file slicing.","background":true}`)
	if w.Code != 200 {
		t.Fatalf("agent: %d %s", w.Code, w.Body.String())
	}
	call := lab.last(t)
	if call.body["agent"] != "deep-research-pro" || call.body["model"] != nil || call.body["background"] != true {
		t.Fatalf("agent call sent %v", call.body)
	}
	before := lab.count()
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","agent":"public","input":"x"}`); w.Code != 400 || lab.count() != before {
		t.Fatalf("model and agent: %d %s", w.Code, w.Body.String())
	}
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"input":"x","environment_id":"env_1"}`), &body)
	if interactionNamesProviderState(body) == "" {
		t.Fatal("a remote environment passed with organizations sharing the project")
	}
	if reason, _ := valuationInteractionProfile([]byte(`{"agent":"deep-research-pro","input":"x"}`), true); reason == "" {
		t.Fatal("an agent interaction was valued")
	}
}

// Under a budget: the request profile, the JSON and stream measurements,
// and what stays outside.
func TestInteractionsReservationProfile(t *testing.T) {
	c := &config.Config{Features: map[string]bool{"quota_streaming": true, "stream_usage": true}}
	decode := func(raw string) map[string]any {
		body, err := quotaJSONObject([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	gen := `"generation_config":{"max_output_tokens":40,"thinking_level":"minimal"}`
	for _, tc := range []struct{ name, body, reason string }{
		{"text", `{"model":"m","input":"hello",` + gen + `}`, ""},
		{"blocks and turns", `{"model":"m","store":false,"stream":true,"system_instruction":"Be brief.","input":[{"type":"text","text":"a"},{"type":"user_input","content":[{"type":"text","text":"b"}]},{"type":"function_call","id":"c1","name":"f","arguments":{}},{"type":"function_result","call_id":"c1","name":"f","result":"ok"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],` + gen + `}`, ""},
		{"no limit", `{"model":"m","input":"hello","generation_config":{"temperature":1}}`, "output_limit_required"},
		{"continuation", `{"model":"m","input":"x","previous_interaction_id":"int_gw1.x",` + gen + `}`, "stored_history_not_bounded"},
		{"agent", `{"agent":"a","input":"x",` + gen + `}`, "agent_not_bounded"},
		{"hosted tool", `{"model":"m","input":"x","tools":[{"type":"google_search"}],` + gen + `}`, "function_tools_only"},
		{"image", `{"model":"m","input":[{"type":"image","data":"AAAA","mime_type":"image/png"}],` + gen + `}`, "media_input_not_bounded"},
		{"reference", `{"model":"m","input":[{"type":"document","uri":"gs://b/a.pdf","mime_type":"application/pdf"}],` + gen + `}`, "media_input_not_bounded"},
		{"tier", `{"model":"m","input":"x","service_tier":"turbo",` + gen + `}`, "unsupported_service_tier"},
		{"background untracked", `{"model":"m","input":"x","background":true,` + gen + `}`, "background_tracking_disabled"},
		{"unknown member", `{"model":"m","input":"x","max_total_tokens":9,` + gen + `}`, "unsupported_parameter"},
	} {
		output, _, reason := quotaInteractionRequest(c, decode(tc.body))
		if reason != tc.reason || tc.reason == "" && output != 40 {
			t.Fatalf("%s: output %d reason %q", tc.name, output, reason)
		}
	}
	if _, _, reason := quotaInteractionRequest(&config.Config{Features: map[string]bool{}}, decode(`{"model":"m","input":"x","stream":true,`+gen+`}`)); reason != "stream_profile_not_supported" {
		t.Fatalf("stream without the stream flags: %q", reason)
	}
	// An inline PDF with a closed, image-only range adds its pages.
	paged := decode(`{"model":"m","input":[{"type":"text","text":"List."},{"type":"document","data":"` + filePDF + `","mime_type":"application/pdf","resolution":"low","processing":{"type":"static","page_options":{"start_page":3,"end_page":4,"content_layers":["page_image"]}}}],` + gen + `}`)
	if floors := quotaTakeInteractionFiles(paged, nil, 560); len(floors) != 2 || floors[0] != 280 {
		t.Fatalf("page floors %v", floors)
	}
	if _, _, reason := quotaInteractionRequest(c, paged); reason != "" {
		t.Fatalf("after the pages were set aside: %q", reason)
	}
	open := decode(`{"model":"m","input":[{"type":"document","data":"` + filePDF + `","mime_type":"application/pdf","processing":{"type":"static","page_options":{"start_page":3,"end_page":4}}}],` + gen + `}`)
	if floors := quotaTakeInteractionFiles(open, nil, 560); floors != nil {
		t.Fatalf("a range without the layer was bounded: %v", floors)
	}
	// The JSON answer settles on its usage; pages reserved as images count
	// as input, and without them the image tokens keep the reservation.
	answer := decode(interactionAnswer)
	if tokens, ok := quotaJSONResponse("interactions", "gemini-3.5-flash-lite", answer, nil, true); !ok || tokens.Input != 545 || tokens.Output != 5 {
		t.Fatalf("measurement %+v %v", tokens, ok)
	}
	if _, ok := quotaJSONResponse("interactions", "gemini-3.5-flash-lite", answer, nil, false); ok {
		t.Fatal("image tokens settled without an approved image ceiling")
	}
	if _, ok := quotaJSONResponse("interactions", "another-model", answer, nil, true); ok {
		t.Fatal("another model's answer settled")
	}
	for name, body := range map[string]string{
		"in progress": `{"id":"x","status":"in_progress","object":"interaction","model":"gemini-3.5-flash-lite"}`,
		"hosted step": strings.Replace(interactionAnswer, `{"signature":"EpYB","type":"thought"}`, `{"type":"google_search_call"}`, 1),
		"failed":      strings.Replace(interactionAnswer, `"status":"completed"`, `"status":"failed"`, 1),
	} {
		if _, ok := quotaJSONResponse("interactions", "gemini-3.5-flash-lite", decode(body), nil, true); ok {
			t.Fatalf("%s settled", name)
		}
	}
	// At the output limit the answer is incomplete and still measured
	// (real answer of 2026-11-25).
	limit := `{"status":"incomplete","usage":{"total_tokens":38,"total_input_tokens":18,"input_tokens_by_modality":[{"modality":"text","tokens":18}],"total_cached_tokens":0,"total_output_tokens":1,"total_tool_use_tokens":0,"total_thought_tokens":19,"initial_input_tokens":18},"service_tier":"standard","steps":[{"signature":"x","type":"thought"},{"content":[{"text":"To","type":"text"}],"type":"model_output"}],"object":"interaction","model":"gemini-3.5-flash-lite"}`
	if tokens, ok := quotaJSONResponse("interactions", "gemini-3.5-flash-lite", decode(limit), nil, false); !ok || tokens.Input != 18 || tokens.Output != 20 {
		t.Fatalf("incomplete answer %+v %v", tokens, ok)
	}
	// The stream: measured from interaction.completed, then done.
	run := func(stream string, images bool) *quotaRequest {
		q := &quotaRequest{profile: "interactions", images: images, reservation: &store.QuotaReservation{UpstreamModel: "gemini-3.5-flash-lite"}}
		copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(stream), "interactions", nil, q)
		return q
	}
	if q := run(interactionStream(""), true); !q.responseValid || q.tokens() == nil || q.tokens().Input != 545 {
		t.Fatalf("stream measurement valid=%v tokens=%+v", q.responseValid, q.tokens())
	}
	cut := interactionStream("")
	if q := run(cut[:strings.Index(cut, "event: interaction.completed")], true); q.responseValid {
		t.Fatal("a cut stream settled")
	}
	if q := run(strings.Replace(interactionStream(""), `"step":{"type":"thought"}`, `"step":{"type":"google_search_call"}`, 1), true); q.responseValid {
		t.Fatal("a stream with a hosted step settled")
	}
}

// A background interaction's reservation settles from the stored
// interaction once it ended.
func TestBackgroundInteractionOutcome(t *testing.T) {
	b := store.BackgroundResponse{UpstreamModel: "gemini-3.5-flash-lite", LastStatus: "in_progress"}
	done := `{"id":"v1_x","status":"completed","usage":{"total_tokens":7,"total_input_tokens":5,"input_tokens_by_modality":[{"modality":"text","tokens":5}],"total_cached_tokens":0,"total_output_tokens":2,"total_tool_use_tokens":0,"total_thought_tokens":0,"initial_input_tokens":5},"service_tier":"standard","steps":[{"type":"user_input","content":[{"text":"Reply with OK.","type":"text"}]},{"signature":"x","type":"thought"},{"content":[{"text":"OK.","type":"text"}],"type":"model_output"}],"object":"interaction","model":"gemini-3.5-flash-lite"}`
	for _, tc := range []struct {
		name, raw, kind string
		terminal        bool
	}{
		{"running", `{"id":"v1_x","status":"in_progress","object":"interaction","model":"gemini-3.5-flash-lite"}`, "", false},
		{"completed", done, "settle", true},
		{"cancelled without usage", `{"id":"v1_x","status":"cancelled","object":"interaction","model":"gemini-3.5-flash-lite"}`, "unknown", true},
		{"failed with usage", strings.Replace(done, `"status":"completed"`, `"status":"failed"`, 1), "settle", true},
		{"another model", strings.Replace(done, `"model":"gemini-3.5-flash-lite"`, `"model":"other"`, 1), "unknown", true},
		{"hosted step", strings.Replace(done, `{"signature":"x","type":"thought"}`, `{"type":"code_execution_call"}`, 1), "unknown", true},
	} {
		o, terminal := backgroundOutcome(b, []byte(tc.raw))
		if terminal != tc.terminal || o.Kind != tc.kind {
			t.Fatalf("%s: %+v terminal=%v", tc.name, o, terminal)
		}
		if tc.name == "completed" && (o.Tokens.Input != 5 || o.Tokens.Output != 2) {
			t.Fatalf("settled tokens %+v", o.Tokens)
		}
	}
	gemini := &config.Provider{Protocol: "gemini"}
	if backgroundPath(gemini, "v1_x") != "/interactions/v1_x" || backgroundPath(&config.Provider{Protocol: "openai"}, "resp_1") != "/responses/resp_1" {
		t.Fatal("background poll path")
	}
	c := &config.Config{Features: map[string]bool{"quota_background_responses": true}}
	if backgroundKindEnabled(c, gemini) {
		t.Fatal("background interactions tracked without gemini_interactions")
	}
}

// Guardrails read the Interactions route like the others: the request's
// texts and tool results, and the answer, streamed or not.
func TestInteractionsGuardrails(t *testing.T) {
	lab := newInteractionLab(t)
	lab.c.Features["guardrails"] = true
	lab.c.Guardrails = []config.Guardrail{
		{ID: "pii-in", Name: "PII in", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"input"}},
		{ID: "no-ticket", Name: "No ticket", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "ticket", Regex: `TCK-\d{6}`}}, Stages: []string{"input"}},
	}
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","store":false,"system_instruction":"Write to ops@example.com.","input":[{"type":"text","text":"Mail ana@example.com."},{"type":"user_input","content":[{"type":"text","text":"Or bo@example.com."}]},{"type":"function_result","call_id":"c","name":"f","result":{"owner":"cy@example.com","rows":["di@example.com"]}},{"type":"function_result","call_id":"d","name":"f","result":[{"type":"text","text":"ed@example.com"}]},{"type":"image","data":"AAAA","mime_type":"image/png"}]}`
	w := lab.do("POST", "/v1beta/interactions", testToken, body)
	if w.Code != 200 {
		t.Fatalf("masked request: %d %s", w.Code, w.Body.String())
	}
	sent, _ := json.Marshal(lab.last(t).body)
	if strings.Contains(string(sent), "@example.com") || !strings.Contains(string(sent), `"data":"AAAA"`) {
		t.Fatalf("the provider received unmasked text: %s", sent)
	}
	before := lab.count()
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","store":false,"input":[{"type":"function_result","call_id":"c","name":"f","result":"see TCK-123456"}]}`); w.Code == 200 || lab.count() != before {
		t.Fatalf("a blocked tool result reached the provider: %d %s", w.Code, w.Body.String())
	}

	// Every shape of a tool result is read, and a shape the walk cannot
	// read is refused, never sent on unchecked.
	for name, input := range map[string]string{
		"list of objects": `[{"type":"function_result","call_id":"c","name":"f","result":[{"snippet":"TCK-123456"}]}]`,
		"list of strings": `[{"type":"function_result","call_id":"c","name":"f","result":["TCK-123456"]}]`,
		"object":          `[{"type":"function_result","call_id":"c","name":"f","result":{"rows":[{"note":"TCK-123456"}]}}]`,
		"untyped text":    `[{"text":"TCK-123456"}]`,
		"turn string":     `[{"type":"user_input","content":"TCK-123456"}]`,
		"mixed list":      `[{"type":"text","text":"TCK-123456"},"x"]`,
		"too deep":        `[{"content":[{"content":[{"content":[{"content":[{"type":"text","text":"TCK-123456"}]}]}]}]}]`,
	} {
		if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","store":false,"input":`+input+`}`); w.Code == 200 || lab.count() != before {
			t.Fatalf("%s reached the provider: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","store":false,"system_instruction":{"parts":[{"text":"TCK-123456"}]},"input":"x"}`); w.Code == 200 || lab.count() != before {
		t.Fatalf("a structured system instruction reached the provider unchecked: %d", w.Code)
	}

	// Output: the answer names CHARLIE; a mask rewrites it, JSON and stream.
	lab.c.Guardrails = []config.Guardrail{{ID: "no-charlie", Name: "No Charlie", Mode: "mask", Patterns: []config.GuardrailPattern{{Name: "charlie", Regex: `CHARLIE`}}, Stages: []string{"output"}}}
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	w = lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"List."}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "CHARLIE") || !strings.Contains(w.Body.String(), ", DELTA") {
		t.Fatalf("masked answer: %d %s", w.Code, w.Body.String())
	}
	if lab.last(t).body["store"] != false {
		t.Fatalf("an answer under an output guardrail was stored: %v", lab.last(t).body["store"])
	}
	w = lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"List.","stream":true}`)
	out := w.Body.String()
	if w.Code != 200 || strings.Contains(out, "CHARLIE") || !strings.Contains(out, ", DELTA") || !strings.Contains(out, "event: interaction.completed") || !strings.HasSuffix(out, "event: done\ndata: [DONE]\n\n") || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("masked stream: %d %q\n%s", w.Code, w.Header().Get("Content-Type"), out)
	}
	if lab.last(t).body["stream"] != false {
		t.Fatal("a guarded stream was not asked for whole")
	}
	if !strings.Contains(out, `"type":"thought_signature"`) {
		t.Fatalf("the thought's signature was not delivered as the provider streams it:\n%s", out)
	}
	// The delivered events are a stream the usage observer reads to its end.
	if result := copyStreamWithUsage(t.Context(), httptest.NewRecorder(), strings.NewReader(out), "interactions", nil); result.Status != "reported" || *result.InputTokens != 545 {
		t.Fatalf("delivered stream: %+v", result)
	}
	// What would leave the original readable elsewhere is refused.
	before = lab.count()
	for name, body := range map[string]string{
		"stored":       `{"model":"public","input":"x","store":true}`,
		"continuation": `{"model":"public","input":"x","previous_interaction_id":"` + lab.s.wrapInteractionID("g", interactionUpstream, "test") + `"}`,
		"background":   `{"model":"public","input":"x","background":true}`,
	} {
		if w := lab.do("POST", "/v1beta/interactions", testToken, body); w.Code != 400 || !strings.Contains(w.Body.String(), "guardrail_output_unsupported") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if lab.count() != before {
		t.Fatal("a refused guarded interaction reached the provider")
	}
	// A block answers the refusal in the route's own shape.
	lab.c.Guardrails[0].Mode, lab.c.Guardrails[0].Refusal = "block", "Withheld by policy."
	w = lab.do("POST", "/v1beta/interactions", testToken, `{"model":"public","input":"List."}`)
	if strings.Contains(w.Body.String(), "CHARLIE") || !strings.Contains(w.Body.String(), "Withheld by policy.") || !strings.Contains(w.Body.String(), `"object":"interaction"`) {
		t.Fatalf("blocked answer: %d %s", w.Code, w.Body.String())
	}
}
