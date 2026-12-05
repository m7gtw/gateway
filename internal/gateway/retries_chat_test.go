package gateway

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Regressions: fallback across translation refusals, retries on chat,
// messages and responses before the first byte, and native Responses
// fallback for stateless requests only.

func retryLogs(s *Server) *lockedBuffer {
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// retryUpstream answers with the handler and counts every call.
func retryUpstream(t *testing.T, handler func(n int64, w http.ResponseWriter, r *http.Request)) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		handler(calls.Add(1), w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

const retryChatAnswer = `{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

func retryOK(_ int64, w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, retryChatAnswer)
}

func retryConfig(c *config.Config, maxBackoff string) {
	c.Features["inference_retries"] = true
	c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "10ms", MaxBackoff: maxBackoff}
}

// A target that cannot express the request is skipped with no provider call,
// and the next target answers; the skip is logged with its reason.
func TestTranslationRefusalOnFirstTargetSecondServesWithoutCallingFirst(t *testing.T) {
	gemini, geminiCalls := retryUpstream(t, retryOK)
	openai, openaiCalls := retryUpstream(t, retryOK)
	s := fixture(t, gemini.URL, openai.URL)
	logs := retryLogs(s)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].Protocol = "gemini" })
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","logprobs":true,"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" || geminiCalls.Load() != 0 || openaiCalls.Load() != 1 {
		t.Fatalf("status=%d provider=%q calls=%d/%d %s", got.Code, got.Header().Get("X-Gateway-Provider"), geminiCalls.Load(), openaiCalls.Load(), got.Body.String())
	}
	record := logs.text()
	if !strings.Contains(record, `"msg":"upstream_attempt_skipped"`) || !strings.Contains(record, `"reason":"translation_refused"`) || !strings.Contains(record, `"provider":"a"`) || !strings.Contains(record, `"field":"logprobs"`) {
		t.Fatalf("skip not logged: %s", record)
	}
	if strings.Count(record, `"msg":"upstream_attempt"`) != 1 {
		t.Fatalf("a skipped target became an attempt: %s", record)
	}
}

// When no target accepts the request the client gets 422 naming the first
// and the last refusal; a single target keeps the encoder's own message.
func TestNoTargetAcceptedNamesFirstAndLastRefusal(t *testing.T) {
	gemini, geminiCalls := retryUpstream(t, retryOK)
	anthropic, anthropicCalls := retryUpstream(t, retryOK)
	s := fixture(t, gemini.URL, anthropic.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[1].Protocol = "gemini", "anthropic"
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","logprobs":true,"messages":[{"role":"user","content":"x"}]}`)
	body := got.Body.String()
	if got.Code != 422 || !strings.Contains(body, "unsupported_on_provider") || !strings.Contains(body, "No target of this model accepted the request") ||
		!strings.Contains(body, "First refusal (a)") || !strings.Contains(body, "last refusal (b)") || geminiCalls.Load()+anthropicCalls.Load() != 0 {
		t.Fatalf("status=%d calls=%d/%d %s", got.Code, geminiCalls.Load(), anthropicCalls.Load(), body)
	}
	c.Models[0].Targets = c.Models[0].Targets[:1]
	got = retryCall(s, "/v1/chat/completions", `{"model":"public","logprobs":true,"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 422 || strings.Contains(got.Body.String(), "No target") || !strings.Contains(got.Body.String(), "logprobs is not supported by the Gemini API") {
		t.Fatalf("single target refusal changed: %d %s", got.Code, got.Body.String())
	}
}

// A 429 with Retry-After is retried on the same target no earlier than the
// provider asked, and both sends are logged with their attempt number.
func TestChatRetry429HonorsRetryAfter(t *testing.T) {
	upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		retryOK(n, w, r)
	})
	s := fixture(t, upstream.URL)
	logs := retryLogs(s)
	retryConfig(s.config.Load(), "2s")
	started := time.Now()
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || calls.Load() != 2 || time.Since(started) < time.Second {
		t.Fatalf("status=%d calls=%d elapsed=%s", got.Code, calls.Load(), time.Since(started))
	}
	if got.Header().Get("Retry-After") != "" {
		t.Fatal("a retried 429's advice reached the client")
	}
	record := logs.text()
	if !strings.Contains(record, `"status":429,"result":"response","duration_ms"`) || !strings.Contains(record, `"attempt":1,"max_attempts":2`) || !strings.Contains(record, `"attempt":2,"max_attempts":2`) {
		t.Fatalf("attempts not logged: %s", record)
	}
}

// A Retry-After that does not fit the operation deadline keeps the
// provider's answer instead of sleeping into a timeout.
func TestChatRetryAfterBeyondDeadlineKeepsAnswer(t *testing.T) {
	upstream, calls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(503)
	})
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	retryConfig(c, "2s")
	c.Models[0].RequestTimeout = "500ms"
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 503 || calls.Load() != 1 || got.Header().Get("Retry-After") != "1" {
		t.Fatalf("status=%d calls=%d retry-after=%q", got.Code, calls.Load(), got.Header().Get("Retry-After"))
	}
}

// Each target spends its own attempts before the alias falls back; a 500 is
// not retried but still falls back.
func TestChatRetryPerTargetThenFallback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		firstCalls int64
	}{{"retryable", 503, 2}, {"not retryable", 500, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			first, firstCalls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) })
			second, secondCalls := retryUpstream(t, retryOK)
			s := fixture(t, first.URL, second.URL)
			retryConfig(s.config.Load(), "20ms")
			got := retryCall(s, "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"x"}]}`)
			if got.Code != 200 || got.Header().Get("X-Gateway-Provider") != "b" || firstCalls.Load() != tc.firstCalls || secondCalls.Load() != 1 {
				t.Fatalf("status=%d calls=%d/%d", got.Code, firstCalls.Load(), secondCalls.Load())
			}
		})
	}
}

// A transport failure is retried; the flag off, a hosted tool or a missing
// policy keeps one send.
func TestChatRetryTransportAndInverseControls(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flag  bool
		body  string
		calls int64
	}{
		{"transport retried", true, `{"model":"public","messages":[{"role":"user","content":"x"}]}`, 2},
		{"function tools retried", true, `{"model":"public","tools":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"x"}]}`, 2},
		{"flag off", false, `{"model":"public","messages":[{"role":"user","content":"x"}]}`, 1},
		{"hosted tool", true, `{"model":"public","tools":[{"type":"web_search"}],"messages":[{"role":"user","content":"x"}]}`, 1},
		{"hosted search options", true, `{"model":"public","web_search_options":{},"messages":[{"role":"user","content":"x"}]}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, r *http.Request) {
				if n == 1 {
					panic(http.ErrAbortHandler) // the connection drops before any answer
				}
				retryOK(n, w, r)
			})
			s := fixture(t, upstream.URL)
			retryConfig(s.config.Load(), "20ms")
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["inference_retries"] = tc.flag })
			got := retryCall(s, "/v1/chat/completions", tc.body)
			want := 200
			if tc.calls == 1 {
				want = 502
			}
			if got.Code != want || calls.Load() != tc.calls {
				t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
			}
		})
	}
}

// A stream that already sent its first event is never sent again, even when
// it breaks: the client has part of the answer.
func TestStreamAlreadyStartedIsNeverRetried(t *testing.T) {
	upstream, calls := retryUpstream(t, func(_ int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part\"}}]}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	s := fixture(t, upstream.URL)
	retryConfig(s.config.Load(), "20ms")
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || calls.Load() != 1 || !strings.Contains(got.Body.String(), "part") {
		t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}
}

// A stream that ends before its first byte is retried: nothing reached the
// client, which receives one clean stream.
func TestStreamEndedBeforeFirstByteIsRetried(t *testing.T) {
	upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			w.WriteHeader(200)
			return
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"whole\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	s := fixture(t, upstream.URL)
	retryConfig(s.config.Load(), "20ms")
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || calls.Load() != 2 || !strings.Contains(got.Body.String(), "whole") || strings.Count(got.Body.String(), "[DONE]") != 1 {
		t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}
	// Without a policy the same empty stream is relayed as it was.
	calls.Store(0)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Retry = nil })
	if got := retryCall(s, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`); calls.Load() != 1 || got.Code != 200 || strings.Contains(got.Body.String(), "whole") {
		t.Fatalf("no policy: status=%d calls=%d", got.Code, calls.Load())
	}
}

// Native Responses: a stateless request is retried; one that continues or
// creates provider state gets exactly one send.
func TestResponsesStatefulNeverRetried(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		calls       int64
	}{
		{"stateless", ``, 2},
		{"store true", `,"store":true`, 2},
		{"function tool", `,"tools":[{"type":"function","name":"f","parameters":{}}]`, 2},
		{"previous response", `,"previous_response_id":"resp_1"`, 1},
		{"conversation", `,"conversation":"conv_1"`, 1},
		{"prompt", `,"prompt":{"id":"pmpt_1"}`, 1},
		{"hosted tool", `,"tools":[{"type":"code_interpreter","container":{"type":"auto"}}]`, 1},
		{"stored file", `,"input":[{"role":"user","content":[{"type":"input_file","file_id":"file_1"}]}]`, 1},
		{"reasoning by id", `,"input":[{"type":"reasoning","id":"rs_1","summary":[]}]`, 1},
		{"reasoning carried", `,"input":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"}]`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, _ *http.Request) {
				if n == 1 {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_2","object":"response","status":"completed","output":[]}`)
			})
			s := fixture(t, upstream.URL+"/v1")
			c := s.config.Load()
			c.Features["openai_responses"] = true
			c.Models[0].Capabilities = []string{"responses"}
			retryConfig(c, "20ms")
			body := `{"model":"public","input":"x"` + tc.extra + `}`
			if strings.Contains(tc.extra, `"input"`) {
				body = `{"model":"public"` + tc.extra + `}`
			}
			got := retryCall(s, "/v1/responses", body)
			want := 200
			if tc.calls == 1 {
				want = 503
			}
			if got.Code != want || calls.Load() != tc.calls {
				t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
			}
		})
	}
}

// Native Messages: retried like chat, except with a container or remote MCP
// servers, which act at the provider.
func TestMessagesRetryAndProviderSideState(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		calls       int64
	}{
		{"plain", ``, 2},
		{"client tool", `,"tools":[{"name":"f","input_schema":{"type":"object"}}]`, 2},
		{"mcp servers", `,"mcp_servers":[{"type":"url","url":"https://mcp.invalid","name":"x"}]`, 1},
		{"server tool", `,"tools":[{"type":"web_search_20250305","name":"web_search"}]`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					w.WriteHeader(503)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
			})
			s := fixture(t, upstream.URL+"/v1")
			c := s.config.Load()
			c.Features["anthropic_messages"] = true
			c.Providers[0].Protocol = "anthropic"
			c.Models[0].Capabilities = []string{"messages"}
			retryConfig(c, "20ms")
			got := retryCall(s, "/v1/messages", `{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]`+tc.extra+`}`)
			want := 200
			if tc.calls == 1 {
				want = 503
			}
			if got.Code != want || calls.Load() != tc.calls {
				t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
			}
		})
	}
}

// A stream clock that fired means the provider accepted the request and was
// still generating: the send is not repeated (that would pay twice).
func TestFirstByteTimeoutIsNotRetried(t *testing.T) {
	upstream, calls := retryUpstream(t, func(_ int64, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	retryConfig(c, "20ms")
	c.Features["stream_timeouts"] = true
	c.Models[0].StreamTimeouts = &config.StreamTimeouts{FirstByte: "100ms"}
	got := retryCall(s, "/v1/chat/completions", `{"model":"public","stream":true,"messages":[{"role":"user","content":"x"}]}`)
	if calls.Load() != 1 || got.Code != 504 {
		t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}
}

// Messages translated through the chat pipeline (an OpenAI target) follow
// the same retry policy as chat.
func TestTranslatedMessagesRetry(t *testing.T) {
	upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.WriteHeader(503)
			return
		}
		retryOK(n, w, r)
	})
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["anthropic_messages"] = true
	c.Models[0].Capabilities = []string{"messages"}
	retryConfig(c, "20ms")
	got := retryCall(s, "/v1/messages", `{"model":"public","max_tokens":5,"messages":[{"role":"user","content":"x"}]}`)
	if got.Code != 200 || calls.Load() != 2 || got.Header().Get("X-Gateway-Translation") != "messages>chat" {
		t.Fatalf("status=%d calls=%d %v %s", got.Code, calls.Load(), got.Header(), got.Body.String())
	}
}

// Native Responses streams are held until their first byte under a policy:
// an empty stream is retried, a started one is relayed.
func TestNativeResponsesStreamBeforeFirstByteRetried(t *testing.T) {
	upstream, calls := retryUpstream(t, func(n int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			w.WriteHeader(200)
			return
		}
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_2\",\"status\":\"completed\",\"output\":[]}}\n\n")
	})
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["openai_responses"] = true
	c.Models[0].Capabilities = []string{"responses"}
	retryConfig(c, "20ms")
	got := retryCall(s, "/v1/responses", `{"model":"public","input":"x","stream":true}`)
	if got.Code != 200 || calls.Load() != 2 || !strings.Contains(got.Body.String(), "response.completed") {
		t.Fatalf("status=%d calls=%d %s", got.Code, calls.Load(), got.Body.String())
	}
}
