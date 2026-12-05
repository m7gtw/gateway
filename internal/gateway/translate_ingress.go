package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Translation between ingress dialects and providers through one canonical
// format. The canonical format is the Chat Completions request,
// response and SSE chunk the chat route already speaks, with the gateway's
// extensions (reasoning_content, cached and cache-write prompt tokens,
// reasoning tokens). Each ingress has one decoder (its request to canonical)
// and one encoder (canonical answer, stream and errors back to its shape);
// each provider keeps the one encoder the chat route already uses. A request
// to /v1/messages, /v1/responses or :generateContent whose alias has a target
// that does not speak that dialect natively is decoded, served by the chat
// pipeline (guardrails, quota, cache, admission, fallback, usage) and
// re-encoded on the way out.

// ingressError is a decoder refusal: 400 for a body that is invalid in its
// own dialect, 422 for a valid field that has no canonical equivalent.
type ingressError struct {
	status int
	msg    string
}

func (e *ingressError) Error() string { return e.msg }

func noEquivalent(format string, args ...any) error {
	return &ingressError{status: 422, msg: fmt.Sprintf(format, args...)}
}

func badIngress(format string, args ...any) error {
	return &ingressError{status: 400, msg: fmt.Sprintf(format, args...)}
}

// nativeIngress reports whether a target serves the ingress capability in
// its own dialect, which keeps the native passthrough.
func nativeIngress(capability, protocol string, t config.Target) bool {
	switch capability {
	case "messages":
		return protocol == "anthropic"
	case "generate_content":
		return protocol == "gemini"
	case "responses":
		return protocol == "openai" && t.NativeResponses()
	}
	return true
}

// translatedAlias reports whether the alias needs the canonical path for this
// ingress: some target does not speak the dialect natively. One such target
// is enough, and then every target goes through the canonical format, so a
// fallback never switches dialect in the middle of a request.
func translatedAlias(c *config.Config, model *config.Model, capability string) bool {
	for _, t := range model.Targets {
		for _, p := range c.Providers {
			if p.ID == t.Provider && !nativeIngress(capability, p.Protocol, t) {
				return true
			}
		}
	}
	return false
}

// ingressCodec encodes the canonical answer back into one ingress dialect.
type ingressCodec interface {
	// response turns a canonical chat.completion into the ingress answer.
	response(chat []byte) ([]byte, error)
	// upstreamError reshapes a provider error body into the ingress error.
	upstreamError(status int, message, code string) []byte
	// stream starts the ingress SSE encoder over the client writer.
	stream(emit sseEmitter) canonicalSink
}

// sseEmitter writes one SSE event; an empty name writes a data-only event.
type sseEmitter func(event string, data any) error

// canonicalSink receives the canonical stream, chunk by chunk.
type canonicalSink interface {
	chunk(c *canonicalChunk) error
	// done is the canonical [DONE]: the answer is complete.
	done() error
	// fail reports a stream that ended or broke before [DONE]; the ingress
	// sees its own error event, never a clean end.
	fail(message, kind string) error
}

type canonicalUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens        int `json:"cached_tokens"`
		CacheCreationTokens int `json:"cache_creation_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// uncachedInput is the prompt that was neither read from nor written to a
// cache; prompt_tokens includes both in the canonical format.
func (u canonicalUsage) uncachedInput() int {
	n := u.PromptTokens - u.PromptTokensDetails.CachedTokens - u.PromptTokensDetails.CacheCreationTokens
	if n < 0 {
		return 0
	}
	return n
}

type canonicalToolDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type canonicalChoice struct {
	Index int `json:"index"`
	Delta struct {
		Content          *string              `json:"content"`
		ReasoningContent string               `json:"reasoning_content"`
		Reasoning        string               `json:"reasoning"`
		Refusal          *string              `json:"refusal"`
		ToolCalls        []canonicalToolDelta `json:"tool_calls"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type canonicalChunk struct {
	ID      string            `json:"id"`
	Choices []canonicalChoice `json:"choices"`
	Usage   *canonicalUsage   `json:"usage"`
	// Error is how some OpenAI-compatible servers report a failure after
	// the first byte.
	Error json.RawMessage `json:"error"`
}

type canonicalMessage struct {
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	Reasoning        string          `json:"reasoning"`
	Refusal          string          `json:"refusal"`
	ToolCalls        []openaiToolUse `json:"tool_calls"`
}

type canonicalResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Choices []struct {
		Index        int              `json:"index"`
		Message      canonicalMessage `json:"message"`
		FinishReason string           `json:"finish_reason"`
	} `json:"choices"`
	Usage *canonicalUsage `json:"usage"`
}

// text reads the assistant content, a string or an array of text parts.
func (m canonicalMessage) text() (string, error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &parts) != nil {
		return "", errors.New("assistant content is neither text nor text parts")
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" || p.Type == "output_text" {
			b.WriteString(p.Text)
		}
	}
	return b.String(), nil
}

func (m canonicalMessage) reasoning() string {
	if m.ReasoningContent != "" {
		return m.ReasoningContent
	}
	return m.Reasoning
}

// parseCanonicalResponse reads the first choice of a chat.completion.
func parseCanonicalResponse(raw []byte) (*canonicalResponse, error) {
	var c canonicalResponse
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("the provider answer is not a chat completion")
	}
	if len(c.Choices) == 0 {
		return nil, errors.New("the provider answer has no choice")
	}
	return &c, nil
}

// toolArguments parses tool-call arguments into the JSON object Messages and
// GenerateContent carry. Empty arguments are the empty object; anything else
// that is not an object is an error, never a silently invented value.
func toolArguments(args string) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return json.RawMessage(`{}`), nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &obj) != nil || obj == nil {
		return nil, errors.New("the provider returned tool arguments that are not a JSON object")
	}
	return json.RawMessage(trimmed), nil
}

// upstreamErrorMessage extracts the message and code of a provider error
// body in any of the shapes the encoders pass through: OpenAI and the
// gateway ({error: {message, code|type}}), Anthropic ({type: error, error:
// {type, message}}), Gemini ({error: {code, message, status}}), Cohere and
// Bedrock ({message}).
func upstreamErrorMessage(body []byte) (message, code string) {
	var e struct {
		Message string          `json:"message"`
		Upper   string          `json:"Message"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		var inner struct {
			Message string          `json:"message"`
			Type    string          `json:"type"`
			Code    json.RawMessage `json:"code"`
			Status  string          `json:"status"`
		}
		var text string
		switch {
		case len(e.Error) > 0 && json.Unmarshal(e.Error, &inner) == nil && inner.Message != "":
			message = inner.Message
			var s string
			if json.Unmarshal(inner.Code, &s) == nil && s != "" {
				code = s
			} else if inner.Status != "" {
				code = inner.Status
			} else {
				code = inner.Type
			}
		case len(e.Error) > 0 && json.Unmarshal(e.Error, &text) == nil && text != "":
			message = text
		case e.Message != "":
			message = e.Message
		case e.Upper != "":
			message = e.Upper
		}
	}
	if message == "" {
		message = strings.TrimSpace(string(body))
		if len(message) > 512 {
			message = message[:512]
		}
		if message == "" || !utf8Printable(message) {
			message = "the provider returned an error"
		}
	}
	return message, code
}

func utf8Printable(s string) bool {
	for _, r := range s {
		if r == 0xFFFD || (r < 0x20 && r != '\n' && r != '\t' && r != '\r') {
			return false
		}
	}
	return true
}

// canonicalUpstreamError rewrites a provider error answer in the canonical
// error shape (OpenAI's), keeping the status, the provider's message and its
// code or type. The body is bounded: an error is never streamed.
func canonicalUpstreamError(resp *http.Response) *http.Response {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	message, code := upstreamErrorMessage(raw)
	var codeValue any
	if code != "" {
		codeValue = code
	}
	out, _ := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": responsesErrorType(resp.StatusCode), "param": nil, "code": codeValue}})
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Del("Content-Length")
	return resp
}

// gatewayProblem reports a body written by problem(): those keep their shape
// on every route, translated or not, as they do on the native routes.
func gatewayProblem(body []byte) bool {
	var outer map[string]json.RawMessage
	if json.Unmarshal(body, &outer) != nil || len(outer) != 1 || outer["error"] == nil {
		return false
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(outer["error"], &inner) != nil || len(inner) != 2 {
		return false
	}
	var code, message string
	return json.Unmarshal(inner["code"], &code) == nil && json.Unmarshal(inner["message"], &message) == nil && code != ""
}

// translationWriter sits between the chat pipeline and the client: it reads
// the canonical answer the pipeline writes and writes the ingress dialect.
// The pipeline is synchronous, so the stream encoder runs on the handler's
// goroutine with no extra buffering beyond one SSE line.
type translationWriter struct {
	dst    http.ResponseWriter
	codec  ingressCodec
	header http.Header
	status int
	mode   int // 0 nothing written, 1 buffered answer, 2 stream
	buf    bytes.Buffer
	over   bool
	line   []byte
	sink   canonicalSink
	ended  bool
	// stopped is set once the answer cannot continue (a failed stream, an
	// oversized answer): Write then refuses more bytes, so the pipeline
	// stops reading the provider instead of draining it.
	stopped bool
	err     error
	// streaming is set when the client asked for a stream.
	streaming bool
	// commitOnHeader sends a stream's headers at WriteHeader.
	commitOnHeader bool
}

var errTranslationStopped = errors.New("the translated answer already ended")

const (
	translationBuffered = 1
	translationStream   = 2
	// translationAnswerLimit bounds a buffered answer, as the encoders do.
	translationAnswerLimit = 16 << 20
	// translationLineLimit bounds one SSE line of the canonical stream.
	translationLineLimit = 8 << 20
)

func newTranslationWriter(dst http.ResponseWriter, codec ingressCodec) *translationWriter {
	return &translationWriter{dst: dst, codec: codec, header: http.Header{}}
}

func (t *translationWriter) Header() http.Header { return t.header }

func (t *translationWriter) Unwrap() http.ResponseWriter { return t.dst }

func (t *translationWriter) WriteHeader(status int) {
	if t.status == 0 {
		t.status = status
	}
	// With client keepalive on, a streamed answer's headers go out
	// with its status, before its first byte, as Write would send them, so
	// a comment can reach a client whose provider is silent before the
	// first event. Without it the commit waits for the first byte, as
	// before.
	if t.commitOnHeader && t.mode == 0 && t.streaming && t.status < 400 {
		t.mode = translationStream
		t.commit("text/event-stream", t.status)
		t.sink = t.codec.stream(t.emit)
	}
}

// commit sends the headers the pipeline set, with the ingress content type.
func (t *translationWriter) commit(contentType string, status int) {
	h := t.dst.Header()
	for name, values := range t.header {
		if name == "Content-Type" || name == "Content-Length" {
			continue
		}
		h[name] = values
	}
	h.Set("Content-Type", contentType)
	h.Del("Content-Length")
	// gateway:problem-logged the inner gateway failure boundary owns this transparently relayed status
	t.dst.WriteHeader(status)
}

func (t *translationWriter) Write(p []byte) (int, error) {
	if t.status == 0 {
		t.status = http.StatusOK
	}
	if t.mode == 0 {
		// A streamed request is read as a stream whatever content type the
		// provider declared (some OpenAI-compatible servers send text/plain).
		if t.status < 400 && (t.streaming || strings.HasPrefix(t.header.Get("Content-Type"), "text/event-stream")) {
			t.mode = translationStream
			t.commit("text/event-stream", t.status)
			t.sink = t.codec.stream(t.emit)
		} else {
			t.mode = translationBuffered
		}
	}
	if t.stopped {
		return 0, errTranslationStopped
	}
	if t.mode == translationBuffered {
		if t.buf.Len()+len(p) > translationAnswerLimit {
			t.over, t.stopped = true, true
			return 0, errTranslationStopped
		}
		t.buf.Write(p)
		return len(p), nil
	}
	t.feed(p)
	if t.err != nil {
		return 0, t.err
	}
	if t.stopped {
		return 0, errTranslationStopped
	}
	return len(p), nil
}

// Flush is called by the pipeline after each relayed read; the encoder has
// already written what that read completed.
func (t *translationWriter) Flush() {
	if t.mode == translationStream {
		_ = http.NewResponseController(t.dst).Flush()
	}
}

func (t *translationWriter) emit(event string, data any) error {
	if t.err != nil {
		return t.err
	}
	b, encoded := data.(preEncodedJSON)
	if !encoded {
		var err error
		if b, err = json.Marshal(data); err != nil {
			return err
		}
	}
	var frame []byte
	if event != "" {
		frame = append(frame, "event: "+event+"\n"...)
	}
	frame = append(frame, "data: "...)
	frame = append(frame, b...)
	frame = append(frame, "\n\n"...)
	if _, err := t.dst.Write(frame); err != nil {
		t.err = err
		return err
	}
	return nil
}

// feed splits the canonical stream into lines, wherever the reads cut it.
func (t *translationWriter) feed(p []byte) {
	for len(p) > 0 && !t.ended && t.err == nil {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if len(t.line)+len(p) > translationLineLimit {
				t.failStream("the provider stream sent an oversized event", "")
				return
			}
			t.line = append(t.line, p...)
			return
		}
		t.line = append(t.line, p[:i]...)
		p = p[i+1:]
		line := bytes.TrimRight(t.line, "\r")
		t.handle(line)
		t.line = t.line[:0]
	}
}

// failStream ends the stream with the ingress's error event; kind is the
// provider's error type or code when it sent one (F-014).
func (t *translationWriter) failStream(message, kind string) {
	t.stopped = true
	t.end(t.sink.fail(message, kind))
}

// errorKinds maps a provider error type or code, in any dialect, to the
// Messages error type, the Gemini status and its HTTP code, so a retryable
// failure stays retryable in the client's dialect.
func errorKinds(kind string) (anthropicType, grpcStatus string, code int) {
	switch strings.ToLower(kind) {
	case "overloaded_error", "overloaded", "unavailable", "service_unavailable", "servicecapacityexceeded", "modelnotreadyexception":
		return "overloaded_error", "UNAVAILABLE", 503
	case "rate_limit_error", "rate_limit_exceeded", "resource_exhausted", "throttlingexception", "too_many_requests":
		return "rate_limit_error", "RESOURCE_EXHAUSTED", 429
	case "invalid_request_error", "invalid_argument", "validationexception", "invalid_request":
		return "invalid_request_error", "INVALID_ARGUMENT", 400
	case "timeout_error", "deadline_exceeded", "modeltimeoutexception":
		return "timeout_error", "DEADLINE_EXCEEDED", 504
	}
	return "api_error", "INTERNAL", 500
}

func (t *translationWriter) end(err error) {
	t.ended = true
	if err != nil && t.err == nil {
		t.err = err
	}
}

func (t *translationWriter) handle(line []byte) {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	payload = bytes.TrimSpace(payload)
	if string(payload) == "[DONE]" {
		t.end(t.sink.done())
		return
	}
	var c canonicalChunk
	if !decodeCanonicalChunkFast(payload, &c) {
		c = canonicalChunk{}
		if json.Unmarshal(payload, &c) != nil {
			return
		}
	}
	if len(c.Error) > 0 && string(c.Error) != "null" {
		message, kind := upstreamErrorMessage(payload)
		t.failStream(message, kind)
		return
	}
	if err := t.sink.chunk(&c); err != nil && t.err == nil {
		t.failStream(err.Error(), "")
	}
}

// finish writes what the pipeline left buffered, or closes a stream that
// stopped before [DONE] with the ingress's error event.
func (t *translationWriter) finish() {
	if t.mode == 0 {
		// Nothing was written: an empty answer is no answer, and an empty
		// error still gets the ingress's error shape.
		if t.status == 0 {
			t.status = http.StatusBadGateway
		}
		t.mode = translationBuffered
	}
	switch t.mode {
	case translationStream:
		if !t.ended && t.err == nil {
			t.failStream("the provider stream ended before the answer was complete", "stream_interrupted")
		}
		t.Flush()
	case translationBuffered:
		body := t.buf.Bytes()
		switch {
		case t.over:
			t.commit("application/json", http.StatusBadGateway)
			_, _ = t.dst.Write(problemBody("translation_failed", "The provider answer exceeds 16 MiB"))
		case t.status >= 400 && gatewayProblem(body):
			t.commit("application/json", t.status)
			_, _ = t.dst.Write(body)
		case t.status >= 400:
			message, code := upstreamErrorMessage(body)
			t.commit("application/json", t.status)
			_, _ = t.dst.Write(t.codec.upstreamError(t.status, message, code))
		default:
			out, err := t.codec.response(body)
			if err != nil {
				t.commit("application/json", http.StatusBadGateway)
				_, _ = t.dst.Write(problemBody("translation_failed", err.Error()))
				return
			}
			t.commit("application/json", t.status)
			_, _ = t.dst.Write(out)
		}
	}
}

func problemBody(code, message string) []byte {
	b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
	return append(b, '\n')
}

// lossNotes collects fields a decoder honored only approximately or left
// out because they are hints with no effect on the answer's content; they
// go back in X-Gateway-Translation-Lossy, never silently.
type lossNotes map[string]bool

func (l lossNotes) add(field string) { l[field] = true }

func (l lossNotes) header() string {
	names := make([]string, 0, len(l))
	for name := range l {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// serveTranslatedIngress decodes an ingress body to the canonical request
// and serves it through the chat pipeline with the ingress encoder on the
// way out. The caller has authenticated, authorized the alias and checked
// the ingress capability.
func (s *Server) serveTranslatedIngress(w http.ResponseWriter, r *http.Request, k *config.Key, alias string, model *config.Model, ingress string, body map[string]json.RawMessage, geminiStream bool) {
	if !s.requireModelFeatures(w, r, k, model, ingress) {
		return
	}
	notes := lossNotes{}
	var chat map[string]json.RawMessage
	var codec ingressCodec
	var stream bool
	var err error
	switch ingress {
	case "messages":
		chat, stream, err = decodeMessagesRequest(body, notes)
		codec = &messagesCodec{model: clientModel(r, alias)}
	case "responses":
		chat, stream, err = decodeResponsesRequestFiles(body, notes, s.current(r).Features["gemini_file_inputs"])
		codec = newResponsesCodec(clientModel(r, alias), body)
	case "generate_content":
		stream = geminiStream
		var thoughts bool
		chat, thoughts, err = decodeGeminiRequest(body, notes)
		codec = &geminiCodec{model: clientModel(r, alias), thoughts: thoughts}
	default:
		err = noEquivalent("route %s is not translated", ingress)
	}
	if u := usageFor(r); u != nil {
		u.ingressTranslated = true
	}
	if err != nil {
		var ie *ingressError
		if errors.As(err, &ie) && ie.status == 400 {
			problem(w, 400, "invalid_request", err.Error())
			return
		}
		problem(w, 422, "unsupported_translation", err.Error())
		return
	}
	chat["model"], _ = json.Marshal(alias)
	if stream {
		chat["stream"] = json.RawMessage(`true`)
		// The ingress dialects all report usage at the end of a stream.
		chat["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	} else {
		delete(chat, "stream")
	}
	var messages []json.RawMessage
	if json.Unmarshal(chat["messages"], &messages) != nil || len(messages) == 0 {
		problem(w, 400, "invalid_request", "the request has no message to send")
		return
	}
	payload, err := json.Marshal(chat)
	if err != nil {
		problem(w, 400, "invalid_request", "Cannot encode request")
		return
	}
	w.Header().Set("X-Gateway-Translation", ingress+">chat")
	if len(notes) > 0 {
		w.Header().Set(translationLossyHeader, notes.header())
	}
	tw := newTranslationWriter(w, codec)
	tw.streaming = stream
	tw.commitOnHeader = stream && s.current(r).Network.ClientKeepalive() > 0 && !isInternalCall(r)
	if stream {
		reserveStreamBuffer(r.Context(), translationLineLimit)
	}
	s.serveChat(tw, r, k, chatCall{alias: alias, model: model, body: chat, stream: stream, messages: messages, quotaPayload: payload, ingress: ingress, fieldNames: ingressFieldNames[ingress], lossy: notes})
	tw.finish()
}

// ingressFieldNames are the client's names of the canonical fields, per
// ingress, for the messages of provider refusals (F-011).
var ingressFieldNames = map[string]map[string]string{
	"messages": {"reasoning_effort": "thinking", "max_completion_tokens": "max_tokens", "stop": "stop_sequences", "user": "metadata.user_id",
		"parallel_tool_calls": "tool_choice.disable_parallel_tool_use"},
	"responses": {"reasoning_effort": "reasoning.effort", "max_completion_tokens": "max_output_tokens", "response_format": "text.format"},
	"generate_content": {"reasoning_effort": "generationConfig.thinkingConfig", "max_completion_tokens": "generationConfig.maxOutputTokens",
		"stop": "generationConfig.stopSequences", "temperature": "generationConfig.temperature", "top_p": "generationConfig.topP",
		"seed": "generationConfig.seed", "presence_penalty": "generationConfig.presencePenalty", "frequency_penalty": "generationConfig.frequencyPenalty",
		"response_format": "generationConfig.responseMimeType", "tool_choice": "toolConfig.functionCallingConfig", "tools": "tools.functionDeclarations"},
}

// withDialectKey accepts the gateway key in the header a provider SDK sends
// it in (x-api-key for Anthropic, x-goog-api-key for Gemini) when there is
// no Authorization header, and removes it from the request (F-006). Never
// from the URL: query strings end up in logs.
func withDialectKey(r *http.Request, header string) *http.Request {
	value := r.Header.Get(header)
	if value == "" {
		return r
	}
	r = r.Clone(r.Context())
	r.Header.Del(header)
	if r.Header.Get("Authorization") == "" {
		r.Header.Set("Authorization", "Bearer "+value)
	}
	return r
}

// rawString marshals a Go string as JSON.
func rawString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
