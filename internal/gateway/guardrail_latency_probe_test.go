package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/detect"
)

// TestGuardrailLatencyProbe measures what guardrails add to a request, end
// to end: the same chat request through the whole gateway handler on
// PostgreSQL, without a guardrail, with every local detector on both stages,
// and with a Presidio and a generic API guardrail whose service is a local
// stand-in that answers at once. The stand-in rows are therefore the
// gateway's own cost of calling a service (building the request, one HTTP
// round trip on loopback, reading the verdict), not the service's analysis
// time, which comes on top. Run on request with
// GATEWAY_TEST_GUARDRAIL_LATENCY_PROBE=<path of the JSON to write>.
func TestGuardrailLatencyProbe(t *testing.T) {
	out := os.Getenv("GATEWAY_TEST_GUARDRAIL_LATENCY_PROBE")
	if out == "" {
		t.Skip("set GATEWAY_TEST_GUARDRAIL_LATENCY_PROBE to the JSON path to write")
	}
	ctx := context.Background()
	db, url := isolatedPostgresStore(t)
	answer, _ := json.Marshal(strings.Repeat("The report covers revenue, churn and the support backlog for every region. ", 13))
	var redacted atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		redacted.Store(int64(strings.Count(string(body), "[REDACTED:")))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":`+string(answer)+`},"finish_reason":"stop"}],"usage":{"prompt_tokens":40,"completion_tokens":30,"total_tokens":70}}`)
	}))
	defer upstream.Close()
	var serviceCalls atomic.Int64
	service := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			serviceCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
	}
	analyzer, generic := service(`[]`), service(`{"action":"NONE"}`)
	defer analyzer.Close()
	defer generic.Close()

	s, _ := adminFixture(t)
	c := s.base
	c.Providers[0].BaseURL = upstream.URL + "/v1"
	c.Models[0].Capabilities = []string{"chat"}
	c.Features["guardrails"] = true
	c.Storage.DatabaseURLEnv = "TEST_GUARDRAIL_LATENCY_DATABASE_URL"
	t.Setenv("TEST_GUARDRAIL_LATENCY_DATABASE_URL", url)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}

	// Every local detector a guardrail may list without a flag of its own,
	// as two guardrails: a mask for personal data, a block for the rest.
	// Each secret rule is part of secret_key, so it is not listed twice.
	block := []string{"secret_key", "private_key", "prompt_injection"}
	skip := append([]string{config.PromptLeakDetector, config.GenericSecretDetector}, block...)
	for _, rule := range detect.Secrets {
		skip = append(skip, rule.Name)
	}
	var mask []string
	for _, d := range config.GuardrailDetectors() {
		if !slices.Contains(skip, d) {
			mask = append(mask, d)
		}
	}
	both := []string{"input", "output"}
	local := []config.Guardrail{
		{ID: "pii", Name: "Personal data", Mode: "mask", Detectors: mask, Stages: both},
		{ID: "secrets", Name: "Secrets and injection", Mode: "block", Detectors: block, Stages: both, Refusal: "Withheld."},
	}
	short := "Summarize the quarterly report for the board in five bullet points, and keep the tone neutral."
	long := strings.Repeat("The quarterly report covers revenue, churn and the support backlog for every region. ", 96)
	personal := short + " Send it to ana@example.com and maria@example.org, phone +55 11 98765-4321, card 4111 1111 1111 1111, from 203.0.113.45."

	type figure struct {
		Case         string  `json:"case"`
		PromptBytes  int     `json:"prompt_bytes"`
		Runs         int     `json:"runs"`
		P50MS        float64 `json:"p50_ms"`
		P95MS        float64 `json:"p95_ms"`
		AllocsPer    float64 `json:"allocs_per_request"`
		KiBPer       float64 `json:"kib_per_request"`
		ServiceCalls int64   `json:"service_calls"`
		Masked       int     `json:"masked_values"`
	}
	const runs, warm = 300, 30
	var figures []figure
	measure := func(name, prompt string, guardrails []config.Guardrail, masked int) {
		editLiveConfig(s, func(c *config.Config) { c.Guardrails = guardrails })
		if err := s.config.Load().Validate(); err != nil {
			t.Fatal(name, err)
		}
		text, _ := json.Marshal(prompt)
		body := `{"model":"public","messages":[{"role":"user","content":` + string(text) + `}]}`
		send := func(id string) {
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+testToken)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Request-Id", id)
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatal(name, w.Code, w.Body.String())
			}
			if got := int(redacted.Load()); got != masked {
				t.Fatal(name, "the provider received", got, "masked values, want", masked)
			}
		}
		for i := 0; i < warm; i++ {
			send("warm-" + name + "-" + strconv.Itoa(i))
		}
		calls0 := serviceCalls.Load()
		ms := make([]float64, 0, runs)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := 0; i < runs; i++ {
			started := time.Now()
			send("probe-" + name + "-" + strconv.Itoa(i))
			ms = append(ms, float64(time.Since(started).Microseconds())/1000)
		}
		runtime.ReadMemStats(&after)
		sort.Float64s(ms)
		figures = append(figures, figure{Case: name, PromptBytes: len(prompt), Runs: runs, P50MS: ms[runs/2], P95MS: ms[runs*95/100],
			AllocsPer: float64(after.Mallocs-before.Mallocs) / runs, KiBPer: float64(after.TotalAlloc-before.TotalAlloc) / runs / 1024,
			ServiceCalls: serviceCalls.Load() - calls0, Masked: masked})
	}
	measure("no_guardrail", short, nil, 0)
	measure("local_detectors", short, local, 0)
	measure("local_detectors_masking", personal, local, 5)
	measure("no_guardrail_long", long, nil, 0)
	measure("local_detectors_long", long, local, 0)
	measure("presidio_stand_in", short, []config.Guardrail{{ID: "presidio", Name: "Presidio", Mode: "block", Provider: &config.GuardrailProvider{Type: "presidio", Endpoint: analyzer.URL, Entities: []string{"PERSON", "LOCATION", "CREDIT_CARD"}}}}, 0)
	measure("generic_api_stand_in", short, []config.Guardrail{{ID: "service", Name: "External service", Mode: "block", Provider: &config.GuardrailProvider{Type: "generic_api", Endpoint: generic.URL + "/check"}}}, 0)

	raw, _ := json.MarshalIndent(map[string]any{"recorded": time.Now().UTC().Format("2006-01-02"), "machine": runtime.GOOS + "/" + runtime.GOARCH, "warm_up": warm, "figures": figures}, "", " ")
	if err := os.WriteFile(out, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Log(string(raw))
}
