package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// TestGuardrailToolCallsFlagKeepsTheUsageRecordPostgres is the data-integrity
// evidence of guardrail_tool_calls: a chat answer whose tool call carries a
// secret is blocked with the flag on and passed with it off, and both
// requests record the same usage row (the 11 input and 7 output tokens the
// upstream reported). Only the guardrail outcome differs.
func TestGuardrailToolCallsFlagKeepsTheUsageRecordPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	lab := newToolLab(t)
	lab.s.SetStore(db, 0)
	t.Setenv("TEST_TOOL_CALLS_DATABASE_URL", url)
	lab.c.Storage.DatabaseURLEnv = "TEST_TOOL_CALLS_DATABASE_URL"
	lab.c.Features["usage_analytics"] = true
	lab.rails(t, config.Guardrail{ID: "keys", Name: "Keys", Mode: "block", Detectors: []string{"secret_key"}, Stages: []string{"output"}})
	api := toolAPIs()["chat"]
	lab.answer.Store(strings.Replace(api.answer, "%s", fakeSecret(), 1))
	send := func(id string, on bool) int {
		lab.c.Features["guardrail_tool_calls"] = on
		r := httptest.NewRequest("POST", api.path, strings.NewReader(api.request))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		w := httptest.NewRecorder()
		lab.s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if on, off := send("toolcalls-on", true), send("toolcalls-off", false); on != 502 || off != 200 {
		t.Fatalf("flag on answered %d, off %d", on, off)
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
		q, err := conn.Query(ctx, `SELECT request_id, model||'/'||coalesce(input_tokens,-1)::text||'/'||coalesce(output_tokens,-1)::text FROM gateway_usage_events WHERE request_id LIKE 'toolcalls-%'`)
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
	if rows["toolcalls-on"] != "public/11/7" || rows["toolcalls-off"] != rows["toolcalls-on"] {
		t.Fatalf("usage rows %v", rows)
	}
}
