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

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// OCI Generative AI chat: Chat
// Completions becomes the GENERIC chat API of /20231130/actions/chat for the
// on-demand models (Meta, OpenAI gpt-oss, Google, xAI), signed with an OCI
// API key. Cohere models use another request format and are refused.

var ociModel = lazyregexp.New(`^[a-z0-9-]+\.[a-zA-Z0-9._:-]{1,120}$`)

var ociChatFields = map[string]bool{"model": true, "messages": true, "max_tokens": true, "max_completion_tokens": true, "temperature": true, "top_p": true, "stop": true, "frequency_penalty": true, "presence_penalty": true, "seed": true, "stream": true, "stream_options": true, "user": true}

var ociRoles = map[string]string{"system": "SYSTEM", "developer": "SYSTEM", "user": "USER", "assistant": "ASSISTANT"}

func ociChatRequest(body map[string]json.RawMessage, model, compartment string, stream bool) ([]byte, string, error) {
	if !ociModel.MatchString(model) {
		return nil, "", errors.New("the target model must be an OCI model id such as meta.llama-3.3-70b-instruct")
	}
	if strings.HasPrefix(model, "cohere.") {
		return nil, "", errors.New("cohere models on OCI use the COHERE request format, not supported here; use a GENERIC model")
	}
	for field, raw := range body {
		if !ociChatFields[field] && !satisfiedWithoutForwarding(field, raw) {
			return nil, "", fmt.Errorf("%s is not supported by OCI Generative AI", field)
		}
	}
	var messages []openaiMessage
	if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, "", errors.New("messages are required")
	}
	out := []map[string]any{}
	for _, m := range messages {
		role, ok := ociRoles[m.Role]
		if !ok {
			return nil, "", fmt.Errorf("role %s is not supported by OCI Generative AI", m.Role)
		}
		content, err := ociContent(m.Content)
		if err != nil {
			return nil, "", err
		}
		out = append(out, map[string]any{"role": role, "content": content})
	}
	chat := map[string]any{"apiFormat": "GENERIC", "messages": out}
	copyNumber := func(from, to string) {
		if raw, ok := body[from]; ok && string(raw) != "null" {
			chat[to] = raw
		}
	}
	copyNumber("max_tokens", "maxTokens")
	copyNumber("max_completion_tokens", "maxTokens")
	copyNumber("temperature", "temperature")
	copyNumber("top_p", "topP")
	copyNumber("frequency_penalty", "frequencyPenalty")
	copyNumber("presence_penalty", "presencePenalty")
	copyNumber("seed", "seed")
	if raw, ok := body["stop"]; ok && string(raw) != "null" {
		var one string
		if json.Unmarshal(raw, &one) == nil {
			chat["stop"] = []string{one}
		} else {
			chat["stop"] = raw
		}
	}
	if stream {
		chat["isStream"] = true
		if includeUsageOf(body) {
			chat["streamOptions"] = map[string]bool{"isIncludeUsage": true}
		}
	}
	payload, err := json.Marshal(map[string]any{"compartmentId": compartment, "servingMode": map[string]string{"servingType": "ON_DEMAND", "modelId": model}, "chatRequest": chat})
	return payload, "/20231130/actions/chat", err
}

// ociContent turns a message's text or parts into OCI's content list.
func ociContent(raw json.RawMessage) ([]map[string]any, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []map[string]any{{"type": "TEXT", "text": text}}, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, errors.New("message content must be text or content parts")
	}
	out := []map[string]any{}
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"type": "TEXT", "text": p.Text})
		case "image_url":
			out = append(out, map[string]any{"type": "IMAGE", "imageUrl": map[string]string{"url": p.ImageURL.URL}})
		default:
			return nil, fmt.Errorf("content part %s is not supported by OCI Generative AI", p.Type)
		}
	}
	return out, nil
}

type ociChoice struct {
	Index   int `json:"index"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	FinishReason *string `json:"finishReason"`
}

type ociUsage struct {
	Prompt     int `json:"promptTokens"`
	Completion int `json:"completionTokens"`
	Total      int `json:"totalTokens"`
}

func (c ociChoice) text() string {
	var b strings.Builder
	for _, part := range c.Message.Content {
		b.WriteString(part.Text)
	}
	return b.String()
}

func ociChatResponse(resp *http.Response, model string, stream, includeUsage bool) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var doc struct {
			ChatResponse struct {
				Choices []ociChoice `json:"choices"`
				Usage   *ociUsage   `json:"usage"`
			} `json:"chatResponse"`
		}
		if json.Unmarshal(raw, &doc) != nil || len(doc.ChatResponse.Choices) == 0 {
			return nil, errors.New("oci answer is not a chat response")
		}
		choices := []any{}
		for _, c := range doc.ChatResponse.Choices {
			finish := "stop"
			if c.FinishReason != nil && *c.FinishReason != "" {
				finish = strings.ToLower(*c.FinishReason)
			}
			choices = append(choices, map[string]any{"index": c.Index, "message": map[string]string{"role": "assistant", "content": c.text()}, "finish_reason": finish})
		}
		out := map[string]any{"id": "chatcmpl-" + corekit.RandomHex(12), "object": "chat.completion", "created": time.Now().Unix(), "model": model, "choices": choices}
		if u := doc.ChatResponse.Usage; u != nil {
			out["usage"] = map[string]int{"prompt_tokens": u.Prompt, "completion_tokens": u.Completion, "total_tokens": u.Total}
		}
		body, _ := json.Marshal(out)
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Header.Set("Content-Type", "application/json")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, ociLineLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "oci", func() error { return translateOCIStream(upstream, writer, model, includeUsage) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// translateOCIStream turns OCI's SSE events, each a partial choice, into
// Chat Completions chunks.
func translateOCIStream(src io.Reader, dst io.Writer, model string, includeUsage bool) error {
	id, created := "chatcmpl-"+corekit.RandomHex(12), time.Now().Unix()
	send := func(delta map[string]any, finish any, usage any) error {
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		if usage != nil {
			chunk["choices"], chunk["usage"] = []any{}, usage
		}
		b, _ := json.Marshal(chunk)
		_, err := io.WriteString(dst, "data: "+string(b)+"\n\n")
		return err
	}
	if err := send(map[string]any{"role": "assistant", "content": ""}, nil, nil); err != nil {
		return err
	}
	s := bufio.NewScanner(src)
	s.Buffer(make([]byte, 64<<10), ociLineLimit)
	for s.Scan() {
		data, ok := strings.CutPrefix(s.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev struct {
			ociChoice
			Usage *ociUsage `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		var err error
		if text := ev.text(); text != "" {
			err = send(map[string]any{"content": text}, nil, nil)
		}
		if err == nil && ev.FinishReason != nil && *ev.FinishReason != "" {
			err = send(map[string]any{}, strings.ToLower(*ev.FinishReason), nil)
		}
		if err == nil && ev.Usage != nil && includeUsage {
			err = send(nil, nil, map[string]int{"prompt_tokens": ev.Usage.Prompt, "completion_tokens": ev.Usage.Completion, "total_tokens": ev.Usage.Total})
		}
		if err != nil {
			return err
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	_, err := io.WriteString(dst, "data: [DONE]\n\n")
	return err
}
