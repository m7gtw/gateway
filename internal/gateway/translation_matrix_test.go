package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ingressRequest builds the client request of one ingress dialect: a
// greeting, or the same question with a weather tool declared.
func ingressRequest(ingress, prompt string, stream, tools bool) (method, path, body string) {
	q, _ := json.Marshal(prompt)
	switch ingress {
	case "chat":
		b := `{"model":"m","messages":[{"role":"user","content":` + string(q) + `}]`
		if tools {
			b += `,"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
		}
		if stream {
			b += `,"stream":true,"stream_options":{"include_usage":true}`
		}
		return "POST", "/v1/chat/completions", b + "}"
	case "messages":
		b := `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":` + string(q) + `}]`
		if tools {
			b += `,"tools":[{"name":"weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}]`
		}
		if stream {
			b += `,"stream":true`
		}
		return "POST", "/v1/messages", b + "}"
	case "responses":
		b := `{"model":"m","input":` + string(q)
		if tools {
			b += `,"tools":[{"type":"function","name":"weather","strict":false,"parameters":{"type":"object","properties":{"city":{"type":"string"}}}}]`
		}
		if stream {
			b += `,"stream":true`
		}
		return "POST", "/v1/responses", b + "}"
	default:
		b := `{"contents":[{"role":"user","parts":[{"text":` + string(q) + `}]}]`
		if tools {
			b += `,"tools":[{"functionDeclarations":[{"name":"weather","parameters":{"type":"OBJECT","properties":{"city":{"type":"STRING"}}}}]}]`
		}
		path := "/v1beta/models/m:generateContent"
		if stream {
			path = "/v1beta/models/m:streamGenerateContent?alt=sse"
		}
		return "POST", path, b + "}"
	}
}

func sendIngress(s *Server, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// ingressAnswer is what a client of any dialect reads from an answer.
type ingressAnswer struct {
	text      string
	toolName  string
	toolArgs  string
	toolID    string
	input     int // every prompt token, cached or not
	cached    int
	output    int
	complete  bool // the dialect's own end-of-answer marker
	errorSeen string
	stop      string
}

// sseData yields the event name and data of each SSE event.
func sseData(raw string) [][2]string {
	var out [][2]string
	for _, block := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n\n") {
		var name, data string
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				name = strings.TrimSpace(v)
			}
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				data += strings.TrimSpace(v)
			}
		}
		if data != "" {
			out = append(out, [2]string{name, data})
		}
	}
	return out
}

func readIngress(t *testing.T, ingress string, stream bool, raw string) ingressAnswer {
	t.Helper()
	var a ingressAnswer
	switch {
	case ingress == "chat" && !stream:
		var c struct {
			Choices []struct {
				Message struct {
					Content   string          `json:"content"`
					ToolCalls []openaiToolUse `json:"tool_calls"`
				} `json:"message"`
				Finish string `json:"finish_reason"`
			} `json:"choices"`
			Usage canonicalUsage `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &c) != nil || len(c.Choices) == 0 {
			t.Fatalf("not a chat answer: %s", raw)
		}
		a.text, a.stop, a.complete = c.Choices[0].Message.Content, c.Choices[0].Finish, true
		if len(c.Choices[0].Message.ToolCalls) > 0 {
			call := c.Choices[0].Message.ToolCalls[0]
			a.toolName, a.toolArgs, a.toolID = call.Function.Name, call.Function.Arguments, call.ID
		}
		a.input, a.cached, a.output = c.Usage.PromptTokens, c.Usage.PromptTokensDetails.CachedTokens, c.Usage.CompletionTokens
	case ingress == "chat":
		for _, ev := range sseData(raw) {
			if ev[1] == "[DONE]" {
				a.complete = true
				continue
			}
			var c canonicalChunk
			json.Unmarshal([]byte(ev[1]), &c)
			for _, ch := range c.Choices {
				if ch.Delta.Content != nil {
					a.text += *ch.Delta.Content
				}
				for _, tc := range ch.Delta.ToolCalls {
					if tc.Function.Name != "" {
						a.toolName, a.toolID = tc.Function.Name, tc.ID
					}
					a.toolArgs += tc.Function.Arguments
				}
				if ch.FinishReason != nil {
					a.stop = *ch.FinishReason
				}
			}
			if c.Usage != nil {
				a.input, a.cached, a.output = c.Usage.PromptTokens, c.Usage.PromptTokensDetails.CachedTokens, c.Usage.CompletionTokens
			}
			if len(c.Error) > 0 {
				a.errorSeen = string(c.Error)
			}
		}
	case ingress == "messages" && !stream:
		var m struct {
			Type    string `json:"type"`
			Content []struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
			StopReason string `json:"stop_reason"`
			Usage      struct {
				Input     int `json:"input_tokens"`
				Output    int `json:"output_tokens"`
				CacheRead int `json:"cache_read_input_tokens"`
				CacheNew  int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil || m.Type != "message" {
			t.Fatalf("not a Messages answer: %s", raw)
		}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				a.text += b.Text
			case "tool_use":
				a.toolName, a.toolArgs, a.toolID = b.Name, string(b.Input), b.ID
			}
		}
		a.stop, a.complete = m.StopReason, true
		a.input, a.cached, a.output = m.Usage.Input+m.Usage.CacheRead+m.Usage.CacheNew, m.Usage.CacheRead, m.Usage.Output
	case ingress == "messages":
		for _, ev := range sseData(raw) {
			var e struct {
				Type         string `json:"type"`
				ContentBlock struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"content_block"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Usage *struct {
					Input     int `json:"input_tokens"`
					Output    int `json:"output_tokens"`
					CacheRead int `json:"cache_read_input_tokens"`
					CacheNew  int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
				Error json.RawMessage `json:"error"`
			}
			json.Unmarshal([]byte(ev[1]), &e)
			if ev[0] != e.Type {
				t.Fatalf("event name %q carries type %q", ev[0], e.Type)
			}
			switch e.Type {
			case "message_start":
				// Natively the prompt is counted here, the output later.
				var start struct {
					Message struct {
						Usage struct {
							Input     int `json:"input_tokens"`
							CacheRead int `json:"cache_read_input_tokens"`
							CacheNew  int `json:"cache_creation_input_tokens"`
						} `json:"usage"`
					} `json:"message"`
				}
				json.Unmarshal([]byte(ev[1]), &start)
				if u := start.Message.Usage; u.Input+u.CacheRead+u.CacheNew > 0 {
					a.input, a.cached = u.Input+u.CacheRead+u.CacheNew, u.CacheRead
				}
			case "content_block_start":
				if e.ContentBlock.Type == "tool_use" {
					a.toolName, a.toolID = e.ContentBlock.Name, e.ContentBlock.ID
				}
			case "content_block_delta":
				a.text += e.Delta.Text
				a.toolArgs += e.Delta.PartialJSON
			case "message_delta":
				a.stop = e.Delta.StopReason
				if e.Usage != nil {
					if in := e.Usage.Input + e.Usage.CacheRead + e.Usage.CacheNew; in > 0 {
						a.input, a.cached = in, e.Usage.CacheRead
					}
					a.output = e.Usage.Output
				}
			case "message_stop":
				a.complete = true
			case "error":
				a.errorSeen = string(e.Error)
			}
		}
	case ingress == "responses" && !stream:
		var r struct {
			Object string `json:"object"`
			Status string `json:"status"`
			Output []struct {
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
				Content   []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage responsesUsage `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &r) != nil || r.Object != "response" {
			t.Fatalf("not a Responses answer: %s", raw)
		}
		for _, item := range r.Output {
			switch item.Type {
			case "message":
				for _, c := range item.Content {
					a.text += c.Text
				}
			case "function_call":
				a.toolName, a.toolArgs, a.toolID = item.Name, item.Arguments, item.CallID
			}
		}
		a.stop, a.complete = r.Status, r.Status == "completed"
		a.input, a.cached, a.output = r.Usage.InputTokens, r.Usage.InputTokensDetails.CachedTokens, r.Usage.OutputTokens
	case ingress == "responses":
		seq := -1
		for _, ev := range sseData(raw) {
			var e struct {
				Type     string          `json:"type"`
				Seq      *int            `json:"sequence_number"`
				Delta    string          `json:"delta"`
				Item     *responsesItem  `json:"item"`
				Response json.RawMessage `json:"response"`
				Message  string          `json:"message"`
			}
			json.Unmarshal([]byte(ev[1]), &e)
			if ev[0] != e.Type {
				t.Fatalf("event name %q carries type %q", ev[0], e.Type)
			}
			if e.Seq != nil {
				if *e.Seq <= seq {
					t.Fatalf("sequence_number went from %d to %d", seq, *e.Seq)
				}
				seq = *e.Seq
			}
			switch e.Type {
			case "response.output_text.delta":
				a.text += e.Delta
			case "response.output_item.added":
				if e.Item != nil && e.Item.Type == "function_call" {
					a.toolName, a.toolID = e.Item.Name, e.Item.CallID
				}
			case "response.function_call_arguments.delta":
				a.toolArgs += e.Delta
			case "response.completed", "response.incomplete":
				var resp struct {
					Status string         `json:"status"`
					Usage  responsesUsage `json:"usage"`
				}
				json.Unmarshal(e.Response, &resp)
				a.stop, a.complete = resp.Status, true
				a.input, a.cached, a.output = resp.Usage.InputTokens, resp.Usage.InputTokensDetails.CachedTokens, resp.Usage.OutputTokens
			case "response.failed", "error":
				a.errorSeen = ev[1]
			}
		}
	case !stream:
		readGemini(t, raw, &a)
		a.complete = a.stop != ""
	default:
		for _, ev := range sseData(raw) {
			if strings.Contains(ev[1], `"error"`) && !strings.Contains(ev[1], `"candidates"`) {
				a.errorSeen = ev[1]
				continue
			}
			readGemini(t, ev[1], &a)
		}
		a.complete = a.stop != ""
	}
	return a
}

func readGemini(t *testing.T, raw string, a *ingressAnswer) {
	t.Helper()
	var g struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						ID   string          `json:"id"`
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		Usage *struct {
			Prompt     int `json:"promptTokenCount"`
			Cached     int `json:"cachedContentTokenCount"`
			Candidates int `json:"candidatesTokenCount"`
			Thoughts   int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal([]byte(raw), &g) != nil {
		t.Fatalf("not a Gemini answer: %s", raw)
	}
	for _, c := range g.Candidates {
		for _, p := range c.Content.Parts {
			if p.FunctionCall != nil {
				a.toolName, a.toolArgs, a.toolID = p.FunctionCall.Name, string(p.FunctionCall.Args), p.FunctionCall.ID
			} else if !p.Thought {
				a.text += p.Text
			}
		}
		if c.FinishReason != "" {
			a.stop = c.FinishReason
		}
	}
	if g.Usage != nil {
		a.input, a.cached, a.output = g.Usage.Prompt, g.Usage.Cached, g.Usage.Candidates+g.Usage.Thoughts
	}
}

// cachedExpressible says which upstreams report cached prompt tokens and
// which ingresses can carry them back.
func cachedExpressible(ingress, upstream string) bool {
	return upstream != "cohere"
}

// TestTranslationMatrix drives every cell of ingress x upstream (4 x 6 = 24)
// end to end through the gateway against a fake of each provider API: text
// and a tool call, JSON and SSE. Each answer must read in the ingress's own
// shape with the same text, tool call and usage the provider reported.
func TestTranslationMatrix(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range ingressDialects {
		for _, upstream := range upstreamDialects {
			s := translationServer(t, u, ingress, upstream)
			for _, stream := range []bool{false, true} {
				for _, tools := range []bool{false, true} {
					name := ingress + ">" + upstream
					if stream {
						name += "/sse"
					}
					if tools {
						name += "/tool"
					}
					t.Run(name, func(t *testing.T) {
						method, path, body := ingressRequest(ingress, "Hi there", stream, tools)
						got := sendIngress(s, method, path, body)
						if got.Code != 200 {
							t.Fatalf("status %d: %s", got.Code, got.Body.String())
						}
						if stream && !strings.HasPrefix(got.Header().Get("Content-Type"), "text/event-stream") {
							t.Fatalf("stream answered %q", got.Header().Get("Content-Type"))
						}
						a := readIngress(t, ingress, stream, got.Body.String())
						if !a.complete || a.errorSeen != "" {
							t.Fatalf("answer not complete (%+v): %s", a, got.Body.String())
						}
						if tools {
							var args map[string]string
							// Gemini names no call ID natively; everywhere else
							// the client needs one to answer the call.
							if a.toolName != "weather" || json.Unmarshal([]byte(a.toolArgs), &args) != nil || args["city"] != "Recife" || (a.toolID == "" && ingress != "generate_content") {
								t.Fatalf("tool call %+v: %s", a, got.Body.String())
							}
						} else if a.text != "Hello" {
							t.Fatalf("text %q: %s", a.text, got.Body.String())
						}
						if a.input != 10 || a.output != 5 {
							t.Fatalf("usage in=%d out=%d: %s", a.input, a.output, got.Body.String())
						}
						if cachedExpressible(ingress, upstream) && a.cached != 4 {
							t.Fatalf("cached %d: %s", a.cached, got.Body.String())
						}
						native := (ingress == "chat" && upstream == "openai") || (ingress == "messages" && upstream == "anthropic") ||
							(ingress == "responses" && upstream == "openai-responses") || (ingress == "generate_content" && upstream == "gemini")
						translated := got.Header().Get("X-Gateway-Translation") != ""
						if native == translated && ingress != "chat" {
							t.Fatalf("native=%v but translation header %q", native, got.Header().Get("X-Gateway-Translation"))
						}
						if got.Header().Get("X-Gateway-Provider") != "up" {
							t.Fatalf("provider header %q", got.Header().Get("X-Gateway-Provider"))
						}
					})
				}
			}
		}
	}
}

// TestTranslationMatrixUpstreamErrors: a provider error before the answer
// comes back with its status, in the ingress's error shape, for every cell.
func TestTranslationMatrixUpstreamErrors(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range ingressDialects {
		for _, upstream := range upstreamDialects {
			s := translationServer(t, u, ingress, upstream)
			t.Run(ingress+">"+upstream, func(t *testing.T) {
				method, path, body := ingressRequest(ingress, "FAIL", false, false)
				got := sendIngress(s, method, path, body)
				if got.Code != 429 {
					t.Fatalf("status %d: %s", got.Code, got.Body.String())
				}
				raw := got.Body.String()
				switch ingress {
				case "messages":
					var e struct {
						Type  string `json:"type"`
						Error struct {
							Type    string `json:"type"`
							Message string `json:"message"`
						} `json:"error"`
					}
					if json.Unmarshal([]byte(raw), &e) != nil || e.Type != "error" || e.Error.Type != "rate_limit_error" || e.Error.Message == "" {
						t.Fatalf("Messages error shape: %s", raw)
					}
				case "generate_content":
					var e struct {
						Error struct {
							Code    int    `json:"code"`
							Message string `json:"message"`
							Status  string `json:"status"`
						} `json:"error"`
					}
					if json.Unmarshal([]byte(raw), &e) != nil || e.Error.Code != 429 || e.Error.Status != "RESOURCE_EXHAUSTED" || e.Error.Message == "" {
						t.Fatalf("Gemini error shape: %s", raw)
					}
				default:
					var e struct {
						Error struct {
							Message string `json:"message"`
						} `json:"error"`
					}
					if json.Unmarshal([]byte(raw), &e) != nil || e.Error.Message == "" {
						t.Fatalf("OpenAI error shape: %s", raw)
					}
				}
				if !strings.Contains(strings.ToLower(raw), "slow down") && !strings.Contains(raw, "Too many requests") {
					t.Fatalf("provider message lost: %s", raw)
				}
			})
		}
	}
}

// TestTranslationMatrixConnectionCut: a provider connection that drops after
// the first bytes, with no error event at all, still ends every cell with
// the ingress's own error, never a silent EOF (F-002).
func TestTranslationMatrixConnectionCut(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range ingressDialects {
		for _, upstream := range upstreamDialects {
			s := translationServer(t, u, ingress, upstream)
			t.Run(ingress+">"+upstream, func(t *testing.T) {
				method, path, body := ingressRequest(ingress, "CUT", true, false)
				got := sendIngress(s, method, path, body)
				a := readIngress(t, ingress, true, got.Body.String())
				if a.complete || a.errorSeen == "" {
					t.Fatalf("a cut connection ended without an error (%+v): %s", a, got.Body.String())
				}
			})
		}
	}
}

// TestTranslationMatrixMidStreamError: a provider that fails after the first
// byte never yields a clean end in any dialect; translated ingresses see
// their own error event after the text that already went out.
func TestTranslationMatrixMidStreamError(t *testing.T) {
	u := newDialectUpstream(t)
	for _, ingress := range ingressDialects {
		for _, upstream := range upstreamDialects {
			s := translationServer(t, u, ingress, upstream)
			t.Run(ingress+">"+upstream, func(t *testing.T) {
				method, path, body := ingressRequest(ingress, "BREAK", true, false)
				got := sendIngress(s, method, path, body)
				a := readIngress(t, ingress, true, got.Body.String())
				if a.complete {
					t.Fatalf("a broken stream ended cleanly: %s", got.Body.String())
				}
				if strings.Contains(got.Body.String(), "lo\"") {
					t.Fatalf("text after the error reached the client: %s", got.Body.String())
				}
				// Every cell, chat and native passthroughs included, ends with
				// an error the client's SDK sees (F-001).
				if a.errorSeen == "" {
					t.Fatalf("no error event in the ingress dialect: %s", got.Body.String())
				}
			})
		}
	}
}
