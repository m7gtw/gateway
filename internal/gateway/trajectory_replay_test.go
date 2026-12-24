package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/realcall"
)

// TestTrajectoryRealReplay replays a coding-agent session through a
// trajectory router over two real models, to check the strategy end to end
// against a provider. Replayed from its recording; live (package realcall)
// nine calls of at most 160 output tokens. It prints one line per turn
// (served model, tokens, cached tokens) and nothing of the key.
func TestTrajectoryRealReplay(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.002", Record: true, Covers: []string{"openai"}})
	rc.SetKeyEnv("OPENAI_API_KEY")
	models := []string{"gpt-4o-mini-2024-07-18", "gpt-4.1-mini-2025-04-14"}
	surfaces := []string{"chat", "messages"}
	c := &config.Config{Version: 1,
		Features:  map[string]bool{"chat_completions": true, "anthropic_messages": true, "auto_routing": true, "tool_aware_routing": true, "stream_usage": true, "metrics_endpoint": true},
		Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"}},
		Keys:      gatewaytest.BootstrapKeys(config.Key{ID: "replay", Principal: "replay", Kind: "service_account", SHA256: sha256Hex(testToken), AllowedModels: []string{"agent", "small", "big"}, Scopes: []string{"route:*"}}),
		Models: []config.Model{
			{ID: "small", Capabilities: surfaces, Targets: []config.Target{{Provider: "p", Model: models[0]}}},
			{ID: "big", Capabilities: surfaces, Targets: []config.Target{{Provider: "p", Model: models[1]}}},
			{ID: "agent", Capabilities: surfaces, AutoRoute: &config.AutoRoute{Strategy: "trajectory", Default: "small", Tiers: map[string]string{"simple": "small", "complex": "big"}}},
		}}
	gatewaytest.PriceModels(c)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	throughSession(s, rc)
	// The recorded run: a failing test, the same failure twice more, a fix,
	// a passing run and three more edits.
	run := []toolStep{stepRead, stepFail, stepFail, stepFail, stepEdit, stepPass, stepEdit, stepEdit, stepEdit}
	want := []string{"default", "default", "complex", "complex", "complex", "simple", "simple", "simple", "simple"}
	tools := []map[string]any{}
	for _, name := range []string{"Read", "Bash", "Edit"} {
		tools = append(tools, map[string]any{"name": name, "description": name + " tool", "input_schema": map[string]any{"type": "object", "additionalProperties": true}})
	}
	var inputTotal, outputTotal [2]int64
	for turn := range run {
		_, value := trajectoryConversation("messages", run[:turn+1])
		body, _ := json.Marshal(map[string]any{"model": "agent", "max_tokens": 160, "tools": tools, "tool_choice": map[string]string{"type": "none"}, "messages": value})
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("anthropic-version", "2023-06-01")
		r.Header.Set("X-Gateway-Session-Id", "replay-1")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("turn %d: %d %s", turn+1, w.Code, w.Body.String())
		}
		var answer struct {
			Usage struct {
				Input     int64 `json:"input_tokens"`
				Output    int64 `json:"output_tokens"`
				CacheRead int64 `json:"cache_read_input_tokens"`
			} `json:"usage"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		h := w.Header()
		route := h.Get("X-Gateway-Auto-Route")
		tier := 0
		if route == "complex" {
			tier = 1
		}
		inputTotal[tier] += answer.Usage.Input + answer.Usage.CacheRead
		outputTotal[tier] += answer.Usage.Output
		fmt.Printf("turn %d route=%s reason=%s transition=%s model=%s input=%d cache_read=%d output=%d\n", turn+1, route, h.Get("X-Gateway-Auto-Route-Reason"), h.Get("X-Gateway-Auto-Route-Transition"), models[tier], answer.Usage.Input, answer.Usage.CacheRead, answer.Usage.Output)
		if route != want[turn] {
			t.Errorf("turn %d routed to %s, want %s", turn+1, route, want[turn])
		}
	}
	fmt.Printf("totals small input=%d output=%d big input=%d output=%d calls=%d\n", inputTotal[0], outputTotal[0], inputTotal[1], outputTotal[1], len(run))
}
