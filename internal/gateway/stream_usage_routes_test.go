package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestStreamUsageNativeRoutesPersistReportedOrMissingWithPostgres(t *testing.T) {
	for _, test := range []struct {
		fixture, capability, protocol, path, body string
		input, output                             int64
	}{
		{"chat", "chat", "openai", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"synthetic-private-request"}],"stream":true,"stream_options":{"include_usage":true}}`, 12, 7},
		{"responses", "responses", "openai", "/v1/responses", `{"model":"public","input":"synthetic-private-request","stream":true,"store":false}`, 3, 9},
		{"messages", "messages", "anthropic", "/v1/messages", `{"model":"public","max_tokens":32,"messages":[{"role":"user","content":"synthetic-private-request"}],"stream":true}`, 11, 5},
		{"gemini", "generate_content", "gemini", "/v1beta/models/public:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"synthetic-private-request"}]}]}`, 8, 6},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			data := streamFixture(t, test.fixture)
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("request body changed")
				}
				if test.capability == "chat" && string(body["stream_options"]) != `{"include_usage":true}` {
					t.Error("stream options changed")
				}
				if r.Header.Get("X-Request-Id") == "" || r.Header.Get("traceparent") == "" {
					t.Error("correlation missing upstream")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// Force chunk boundaries through JSON, unicode and tool argument fragments.
				for offset := 0; offset < len(data); offset += 7 {
					end := offset + 7
					if end > len(data) {
						end = len(data)
					}
					w.Write(data[offset:end])
					http.NewResponseController(w).Flush()
				}
			}))
			defer upstream.Close()
			s, _ := adminFixture(t)
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Providers[0].Protocol = test.protocol
			c.Providers[0].BaseURL = upstream.URL + "/v1"
			c.Models[0].Capabilities = []string{test.capability}
			c.Features[config.InferenceCapabilityFlags[test.capability]] = true
			// A stream observer failure must not fall back after bytes have been sent.
			c.Models[0].Targets = append(c.Models[0].Targets, c.Models[0].Targets[0])
			var logs bytes.Buffer
			s.log = slog.New(slog.NewJSONHandler(&logs, nil))
			for _, enabled := range []bool{false, true} {
				c.Features["stream_usage"] = enabled
				id := fmt.Sprintf("stream-%s-%t", test.fixture, enabled)
				request := httptest.NewRequest("POST", test.path, strings.NewReader(test.body))
				request.Header.Set("Authorization", "Bearer "+testToken)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Request-Id", id)
				recorder := httptest.NewRecorder()
				s.Handler().ServeHTTP(recorder, request)
				if recorder.Code != 200 || !bytes.Equal(recorder.Body.Bytes(), data) {
					t.Fatalf("native route changed SSE: %d", recorder.Code)
				}
				event, err := db.Request(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				if enabled {
					if event.InputTokens == nil || event.OutputTokens == nil || *event.InputTokens != test.input || *event.OutputTokens != test.output {
						t.Fatalf("reported counters not persisted: %+v", event)
					}
				} else if event.InputTokens != nil || event.OutputTokens != nil {
					t.Fatal("flag disabled but counters persisted")
				}
				if event.RequestID != id || event.TraceID == "" || !strings.Contains(logs.String(), id) {
					t.Fatal("stored journey correlation missing")
				}
			}
			if calls.Load() != 2 {
				t.Fatal("stream caused an additional upstream attempt")
			}
			for _, secret := range []string{testToken, "synthetic-private-request", "synthetic-private", "São Paulo"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("stream/request content leaked to logs: %s", secret)
				}
			}
		})
	}
}

func TestStreamUsageIncompleteRouteNeverRetriesOrRecordsPartialWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	var calls atomic.Int32
	data := strings.TrimSuffix(string(streamFixture(t, "chat")), sseEvent("", "[DONE]"))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, data)
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["stream_usage"] = true
	c.Providers[0].BaseURL = upstream.URL
	c.Models[0].Targets = append(c.Models[0].Targets, c.Models[0].Targets[0])
	request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"test"}],"stream":true}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("X-Request-Id", "stream-incomplete-route")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, request)
	if recorder.Code != 200 || recorder.Body.String() != data || calls.Load() != 1 {
		t.Fatal("incomplete stream changed or retried")
	}
	event, err := db.Request(context.Background(), "stream-incomplete-route")
	if err != nil {
		t.Fatal(err)
	}
	if event.InputTokens != nil || event.OutputTokens != nil {
		t.Fatal("partial usage recorded as final")
	}
}

func TestStreamUsageCancelledRoutePersistsNoFinalCountersWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseEvent("", `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7}}`))
		http.NewResponseController(w).Flush()
		testwait.Gone(t, r)
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["stream_usage"] = true
	c.Providers[0].BaseURL = upstream.URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"test"}],"stream":true}`)).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("X-Request-Id", "stream-cancelled-route")
	recorder := &streamBlockingWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(recorder, request); close(done) }()
	select {
	case <-recorder.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("stream not forwarded")
	}
	close(recorder.release)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not cancel")
	}
	event, err := db.Request(context.Background(), "stream-cancelled-route")
	if err != nil {
		t.Fatal(err)
	}
	if event.InputTokens != nil || event.OutputTokens != nil {
		t.Fatal("cancelled stream reported final usage")
	}
}
