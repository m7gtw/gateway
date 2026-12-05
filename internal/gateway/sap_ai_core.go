package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SAP Generative AI Hub through an orchestration deployment of SAP AI
// Core: one deployment serves every model of the hub with one schema, so a
// connection is its deployment URL and the target model is the hub's model
// name (gpt-4o, anthropic--claude-4-sonnet, gemini-2.5-flash). Chat
// Completions become the v2 completion request: the messages are the prompt
// template, the sampling fields the model params. The answer's final_result
// is a Chat Completions answer or chunk. The bearer token comes from the
// service key's OAuth client (cloudauth.NewClientCredentials) and every call
// carries the AI-Resource-Group header (authorizeUpstream).

var sapParamFields = map[string]bool{
	"max_tokens": true, "max_completion_tokens": true, "temperature": true, "top_p": true, "frequency_penalty": true,
	"presence_penalty": true, "stop": true, "n": true, "seed": true, "logprobs": true, "top_logprobs": true, "logit_bias": true,
}

var sapIgnoredFields = map[string]bool{"model": true, "stream": true, "stream_options": true, "user": true, "metadata": true, "store": true, "parallel_tool_calls": true}

func sapChatRequest(body map[string]json.RawMessage, model string, stream bool) ([]byte, string, error) {
	params := map[string]json.RawMessage{}
	prompt := map[string]any{}
	for field, raw := range body {
		switch {
		case sapIgnoredFields[field]:
		case sapParamFields[field]:
			params[field] = raw
		case field == "messages":
			prompt["template"] = raw
		case field == "tools" || field == "response_format":
			prompt[field] = raw
		case field == "tool_choice":
			// The orchestration service lets the model choose; only auto
			// keeps the client's meaning.
			var option string
			if json.Unmarshal(raw, &option) != nil || option != "auto" {
				return nil, "", errors.New("tool_choice other than auto is not supported by SAP AI Core orchestration")
			}
		default:
			return nil, "", fmt.Errorf("%s is not supported by SAP AI Core orchestration", field)
		}
	}
	if prompt["template"] == nil {
		return nil, "", errors.New("messages is required")
	}
	config := map[string]any{"modules": map[string]any{"prompt_templating": map[string]any{
		"prompt": prompt,
		"model":  map[string]any{"name": model, "params": params, "version": "latest"},
	}}}
	if stream {
		config["stream"] = map[string]bool{"enabled": true}
	}
	payload, err := json.Marshal(map[string]any{"config": config})
	return payload, "/v2/completion", err
}

type sapResult struct {
	FinalResult *struct {
		ID      string            `json:"id"`
		Choices []json.RawMessage `json:"choices"`
		Usage   json.RawMessage   `json:"usage"`
	} `json:"final_result"`
	Error json.RawMessage `json:"error"`
	Code  json.RawMessage `json:"code"`
}

func sapChatResponse(resp *http.Response, model string, stream, includeUsage bool) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var doc sapResult
		if json.Unmarshal(raw, &doc) != nil || doc.FinalResult == nil || len(doc.FinalResult.Choices) == 0 {
			return nil, errors.New("SAP AI Core answer has no final_result")
		}
		out := map[string]any{"id": watsonxID(doc.FinalResult.ID), "object": "chat.completion", "created": time.Now().Unix(), "model": model, "choices": doc.FinalResult.Choices}
		if len(doc.FinalResult.Usage) > 0 && string(doc.FinalResult.Usage) != "null" {
			out["usage"] = doc.FinalResult.Usage
		}
		body, _ := json.Marshal(out)
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Header.Set("Content-Type", "application/json")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, watsonxLineLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "sap_ai_core", func() error { return translateSAPStream(upstream, writer, model, includeUsage) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// translateSAPStream relays each event's final_result chunk with the alias
// as the model; an in-stream error becomes an error chunk, and the usage
// leaves once at the end when asked for.
func translateSAPStream(src io.Reader, dst io.Writer, model string, includeUsage bool) error {
	id, created := "", time.Now().Unix()
	var usage json.RawMessage
	s := bufio.NewScanner(src)
	s.Buffer(make([]byte, 64<<10), watsonxLineLimit)
	for s.Scan() {
		data, ok := strings.CutPrefix(s.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev sapResult
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if len(ev.Error) > 0 && string(ev.Error) != "null" || len(ev.Code) > 0 && string(ev.Code) != "null" {
			b, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "provider_error", "message": "SAP AI Core stream error", "details": json.RawMessage(data)}})
			_, err := io.WriteString(dst, "data: "+string(b)+"\n\n")
			return err
		}
		if ev.FinalResult == nil {
			continue
		}
		if id == "" {
			id = watsonxID(ev.FinalResult.ID)
		}
		if len(ev.FinalResult.Usage) > 0 && string(ev.FinalResult.Usage) != "null" {
			usage = ev.FinalResult.Usage
		}
		if len(ev.FinalResult.Choices) == 0 {
			continue
		}
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": ev.FinalResult.Choices})
		if _, err := io.WriteString(dst, "data: "+string(b)+"\n\n"); err != nil {
			return err
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if includeUsage && usage != nil {
		if id == "" {
			id = watsonxID("")
		}
		b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{}, "usage": usage})
		if _, err := io.WriteString(dst, "data: "+string(b)+"\n\n"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
