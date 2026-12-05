package bench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// Client dialects a target can speak. A gateway translates between them, so
// the same upstream can be measured behind each ingress route.
const (
	APIChat      = "chat"
	APIResponses = "responses"
	APIMessages  = "messages"
)

func validAPI(api string) bool {
	return api == "" || api == APIChat || api == APIResponses || api == APIMessages
}

func (t Target) api() string {
	if t.API == "" {
		return APIChat
	}
	return t.API
}

// request returns the path below base_url and the body of one call in the
// target's dialect, with the same prompt and output ceiling in all of them.
func request(t Target, o Options) (string, []byte) {
	user := []map[string]string{{"role": "user", "content": o.Prompt}}
	var body map[string]any
	path := "/chat/completions"
	switch t.api() {
	case APIResponses:
		// store:false keeps a translated route from refusing a stored
		// response and a native one from keeping a copy per call.
		path, body = "/responses", map[string]any{"model": t.Model, "input": o.Prompt, "max_output_tokens": o.MaxTokens, "stream": o.Stream, "store": false}
	case APIMessages:
		path, body = "/messages", map[string]any{"model": t.Model, "max_tokens": o.MaxTokens, "stream": o.Stream, "messages": user}
	default:
		body = map[string]any{"model": t.Model, "max_tokens": o.MaxTokens, "stream": o.Stream, "messages": user}
		if o.Stream {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
	}
	raw, _ := json.Marshal(body)
	return path, raw
}

// readJSON returns the output tokens of a complete JSON answer. An answer
// that does not decode, or that is not the dialect's finished object, is a
// failure: a 200 with a broken body must not count as a fast success. An
// answer stopped by the output ceiling is complete in every dialect (Chat
// finish_reason length, Messages max_tokens, Responses incomplete for
// max_output_tokens).
func readJSON(api string, r io.Reader) (int, string) {
	var out struct {
		Object            string          `json:"object"`
		Type              string          `json:"type"`
		Status            string          `json:"status"`
		Error             json.RawMessage `json:"error"`
		Choices           []any           `json:"choices"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage struct {
			Completion int `json:"completion_tokens"`
			Output     int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(r).Decode(&out); err != nil {
		return 0, "invalid body"
	}
	if hasError(out.Error) {
		return 0, "error body"
	}
	switch api {
	case APIResponses:
		if out.Object != "response" || !(out.Status == "completed" || out.Status == "incomplete" && atCeiling(out.IncompleteDetails)) {
			return 0, "incomplete response"
		}
		return out.Usage.Output, ""
	case APIMessages:
		if out.Type != "message" {
			return 0, "incomplete response"
		}
		return out.Usage.Output, ""
	}
	if len(out.Choices) == 0 {
		return 0, "incomplete response"
	}
	return out.Usage.Completion, ""
}

// hasError says an error member is present and not null.
func hasError(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

func atCeiling(d *struct {
	Reason string `json:"reason"`
}) bool {
	return d != nil && d.Reason == "max_output_tokens"
}

// streamResult is what one streamed answer measured: the first text token,
// the output tokens the dialect reported (or the text events counted when
// it reported none) and whether the dialect's terminal event arrived.
type streamResult struct {
	ttft     time.Duration
	tokens   int
	failure  string
	complete bool
}

// streamEvent is the union of the fields the three dialects use on the
// events gwbench reads; one decode per event keeps the client's own cost
// flat across dialects.
type streamEvent struct {
	Type    string          `json:"type"`
	Delta   json.RawMessage `json:"delta"`
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		Completion int `json:"completion_tokens"`
		Output     int `json:"output_tokens"`
	} `json:"usage"`
	Response *struct {
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage *struct {
			Output int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"response"`
}

// readStream reads an SSE answer in the target's dialect. Chat ends with
// [DONE], Responses with response.completed (or response.incomplete at the
// output ceiling), Messages with message_stop; a stream that stops before
// that was cut, and a stream with an error event failed, even if a
// terminal event follows. The event type comes from the data's "type", or
// from the event: line when the data has none.
func readStream(api string, r io.Reader, start time.Time) streamResult {
	var res streamResult
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	chunks := 0
	text := func() {
		if res.ttft == 0 {
			res.ttft = time.Since(start)
		}
		chunks++
	}
	fail := func(kind string) {
		if res.failure == "" {
			res.failure = kind
		}
	}
	event := ""
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := strings.CutPrefix(line, "event:"); ok {
			event = strings.TrimSpace(name)
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			if line == "" {
				event = ""
			}
			continue
		}
		data = strings.TrimSpace(data)
		if api == APIChat && data == "[DONE]" {
			res.complete = true
			continue
		}
		var ev streamEvent
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Type == "" {
			ev.Type = event
		}
		switch api {
		case APIChat:
			if hasError(ev.Error) {
				fail("stream error")
			}
			if len(ev.Choices) > 0 && ev.Choices[0].Delta.Content != "" {
				text()
			}
			if ev.Usage != nil {
				res.tokens = ev.Usage.Completion
			}
		case APIResponses:
			switch ev.Type {
			case "response.output_text.delta":
				var delta string
				if json.Unmarshal(ev.Delta, &delta) == nil && delta != "" {
					text()
				}
			case "response.completed", "response.incomplete":
				if ev.Type == "response.incomplete" && (ev.Response == nil || !atCeiling(ev.Response.IncompleteDetails)) {
					fail("stream response.incomplete")
				}
				res.complete = true
				if ev.Response != nil && ev.Response.Usage != nil {
					res.tokens = ev.Response.Usage.Output
				}
			case "response.failed", "error":
				fail("stream " + ev.Type)
			}
		case APIMessages:
			switch ev.Type {
			case "content_block_delta":
				var delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if json.Unmarshal(ev.Delta, &delta) == nil && delta.Type == "text_delta" && delta.Text != "" {
					text()
				}
			case "message_delta":
				if ev.Usage != nil {
					res.tokens = ev.Usage.Output
				}
			case "message_stop":
				res.complete = true
			case "error":
				fail("stream error")
			}
		}
	}
	if err := scanner.Err(); err != nil {
		fail(fmt.Sprintf("stream read: %v", err))
	}
	if !res.complete {
		fail("incomplete stream")
	}
	if res.failure == "" && chunks == 0 && res.tokens == 0 {
		res.failure = "empty stream"
	}
	if res.tokens == 0 {
		res.tokens = chunks
	}
	return res
}
