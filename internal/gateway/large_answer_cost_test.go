package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// largeAnswerRoutes are the buffered JSON routes priced by the answer's
// usage: each answer reports 9 input and 4 output tokens (embeddings: 9
// input) beside filler text or vector of the size asked.
var largeAnswerRoutes = []struct {
	capability, protocol, flag, path, body, cost string
	answer                                       func(filler string) (usage, rest string)
}{
	// 9 input tokens at 1 USD and 4 output tokens at 2 USD per million.
	{"chat", "openai", "chat_completions", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, "0.000017", func(f string) (string, string) {
		return `"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}`, `"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"` + f + `"},"finish_reason":"stop"}]`
	}},
	{"responses", "openai", "openai_responses", "/v1/responses", `{"model":"public","input":"hi","store":false}`, "0.000017", func(f string) (string, string) {
		return `"usage":{"input_tokens":9,"output_tokens":4,"total_tokens":13}`, `"id":"resp_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"` + f + `","annotations":[]}]}]`
	}},
	{"messages", "anthropic", "anthropic_messages", "/v1/messages", `{"model":"public","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, "0.000017", func(f string) (string, string) {
		return `"usage":{"input_tokens":9,"output_tokens":4}`, `"id":"msg_1","type":"message","role":"assistant","model":"upstream-model","content":[{"type":"text","text":"` + f + `"}],"stop_reason":"end_turn"`
	}},
	{"generate_content", "gemini", "gemini_generate_content", "/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "0.000017", func(f string) (string, string) {
		return `"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4,"totalTokenCount":13}`, `"candidates":[{"content":{"role":"model","parts":[{"text":"` + f + `"}]},"finishReason":"STOP"}],"modelVersion":"upstream-model"`
	}},
	{"embeddings", "openai", "embeddings", "/v1/embeddings", `{"model":"public","input":"hi"}`, "0.000009", func(f string) (string, string) {
		return `"usage":{"prompt_tokens":9,"total_tokens":9}`, `"object":"list","model":"upstream-model","data":[{"object":"embedding","index":0,"embedding":[` + strings.Repeat("0.25,", len(f)/5) + `0.5]}]`
	}},
}

// largeAnswerFixture is a priced gateway in front of an upstream that
// answers one route with about size bytes, the usage member first or last.
func largeAnswerFixture(t *testing.T, route int, size int, usageFirst bool) *Server {
	t.Helper()
	tc := largeAnswerRoutes[route]
	usage, rest := tc.answer(strings.Repeat("lorem ipsum ", size/12))
	answer := "{" + rest + "," + usage + "}"
	if usageFirst {
		answer = "{" + usage + "," + rest + "}"
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(upstream.Close)
	s := pricedFixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features[tc.flag] = true
	c.Providers[0].Protocol = tc.protocol
	if tc.protocol == "anthropic" {
		c.Providers[0].APIVersion = "2023-06-01"
	}
	c.Models[0].Capabilities = []string{tc.capability}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	return s
}

// A buffered answer longer than the 64 KiB the usage observer used to keep
// is valued like a short one: its cost follows it as the trailer, wherever
// the provider put the usage member.
func TestLargeBufferedAnswerKeepsItsCost(t *testing.T) {
	for route, tc := range largeAnswerRoutes {
		for _, size := range []int{1 << 10, 200 << 10, 3 << 20} {
			for _, usageFirst := range []bool{true, false} {
				gateway := httptest.NewServer(largeAnswerFixture(t, route, size, usageFirst).Handler())
				req, _ := http.NewRequest("POST", gateway.URL+tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+testToken)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				gateway.Close()
				if resp.StatusCode != 200 || len(raw) < size {
					t.Fatalf("%s %d usageFirst=%v: %d, %d bytes: %.200s", tc.capability, size, usageFirst, resp.StatusCode, len(raw), raw)
				}
				if got := resp.Trailer.Get(costHeader) + resp.Header.Get(costHeader); got != tc.cost {
					t.Errorf("%s %d bytes usageFirst=%v: cost %q, want %q", tc.capability, size, usageFirst, got, tc.cost)
				}
			}
		}
	}
}

// The usage ledger records the tokens and the known cost of a large
// buffered answer, the same values as for a short one: before, the
// row was written with no tokens and an unknown valuation.
func TestLargeBufferedAnswerIsRecordedValuedPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for route, tc := range largeAnswerRoutes {
		for _, size := range []int{1 << 10, 200 << 10, 6 << 20} {
			s := largeAnswerFixture(t, route, size, false)
			s.SetStore(db, 0)
			s.config.Load().Features["usage_analytics"] = true
			id := fmt.Sprintf("large-answer-%s-%d", tc.capability, size)
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Request-Id", id)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != 200 || w.Body.Len() < size {
				t.Fatalf("%s: %d, %d bytes", id, w.Code, w.Body.Len())
			}
			var input, output *int64
			var state, reason string
			var amount *string
			if err := conn.QueryRow(ctx, `SELECT e.input_tokens,e.output_tokens,v.state,v.reason,trim(trailing '0' from v.amount_usd::text) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1`, id).Scan(&input, &output, &state, &reason, &amount); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			wantOutput := int64(4)
			if tc.capability == "embeddings" {
				wantOutput = 0
			}
			if input == nil || *input != 9 || output == nil || *output != wantOutput || state != "known" || amount == nil || *amount != tc.cost {
				t.Errorf("%s: input %v output %v valuation %s (%s) amount %v, want 9, %d, known, %s", id, shown(input), shown(output), state, reason, shown(amount), wantOutput, tc.cost)
			}
		}
	}
}

func shown[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// longResponsesStream is a native Responses stream in the provider's shape
// whose answer is about size bytes: the text arrives in deltas, and the
// done events and the terminal event each repeat it whole.
func longResponsesStream(size int) string {
	delta := strings.Repeat("lorem ipsum ", 100)
	var b strings.Builder
	event := func(kind, rest string) {
		b.WriteString("event: " + kind + "\ndata: {\"type\":\"" + kind + "\"," + rest + "}\n\n")
	}
	head := `"id":"resp_1","object":"response","created_at":1,"model":"upstream-model","store":false`
	event("response.created", `"sequence_number":0,"response":{`+head+`,"status":"in_progress","output":[],"usage":null}`)
	event("response.output_item.added", `"sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}`)
	event("response.content_part.added", `"sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}`)
	n := size / len(delta)
	for i := 0; i < n; i++ {
		event("response.output_text.delta", `"sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"`+delta+`"`)
	}
	text := strings.Repeat(delta, n)
	part := `{"type":"output_text","text":"` + text + `","annotations":[]}`
	item := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[` + part + `]}`
	event("response.output_text.done", `"sequence_number":4,"item_id":"msg_1","output_index":0,"content_index":0,"text":"`+text+`"`)
	event("response.content_part.done", `"sequence_number":5,"item_id":"msg_1","output_index":0,"content_index":0,"part":`+part)
	event("response.output_item.done", `"sequence_number":6,"output_index":0,"item":`+item)
	event("response.completed", `"sequence_number":7,"response":{`+head+`,"status":"completed","output":[`+item+`],"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":0},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":13}}`)
	return b.String()
}

// A long native Responses stream ends with a terminal event that repeats
// the whole output, megabytes above the bound of one observed event. The
// stream is still measured: its cost follows as the trailer and the ledger
// records its tokens and a known cost, with and without durable usage.
// A short stream is the control.
func TestLongResponsesStreamIsMeasuredAndValuedPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, durable := range []bool{false, true} {
		for _, size := range []int{2 << 10, 3 << 20} {
			stream := longResponsesStream(size)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, stream)
			}))
			s := pricedFixture(t, upstream.URL+"/v1")
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["openai_responses"], c.Features["usage_analytics"], c.Features["durable_usage"] = true, true, durable
			c.Models[0].Capabilities = []string{"responses"}
			c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
			gateway := httptest.NewServer(s.Handler())
			id := fmt.Sprintf("large-answer-stream-%v-%d", durable, size)
			req, _ := http.NewRequest("POST", gateway.URL+"/v1/responses", strings.NewReader(`{"model":"public","input":"hi","store":false,"stream":true}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Request-Id", id)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			gateway.Close()
			upstream.Close()
			if resp.StatusCode != 200 || string(raw) != stream {
				t.Fatalf("%s: %d, %d of %d bytes relayed", id, resp.StatusCode, len(raw), len(stream))
			}
			if got := resp.Trailer.Get(costHeader); got != "0.000017" {
				t.Errorf("%s: cost trailer %q", id, got)
			}
			var input, output *int64
			var state, reason string
			var amount *string
			if err := conn.QueryRow(ctx, `SELECT e.input_tokens,e.output_tokens,v.state,v.reason,trim(trailing '0' from v.amount_usd::text) FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.request_id=$1`, id).Scan(&input, &output, &state, &reason, &amount); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			if input == nil || *input != 9 || output == nil || *output != 4 || state != "known" || amount == nil || *amount != "0.000017" {
				t.Errorf("%s: input %v output %v valuation %s (%s) amount %v", id, shown(input), shown(output), state, reason, shown(amount))
			}
		}
	}
}
