package gateway

import (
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
	complexityWeights = map[string]float64{"tokens": 0.10, "code": 0.30, "reasoning": 0.25, "technical": 0.25, "simple": 0.05, "multi_step": 0.03, "questions": 0.02}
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
	// Evidence is whether the tier rests on what the prompt says (a keyword
	// rule or a content dimension), not only on its length: a short prompt
	// can be hard, so length alone never lets the classifier be skipped.
	Evidence bool `json:"-"`
}

// scoreComplexity returns the tier of a prompt. Keyword rules decide first;
// two or more reasoning markers force the reasoning tier once the score
// clears the simple boundary.
func scoreComplexity(text string, a *config.AutoRoute) complexityResult {
	p := newPromptText(text)
	lower := p.lower
	for _, rule := range a.KeywordRules {
		for _, k := range rule.Keywords {
			if p.has(k) {
				return complexityResult{Tier: rule.Tier, Signals: []string{"rule (" + k + ")"}, Rule: true, Evidence: true}
			}
		}
	}
	signals := []string{}
	score := 0.0
	evidence := false
	add := func(name string, value float64, signal string) {
		score += value * complexityWeights[name]
		evidence = evidence || name != "tokens"
		if signal != "" {
			signals = append(signals, signal)
		}
	}
	tokens := utf8.RuneCountInString(text) / 4
	switch {
	case tokens < 15:
		add("tokens", -1, "short")
	case tokens > 400:
		add("tokens", 1, "long")
	}
	tiered := func(name string, hits []string, low, high int, lowScore, highScore float64) {
		switch {
		case len(hits) >= high:
			add(name, highScore, name+" ("+strings.Join(hits[:min(3, len(hits))], ", ")+")")
		case len(hits) >= low:
			add(name, lowScore, name+" ("+strings.Join(hits[:min(3, len(hits))], ", ")+")")
		}
	}
	tiered("code", p.matches(complexityCode), 1, 2, 0.5, 1)
	reasoning := p.matches(complexityReasoning)
	tiered("reasoning", reasoning, 1, 2, 0.7, 1)
	tiered("technical", p.matches(complexityTechnical), 2, 4, 0.5, 1)
	tiered("simple", p.matches(complexitySimple), 1, 2, -1, -1)
	for _, p := range complexityMultiStep {
		if p.MatchString(lower) {
			add("multi_step", 0.5, "multi-step")
			break
		}
	}
	if n := strings.Count(text, "?"); n > 3 {
		add("questions", 0.5, "questions")
	}
	b := a.EffectiveBoundaries()
	tier := "reasoning"
	switch {
	case len(reasoning) >= 2 && score >= b.SimpleMedium:
	case score < b.SimpleMedium:
		tier = "simple"
	case score < b.MediumComplex:
		tier = "medium"
	case score < b.ComplexReasoning:
		tier = "complex"
	}
	return complexityResult{Tier: tier, Score: score, Signals: signals, Evidence: evidence}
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
