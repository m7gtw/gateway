package gateway

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Amazon SageMaker endpoints for chat: the target model is the endpoint name, and the endpoint
// runs a container with the OpenAI Messages API (LMI or TGI), so the body is
// Chat Completions without the model. Requests are signed with SigV4 for the
// sagemaker service; streaming goes through InvokeEndpointWithResponseStream,
// whose AWS event stream carries the container's own SSE bytes.

var sagemakerEndpoint = lazyregexp.New(`^[a-zA-Z0-9](-*[a-zA-Z0-9]){0,62}$`)

func sagemakerChatRequest(body map[string]json.RawMessage, endpoint string, stream bool) ([]byte, string, error) {
	if !sagemakerEndpoint.MatchString(endpoint) {
		return nil, "", errors.New("the target model must be a SageMaker endpoint name")
	}
	out := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		if k != "model" {
			out[k] = v
		}
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	path := "/endpoints/" + endpoint + "/invocations"
	if stream {
		path += "-response-stream"
	}
	return payload, path, nil
}

func sagemakerChatResponse(resp *http.Response, model string, stream bool) (*http.Response, error) {
	if resp.StatusCode >= 300 {
		return resp, nil
	}
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var doc map[string]json.RawMessage
		var choices []json.RawMessage
		if json.Unmarshal(raw, &doc) != nil || json.Unmarshal(doc["choices"], &choices) != nil || len(choices) == 0 {
			return nil, errors.New("sagemaker endpoint answer is not a chat completion; deploy a container with the Messages API")
		}
		doc["model"], _ = json.Marshal(model)
		out, _ := json.Marshal(doc)
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
		resp.Header.Set("Content-Type", "application/json")
		return resp, nil
	}
	reserveTranslatorBuffer(resp, eventStreamFrameLimit)
	reader, writer := io.Pipe()
	upstream := resp.Body
	translateChatInBackground(upstream, writer, "sagemaker", func() error { return relaySageMakerStream(upstream, writer, model) })
	resp.Body = reader
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	return resp, nil
}

// relaySageMakerStream relays the SSE lines of each PayloadPart with the
// alias as the model, as the other adapters answer; turns a stream exception
// into an error chunk and ends with [DONE] when the container did not.
func relaySageMakerStream(src io.Reader, dst io.Writer, model string) error {
	r := bufio.NewReader(src)
	var pending []byte
	done := false
	emit := func(line []byte) error {
		if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
			if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
				done = true
			} else if chunk := map[string]json.RawMessage{}; json.Unmarshal(data, &chunk) == nil {
				chunk["model"], _ = json.Marshal(model)
				out, _ := json.Marshal(chunk)
				line = append([]byte("data: "), out...)
			}
		}
		_, err := dst.Write(append(line, '\n'))
		return err
	}
	for {
		headers, payload, err := readEvent(r)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if headers[":message-type"] == "exception" {
			b, _ := json.Marshal(map[string]any{"error": map[string]string{"type": headers[":exception-type"], "message": string(payload)}})
			_, err = io.WriteString(dst, "data: "+string(b)+"\n\n")
			return err
		}
		if headers[":event-type"] != "PayloadPart" {
			continue
		}
		// The part is the raw blob; a JSON envelope with base64 Bytes is
		// accepted too. A line may straddle two parts.
		var envelope struct {
			Bytes string `json:"Bytes"`
		}
		if bytes.HasPrefix(payload, []byte(`{"Bytes"`)) && json.Unmarshal(payload, &envelope) == nil {
			if decoded, err := base64.StdEncoding.DecodeString(envelope.Bytes); err == nil {
				payload = decoded
			}
		}
		pending = append(pending, payload...)
		for {
			i := bytes.IndexByte(pending, '\n')
			if i < 0 {
				break
			}
			if err := emit(pending[:i]); err != nil {
				return err
			}
			pending = pending[i+1:]
		}
	}
	if len(pending) > 0 {
		if err := emit(pending); err != nil {
			return err
		}
		if _, err := io.WriteString(dst, "\n"); err != nil {
			return err
		}
	}
	if !done {
		_, err := io.WriteString(dst, "data: [DONE]\n\n")
		return err
	}
	return nil
}
