package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestStageCountersAreExactUnderConcurrency(t *testing.T) {
	var c stageCounters
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.add(stageReceived)
				if j%2 == 0 {
					c.add(stageAuthenticated)
				}
			}
		}()
	}
	wg.Wait()
	got := c.take()
	if got["received"] != 64000 || got["authenticated"] != 32000 || len(got) != 2 {
		t.Fatalf("counts %v", got)
	}
	// A failed flush puts its counts back for the next one.
	c.add(stageReceived)
	c.restore(got)
	if again := c.take(); again["received"] != 64001 || again["authenticated"] != 32000 {
		t.Fatalf("restored counts %v", again)
	}
	if empty := c.take(); len(empty) != 0 {
		t.Fatalf("counts after take %v", empty)
	}
}

// Every inference request is counted at the stages it reached, refusals
// before persistence included; the API sums the flushed minutes.
func TestStageDenominatorsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "chat") {
			_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`))
		}
	}))
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL)
	editLiveConfig(s, func(c *config.Config) {
		c.Features["stage_denominators"] = true
	})
	chat := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	// Two answered, one without a credential, one with a wrong one, one for
	// a model the key may not use: five received, three authenticated,
	// two admitted, responded and persisted.
	for _, tc := range []struct{ token, body string }{
		{testToken, chat}, {testToken, chat}, {"", chat}, {"gw_wrong_token_with_enough_entropy_here", chat},
		{testToken, strings.Replace(chat, "public", "forbidden-model", 1)},
	} {
		_ = call(s, "POST", "/v1/chat/completions", tc.token, tc.body)
	}
	// Admin and health routes are not inference requests.
	_ = adminGet(s, "/api/admin/config", admin)
	ctx := context.Background()
	s.flushStages(ctx)
	got := adminGet(s, "/api/v1/admin/analytics/stages", admin)
	var report struct {
		Stages []struct {
			Stage    string   `json:"stage"`
			Count    int64    `json:"count"`
			Coverage *float64 `json:"coverage"`
		} `json:"stages"`
		FlushSeconds int `json:"flush_seconds"`
	}
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &report) != nil {
		t.Fatal(got.Code, got.Body.String())
	}
	counts := map[string]int64{}
	for _, s := range report.Stages {
		counts[s.Stage] = s.Count
	}
	want := map[string]int64{"received": 5, "authenticated": 3, "admitted": 2, "responded": 2, "persisted": 2, "valued": 0, "reconciled": 0}
	for stage, n := range want {
		if counts[stage] != n {
			t.Fatalf("stage %s: %d, want %d (%v)", stage, counts[stage], n, counts)
		}
	}
	if report.Stages[0].Coverage == nil || *report.Stages[0].Coverage != 1 || report.FlushSeconds != 15 {
		t.Fatalf("coverage %+v", report)
	}
	// A second flush adds to the same minute; nothing pending adds nothing.
	_ = call(s, "POST", "/v1/chat/completions", "", chat)
	s.flushStages(ctx)
	s.flushStages(ctx)
	got = adminGet(s, "/api/v1/admin/analytics/stages", admin)
	if !strings.Contains(got.Body.String(), `{"stage":"received","count":6,`) {
		t.Fatal("second flush", got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/analytics/stages?from=2026-01-01T00:00:00Z&to=2026-03-01T00:00:00Z", admin); got.Code != 400 {
		t.Fatal("range over 31 days", got.Code)
	}
	// With the flag off, nothing is counted and the API is absent.
	editLiveConfig(s, func(c *config.Config) {
		c.Features["stage_denominators"] = false
	})
	_ = call(s, "POST", "/v1/chat/completions", "", chat)
	if pending := s.stages.take(); len(pending) != 0 {
		t.Fatal("counted with the flag off", pending)
	}
	if got := adminGet(s, "/api/v1/admin/analytics/stages", admin); got.Code != 404 {
		t.Fatal("API with the flag off", got.Code)
	}
}
