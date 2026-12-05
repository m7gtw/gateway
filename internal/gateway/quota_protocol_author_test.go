package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestQuotaProtocolAuthorNativeProfilesAndStrictCounterUnits(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c := s.base
	m := &c.Models[0]
	for _, flag := range []string{"quota_native_protocols", "quota_streaming", "quota_embeddings", "stream_usage"} {
		c.Features[flag] = true
	}
	cases := []struct {
		capability, protocol, request, response string
		input, output                           int64
	}{
		{"chat", "openai", `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`, `{"model":"upstream-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`, 2, 1},
		{"messages", "anthropic", `{"model":"public","messages":[{"role":"user","content":"hi"}],"system":"Be concise","max_tokens":8}`, `{"id":"msg_test","type":"message","model":"upstream-model","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`, 2, 1},
		{"generate_content", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}}`, `{"modelVersion":"upstream-model","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`, 2, 1},
		{"embeddings", "openai", `{"model":"public","input":["hi"],"encoding_format":"float"}`, `{"model":"upstream-model","object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`, 2, 0},
	}
	for _, tc := range cases {
		t.Run(tc.capability, func(t *testing.T) {
			c.Providers[0].Protocol = tc.protocol
			a, reason := quotaProfile(c, m, tc.capability, []byte(tc.request))
			if reason != "" || a.InputTokens < 4096 || (tc.capability != "embeddings" && a.OutputTokens != 8) {
				t.Fatal(a, reason)
			}
			u := &usageState{quota: &quotaRequest{profile: tc.capability, reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}}
			observeQuotaResponse(u, []byte(tc.response))
			if !u.quota.responseValid || *u.quota.reportedInput != tc.input || *u.quota.reportedOutput != tc.output {
				t.Fatalf("valid profile lost counts: %+v", u.quota)
			}
			for _, bad := range []string{strings.Replace(tc.response, "upstream-model", "wrong-model", 1), strings.TrimSuffix(tc.response, "}") + `,"error":{}}`, tc.response + `{}`} {
				observeQuotaResponse(u, []byte(bad))
				if u.quota.responseValid {
					t.Fatal("ambiguous refund", bad)
				}
			}
		})
	}
	c.Providers[0].Protocol = "gemini"
	// An image is counted, never priced as text: the reservation adds the
	// rate's per-image ceiling, or refuses without one.
	if a, reason := quotaProfile(c, m, "generate_content", []byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"`+encodedImage(t, "png", 64, 64)+`"}}]}],"generationConfig":{"maxOutputTokens":8}}`)); reason != "" || a.Images != 1 {
		t.Fatal("image not counted for its ceiling", reason)
	}
	if _, reason := quotaProfile(c, m, "generate_content", []byte(`{"contents":[{"parts":[{"inlineData":{"mimeType":"video/mp4","data":"xxx"}}]}],"generationConfig":{"maxOutputTokens":8}}`)); reason == "" {
		t.Fatal("video priced as text")
	}
}
func TestQuotaProtocolAuthorSSEExactBytesAndUnknownBoundaries(t *testing.T) {
	cases := []struct{ profile, stream string }{
		{"chat", sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"Olá"},"finish_reason":"stop"}],"usage":null}`) + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`) + sseEvent("", "[DONE]")},
		// Usage on the finishing chunk, repeated on the usage-only chunk.
		{"chat", sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"Olá"},"finish_reason":null}]}`) + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`) + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`) + sseEvent("", "[DONE]")},
		{"messages", sseEvent("message_start", `{"type":"message_start","message":{"id":"msg1","type":"message","role":"assistant","model":"upstream-model","content":[],"usage":{"input_tokens":2,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`) + sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) + sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Olá"}}`) + sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`) + sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`) + sseEvent("message_stop", `{"type":"message_stop"}`)},
		{"generate_content", sseEvent("", `{"modelVersion":"upstream-model","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Olá"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}`)},
	}
	for _, tc := range cases {
		t.Run(tc.profile, func(t *testing.T) {
			for _, step := range []int{1, 2, 17, 4096} {
				q := &quotaRequest{profile: tc.profile, reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
				o := newStreamUsageObserver(tc.profile)
				o.quota = &quotaStreamObservation{request: q}
				for i := 0; i < len(tc.stream); i += step {
					end := i + step
					if end > len(tc.stream) {
						end = len(tc.stream)
					}
					o.write([]byte(tc.stream[i:end]))
				}
				result := o.finish("")
				if !q.responseValid || result.Status != "reported" || *q.reportedInput != 2 || *q.reportedOutput != 1 {
					t.Fatalf("step=%d: %+v %+v", step, result, q)
				}
			}
			for _, bad := range []string{strings.Replace(tc.stream, "upstream-model", "wrong-model", 1), tc.stream[:len(tc.stream)-2], tc.stream + sseEvent("", `{"error":{"message":"fail"}}`)} {
				q := &quotaRequest{profile: tc.profile, reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
				recorder := httptest.NewRecorder()
				copyStreamWithUsage(context.Background(), recorder, strings.NewReader(bad), tc.profile, nil, q)
				if q.responseValid || recorder.Body.String() != bad {
					t.Fatal("unsafe refund or changed SSE bytes")
				}
			}
		})
	}
}
func TestQuotaProtocolAuthorRoutesSettleAndPreserveCorrelationPostgres(t *testing.T) {
	for _, testCase := range []string{"messages", "generate_content", "embeddings", "chat", "messages_stream", "generate_content_stream"} {
		t.Run(testCase, func(t *testing.T) {
			capability := strings.TrimSuffix(testCase, "_stream")
			streaming := strings.HasSuffix(testCase, "_stream")
			db, url := isolatedPostgresStore(t)
			path, protocol, request, response := "/v1/messages", "anthropic", `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`, `{"id":"msg_test","type":"message","model":"upstream-model","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1,"speed":"standard"}}`
			switch capability {
			case "generate_content":
				path, protocol, request, response = "/v1beta/models/public:generateContent", "gemini", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}}`, `{"modelVersion":"upstream-model","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`
			case "embeddings":
				path, protocol, request, response = "/v1/embeddings", "openai", `{"model":"public","input":"hi"}`, `{"model":"upstream-model","object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`
			case "chat":
				path, protocol, request, response = "/v1/chat/completions", "openai", `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`, sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)+sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)+sseEvent("", "[DONE]")
			}
			if streaming {
				if capability == "messages" {
					request = strings.TrimSuffix(request, "}") + `,"stream":true}`
					response = sseEvent("message_start", `{"type":"message_start","message":{"id":"msg1","type":"message","role":"assistant","model":"upstream-model","content":[],"usage":{"input_tokens":2,"output_tokens":0,"speed":"standard"}}}`) + sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1,"speed":"standard"}}`) + sseEvent("message_stop", `{"type":"message_stop"}`)
				} else {
					path = "/v1beta/models/public:streamGenerateContent?alt=sse"
					response = sseEvent("", response)
				}
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
					t.Error("missing correlation")
				}
				w.Header().Set("Content-Type", "application/json")
				if capability == "chat" || streaming {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = w.Write([]byte(response))
			}))
			defer upstream.Close()
			s, _ := adminFixture(t)
			s.base.Providers[0].ID = "provider"
			s.base.Models[0].Targets[0].Provider = "provider"
			s.base.Providers[0].Protocol = protocol
			s.base.Providers[0].BaseURL = upstream.URL + "/v1"
			s.base.Models[0].Capabilities = []string{capability}
			s.base.Models[0].Targets[0].Paths = map[string]string{capability: "/" + capability}
			if capability == "generate_content" {
				s.base.Models[0].Targets[0].Paths = nil
			}
			s.base.Keys[0].Scopes = []string{"route:*"}
			for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage", "quota_native_protocols", "quota_streaming", "quota_embeddings", "stream_usage", "anthropic_messages", "gemini_generate_content", "embeddings"} {
				s.base.Features[flag] = true
			}
			s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_PROTOCOL_DB"
			t.Setenv("TEST_QUOTA_PROTOCOL_DB", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_limit", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: s.base.Providers[0].ID, Model: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "protocol_v1"}}}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(context.Background()); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(request))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, req)
			if got.Code != 200 || got.Body.String() != response {
				t.Fatalf("status=%d %s", got.Code, got.Body.String())
			}
			ledger, err := db.QuotaLedger(context.Background(), 10, 0)
			if err != nil || len(ledger) != 1 || ledger[0].State != "settled" || ledger[0].InputTokens == nil || *ledger[0].InputTokens != 2 {
				t.Fatalf("ledger=%+v %v", ledger, err)
			}
			if capability == "messages" {
				proof, fingerprint, err := db.QuotaMeasurement(context.Background(), ledger[0].ID)
				want := store.QuotaMeasurement{ID: ledger[0].ID, ProviderID: "provider", UpstreamModel: "upstream-model", ResponseModel: "upstream-model", Connection: config.QuotaConnection(s.base.Providers[0]), InputTokens: 2, OutputTokens: 1}
				canonical, _ := json.Marshal(want)
				sum := sha256.Sum256(canonical)
				if err != nil || !reflect.DeepEqual(proof, want) || fingerprint != hex.EncodeToString(sum[:]) || ledger[0].ActualUSD == nil || *ledger[0].ActualUSD != "0.000003" {
					t.Fatalf("standard speed changed proof or charge: %+v fingerprint=%q err=%v", proof, fingerprint, err)
				}
			}
			encoded, _ := json.Marshal(ledger)
			if strings.Contains(string(encoded), "hi") || strings.Contains(string(encoded), "Bearer") {
				t.Fatal("payload leaked")
			}
		})
	}
}

func TestQuotaChatStreamRefusesRunningOrConflictingUsage(t *testing.T) {
	chunk := func(choices, usage string) string {
		return sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"upstream-model","choices":`+choices+`,"usage":`+usage+`}`)
	}
	text := `[{"index":0,"delta":{"content":"Olá"},"finish_reason":null}]`
	stop := `[{"index":0,"delta":{},"finish_reason":"stop"}]`
	for name, stream := range map[string]string{
		"usage before the finish":    chunk(text, `{"prompt_tokens":2,"completion_tokens":1}`) + chunk(stop, "null") + chunk("[]", `{"prompt_tokens":2,"completion_tokens":1}`),
		"repeated usage disagrees":   chunk(text, "null") + chunk(stop, `{"prompt_tokens":2,"completion_tokens":1}`) + chunk("[]", `{"prompt_tokens":2,"completion_tokens":5}`),
		"two choices carrying usage": chunk(text, "null") + chunk(`[{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{},"finish_reason":"stop"}]`, `{"prompt_tokens":2,"completion_tokens":1}`),
	} {
		q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: "upstream-model"}}
		o := newStreamUsageObserver("chat")
		o.quota = &quotaStreamObservation{request: q}
		o.write([]byte(stream + sseEvent("", "[DONE]")))
		// The analytics count may accept n>1 choices; the quota settles only
		// a single choice, so it must refuse every case here.
		if o.finish(""); q.responseValid {
			t.Errorf("%s: quota accepted the usage", name)
		}
	}
}
