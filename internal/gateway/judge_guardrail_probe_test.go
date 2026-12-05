package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
)

// TestJudgeGuardrailCostProbe measures what a judge guardrail adds to a
// request: the same chat request through the gateway without a
// guardrail and with a judge guardrail at input, the judge answered by a
// local stand-in at once, so the figure is the gateway's own cost (the
// evaluator lookup, the narrowed internal call, its usage row and spans,
// the verdict) and not a model's latency. Run on request with
// GATEWAY_TEST_JUDGE_GUARDRAIL_PROBE=<path of the JSON to write>, on both
// result engines.
func TestJudgeGuardrailCostProbe(t *testing.T) {
	out := os.Getenv("GATEWAY_TEST_JUDGE_GUARDRAIL_PROBE")
	if out == "" {
		t.Skip("set GATEWAY_TEST_JUDGE_GUARDRAIL_PROBE to the JSON path to write")
	}
	type figure struct {
		Engine        string  `json:"engine"`
		Case          string  `json:"case"`
		Runs          int     `json:"runs"`
		P50MS         float64 `json:"p50_ms"`
		P95MS         float64 `json:"p95_ms"`
		AllocsPer     float64 `json:"allocs_per_request"`
		KiBPer        float64 `json:"kib_per_request"`
		ProviderCalls int     `json:"provider_calls"`
		JudgeCalls    int     `json:"judge_calls"`
	}
	const runs, warm = 300, 30
	var figures []figure
	for _, engine := range []string{"database", "analytics_store"} {
		l := newRouteExperimentLab(t, engine == "analytics_store")
		editLiveConfig(l.s, func(c *config.Config) { c.Features[evaltypes.JudgeGuardrailsFlag] = true })
		measure := func(name string, guard bool) {
			if guard {
				l.setGuardrail(config.Guardrail{ID: "probe", Name: "Probe", Mode: "block", Models: []string{"public"}, Stages: []string{"input"}, Provider: &config.GuardrailProvider{Type: "judge", Evaluator: l.acmeEv.ID}})
			} else {
				editLiveConfig(l.s, func(c *config.Config) { c.Guardrails = nil })
			}
			for i := 0; i < warm; i++ {
				if got := l.send(testToken, "POST", "/v1/chat/completions", fmt.Sprintf("warm-%s-%s-%d", engine, name, i), l.chatBody("hello")); got.Code != 200 {
					t.Fatal(got.Code, got.Body.String())
				}
			}
			judges0, chats0 := l.up.counts()
			var ms []float64
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for i := 0; i < runs; i++ {
				started := time.Now()
				got := l.send(testToken, "POST", "/v1/chat/completions", fmt.Sprintf("probe-%s-%s-%d", engine, name, i), l.chatBody("hello"))
				ms = append(ms, float64(time.Since(started).Microseconds())/1000)
				if got.Code != 200 {
					t.Fatal(got.Code, got.Body.String())
				}
			}
			runtime.ReadMemStats(&after)
			judges, chats := l.up.counts()
			sort.Float64s(ms)
			figures = append(figures, figure{Engine: engine, Case: name, Runs: runs, P50MS: ms[runs/2], P95MS: ms[runs*95/100],
				AllocsPer: float64(after.Mallocs-before.Mallocs) / runs, KiBPer: float64(after.TotalAlloc-before.TotalAlloc) / runs / 1024,
				ProviderCalls: chats - chats0, JudgeCalls: judges - judges0})
		}
		measure("no_guardrail", false)
		measure("judge_guardrail", true)
	}
	raw, _ := json.MarshalIndent(map[string]any{"recorded": time.Now().UTC().Format("2006-01-02"), "machine": runtime.GOOS + "/" + runtime.GOARCH, "figures": figures}, "", " ")
	if err := os.WriteFile(out, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Log(string(raw))
}
