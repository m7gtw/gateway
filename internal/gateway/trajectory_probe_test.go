package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// TestTrajectoryDecisionProbe measures what the trajectory strategy adds to
// a request: reading the conversation of the surface, scoring it and moving
// the session's state. It runs only on request:
//
//	GATEWAY_TRAJECTORY_PROBE_OUT=<file> go test ./internal/gateway -run TestTrajectoryDecisionProbe
//
// and writes the figures as JSON (docs/performance/trajectory-routing.json).
func TestTrajectoryDecisionProbe(t *testing.T) {
	out := os.Getenv("GATEWAY_TRAJECTORY_PROBE_OUT")
	if out == "" {
		t.Skip("set GATEWAY_TRAJECTORY_PROBE_OUT=<file> to measure the trajectory decision")
	}
	s, up := trajectoryFixture(t, nil)
	c := s.config.Load()
	model := &c.Models[len(c.Models)-1]
	key := &c.Keys[0]
	// A coding run: reads with a file's worth of output, failing and passing
	// test runs, edits. Two messages per step, plus the opening one.
	cycle := []toolStep{stepRead, stepFail, stepEdit, stepPass, stepRead, stepRead, stepEdit, stepFail, stepFail, stepEdit}
	listing := strings.Repeat("func handler(w http.ResponseWriter, r *http.Request) { /* ... */ }\n", 3)
	type figure struct {
		Surface  string  `json:"surface"`
		Messages int     `json:"messages"`
		Bytes    int     `json:"bytes"`
		Runs     int     `json:"runs"`
		P50MS    float64 `json:"p50_ms"`
		P95MS    float64 `json:"p95_ms"`
		MaxMS    float64 `json:"max_ms"`
	}
	var figures []figure
	const runs = 2000
	for _, messages := range []int{50, 600} {
		steps := make([]toolStep, 0, messages/2)
		for len(steps) < (messages-1)/2 {
			st := cycle[len(steps)%len(cycle)]
			if st.tool == "Read" {
				st.output = listing
			}
			steps = append(steps, st)
		}
		for _, surface := range agentSurfaces {
			field, value := trajectoryConversation(surface, steps)
			raw, _ := json.Marshal(value)
			body := map[string]json.RawMessage{field: raw}
			// A new session each time: the same turn of one session again
			// would take the shorter path of a repeat.
			var n uint32
			decide := func() {
				n++
				session := affinityKey{byte(messages >> 4), byte(len(surface)), byte(n >> 16), byte(n >> 8), byte(n)}
				in := autoRouteInput{history: requestHistory(surface, body, model.AutoRoute.EffectiveMaxInputChars()), session: &session, requestID: "probe"}
				if d := s.decideAutoRoute(t.Context(), c, key, model, in); d.Target == "" {
					t.Fatal("no decision")
				}
			}
			for range 200 {
				decide()
			}
			times := make([]float64, runs)
			for i := range times {
				started := time.Now()
				decide()
				times[i] = float64(time.Since(started).Nanoseconds()) / 1e6
			}
			sort.Float64s(times)
			round := func(v float64) float64 { return float64(int(v*10000+0.5)) / 10000 }
			figures = append(figures, figure{Surface: surface, Messages: len(steps)*2 + 1, Bytes: len(raw), Runs: runs, P50MS: round(times[runs/2]), P95MS: round(times[runs*95/100]), MaxMS: round(times[runs-1])})
		}
	}
	if up.calls.Load() != 0 {
		t.Fatal("the decision called a provider", up.calls.Load())
	}
	record := map[string]any{"probe_name": "trajectory_routing", "recorded": time.Now().UTC().Format("2006-01-02"), "probe": "internal/gateway/trajectory_probe_test.go (TestTrajectoryDecisionProbe)", "strategy": config.AutoRouteTrajectory, "provider_calls": up.calls.Load(), "figures": figures}
	encoded, _ := json.MarshalIndent(record, "", " ")
	if err := os.WriteFile(out, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	fmt.Println(string(encoded))
}
