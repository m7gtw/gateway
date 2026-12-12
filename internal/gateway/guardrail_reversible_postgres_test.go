package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// TestReversibleMaskFlagKeepsTheUsageRecordPostgres is the data-integrity
// evidence of guardrail_reversible_masking: the flag decides whether a mask
// may be reversible, and a request under one records the same usage row
// (the 11 input and 7 output tokens the upstream reported) as the same
// request under the configuration the flag off allows. Only the guardrail
// outcome, the text sent and the answer the client reads differ.
func TestReversibleMaskFlagKeepsTheUsageRecordPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"to [EMAIL_1]"}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	s.SetStore(db, 0)
	t.Setenv("TEST_REVERSIBLE_MASK_DATABASE_URL", url)
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_REVERSIBLE_MASK_DATABASE_URL"
	c.Features["usage_analytics"], c.Features["guardrails"], c.Features["guardrail_tool_calls"] = true, true, true
	send := func(id string, on bool) (int, string, string) {
		c.Features[config.ReversibleMaskFlag] = on
		c.Guardrails = nil
		if on {
			c.Guardrails = []config.Guardrail{reversiblePII()}
		}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"Write to `+anaEmail+`"}]}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code, w.Header().Get("X-Gateway-Guardrails"), w.Body.String()
	}
	if code, header, body := send("reversiblemask-on", true); code != 200 || header != "pii=1" || !strings.Contains(body, "to "+anaEmail) {
		t.Fatalf("flag on: %d %q %s", code, header, body)
	}
	if code, header, body := send("reversiblemask-off", false); code != 200 || header != "" || !strings.Contains(body, "to [EMAIL_1]") {
		t.Fatalf("flag off: %d %q %s", code, header, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows := map[string]string{}
	waitFor(t, "both usage rows", func() bool {
		q, err := conn.Query(ctx, `SELECT request_id, model||'/'||coalesce(input_tokens,-1)::text||'/'||coalesce(output_tokens,-1)::text FROM gateway_usage_events WHERE request_id LIKE 'reversiblemask-%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		for q.Next() {
			var id, v string
			_ = q.Scan(&id, &v)
			rows[id] = v
		}
		return len(rows) == 2
	})
	if rows["reversiblemask-on"] != "public/11/7" || rows["reversiblemask-off"] != rows["reversiblemask-on"] {
		t.Fatalf("usage rows %v", rows)
	}
}

// What the gateway keeps of a request under a reversible mask holds the
// placeholder, never the value: the sent view and the answer of its content
// capture (a JSON answer and a streamed one), its logs and its request log
// row. The client still reads its own value. Only the received view, which
// stores what the client sent, holds it.
func TestReversibleMaskStaysOutOfContentCapturePostgres(t *testing.T) {
	lab := newContentLabWith(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), anaEmail) {
			t.Errorf("the provider received the value: %s", raw)
		}
		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, part := range []string{"Sent to [EMA", "IL_1] today"} {
				_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"` + part + `"}}]}` + "\n\n"))
				w.(http.Flusher).Flush()
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"Sent to [EMAIL_1] today"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`))
	})
	s := lab.s
	editLiveConfig(s, func(c *config.Config) {
		c.Features["guardrails"], c.Features["guardrail_tool_calls"], c.Features[config.ReversibleMaskFlag], c.Features["content_capture_evaluation"] = true, true, true, true
		c.Guardrails = []config.Guardrail{reversiblePII()}
	})
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","retention_days":7,"request_view":"both"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for id, stream := range map[string]string{"rev-json": "", "rev-stream": `"stream":true,`} {
		w := lab.chat(t, lab.keyA, id, `{"model":"public",`+stream+`"messages":[{"role":"user","content":"Write to `+anaEmail+`"}]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), anaEmail) || strings.Contains(w.Body.String(), "EMAIL_1") {
			t.Fatalf("%s: the client did not get its value: %d %s", id, w.Code, w.Body)
		}
		var list struct {
			Data []struct{ ID string }
		}
		waitFor(t, "the capture of "+id, func() bool {
			return json.Unmarshal(adminGet(s, "/api/v1/admin/content-captures?request_id="+id, lab.admin).Body.Bytes(), &list) == nil && len(list.Data) == 1
		})
		// The bootstrap token reads the sent view and the answer, never the
		// received view: nothing it is shown holds the value.
		reveal := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+list.Data[0].ID+"/reveal", lab.admin, lab.csrf, "")
		if got := reveal.Body.String(); reveal.Code != 200 || strings.Contains(got, anaEmail) || !strings.Contains(got, "Write to [EMAIL_1]") || !strings.Contains(got, "Sent to [EMAIL_1] today") || !strings.Contains(got, `"withheld":["received"]`) {
			t.Errorf("%s: reveal %d %s", id, reveal.Code, got)
		}
		if w := adminGet(s, "/api/v1/admin/logs?request_id="+id, lab.admin); strings.Contains(w.Body.String(), anaEmail) {
			t.Errorf("%s: the value is in the request log", id)
		}
	}
	if strings.Contains(lab.logs.text(), anaEmail) {
		t.Error("the value was logged")
	}
}
