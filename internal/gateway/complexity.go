package gateway

import (
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Complexity routing: a local, sub-millisecond score of
// the prompt picks a tier (simple, medium, complex, reasoning). The
// dimensions, weights and boundaries follow the usual complexity-router
// defaults; the keyword lists also cover Portuguese.

var (
	complexityCode = []string{"function", "class", "def", "const", "import", "export", "return", "async", "await", "exception", "error", "debug", "api", "endpoint", "database", "sql", "query", "schema", "algorithm", "implement", "refactor", "optimize", "python", "javascript", "typescript", "java", "rust", "golang", "react", "docker", "kubernetes", "git", "commit", "pull request",
		"função", "classe", "código", "erro", "exceção", "banco de dados", "consulta", "algoritmo", "implemente", "implementar", "refatore", "refatorar", "otimize", "otimizar", "depurar"}
	complexityReasoning = []string{"step by step", "think through", "let's think", "reason through", "analyze this", "break down", "explain your reasoning", "show your work", "chain of thought", "think carefully", "consider all", "evaluate", "pros and cons", "compare and contrast", "weigh the options", "deduce", "infer", "prove",
		"passo a passo", "pense com cuidado", "raciocine", "analise", "explique seu raciocínio", "mostre o raciocínio", "avalie", "prós e contras", "compare e contraste", "deduza", "demonstre", "prove que"}
	complexityTechnical = []string{"architecture", "distributed", "scalable", "microservice", "machine learning", "neural network", "deep learning", "encryption", "authentication", "authorization", "performance", "latency", "throughput", "benchmark", "concurrency", "parallel", "threading", "memory", "cpu", "gpu", "optimization", "protocol", "tcp", "http", "grpc", "websocket", "container", "orchestration",
		"arquitetura", "distribuído", "escalável", "microsserviço", "aprendizado de máquina", "rede neural", "criptografia", "autenticação", "autorização", "desempenho", "latência", "vazão", "concorrência", "paralelo", "memória", "otimização", "protocolo", "orquestração"}
	complexitySimple = []string{"what is", "what's", "define", "definition of", "who is", "who was", "when did", "when was", "where is", "how many", "how much", "yes or no", "true or false", "simple", "brief", "short", "quick", "hello", "hi", "hey", "thanks", "thank you", "bye",
		"o que é", "o que significa", "defina", "quem é", "quem foi", "quando foi", "onde fica", "quantos", "quantas", "quanto", "sim ou não", "verdadeiro ou falso", "simples", "breve", "rápido", "olá", "oi", "obrigado", "obrigada", "tchau"}
	complexityMultiStep = []*lazyregexp.Regexp{
		lazyregexp.New(`\b(first|primeiro)\b.*\b(then|depois|em seguida)\b`),
		lazyregexp.New(`\b(step|passo|etapa) \d`),
		lazyregexp.New(`(?m)^\s*\d+[.)]\s`),
	}
)

// promptText is the lowercased prompt plus its set of words, so a single
// word keyword is a map lookup ("api" never matches "capital") and the
// scorer stays linear in the prompt.
type promptText struct {
	lower string
	words map[string]bool
}

func newPromptText(text string) promptText {
	lower := strings.ToLower(text)
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\'' }) {
		words[w] = true
	}
	return promptText{lower: lower, words: words}
}

func (p promptText) has(keyword string) bool {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	if strings.ContainsFunc(keyword, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\'' }) {
		return strings.Contains(p.lower, keyword)
	}
	return p.words[keyword]
}

func (p promptText) matches(keywords []string) []string {
	var hits []string
	for _, k := range keywords {
		if p.has(k) {
			hits = append(hits, k)
		}
	}
	return hits
}

type complexityResult struct {
	Tier    string   `json:"tier"`
	Score   float64  `json:"score"`
	Signals []string `json:"signals"`
	Rule    bool     `json:"rule"`
	// Dimensions are the terms of the score, one per dimension, in a fixed
	// order; empty when a keyword rule decided.
	Dimensions []complexityDimension `json:"dimensions,omitempty"`
	// Evidence is whether the tier rests on what the prompt says (a keyword
	// rule or a content dimension), not only on its length: a short prompt
	// can be hard, so length alone never lets the classifier be skipped.
	Evidence bool `json:"-"`
}

// complexityDimension is one term of the score: the dimension's value
// (-1 to 1), its weight and what it added to the score.
type complexityDimension struct {
	Name         string  `json:"name"`
	Value        float64 `json:"value"`
	Weight       float64 `json:"weight"`
	Contribution float64 `json:"contribution"`
}

// complexityLists are the keyword lists the score reads: the built-in
// ones, the configured ones instead of them (replace) or both (extend).
// The lists are walked in place, so the built-in path allocates nothing.
type complexityLists struct {
	builtin, extra []string
}

func (l complexityLists) matches(p promptText) []string {
	hits := p.matches(l.builtin)
	for _, k := range l.extra {
		if p.has(k) && !slices.ContainsFunc(hits, func(h string) bool { return strings.EqualFold(h, k) }) {
			hits = append(hits, k)
		}
	}
	return hits
}

func complexityKeywordLists(a *config.AutoRoute, builtin []string, pick func(*config.ComplexityKeywords) []string) complexityLists {
	if a.Complexity == nil || a.Complexity.Keywords == nil {
		return complexityLists{builtin: builtin}
	}
	k := a.Complexity.Keywords
	configured := pick(k)
	switch {
	case configured == nil:
		return complexityLists{builtin: builtin}
	case k.Mode == "replace":
		return complexityLists{builtin: configured}
	}
	return complexityLists{builtin: builtin, extra: configured}
}

// scoreComplexity returns the tier of a prompt. Keyword rules decide first;
// two or more reasoning markers force the reasoning tier once the score
// clears the simple boundary. Weights, keyword lists and the length
// thresholds come from auto_route.complexity over the built-in ones.
// explain adds each dimension's term, for the routing test only, so the
// request path allocates nothing for it.
func scoreComplexity(text string, a *config.AutoRoute, explain bool) complexityResult {
	p := newPromptText(text)
	lower := p.lower
	for _, rule := range a.KeywordRules {
		for _, k := range rule.Keywords {
			if p.has(k) {
				return complexityResult{Tier: rule.Tier, Signals: []string{"rule (" + k + ")"}, Rule: true, Evidence: true}
			}
		}
	}
	weights := a.EffectiveComplexityWeights()
	signals := []string{}
	score := 0.0
	evidence := false
	names := [...]string{"tokens", "code", "reasoning", "technical", "simple", "multi_step", "questions"}
	weight := [...]float64{weights.Tokens, weights.Code, weights.Reasoning, weights.Technical, weights.Simple, weights.MultiStep, weights.Questions}
	var dimensions []complexityDimension
	if explain {
		dimensions = make([]complexityDimension, len(names))
		for i := range names {
			dimensions[i] = complexityDimension{Name: names[i], Weight: weight[i]}
		}
	}
	add := func(index int, value float64, signal string) {
		if weight[index] == 0 {
			// A dimension weighted 0 is off: no score, no evidence, no signal.
			return
		}
		if dimensions != nil {
			dimensions[index].Value = value
			dimensions[index].Contribution = math.Round(value*weight[index]*10000) / 10000
		}
		score += value * weight[index]
		evidence = evidence || index != 0
		if signal != "" {
			signals = append(signals, signal)
		}
	}
	tokens := utf8.RuneCountInString(text) / 4
	short, long := a.EffectiveTokenThresholds()
	switch {
	case tokens < short:
		add(0, -1, "short")
	case tokens > long:
		add(0, 1, "long")
	}
	tiered := func(index int, hits []string, low, high int, lowScore, highScore float64) {
		name := names[index]
		switch {
		case len(hits) >= high:
			add(index, highScore, name+" ("+strings.Join(hits[:min(3, len(hits))], ", ")+")")
		case len(hits) >= low:
			add(index, lowScore, name+" ("+strings.Join(hits[:min(3, len(hits))], ", ")+")")
		}
	}
	lists := func(builtin []string, pick func(*config.ComplexityKeywords) []string) []string {
		return complexityKeywordLists(a, builtin, pick).matches(p)
	}
	tiered(1, lists(complexityCode, func(k *config.ComplexityKeywords) []string { return k.Code }), 1, 2, 0.5, 1)
	reasoning := lists(complexityReasoning, func(k *config.ComplexityKeywords) []string { return k.Reasoning })
	tiered(2, reasoning, 1, 2, 0.7, 1)
	tiered(3, lists(complexityTechnical, func(k *config.ComplexityKeywords) []string { return k.Technical }), 2, 4, 0.5, 1)
	tiered(4, lists(complexitySimple, func(k *config.ComplexityKeywords) []string { return k.Simple }), 1, 2, -1, -1)
	for _, p := range complexityMultiStep {
		if p.MatchString(lower) {
			add(5, 0.5, "multi-step")
			break
		}
	}
	if n := strings.Count(text, "?"); n > 3 {
		add(6, 0.5, "questions")
	}
	b := a.EffectiveBoundaries()
	tier := "reasoning"
	switch {
	case len(reasoning) >= 2 && weights.Reasoning > 0 && score >= b.SimpleMedium:
	case score < b.SimpleMedium:
		tier = "simple"
	case score < b.MediumComplex:
		tier = "medium"
	case score < b.ComplexReasoning:
		tier = "complex"
	}
	return complexityResult{Tier: tier, Score: score, Signals: signals, Dimensions: dimensions, Evidence: evidence}
}

// tierAlias maps a tier to its alias: the tier itself, else the next more
// capable configured tier, else the closest less capable one.
func tierAlias(a *config.AutoRoute, tier string) (string, string) {
	order := config.ComplexityTiers
	at := 0
	for i, t := range order {
		if t == tier {
			at = i
		}
	}
	for i := at; i < len(order); i++ {
		if alias := a.Tiers[order[i]]; alias != "" {
			return order[i], alias
		}
	}
	for i := at - 1; i >= 0; i-- {
		if alias := a.Tiers[order[i]]; alias != "" {
			return order[i], alias
		}
	}
	return "", ""
}
