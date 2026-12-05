package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// MockOptions shapes the simulated provider. TTFT is the wait before the
// first token and Interval the gap between tokens, so a run can isolate the
// gateway (zero) or mimic a real model (e.g. 300ms and 20ms).
type MockOptions struct {
	TTFT     time.Duration
	Interval time.Duration
	Tokens   int
}

// mockPromptTokens is the input count every dialect reports.
const mockPromptTokens = 8

// MockHandler is a simulated provider with fixed timing that speaks the
// dialects the gateway translates to: OpenAI Chat Completions and
// Responses, Anthropic Messages and Gemini generateContent, JSON and SSE.
// The same upstream behind every target is what makes the comparison fair:
// any difference left is the gateway's own work.
//
// A model named "name@300ms,20ms" overrides TTFT and interval for that
// call, so one running mock serves an instant and a realistic profile and
// each gateway selects it through an ordinary model alias. Gemini model
// names cannot carry "@" or ",", so "name--300ms--20ms" is the same
// profile spelled for a URL path segment.
//
// Every answer is the same for the same model: "ok " per token, usage of
// 8 input and Tokens output tokens in the dialect's own fields, and the
// dialect's terminal event.
func MockHandler(o MockOptions) http.Handler {
	m := mock{opts: o, tokens: max(1, o.Tokens)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"mock","object":"model","owned_by":"gwbench"}]}`))
	})
	mux.HandleFunc("POST /v1/chat/completions", m.chat)
	mux.HandleFunc("POST /v1/responses", m.responses)
	mux.HandleFunc("POST /v1/messages", m.messages)
	mux.HandleFunc("POST /v1beta/models/", m.gemini)
	return mux
}

type mock struct {
	opts   MockOptions
	tokens int
}

// timing reads the profile from the model name, or the defaults.
func (m mock) timing(model string) (time.Duration, time.Duration) {
	var first, gap string
	if _, spec, ok := strings.Cut(model, "@"); ok {
		first, gap, ok = strings.Cut(spec, ",")
		if !ok {
			return m.opts.TTFT, m.opts.Interval
		}
	} else if parts := strings.Split(model, "--"); len(parts) == 3 {
		first, gap = parts[1], parts[2]
	} else {
		return m.opts.TTFT, m.opts.Interval
	}
	ttft, err1 := time.ParseDuration(first)
	interval, err2 := time.ParseDuration(gap)
	// A model name is caller input: a profile outside 0..1 minute is not one.
	if err1 != nil || err2 != nil || ttft < 0 || interval < 0 || ttft > maxMockWait || interval > maxMockWait {
		return m.opts.TTFT, m.opts.Interval
	}
	return ttft, interval
}

// maxMockWait bounds the TTFT and interval a model name can ask for, and
// maxMockBody the request body the mock reads.
const (
	maxMockWait = time.Minute
	maxMockBody = 1 << 20
)

// decode reads the fields every dialect's request shares.
func decode(w http.ResponseWriter, r *http.Request) (string, bool, bool) {
	var in struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMockBody)).Decode(&in); err != nil {
		http.Error(w, `{"error":{"message":"invalid json"}}`, http.StatusBadRequest)
		return "", false, false
	}
	return in.Model, in.Stream, true
}

// sse writes one event and flushes it. An empty name writes a data-only
// event (Chat Completions, Gemini); end is the event terminator, "\r\n\r\n"
// for Gemini as Google sends it.
type sse struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func newSSE(w http.ResponseWriter) sse {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	return sse{w: w, flusher: flusher}
}

func (s sse) send(event string, v any, end string) {
	b, _ := json.Marshal(v)
	if event != "" {
		fmt.Fprintf(s.w, "event: %s\n", event)
	}
	fmt.Fprintf(s.w, "data: %s%s", b, end)
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// pause waits d, or returns false when the client went away first, so a
// departed caller does not leave the handler sleeping.
func pause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// each waits the TTFT, then calls token for every output token with the
// interval between them; false when the client left.
func (m mock) each(ctx context.Context, ttft, interval time.Duration, token func(i int)) bool {
	if !pause(ctx, ttft) {
		return false
	}
	for i := 0; i < m.tokens; i++ {
		if i > 0 && !pause(ctx, interval) {
			return false
		}
		token(i)
	}
	return true
}

func (m mock) wait(ctx context.Context, ttft, interval time.Duration) bool {
	return pause(ctx, ttft+time.Duration(m.tokens-1)*interval)
}

func (m mock) chat(w http.ResponseWriter, r *http.Request) {
	model, stream, ok := decode(w, r)
	if !ok {
		return
	}
	ttft, interval := m.timing(model)
	tokens := m.tokens
	usage := map[string]int{"prompt_tokens": mockPromptTokens, "completion_tokens": tokens, "total_tokens": mockPromptTokens + tokens}
	created := time.Now().Unix()
	if !stream {
		if !m.wait(r.Context(), ttft, interval) {
			return
		}
		writeJSON(w, map[string]any{
			"id": "chatcmpl-mock", "object": "chat.completion", "created": created, "model": model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": strings.Repeat("ok ", tokens)}}},
			"usage":   usage,
		})
		return
	}
	out := newSSE(w)
	chunk := func(choices []any) map[string]any {
		return map[string]any{"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": created, "model": model, "choices": choices}
	}
	if !m.each(r.Context(), ttft, interval, func(int) {
		out.send("", chunk([]any{map[string]any{"index": 0, "delta": map[string]string{"content": "ok "}, "finish_reason": nil}}), "\n\n")
	}) {
		return
	}
	out.send("", chunk([]any{map[string]any{"index": 0, "delta": map[string]string{}, "finish_reason": "stop"}}), "\n\n")
	final := chunk([]any{})
	final["usage"] = usage
	out.send("", final, "\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// responses answers the OpenAI Responses API: a completed response object,
// or the event sequence from response.created to response.completed, whose
// response carries the usage.
func (m mock) responses(w http.ResponseWriter, r *http.Request) {
	model, stream, ok := decode(w, r)
	if !ok {
		return
	}
	ttft, interval := m.timing(model)
	created := time.Now().Unix()
	text := strings.Repeat("ok ", m.tokens)
	part := func(text string) map[string]any {
		return map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
	}
	item := func(status string, content []any) map[string]any {
		return map[string]any{"id": "msg_mock", "type": "message", "status": status, "role": "assistant", "content": content}
	}
	response := func(status string, output []any, usage any) map[string]any {
		return map[string]any{"id": "resp_mock", "object": "response", "created_at": created, "status": status, "error": nil, "incomplete_details": nil,
			"model": model, "output": output, "store": false, "usage": usage}
	}
	usage := map[string]any{"input_tokens": mockPromptTokens, "input_tokens_details": map[string]int{"cached_tokens": 0},
		"output_tokens": m.tokens, "output_tokens_details": map[string]int{"reasoning_tokens": 0}, "total_tokens": mockPromptTokens + m.tokens}
	done := item("completed", []any{part(text)})
	if !stream {
		if !m.wait(r.Context(), ttft, interval) {
			return
		}
		writeJSON(w, response("completed", []any{done}, usage))
		return
	}
	out := newSSE(w)
	seq := 0
	send := func(event string, fields map[string]any) {
		fields["type"], fields["sequence_number"] = event, seq
		seq++
		out.send(event, fields, "\n\n")
	}
	at := func(fields map[string]any) map[string]any {
		fields["item_id"], fields["output_index"], fields["content_index"] = "msg_mock", 0, 0
		return fields
	}
	send("response.created", map[string]any{"response": response("in_progress", []any{}, nil)})
	send("response.in_progress", map[string]any{"response": response("in_progress", []any{}, nil)})
	if !m.each(r.Context(), ttft, interval, func(i int) {
		if i == 0 {
			send("response.output_item.added", map[string]any{"output_index": 0, "item": item("in_progress", []any{})})
			send("response.content_part.added", at(map[string]any{"part": part("")}))
		}
		send("response.output_text.delta", at(map[string]any{"delta": "ok ", "logprobs": []any{}}))
	}) {
		return
	}
	send("response.output_text.done", at(map[string]any{"text": text, "logprobs": []any{}}))
	send("response.content_part.done", at(map[string]any{"part": part(text)}))
	send("response.output_item.done", map[string]any{"output_index": 0, "item": done})
	send("response.completed", map[string]any{"response": response("completed", []any{done}, usage)})
}

// messages answers the Anthropic Messages API: a message, or the stream
// from message_start (input usage) to message_delta (cumulative output
// usage and stop reason) and message_stop.
func (m mock) messages(w http.ResponseWriter, r *http.Request) {
	model, stream, ok := decode(w, r)
	if !ok {
		return
	}
	ttft, interval := m.timing(model)
	usage := func(output int) map[string]any {
		return map[string]any{"input_tokens": mockPromptTokens, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
			"cache_creation": map[string]int{"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 0}, "output_tokens": output, "service_tier": "standard"}
	}
	message := func(content []any, stop any, output int) map[string]any {
		return map[string]any{"id": "msg_mock", "type": "message", "role": "assistant", "model": model, "content": content,
			"stop_reason": stop, "stop_sequence": nil, "usage": usage(output)}
	}
	if !stream {
		if !m.wait(r.Context(), ttft, interval) {
			return
		}
		writeJSON(w, message([]any{map[string]string{"type": "text", "text": strings.Repeat("ok ", m.tokens)}}, "end_turn", m.tokens))
		return
	}
	out := newSSE(w)
	send := func(event string, fields map[string]any) {
		fields["type"] = event
		out.send(event, fields, "\n\n")
	}
	// The API reports one output token in message_start.
	send("message_start", map[string]any{"message": message([]any{}, nil, 1)})
	if !m.each(r.Context(), ttft, interval, func(i int) {
		if i == 0 {
			send("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
			send("ping", map[string]any{})
		}
		send("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": "ok "}})
	}) {
		return
	}
	send("content_block_stop", map[string]any{"index": 0})
	send("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": m.tokens}})
	send("message_stop", map[string]any{})
}

// gemini answers models/{model}:generateContent with one
// GenerateContentResponse, and :streamGenerateContent?alt=sse with one per
// token, each with the running usageMetadata; the last one carries the
// finish reason and the final counts.
func (m mock) gemini(w http.ResponseWriter, r *http.Request) {
	model, action, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1beta/models/"), ":")
	stream := action == "streamGenerateContent"
	if !found || model == "" || strings.Contains(model, "/") || (action != "generateContent" && !stream) {
		http.Error(w, `{"error":{"code":404,"message":"unknown method","status":"NOT_FOUND"}}`, http.StatusNotFound)
		return
	}
	if stream && r.URL.Query().Get("alt") != "sse" {
		// The JSON-array stream is not simulated: the gateway asks for SSE.
		http.Error(w, `{"error":{"code":400,"message":"alt=sse required","status":"INVALID_ARGUMENT"}}`, http.StatusBadRequest)
		return
	}
	var in map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMockBody)).Decode(&in); err != nil || in["contents"] == nil {
		http.Error(w, `{"error":{"code":400,"message":"invalid json","status":"INVALID_ARGUMENT"}}`, http.StatusBadRequest)
		return
	}
	ttft, interval := m.timing(model)
	usage := func(output int) map[string]any {
		u := map[string]any{"promptTokenCount": mockPromptTokens, "totalTokenCount": mockPromptTokens + output,
			"promptTokensDetails": []any{map[string]any{"modality": "TEXT", "tokenCount": mockPromptTokens}}}
		if output > 0 {
			u["candidatesTokenCount"] = output
		}
		return u
	}
	answer := func(text string, finish string, output int) map[string]any {
		candidate := map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]string{"text": text}}}, "index": 0}
		if finish != "" {
			candidate["finishReason"] = finish
		}
		return map[string]any{"candidates": []any{candidate}, "usageMetadata": usage(output), "modelVersion": model, "responseId": "mock-response"}
	}
	if !stream {
		if !m.wait(r.Context(), ttft, interval) {
			return
		}
		writeJSON(w, answer(strings.Repeat("ok ", m.tokens), "STOP", m.tokens))
		return
	}
	out := newSSE(w)
	if !m.each(r.Context(), ttft, interval, func(i int) {
		finish := ""
		if i == m.tokens-1 {
			finish = "STOP"
		}
		out.send("", answer("ok ", finish, i+1), "\r\n\r\n")
	}) {
		return
	}
}
