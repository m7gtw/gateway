package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestScoreComplexityTiersInEnglishAndPortuguese(t *testing.T) {
	a := &config.AutoRoute{}
	// Code alone scores 0.30, which is medium under the default
	// weights; code with technical terms reaches complex.
	for prompt, want := range map[string]string{
		"hi":                             "simple",
		"What is the capital of France?": "simple",
		// One code word in a very short prompt stays simple: length pulls it down.
		"fix this python bug": "simple",
		"O que é uma API?":    "simple",
		"Summarize the plot of the novel in a paragraph for my book club meeting next week":                                               "simple",
		"Write a Python function that parses a CSV file and returns the rows as a list":                                                   "medium",
		"Implemente uma função em Go que leia um arquivo e conte as linhas, com tratamento de erro":                                       "medium",
		"Refactor this Python function to cut latency and memory use in our distributed architecture":                                     "complex",
		"Refatore esta função para otimizar a consulta ao banco de dados, com autenticação, criptografia e melhor desempenho":             "complex",
		"Think step by step and explain your reasoning: evaluate the pros and cons of microservice architecture for a distributed system": "reasoning",
		"Pense com cuidado e analise passo a passo os prós e contras de usar filas":                                                       "reasoning",
	} {
		if got := scoreComplexity(prompt, a, false); got.Tier != want {
			t.Errorf("%q: %s (score %.3f, %v)", prompt, got.Tier, got.Score, got.Signals)
		}
	}
	// "api" is a whole word: "capital" must not count as code.
	if got := scoreComplexity("What is the capital city?", a, false); strings.Contains(strings.Join(got.Signals, " "), "code") {
		t.Fatal("substring matched as a keyword", got.Signals)
	}
	rules := &config.AutoRoute{KeywordRules: []config.ComplexityKeywordRule{{Keywords: []string{"contrato"}, Tier: "reasoning"}}}
	if got := scoreComplexity("oi, revise este contrato", rules, false); got.Tier != "reasoning" || !got.Rule {
		t.Fatal("keyword rule", got)
	}
}

func TestTierAliasFallsToTheNextCapableTier(t *testing.T) {
	a := &config.AutoRoute{Tiers: map[string]string{"medium": "mid", "reasoning": "big"}}
	for tier, want := range map[string]string{"simple": "mid", "medium": "mid", "complex": "big", "reasoning": "big"} {
		if _, alias := tierAlias(a, tier); alias != want {
			t.Errorf("%s -> %s, want %s", tier, alias, want)
		}
	}
	if _, alias := tierAlias(&config.AutoRoute{Tiers: map[string]string{"simple": "small"}}, "reasoning"); alias != "small" {
		t.Fatal("no more capable tier falls back down", alias)
	}
}

func TestComplexityRoutingEndToEnd(t *testing.T) {
	s, embeddings, _ := autoRouteFixture(t)
	c := s.config.Load()
	c.Models[len(c.Models)-1].AutoRoute = &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public", "complex": "coder", "reasoning": "weather"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	before := embeddings.Load()
	for prompt, want := range map[string]string{
		"hello there": "upstream-model",
		"Refactor this Python function to use async and await, and fix the database query error":   "coder-upstream",
		"Think step by step and evaluate the pros and cons of each option, then deduce the answer": "weather-upstream",
	} {
		got := autoChat(s, prompt)
		if got.Code != 200 || !strings.Contains(got.Body.String(), "served by "+want) {
			t.Errorf("%q: %d %s %s", prompt, got.Code, got.Header().Get("X-Gateway-Auto-Route"), got.Body.String())
		}
	}
	if embeddings.Load() != before {
		t.Fatal("complexity routing called the embedding model")
	}
	// A key that may not call the tier's alias gets the default, never a
	// more capable alias.
	c.Keys[0].AllowedModels = []string{"auto", "public", "weather"}
	if got := autoChat(s, "Refactor this Python function to use async and await, and fix the database query error"); got.Header().Get("X-Gateway-Auto-Route") != "default" {
		t.Fatal("not permitted tier", got.Header())
	}
	c.Keys[0].AllowedModels = []string{"auto", "public", "coder", "weather"}
	// The admin test shows tier and signals.
	d := s.decideAutoRoute(t.Context(), c, &config.Key{AllowedModels: []string{"*"}}, &c.Models[len(c.Models)-1], promptInput("Implement a Go function with error handling", nil, ""))
	raw, _ := json.Marshal(d)
	if d.Tier == "" || len(d.Signals) == 0 || d.Reason != "complexity" {
		t.Fatal(string(raw))
	}
}

func TestComplexityValidation(t *testing.T) {
	s, _, _ := autoRouteFixture(t)
	c := s.config.Load()
	m := &c.Models[len(c.Models)-1]
	for name, a := range map[string]config.AutoRoute{
		"no tiers":          {Strategy: "complexity", Default: "public"},
		"unknown tier":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"huge": "coder"}},
		"tier to auto":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "auto"}},
		"routes mixed":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Routes: []config.AutoRouteRoute{{Name: "r", Target: "coder", Utterances: []string{"x"}}}},
		"bad boundaries":    {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Boundaries: &config.ComplexityBoundaries{SimpleMedium: 0.5, MediumComplex: 0.4, ComplexReasoning: 0.9}},
		"rule tier":         {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, KeywordRules: []config.ComplexityKeywordRule{{Keywords: []string{"x"}, Tier: "huge"}}},
		"tiers on semantic": {EmbeddingModel: "embed", Default: "public", Tiers: map[string]string{"simple": "public"}, Routes: []config.AutoRouteRoute{{Name: "r", Target: "coder", Utterances: []string{"x"}}}},
		"unknown strategy":  {Strategy: "llm", Default: "public", Tiers: map[string]string{"simple": "public"}},
		// The prompt is cut to max_input_chars before scoring.
		"negative input":     {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, MaxInputChars: -5},
		"oversized input":    {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, MaxInputChars: 20001},
		"weight above 1":     {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Weights: &config.ComplexityWeights{Code: new(1.5)}}},
		"negative weight":    {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Weights: &config.ComplexityWeights{Simple: new(-0.1)}}},
		"NaN weight":         {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Weights: &config.ComplexityWeights{Tokens: new(math.NaN())}}},
		"keyword mode":       {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Mode: "merge", Code: []string{"x"}}}},
		"empty list":         {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Code: []string{}}}},
		"blank keyword":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Simple: []string{" "}}}},
		"dup keyword":        {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Technical: []string{"Kafka", "kafka"}}}},
		"long keyword":       {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Reasoning: []string{strings.Repeat("x", 101)}}}},
		"many keywords":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Code: manyWords(501)}}},
		"thresholds":         {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{TokenThresholds: &config.ComplexityTokenThresholds{Simple: 400}}},
		"threshold cap":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{TokenThresholds: &config.ComplexityTokenThresholds{Complex: 5001}}},
		"neg threshold":      {Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public"}, Complexity: &config.ComplexityTuning{TokenThresholds: &config.ComplexityTokenThresholds{Simple: -1}}},
		"tuning on semantic": {EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{{Name: "r", Target: "coder", Utterances: []string{"x"}}}, Complexity: &config.ComplexityTuning{}},
	} {
		a := a
		m.AutoRoute = &a
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func manyWords(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("word%d", i)
	}
	return out
}

// Weights, keyword lists and the length thresholds replace the built-in
// ones dimension by dimension; the routing test shows each dimension's term
// and the terms add up to the score.
func TestComplexityTuning(t *testing.T) {
	prompt := "Write a Python function that parses a CSV file and returns the rows as a list"
	if got := scoreComplexity(prompt, &config.AutoRoute{}, false); got.Tier != "medium" || got.Dimensions != nil {
		t.Fatal("built-in", got)
	}
	// Code weighs nothing: only length is left, and the prompt is simple.
	zero := &config.AutoRoute{Complexity: &config.ComplexityTuning{Weights: &config.ComplexityWeights{Code: new(0.0)}}}
	if got := scoreComplexity(prompt, zero, false); got.Tier != "simple" || strings.Contains(strings.Join(got.Signals, " "), "code") || got.Evidence {
		t.Fatal("code weight 0 is off: no score, signal or evidence", got)
	}
	// A heavier code weight reaches complex (two code words: 1 x 0.5).
	heavy := &config.AutoRoute{Complexity: &config.ComplexityTuning{Weights: &config.ComplexityWeights{Code: new(0.5)}}}
	if got := scoreComplexity(prompt, heavy, false); got.Tier != "complex" {
		t.Fatal("code weight 0.5", got)
	}
	domain := "Review the kafka consumer lag and the debezium connector settings"
	if got := scoreComplexity(domain, &config.AutoRoute{}, false); got.Tier != "simple" {
		t.Fatal("domain words are not built in", got)
	}
	extend := &config.AutoRoute{Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Technical: []string{"Kafka", "consumer lag", "debezium", "connector"}}}}
	got := scoreComplexity(domain, extend, true)
	if got.Tier != "medium" || !strings.Contains(strings.Join(got.Signals, " "), "technical (Kafka") {
		t.Fatal("extend", got)
	}
	sum := 0.0
	for _, d := range got.Dimensions {
		sum += d.Contribution
	}
	if len(got.Dimensions) != 7 || got.Dimensions[3].Name != "technical" || got.Dimensions[3].Weight != 0.25 || got.Dimensions[3].Value != 1 || math.Abs(sum-got.Score) > 1e-3 {
		t.Fatalf("dimensions %+v score %v", got.Dimensions, got.Score)
	}
	// Extend keeps the built-in words; replace drops them.
	builtin := "Refactor this Python function to cut latency and memory use in our distributed architecture"
	if got := scoreComplexity(builtin, extend, false); got.Tier != "complex" {
		t.Fatal("extend dropped the built-in words", got)
	}
	replace := &config.AutoRoute{Complexity: &config.ComplexityTuning{Keywords: &config.ComplexityKeywords{Mode: "replace", Technical: []string{"kafka", "debezium"}, Code: []string{"kafka"}}}}
	if got := scoreComplexity(builtin, replace, false); strings.Contains(strings.Join(got.Signals, " "), "technical") || strings.Contains(strings.Join(got.Signals, " "), "code") {
		t.Fatal("replace kept the built-in words", got)
	}
	// Replacing one list leaves the others built in.
	if got := scoreComplexity("Think step by step and deduce", replace, false); !strings.Contains(strings.Join(got.Signals, " "), "reasoning") {
		t.Fatal("replace touched another list", got)
	}
	// Token thresholds: a lower complex threshold makes a medium prompt long.
	if got := scoreComplexity(prompt, &config.AutoRoute{Complexity: &config.ComplexityTuning{TokenThresholds: &config.ComplexityTokenThresholds{Simple: 5, Complex: 10}}}, true); got.Dimensions[0].Value != 1 || got.Tier != "complex" {
		t.Fatal("thresholds", got)
	}
	// The routing test returns the dimensions; the request path does not.
	s, _, _ := autoRouteFixture(t)
	c := s.config.Load()
	auto := &c.Models[len(c.Models)-1]
	auto.AutoRoute = &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public", "complex": "coder"}, Complexity: extend.Complexity}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	in := promptInput(domain, nil, "")
	if d := s.decideAutoRoute(t.Context(), c, &c.Keys[0], auto, in); d.Route != "complex" || d.Dimensions != nil {
		t.Fatal("request path", d)
	}
	in.dryRun = true
	if d := s.decideAutoRoute(t.Context(), c, &c.Keys[0], auto, in); len(d.Dimensions) != 7 {
		t.Fatal("routing test", d)
	}
}

func BenchmarkScoreComplexity(b *testing.B) {
	a := &config.AutoRoute{}
	prompt := strings.Repeat("Refatore esta função para reduzir a latência e o uso de memória na nossa arquitetura distribuída. ", 20)
	for b.Loop() {
		scoreComplexity(prompt, a, false)
	}
}
