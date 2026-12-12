package config

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// AutoRoute makes an alias pick, per request, which other alias serves it:
// the last user message is embedded and compared with each route's example
// utterances. The routed alias is a normal
// alias, so its targets, fallbacks, cache, quotas and prices apply.
type AutoRoute struct {
	// Strategy is semantic (default: embeddings against utterances),
	// complexity (local scoring into tiers, optionally a classifier model)
	// or trajectory (the agent's tool results move the session across the
	// tiers; tool_aware_routing).
	Strategy string `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	// EmbeddingModel is the alias that embeds utterances and prompts.
	EmbeddingModel string `yaml:"embedding_model,omitempty" json:"embedding_model,omitempty"`
	// Default serves prompts no route matches.
	Default string `yaml:"default" json:"default"`
	// MaxInputChars bounds the prompt text sent to the embedding model.
	MaxInputChars int              `yaml:"max_input_chars,omitempty" json:"max_input_chars,omitempty"`
	Routes        []AutoRouteRoute `yaml:"routes,omitempty" json:"routes,omitempty"`
	// Tiers maps simple, medium, complex and reasoning to aliases
	// (complexity). A missing tier uses the next more capable one.
	Tiers        map[string]string       `yaml:"tiers,omitempty" json:"tiers,omitempty"`
	Boundaries   *ComplexityBoundaries   `yaml:"boundaries,omitempty" json:"boundaries,omitempty"`
	KeywordRules []ComplexityKeywordRule `yaml:"keyword_rules,omitempty" json:"keyword_rules,omitempty"`
	// Classifier lets a chat model pick the tier (complexity), on every
	// request or only where the local score is not confident.
	Classifier *ComplexityClassifier `yaml:"classifier,omitempty" json:"classifier,omitempty"`
	// StallEscalation moves an agent that keeps repeating the same tool
	// call one tier up (complexity).
	StallEscalation *StallEscalation `yaml:"stall_escalation,omitempty" json:"stall_escalation,omitempty"`
	// Trajectory tunes the trajectory strategy.
	Trajectory *TrajectoryRouting `yaml:"trajectory,omitempty" json:"trajectory,omitempty"`
	// ModalityRouting moves a request that carries image, audio or file
	// input off a routed alias that cannot take it: to the next more
	// capable tier (or the next matching route) that can, else to default;
	// with none, the request is refused before any provider call.
	ModalityRouting bool `yaml:"modality_routing,omitempty" json:"modality_routing,omitempty"`
	// Complexity tunes the local complexity score (complexity).
	Complexity *ComplexityTuning `yaml:"complexity,omitempty" json:"complexity,omitempty"`
	// Session keeps a session on the tier or route its requests reached
	// (semantic and complexity; auto_route_session_hold).
	Session *AutoRouteSession `yaml:"session,omitempty" json:"session,omitempty"`
}

// AutoRouteSession holds a session of a semantic or complexity router where
// its earlier requests were served, so a short follow-up does not drop the
// conversation to a cheaper model and lose the provider's prompt cache. It
// needs a session identifier; without one every request is judged alone.
type AutoRouteSession struct {
	// Mode is hold_highest (complexity only, and its default: the session
	// is served by the highest tier any of its requests reached) or
	// pin_first (the session stays on the first tier or route decided for
	// it; the only mode of semantic, and its default).
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Header names the request header carrying the session identifier
	// (default X-Gateway-Session-Id), with the rules of affinity.header.
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
	// TTL is how long a hold lives after the session's last request
	// (1m..24h; default 1h).
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// MaxEntries bounds the sessions this alias tracks per replica
	// (100..100000; default 10000); past it the least recently used goes.
	MaxEntries int `yaml:"max_entries,omitempty" json:"max_entries,omitempty"`
}

const (
	SessionHoldHighest  = "hold_highest"
	SessionHoldPinFirst = "pin_first"
)

// EffectiveSessionMode is the hold mode of a router with a session block:
// the configured one, else hold_highest on tiers and pin_first on routes.
func (a AutoRoute) EffectiveSessionMode() string {
	if a.Session != nil && a.Session.Mode != "" {
		return a.Session.Mode
	}
	if a.Strategy == "complexity" {
		return SessionHoldHighest
	}
	return SessionHoldPinFirst
}

// HeaderName is the canonical session header.
func (h AutoRouteSession) HeaderName() string {
	return RoutingAffinityPolicy{Header: h.Header}.HeaderName()
}

// TTLDuration is the parsed TTL; validation guarantees the bounds.
func (h AutoRouteSession) TTLDuration() time.Duration {
	return RoutingAffinityPolicy{TTL: h.TTL}.TTLDuration()
}

// Capacity is the effective per-replica session bound.
func (h AutoRouteSession) Capacity() int {
	return RoutingAffinityPolicy{MaxEntries: h.MaxEntries}.Capacity()
}

// validateAutoRouteSession checks the session block of a semantic or
// complexity router.
func validateAutoRouteSession(c *Config, id string, a *AutoRoute) error {
	h := a.Session
	if h == nil {
		return nil
	}
	if !c.Features["auto_route_session_hold"] {
		return fmt.Errorf("auto-routed model %q: session requires the auto_route_session_hold feature", id)
	}
	switch {
	case h.Mode == "" || h.Mode == SessionHoldPinFirst:
	case h.Mode == SessionHoldHighest && a.Strategy == "complexity":
	case h.Mode == SessionHoldHighest:
		return fmt.Errorf("auto-routed model %q: session mode hold_highest needs the tiers of the complexity strategy; semantic routes have no order, use pin_first", id)
	default:
		return fmt.Errorf("auto-routed model %q: session mode must be hold_highest or pin_first", id)
	}
	if h.Header != "" && !validAffinityHeader(h.Header) {
		return fmt.Errorf("auto-routed model %q: session header must be 1..64 letters, digits or dashes and not a credential or hop-by-hop header", id)
	}
	if h.TTL != "" {
		if d, err := time.ParseDuration(h.TTL); err != nil || d < time.Minute || d > 24*time.Hour {
			return fmt.Errorf("auto-routed model %q: session ttl must be a duration from 1m to 24h", id)
		}
	}
	if h.MaxEntries != 0 && (h.MaxEntries < 100 || h.MaxEntries > 100000) {
		return fmt.Errorf("auto-routed model %q: session max_entries must be 100..100000", id)
	}
	return nil
}

// InputModalities are the kinds of request input an alias may declare it
// takes (models[].input_modalities) and that modality routing reads.
var InputModalities = []string{"text", "image", "audio", "file"}

// ComplexityTuning replaces the complexity score's built-in weights, keyword
// lists and length thresholds. Anything omitted keeps its built-in value.
type ComplexityTuning struct {
	Weights         *ComplexityWeights         `yaml:"weights,omitempty" json:"weights,omitempty"`
	Keywords        *ComplexityKeywords        `yaml:"keywords,omitempty" json:"keywords,omitempty"`
	TokenThresholds *ComplexityTokenThresholds `yaml:"token_thresholds,omitempty" json:"token_thresholds,omitempty"`
}

// ComplexityWeights weigh the seven dimensions of the score. Weights are
// not renormalized: the boundaries are read against the weighted sum.
type ComplexityWeights struct {
	Tokens    *float64 `yaml:"tokens,omitempty" json:"tokens,omitempty"`
	Code      *float64 `yaml:"code,omitempty" json:"code,omitempty"`
	Reasoning *float64 `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	Technical *float64 `yaml:"technical,omitempty" json:"technical,omitempty"`
	Simple    *float64 `yaml:"simple,omitempty" json:"simple,omitempty"`
	MultiStep *float64 `yaml:"multi_step,omitempty" json:"multi_step,omitempty"`
	Questions *float64 `yaml:"questions,omitempty" json:"questions,omitempty"`
}

// ComplexityKeywords replace or extend the built-in English and Portuguese
// word lists of four dimensions. A list left out keeps the built-in one.
type ComplexityKeywords struct {
	// Mode is extend (default: the list is added to the built-in one) or
	// replace (the list is used instead of it).
	Mode      string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	Code      []string `yaml:"code,omitempty" json:"code,omitempty"`
	Reasoning []string `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	Technical []string `yaml:"technical,omitempty" json:"technical,omitempty"`
	Simple    []string `yaml:"simple,omitempty" json:"simple,omitempty"`
}

// ComplexityTokenThresholds are the estimated token counts (characters
// divided by four) below which a prompt counts as short and above which it
// counts as long.
type ComplexityTokenThresholds struct {
	Simple  int `yaml:"simple,omitempty" json:"simple,omitempty"`
	Complex int `yaml:"complex,omitempty" json:"complex,omitempty"`
}

// ComplexityWeightValues are the effective weights, one per dimension.
type ComplexityWeightValues struct {
	Tokens, Code, Reasoning, Technical, Simple, MultiStep, Questions float64
}

// DefaultComplexityWeights are the built-in dimension weights.
var DefaultComplexityWeights = ComplexityWeightValues{Tokens: 0.10, Code: 0.30, Reasoning: 0.25, Technical: 0.25, Simple: 0.05, MultiStep: 0.03, Questions: 0.02}

const (
	// DefaultComplexitySimpleTokens and DefaultComplexityComplexTokens are
	// the built-in thresholds of the length dimension.
	DefaultComplexitySimpleTokens  = 15
	DefaultComplexityComplexTokens = 400
	// MaxComplexityTokens is the longest prompt the router reads
	// (max_input_chars, at most 20000 characters) in estimated tokens.
	MaxComplexityTokens = 5000
	// MaxComplexityKeywords bounds each keyword list.
	MaxComplexityKeywords = 500
)

// EffectiveComplexityWeights are the configured weights over the defaults.
func (a AutoRoute) EffectiveComplexityWeights() ComplexityWeightValues {
	w := DefaultComplexityWeights
	if a.Complexity == nil || a.Complexity.Weights == nil {
		return w
	}
	c := a.Complexity.Weights
	for _, f := range []struct{ set, to *float64 }{{c.Tokens, &w.Tokens}, {c.Code, &w.Code}, {c.Reasoning, &w.Reasoning}, {c.Technical, &w.Technical}, {c.Simple, &w.Simple}, {c.MultiStep, &w.MultiStep}, {c.Questions, &w.Questions}} {
		if f.set != nil {
			*f.to = *f.set
		}
	}
	return w
}

// EffectiveTokenThresholds are the configured length thresholds over the
// defaults (15 and 400 estimated tokens).
func (a AutoRoute) EffectiveTokenThresholds() (simple, complex int) {
	simple, complex = DefaultComplexitySimpleTokens, DefaultComplexityComplexTokens
	if a.Complexity == nil || a.Complexity.TokenThresholds == nil {
		return simple, complex
	}
	if t := a.Complexity.TokenThresholds; t.Simple != 0 {
		simple = t.Simple
	}
	if t := a.Complexity.TokenThresholds; t.Complex != 0 {
		complex = t.Complex
	}
	return simple, complex
}

func validateComplexityTuning(id string, t *ComplexityTuning) error {
	if t == nil {
		return nil
	}
	if w := t.Weights; w != nil {
		for _, f := range []struct {
			name  string
			value *float64
		}{{"tokens", w.Tokens}, {"code", w.Code}, {"reasoning", w.Reasoning}, {"technical", w.Technical}, {"simple", w.Simple}, {"multi_step", w.MultiStep}, {"questions", w.Questions}} {
			// The negated range also refuses NaN.
			if f.value != nil && !(*f.value >= 0 && *f.value <= 1) {
				return fmt.Errorf("auto-routed model %q: complexity weight %s must be between 0 and 1", id, f.name)
			}
		}
	}
	if k := t.Keywords; k != nil {
		if k.Mode != "" && k.Mode != "extend" && k.Mode != "replace" {
			return fmt.Errorf("auto-routed model %q: complexity keywords mode must be extend or replace", id)
		}
		for _, f := range []struct {
			name string
			list []string
		}{{"code", k.Code}, {"reasoning", k.Reasoning}, {"technical", k.Technical}, {"simple", k.Simple}} {
			if f.list != nil && (len(f.list) == 0 || len(f.list) > MaxComplexityKeywords) {
				return fmt.Errorf("auto-routed model %q: complexity keywords %s needs 1 to %d keywords; set its weight to 0 to turn the dimension off", id, f.name, MaxComplexityKeywords)
			}
			seen := map[string]bool{}
			for _, word := range f.list {
				key := strings.ToLower(strings.TrimSpace(word))
				if key == "" || utf8.RuneCountInString(word) > 100 || seen[key] {
					return fmt.Errorf("auto-routed model %q: complexity keywords %s must be unique and 1 to 100 characters", id, f.name)
				}
				seen[key] = true
			}
		}
	}
	if th := t.TokenThresholds; th != nil {
		simple, complex := AutoRoute{Complexity: t}.EffectiveTokenThresholds()
		if th.Simple < 0 || th.Complex < 0 || simple < 1 || complex <= simple || complex > MaxComplexityTokens {
			return fmt.Errorf("auto-routed model %q: complexity token_thresholds need 1 <= simple < complex <= %d", id, MaxComplexityTokens)
		}
	}
	return nil
}

// validateInputModalities checks a model's declared input modalities.
func validateInputModalities(m Model) error {
	seen := map[string]bool{}
	for _, v := range m.InputModalities {
		if !slices.Contains(InputModalities, v) || seen[v] {
			return fmt.Errorf("model %q: input_modalities takes text, image, audio and file, each once", m.ID)
		}
		seen[v] = true
	}
	return nil
}

// ComplexityClassifier asks a chat alias for the tier. The alias runs as
// the calling key, restricted to that alias, so quota, RPM and the ledger
// see the call; a failure falls back to the local score or to default.
type ComplexityClassifier struct {
	// Mode is model (every request), local_first (the local score decides
	// up to MaxLocalTier) or near_boundary (the model decides only when the
	// score is within BoundaryMargin of a tier limit). The trajectory
	// strategy takes ambiguous: only a turn its score leaves undecided.
	Mode  string `yaml:"mode" json:"mode"`
	Model string `yaml:"model" json:"model"`
	// TimeoutMS bounds the classifier call, 3000 when unset.
	TimeoutMS      int     `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty"`
	MaxLocalTier   string  `yaml:"max_local_tier,omitempty" json:"max_local_tier,omitempty"`
	BoundaryMargin float64 `yaml:"boundary_margin,omitempty" json:"boundary_margin,omitempty"`
	// Fallback is local (the scored tier, default) or default (the
	// default alias) when the classifier fails.
	Fallback string `yaml:"fallback,omitempty" json:"fallback,omitempty"`
}

// EffectiveTimeoutMS defaults to 3000 ms.
func (c ComplexityClassifier) EffectiveTimeoutMS() int {
	if c.TimeoutMS == 0 {
		return 3000
	}
	return c.TimeoutMS
}

// EffectiveBoundaryMargin defaults to 0.05.
func (c ComplexityClassifier) EffectiveBoundaryMargin() float64 {
	if c.BoundaryMargin == 0 {
		return 0.05
	}
	return c.BoundaryMargin
}

// StallEscalation: when the newest assistant tool call repeats at least
// RepeatThreshold times among the last Window calls, the tier goes one up.
type StallEscalation struct {
	Window          int `yaml:"window,omitempty" json:"window,omitempty"`
	RepeatThreshold int `yaml:"repeat_threshold,omitempty" json:"repeat_threshold,omitempty"`
}

// EffectiveWindow defaults to 6 calls.
func (s StallEscalation) EffectiveWindow() int {
	if s.Window == 0 {
		return 6
	}
	return s.Window
}

// EffectiveRepeatThreshold defaults to 3 repeats.
func (s StallEscalation) EffectiveRepeatThreshold() int {
	if s.RepeatThreshold == 0 {
		return 3
	}
	return s.RepeatThreshold
}

// ComplexityBoundaries are the score limits between tiers.
type ComplexityBoundaries struct {
	SimpleMedium     float64 `yaml:"simple_medium" json:"simple_medium"`
	MediumComplex    float64 `yaml:"medium_complex" json:"medium_complex"`
	ComplexReasoning float64 `yaml:"complex_reasoning" json:"complex_reasoning"`
}

// ComplexityKeywordRule sends a prompt containing any keyword to a tier,
// before any scoring.
type ComplexityKeywordRule struct {
	Keywords []string `yaml:"keywords" json:"keywords"`
	Tier     string   `yaml:"tier" json:"tier"`
}

// ComplexityTiers in increasing capability.
var ComplexityTiers = []string{"simple", "medium", "complex", "reasoning"}

// EffectiveBoundaries defaults to 0.15, 0.35 and 0.60.
func (a AutoRoute) EffectiveBoundaries() ComplexityBoundaries {
	if a.Boundaries == nil {
		return ComplexityBoundaries{SimpleMedium: 0.15, MediumComplex: 0.35, ComplexReasoning: 0.60}
	}
	return *a.Boundaries
}

// A semantic route takes at most MaxAutoRouteUtterances examples of at
// most MaxAutoRouteUtteranceChars characters each.
const (
	MaxAutoRouteUtterances     = 100
	MaxAutoRouteUtteranceChars = 500
)

type AutoRouteRoute struct {
	Name        string   `yaml:"name" json:"name"`
	Target      string   `yaml:"target" json:"target"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Utterances  []string `yaml:"utterances" json:"utterances"`
	// Threshold is the minimum cosine similarity, 0.5 when unset.
	Threshold float64 `yaml:"threshold,omitempty" json:"threshold,omitempty"`
}

const DefaultAutoRouteThreshold = 0.5

func (r AutoRouteRoute) EffectiveThreshold() float64 {
	if r.Threshold == 0 {
		return DefaultAutoRouteThreshold
	}
	return r.Threshold
}

func (a AutoRoute) EffectiveMaxInputChars() int {
	if a.MaxInputChars == 0 {
		return 2000
	}
	return a.MaxInputChars
}

// validateRoutingModes runs after every alias is known. A routed alias must be
// a plain chat alias: no chaining through another auto alias or a wildcard.
func (c *Config) validateRoutingModes() error {
	byID := map[string]*Model{}
	for i := range c.Models {
		// An auto-routed alias has no targets; the API and console read an
		// empty list, never null.
		if c.Models[i].Targets == nil {
			c.Models[i].Targets = []Target{}
		}
		byID[c.Models[i].ID] = &c.Models[i]
	}
	plainChat := func(id string) bool {
		m := byID[id]
		return m != nil && m.AutoRoute == nil && !IsWildcardAlias(id) && m.Supports("chat")
	}
	for _, m := range c.Models {
		for _, t := range m.Targets {
			if len(t.Tags) > 8 {
				return fmt.Errorf("model %q target %q has more than 8 tags", m.ID, t.Provider)
			}
			for k, v := range t.Tags {
				allowed, known := c.UsageTags.AllowedValues[k]
				// A tag no request can carry would make the target unreachable.
				if !ValidUsageTagToken(k) || !ValidUsageTagToken(v) || (len(c.UsageTags.AllowedValues) > 0 && (!known || !slices.Contains(allowed, v))) {
					return fmt.Errorf("model %q target %q tag %s=%s is not a permitted usage tag", m.ID, t.Provider, k, v)
				}
			}
		}
		for _, fb := range []string{m.ContextWindowFallback, m.ContentPolicyFallback} {
			if fb != "" && (fb == m.ID || !plainChat(fb)) {
				return fmt.Errorf("model %q: fallback %q must be another chat alias that is not auto-routed or a wildcard", m.ID, fb)
			}
		}
		if !validPolicyEnum(routingStrategyPolicy, m.RoutingStrategy) {
			return fmt.Errorf("model %q: routing_strategy must be ordered, cost or least_busy", m.ID)
		}
		switch m.RoutingStrategy {
		case "", "ordered":
		case "cost", "least_busy":
			weighted := false
			for _, t := range m.Targets {
				weighted = weighted || t.Weight != nil
			}
			if len(m.Targets) < 2 || weighted || m.LatencyRouting != nil || m.AutoRoute != nil {
				return fmt.Errorf("model %q: routing_strategy %q needs two or more targets and no weights, latency_routing or auto_route", m.ID, m.RoutingStrategy)
			}
		default:
			return fmt.Errorf("model %q: routing_strategy must be ordered, cost or least_busy", m.ID)
		}
	}
	total := 0
	for _, m := range c.Models {
		a := m.AutoRoute
		if a == nil {
			continue
		}
		surfaces := !slices.ContainsFunc(m.Capabilities, func(c string) bool { return !slices.Contains(AutoRouteCapabilities, c) })
		if len(m.Targets) > 0 || IsWildcardAlias(m.ID) || m.Retry != nil || m.Cache != nil || m.LatencyRouting != nil || !surfaces {
			return fmt.Errorf("auto-routed model %q takes no targets, retry, cache or latency routing, and serves chat, messages and responses only; the routed aliases carry those", m.ID)
		}
		// A routed alias answers on every surface the router declares
		// (chat when it declares none), so no request is routed to an alias
		// that cannot serve it.
		candidate := func(id string) bool {
			c := byID[id]
			if c == nil || c.AutoRoute != nil || IsWildcardAlias(id) {
				return false
			}
			for _, capability := range AutoRouteCapabilities {
				if m.Supports(capability) && !c.Supports(capability) {
					return false
				}
			}
			return true
		}
		if len(m.InputModalities) > 0 {
			return fmt.Errorf("auto-routed model %q declares no input_modalities: the aliases it routes to do", m.ID)
		}
		if !candidate(a.Default) {
			return fmt.Errorf("auto-routed model %q: default %q must be an alias that is not auto-routed or a wildcard and serves every capability of the router", m.ID, a.Default)
		}
		if a.Strategy != "complexity" && a.Complexity != nil {
			return fmt.Errorf("auto-routed model %q: complexity belongs to the complexity strategy", m.ID)
		}
		if a.Strategy != AutoRouteTrajectory && a.Trajectory != nil {
			return fmt.Errorf("auto-routed model %q: trajectory belongs to the trajectory strategy", m.ID)
		}
		if a.Strategy == AutoRouteTrajectory {
			if !c.Features["tool_aware_routing"] {
				return fmt.Errorf("auto-routed model %q: the trajectory strategy requires the tool_aware_routing feature", m.ID)
			}
			if err := validateTrajectory(m.ID, a, candidate, plainChat); err != nil {
				return err
			}
			if a.Session != nil {
				return fmt.Errorf("auto-routed model %q: session belongs to the semantic and complexity strategies; the trajectory strategy holds sessions with trajectory.hold", m.ID)
			}
			if total += a.EffectiveTrajectory().EffectiveHold().Capacity(); total > MaxAffinityEntriesTotal {
				return fmt.Errorf("trajectory hold max_entries of every alias together exceed %d", MaxAffinityEntriesTotal)
			}
			continue
		}
		if err := validateAutoRouteSession(c, m.ID, a); err != nil {
			return err
		}
		if a.Session != nil {
			if total += a.Session.Capacity(); total > MaxAffinityEntriesTotal {
				return fmt.Errorf("session and trajectory hold max_entries of every alias together exceed %d", MaxAffinityEntriesTotal)
			}
		}
		if a.Strategy == "complexity" {
			if err := validateComplexity(m.ID, a, candidate, plainChat); err != nil {
				return err
			}
			continue
		}
		if !validPolicyEnum(autoStrategyPolicy, a.Strategy) {
			return fmt.Errorf("auto-routed model %q: strategy must be semantic, complexity or trajectory", m.ID)
		}
		if len(a.Tiers) > 0 || a.Boundaries != nil || len(a.KeywordRules) > 0 || a.Classifier != nil || a.StallEscalation != nil {
			return fmt.Errorf("auto-routed model %q: tiers, boundaries, keyword_rules, classifier and stall_escalation belong to the complexity and trajectory strategies", m.ID)
		}
		if e := byID[a.EmbeddingModel]; e == nil || e.AutoRoute != nil || IsWildcardAlias(a.EmbeddingModel) || !e.Supports("embeddings") {
			return fmt.Errorf("auto-routed model %q: embedding_model %q must be an embeddings alias", m.ID, a.EmbeddingModel)
		}
		if a.MaxInputChars < 0 || a.MaxInputChars > 20000 || len(a.Routes) == 0 || len(a.Routes) > 32 {
			return fmt.Errorf("auto-routed model %q needs 1 to 32 routes and max_input_chars up to 20000", m.ID)
		}
		names := map[string]bool{}
		for _, r := range a.Routes {
			if r.Name == "" || len(r.Name) > 64 || names[r.Name] || r.Name == "default" {
				return fmt.Errorf("auto-routed model %q has an empty, long, reserved or duplicate route name %q", m.ID, r.Name)
			}
			names[r.Name] = true
			if !candidate(r.Target) {
				return fmt.Errorf("auto-routed model %q route %q: target %q must be an alias that is not auto-routed or a wildcard and serves every capability of the router", m.ID, r.Name, r.Target)
			}
			if !validPolicyProbability(r.Threshold, 1) || len(r.Utterances) == 0 || len(r.Utterances) > MaxAutoRouteUtterances {
				return fmt.Errorf("auto-routed model %q route %q needs 1 to 100 utterances and a threshold between 0 and 1", m.ID, r.Name)
			}
			if len(r.Description) > 500 {
				return fmt.Errorf("auto-routed model %q route %q: description is at most 500 bytes of UTF-8", m.ID, r.Name)
			}
			for _, u := range r.Utterances {
				if strings.TrimSpace(u) == "" || utf8.RuneCountInString(u) > MaxAutoRouteUtteranceChars {
					return fmt.Errorf("auto-routed model %q route %q has an empty or longer than 500 characters utterance", m.ID, r.Name)
				}
			}
		}
	}
	return nil
}

func validateClassifier(id string, a *AutoRoute, plainChat func(string) bool) error {
	if st := a.StallEscalation; st != nil {
		w, r := st.EffectiveWindow(), st.EffectiveRepeatThreshold()
		if st.Window < 0 || w < 2 || w > 50 || st.RepeatThreshold < 0 || r < 2 || r > w {
			return fmt.Errorf("auto-routed model %q: stall_escalation needs a window of 2 to 50 calls and a repeat_threshold from 2 up to the window", id)
		}
	}
	c := a.Classifier
	if c == nil {
		return nil
	}
	if c.Model == "" || !plainChat(c.Model) {
		return fmt.Errorf("auto-routed model %q: classifier model %q must be a chat alias that is not auto-routed or a wildcard", id, c.Model)
	}
	if c.TimeoutMS < 0 || c.TimeoutMS > 0 && (c.TimeoutMS < 100 || c.TimeoutMS > 30000) {
		return fmt.Errorf("auto-routed model %q: classifier timeout_ms must be between 100 and 30000", id)
	}
	if c.Fallback != "" && c.Fallback != "local" && c.Fallback != "default" {
		return fmt.Errorf("auto-routed model %q: classifier fallback must be local or default", id)
	}
	switch c.Mode {
	case "model":
		if c.MaxLocalTier != "" || c.BoundaryMargin != 0 {
			return fmt.Errorf("auto-routed model %q: max_local_tier belongs to local_first and boundary_margin to near_boundary", id)
		}
	case "local_first":
		// The most capable tier would let the local score decide everything
		// and never call the classifier.
		if !slices.Contains(ComplexityTiers[:len(ComplexityTiers)-1], c.MaxLocalTier) || c.BoundaryMargin != 0 {
			return fmt.Errorf("auto-routed model %q: local_first needs max_local_tier simple, medium or complex, and no boundary_margin", id)
		}
	case "near_boundary":
		if !validPolicyProbability(c.BoundaryMargin, 0.5) || c.MaxLocalTier != "" {
			return fmt.Errorf("auto-routed model %q: near_boundary takes a boundary_margin from 0 to 0.5 and no max_local_tier", id)
		}
	default:
		return fmt.Errorf("auto-routed model %q: classifier mode must be model, local_first or near_boundary", id)
	}
	return nil
}

func validateComplexity(id string, a *AutoRoute, candidate, plainChat func(string) bool) error {
	if a.EmbeddingModel != "" || len(a.Routes) > 0 || a.MaxInputChars < 0 || a.MaxInputChars > 20000 {
		return fmt.Errorf("auto-routed model %q: the complexity strategy takes tiers, not embedding_model or routes", id)
	}
	known := map[string]bool{}
	for _, t := range ComplexityTiers {
		known[t] = true
	}
	if len(a.Tiers) == 0 {
		return fmt.Errorf("auto-routed model %q: complexity needs tiers (simple, medium, complex, reasoning)", id)
	}
	for tier, alias := range a.Tiers {
		if !known[tier] || !candidate(alias) {
			return fmt.Errorf("auto-routed model %q: tier %q must be simple, medium, complex or reasoning and point to an alias that is not auto-routed or a wildcard and serves every capability of the router", id, tier)
		}
	}
	if b := a.Boundaries; b != nil && !(0 < b.SimpleMedium && b.SimpleMedium < b.MediumComplex && b.MediumComplex < b.ComplexReasoning && b.ComplexReasoning <= 1) {
		return fmt.Errorf("auto-routed model %q: boundaries must increase within (0, 1]", id)
	}
	if err := validateComplexityTuning(id, a.Complexity); err != nil {
		return err
	}
	if len(a.KeywordRules) > 32 {
		return fmt.Errorf("auto-routed model %q: at most 32 keyword_rules", id)
	}
	for _, r := range a.KeywordRules {
		if !known[r.Tier] || len(r.Keywords) == 0 || len(r.Keywords) > 100 {
			return fmt.Errorf("auto-routed model %q: each keyword rule needs 1 to 100 keywords and a known tier", id)
		}
		for _, k := range r.Keywords {
			if strings.TrimSpace(k) == "" || utf8.RuneCountInString(k) > 100 {
				return fmt.Errorf("auto-routed model %q: keywords must be 1 to 100 characters", id)
			}
		}
	}
	return validateClassifier(id, a, plainChat)
}

// RoutingHelperGap reports a model ceiling (a team policy, or an
// organization's allowed_models with nil scopes) that lets a caller reach an
// auto-routing alias but not an alias it calls on the caller's behalf. The
// embedding and classifier calls run under the same ceiling, so without
// their alias they are refused and every request silently goes to the
// default; refusing the ceiling instead makes the gap visible when it is set.
func (c *Config) RoutingHelperGap(allowed, scopes []string) error {
	if scopes != nil && !slices.ContainsFunc(AutoRouteCapabilities, func(c string) bool { return slices.Contains(scopes, "route:"+c) }) {
		return nil // no surface an auto-routed alias serves, so it is unreachable
	}
	expanded := c.ExpandModels(allowed)
	reaches := func(alias string) bool {
		return slices.ContainsFunc(expanded, func(entry string) bool { return AllowsModel(entry, alias) })
	}
	// A ceiling that grants only a model alias of the auto-routing
	// model reaches it as well.
	reachesRouted := func(id string) bool {
		if reaches(id) {
			return true
		}
		for _, alias := range c.Models {
			if alias.AliasOf == id && c.FeatureOn("model_aliases") && !alias.Disabled && reaches(alias.ID) {
				return true
			}
		}
		return false
	}
	for _, m := range c.Models {
		a := m.AutoRoute
		if a == nil || !reachesRouted(m.ID) {
			continue
		}
		if a.EmbeddingModel != "" && !reaches(a.EmbeddingModel) {
			return fmt.Errorf("allows auto-routing alias %q but not its embedding alias %q; allow both or neither", m.ID, a.EmbeddingModel)
		}
		if a.EmbeddingModel != "" && scopes != nil && !slices.Contains(scopes, "route:embeddings") {
			return fmt.Errorf("allows auto-routing alias %q but not the route:embeddings scope its embedding alias %q needs", m.ID, a.EmbeddingModel)
		}
		if a.Classifier != nil && a.Classifier.Model != "" && !reaches(a.Classifier.Model) {
			return fmt.Errorf("allows auto-routing alias %q but not its classifier alias %q; allow both or neither", m.ID, a.Classifier.Model)
		}
		if a.Classifier != nil && a.Classifier.Model != "" && scopes != nil && !slices.Contains(scopes, "route:chat") {
			// The classifier is a chat call whatever surface the request
			// came in on.
			return fmt.Errorf("allows auto-routing alias %q but not the route:chat scope its classifier alias %q needs", m.ID, a.Classifier.Model)
		}
	}
	return nil
}
