package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Request ceilings (request_ceilings). See internal/config/request_ceilings.go
// for the three ceilings and the inheritance rule. Here:
//
//   - the stored ceilings (console and API) are a snapshot every replica
//     refreshes every requestCeilingTTL, at once on the replica that wrote;
//     a stored row replaces the YAML entry of the same subject;
//   - the default model fills an empty model of a chat, Responses or
//     Messages request before the alias is resolved, so it is checked like
//     a model the client named;
//   - the caps are applied to the client's body at admission (quota,
//     guardrails and caches see the capped request) and again to every
//     attempt's body after the target's own request policy, fallbacks
//     included, so neither a target policy nor a translation raises them;
//   - native passthrough cannot be capped, so a caller with an output or
//     effort ceiling is refused there before the send; a Realtime session
//     is capped event by event (realtime_ceilings.go).

const requestCeilingTTL = 30 * time.Second

// requestCeiling is the effective ceiling of one request.
type requestCeiling struct {
	maxOutput    int
	effort       string
	effortRank   int
	defaultModel string
	// injected: the client asked for no output limit and the admission set
	// one, so an attempt may lower it to its target's own maximum.
	injected bool
	sources  []string
}

func (c *requestCeiling) caps() bool { return c != nil && (c.maxOutput > 0 || c.effort != "") }

// ceilingCache is the stored ceilings' snapshot.
type ceilingCache struct {
	mu      sync.Mutex
	at      time.Time
	loaded  bool
	loading chan struct{}
	rows    map[string]config.RequestCeiling
	gen     uint64
}

func ceilingKey(scope, id, team string) string { return scope + "\x00" + id + "\x00" + team }

func (c *ceilingCache) invalidate() {
	c.mu.Lock()
	c.at = time.Time{}
	c.gen++
	c.mu.Unlock()
}

var errCeilingsUnavailable = errors.New("request ceilings unavailable")

// storedCeilings returns the snapshot, refreshing it when stale. One
// refresh runs at a time; with a snapshot others use it meanwhile, and the
// last good one survives a failed refresh. Without any snapshot a failure
// is an error: a ceiling never silently stops applying.
func (s *Server) storedCeilings(ctx context.Context) (map[string]config.RequestCeiling, error) {
	return s.storedCeilingsBounded(ctx, s.config.Load().Storage.Database.AdmissionBound())
}

func (s *Server) storedCeilingsBounded(ctx context.Context, bound time.Duration) (map[string]config.RequestCeiling, error) {
	if s.store == nil {
		return nil, nil
	}
	c := &s.ceilings
	c.mu.Lock()
	if c.loaded && time.Since(c.at) < requestCeilingTTL {
		defer c.mu.Unlock()
		return c.rows, nil
	}
	if c.loading != nil {
		wait := c.loading
		if c.loaded {
			defer c.mu.Unlock()
			return c.rows, nil
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, errCeilingsUnavailable
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.loaded {
			return nil, errCeilingsUnavailable
		}
		return c.rows, nil
	}
	done := make(chan struct{})
	c.loading = done
	gen := c.gen
	c.mu.Unlock()
	lctx, cancel := context.WithTimeout(ctx, bound)
	rows, err := s.store.RequestCeilings(lctx)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loading = nil
	close(done)
	if err != nil {
		if c.loaded {
			return c.rows, nil
		}
		return nil, errCeilingsUnavailable
	}
	next := make(map[string]config.RequestCeiling, len(rows))
	for _, row := range rows {
		next[ceilingKey(row.Scope, row.Subject, row.TeamID)] = row.Ceiling
	}
	c.rows, c.loaded = next, true
	if gen == c.gen {
		c.at = time.Now()
	}
	return c.rows, nil
}

// yamlCeiling finds the YAML entry of one subject.
func yamlCeiling(c *config.Config, scope, id, team string) (config.RequestCeiling, bool) {
	for _, entry := range c.RequestCeilings {
		if es, eid, eteam := entry.Subject(); es == scope && eid == id && eteam == team {
			return entry, true
		}
	}
	return config.RequestCeiling{}, false
}

// ceilingOf is one subject's ceiling: the stored row, else the YAML entry.
func ceilingOf(c *config.Config, stored map[string]config.RequestCeiling, scope, id, team string) (config.RequestCeiling, string, bool) {
	if id == "" {
		return config.RequestCeiling{}, "", false
	}
	key := ceilingKey(scope, id, team)
	if row, ok := stored[key]; ok {
		return row, "stored", true
	}
	if entry, ok := yamlCeiling(c, scope, id, team); ok {
		return entry, "yaml", true
	}
	return config.RequestCeiling{}, "", false
}

// ceilingLevels are the subjects of a request, widest first.
func ceilingLevels(organization string, k *config.Key, endUser string) [][3]string {
	team, key := "", ""
	if k != nil {
		team, key = k.Team, k.ID
	}
	levels := [][3]string{{config.CeilingOrganization, organization, ""}, {config.CeilingTeam, team, team}, {config.CeilingKey, key, ""}}
	if team != "" {
		levels = append(levels, [3]string{config.CeilingEndUser, endUser, team})
	}
	return levels
}

// combineCeilings: the smallest output cap, the lowest effort, the most
// specific default model.
func combineCeilings(entries []config.RequestCeiling, sources []string) *requestCeiling {
	out := &requestCeiling{effortRank: math.MaxInt}
	for i, e := range entries {
		if e.MaxOutputTokens > 0 && (out.maxOutput == 0 || e.MaxOutputTokens < out.maxOutput) {
			out.maxOutput = e.MaxOutputTokens
		}
		if rank, ok := config.ReasoningEffortRank(e.ReasoningEffort); ok && rank < out.effortRank {
			out.effort, out.effortRank = e.ReasoningEffort, rank
		}
		if e.DefaultModel != "" {
			out.defaultModel = e.DefaultModel
		}
		out.sources = append(out.sources, sources[i])
	}
	if out.maxOutput == 0 && out.effort == "" && out.defaultModel == "" {
		return nil
	}
	return out
}

// effectiveCeiling is the request's ceiling, or nil when none applies.
func (s *Server) effectiveCeiling(ctx context.Context, c *config.Config, organization string, k *config.Key, endUser string) (*requestCeiling, error) {
	if c == nil || !c.Features[config.RequestCeilingsFlag] || k == nil {
		return nil, nil
	}
	stored, err := s.storedCeilings(ctx)
	if err != nil {
		return nil, err
	}
	var entries []config.RequestCeiling
	var sources []string
	for _, level := range ceilingLevels(organization, k, endUser) {
		if entry, source, ok := ceilingOf(c, stored, level[0], level[1], level[2]); ok {
			entries = append(entries, entry)
			sources = append(sources, level[0]+":"+source)
		}
	}
	return combineCeilings(entries, sources), nil
}

// requestEndUser is the end user the request declares: the header the
// caller captured, else the body's OpenAI user field.
func (s *Server) requestEndUser(r *http.Request, body map[string]json.RawMessage) string {
	if !s.current(r).Features["end_user_tracking"] {
		return ""
	}
	if u := usageFor(r); u != nil && u.endUser != "" {
		return u.endUser
	}
	var v string
	if raw, ok := body["user"]; ok && json.Unmarshal(raw, &v) == nil && corekit.ValidEndUser(v) {
		return v
	}
	return ""
}

func requestOrganization(r *http.Request) string {
	if u := usageFor(r); u != nil {
		return u.organization
	}
	return ""
}

// requestCeilingFor resolves the request's ceiling once and keeps it on the
// usage state for the attempts; it answers 503 when it cannot be read.
func (s *Server) requestCeilingFor(w http.ResponseWriter, r *http.Request, k *config.Key, body map[string]json.RawMessage) (*requestCeiling, bool) {
	u := usageFor(r)
	if u != nil && u.ceilingResolved {
		return u.ceiling, true
	}
	ceiling, err := s.effectiveCeiling(r.Context(), s.current(r), requestOrganization(r), k, s.requestEndUser(r, body))
	if err != nil {
		w.Header().Set("Retry-After", "1")
		s.fail(w, r, 503, "request_ceilings_unavailable", "Request ceilings could not be read; retry", err)
		return nil, false
	}
	if u != nil {
		u.ceiling, u.ceilingResolved = ceiling, true
	}
	return ceiling, true
}

// applyDefaultModel fills an absent or empty model with the effective
// default model. It reports false after answering an error.
func (s *Server) applyDefaultModel(w http.ResponseWriter, r *http.Request, k *config.Key, body map[string]json.RawMessage) (changed, ok bool) {
	if body == nil || !s.current(r).Features[config.RequestCeilingsFlag] {
		return false, true
	}
	if raw, present := body["model"]; present {
		var name string
		if json.Unmarshal(raw, &name) != nil || name != "" {
			return false, true
		}
	}
	ceiling, ok := s.requestCeilingFor(w, r, k, body)
	if !ok {
		return false, false
	}
	if ceiling == nil || ceiling.defaultModel == "" {
		return false, true
	}
	body["model"], _ = json.Marshal(ceiling.defaultModel)
	w.Header().Set("X-Gateway-Default-Model", ceiling.defaultModel)
	return true, true
}

// refuseUncappable refuses a route the gateway cannot cap (native
// passthrough) for a caller with an output or effort ceiling.
func (s *Server) refuseUncappable(w http.ResponseWriter, r *http.Request, k *config.Key, route string) bool {
	if !s.current(r).Features[config.RequestCeilingsFlag] {
		return false
	}
	ceiling, ok := s.requestCeilingFor(w, r, k, nil)
	if !ok {
		return true
	}
	if !ceiling.caps() {
		return false
	}
	problem(w, 422, "request_ceiling_unsupported", "A request ceiling applies to this caller and "+route+" cannot be capped; use an endpoint the gateway can cap, or remove the ceiling")
	return true
}

// modelOutputMaximum is the smallest output maximum the quota rates know
// for the alias's targets, 0 when none is known.
func modelOutputMaximum(c *config.Config, m *config.Model) int {
	least := 0
	if m == nil {
		return 0
	}
	for _, t := range m.Targets {
		if max := targetOutputMaximum(c, t); max > 0 && (least == 0 || max < least) {
			least = max
		}
	}
	return least
}

// targetOutputMaximum is the model's own output maximum from the quota
// rate of the target's provider and model, 0 when unknown.
func targetOutputMaximum(c *config.Config, t config.Target) int {
	if c == nil {
		return 0
	}
	for _, rate := range c.Quotas.Rates {
		if rate.ProviderID == t.Provider && rate.Model == t.Model && rate.MaxOutputTokens > 0 && rate.MaxOutputTokens <= math.MaxInt32 {
			return int(rate.MaxOutputTokens)
		}
	}
	return 0
}

// Thinking token budgets of each effort, as the gateway itself translates
// an effort (bedrock.go and cohere_chat.go); xhigh and max cap only effort
// words (-1: no budget cap).
func thinkingBudgetCap(rank int, table map[string]int) int {
	switch {
	case rank <= 0:
		return 0
	case rank <= 2:
		return table["low"]
	case rank == 3:
		return table["medium"]
	case rank == 4:
		return table["high"]
	}
	return -1
}

// ceilingBody applies a ceiling to one JSON body.
type ceilingBody struct {
	out     map[string]json.RawMessage
	copied  bool
	changed bool
}

func (b *ceilingBody) set(name string, value any) {
	if !b.copied {
		next := make(map[string]json.RawMessage, len(b.out)+1)
		for k, v := range b.out {
			next[k] = v
		}
		b.out, b.copied = next, true
	}
	if value == nil {
		delete(b.out, name)
	} else {
		raw, _ := json.Marshal(value)
		b.out[name] = raw
	}
	b.changed = true
}

func (b *ceilingBody) present(name string) bool {
	raw, ok := b.out[name]
	return ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// wholeNumber reads a positive whole JSON number (500, 500.0, 5e2).
func wholeNumber(raw json.RawMessage) (int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] == '"' {
		return 0, false
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || f < 1 || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// capLimits lowers every output-limit field above limit, and sets field to
// fill when none is present and fill > 0.
func (b *ceilingBody) capLimits(limit, fill int, field string, names ...string) error {
	sent := false
	for _, name := range names {
		if !b.present(name) {
			continue
		}
		sent = true
		n, ok := wholeNumber(b.out[name])
		if !ok {
			return errors.New(name + " must be a positive whole number")
		}
		if n > limit {
			b.set(name, limit)
		}
	}
	if !sent && fill > 0 {
		for _, name := range names {
			if _, ok := b.out[name]; ok {
				b.set(name, nil)
			}
		}
		b.set(field, fill)
	}
	return nil
}

// lowerEffortWord lowers a known effort word above the ceiling to it.
func lowerEffortWord(word string, c *requestCeiling) (string, bool) {
	if rank, ok := config.ReasoningEffortRank(word); ok && rank > c.effortRank {
		return c.effort, true
	}
	return word, false
}

// objectMember edits one member of an object field; f returns the new
// member value and whether it changed (nil removes it).
func editObject(raw json.RawMessage, f func(map[string]any) bool) (map[string]any, bool) {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, false
	}
	if !f(obj) {
		return nil, false
	}
	return obj, true
}

// lowerEffortMember lowers obj[name] when it is an effort word.
func lowerEffortMember(obj map[string]any, name string, c *requestCeiling) bool {
	word, ok := obj[name].(string)
	if !ok {
		return false
	}
	if lowered, changed := lowerEffortWord(word, c); changed {
		obj[name] = lowered
		return true
	}
	return false
}

// capBudgetMember caps obj[name], a thinking token budget; -1 (dynamic)
// counts as unbounded.
func capBudgetMember(obj map[string]any, name string, budget int) bool {
	if budget < 0 {
		return false
	}
	v, ok := obj[name].(float64)
	if !ok || (v >= 0 && v <= float64(budget)) {
		return false
	}
	obj[name] = budget
	return true
}

// thinkingControls lowers the provider-native thinking controls that a
// body forwarded as is may carry: OpenRouter's reasoning {effort,
// max_tokens}, a thinking {budget_tokens} (Claude) or {token_budget}
// (Cohere) object, Gemini's thinking_config, vLLM and Qwen enable_thinking
// switches. It is applied to the body and to its extra_body.
func thinkingControls(obj map[string]any, c *requestCeiling) bool {
	changed := false
	if word, ok := obj["reasoning_effort"].(string); ok {
		if lowered, did := lowerEffortWord(word, c); did {
			obj["reasoning_effort"], changed = lowered, true
		}
	}
	claude := thinkingBudgetCap(c.effortRank, claudeThinkingBudget)
	cohere := thinkingBudgetCap(c.effortRank, cohereThinkingBudget)
	if reasoning, ok := obj["reasoning"].(map[string]any); ok {
		changed = lowerEffortMember(reasoning, "effort", c) || changed
		changed = capBudgetMember(reasoning, "max_tokens", claude) || changed
		if c.effortRank == 0 && reasoning["enabled"] == true {
			reasoning["enabled"], changed = false, true
		}
	}
	if thinking, ok := obj["thinking"].(map[string]any); ok {
		if c.effortRank == 0 {
			if thinking["type"] == "enabled" || thinking["type"] == "adaptive" {
				obj["thinking"], changed = map[string]any{"type": "disabled"}, true
			}
		} else {
			changed = capBudgetMember(thinking, "budget_tokens", claude) || changed
			changed = capBudgetMember(thinking, "token_budget", cohere) || changed
		}
	}
	for _, name := range []string{"thinking_config", "thinkingConfig"} {
		if config, ok := obj[name].(map[string]any); ok {
			changed = geminiThinkingControls(config, c) || changed
		}
	}
	if google, ok := obj["google"].(map[string]any); ok {
		if config, ok := google["thinking_config"].(map[string]any); ok {
			changed = geminiThinkingControls(config, c) || changed
		}
	}
	if c.effortRank == 0 {
		if obj["enable_thinking"] == true {
			obj["enable_thinking"], changed = false, true
		}
		if kwargs, ok := obj["chat_template_kwargs"].(map[string]any); ok && kwargs["enable_thinking"] == true {
			kwargs["enable_thinking"], changed = false, true
		}
	}
	return changed
}

// geminiThinkingControls caps a Gemini thinking budget (thinkingBudget or
// thinking_budget; -1 is dynamic, so unbounded) and lowers a thinking level.
// A ceiling of none sets the budget to 0 and the level to minimal, the
// lowest Gemini has.
func geminiThinkingControls(config map[string]any, c *requestCeiling) bool {
	changed := false
	budget := thinkingBudgetCap(c.effortRank, claudeThinkingBudget)
	for _, name := range []string{"thinkingBudget", "thinking_budget"} {
		v, ok := config[name].(float64)
		if !ok || budget < 0 {
			continue
		}
		if v < 0 || v > float64(budget) {
			config[name], changed = budget, true
		}
	}
	for _, name := range []string{"thinkingLevel", "thinking_level"} {
		word, ok := config[name].(string)
		if !ok {
			continue
		}
		ceiling := c.effort
		if c.effortRank <= 1 {
			ceiling = "minimal"
		}
		if rank, known := configRank(word); known && rank > max(c.effortRank, 1) {
			config[name], changed = ceiling, true
		}
	}
	return changed
}

func configRank(word string) (int, bool) { return config.ReasoningEffortRank(word) }

// capChatBody applies the ceiling to a canonical Chat Completions body.
// fill is the output limit set when the body has none (0: none set).
func capChatBody(body map[string]json.RawMessage, c *requestCeiling, fill int) (map[string]json.RawMessage, bool, error) {
	b := &ceilingBody{out: body}
	if c.maxOutput > 0 {
		if err := b.capLimits(c.maxOutput, fill, "max_completion_tokens", "max_tokens", "max_completion_tokens"); err != nil {
			return body, false, err
		}
	}
	if c.effort != "" {
		if raw, ok := b.out["reasoning_effort"]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			var word string
			if json.Unmarshal(raw, &word) == nil {
				if lowered, did := lowerEffortWord(word, c); did {
					b.set("reasoning_effort", lowered)
				}
			} else if obj, did := editObject(raw, func(o map[string]any) bool { return lowerEffortMember(o, "effort", c) }); did {
				b.set("reasoning_effort", obj)
			}
		}
		for _, name := range []string{"reasoning", "thinking", "thinking_config", "chat_template_kwargs", "enable_thinking", "extra_body"} {
			raw, ok := b.out[name]
			if !ok {
				continue
			}
			if name == "enable_thinking" {
				if c.effortRank == 0 && bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
					b.set(name, false)
				}
				continue
			}
			// Each field is edited as the member of a one-field object, so
			// the same rules read it at the top level and in extra_body.
			wrapper := map[string]any{}
			var value any
			if json.Unmarshal(raw, &value) != nil {
				continue
			}
			if name == "extra_body" {
				obj, isObject := value.(map[string]any)
				if !isObject {
					continue
				}
				if thinkingControls(obj, c) {
					b.set(name, obj)
				}
				continue
			}
			wrapper[name] = value
			if thinkingControls(wrapper, c) {
				b.set(name, wrapper[name])
			}
		}
	}
	return b.out, b.changed, nil
}

// attemptChatCeiling applies the ceiling to one attempt's Chat Completions
// body, after the target's request policy. A translated provider (not
// openai) has no effort below low: none and minimal there mean no thinking.
func attemptChatCeiling(c *config.Config, ceiling *requestCeiling, t config.Target, protocol string, body map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if !ceiling.caps() {
		return body, nil
	}
	fill := ceiling.maxOutput
	if max := targetOutputMaximum(c, t); max > 0 && max < fill {
		fill = max
	}
	out, _, err := capChatBody(body, ceiling, fill)
	if err != nil {
		return body, err
	}
	if ceiling.injected && ceiling.maxOutput > 0 {
		if max := targetOutputMaximum(c, t); max > 0 {
			b := &ceilingBody{out: out}
			if err := b.capLimits(max, 0, "max_completion_tokens", "max_tokens", "max_completion_tokens"); err == nil {
				out = b.out
			}
		}
	}
	if protocol != "openai" && ceiling.effortRank <= 1 {
		if _, ok := out["reasoning_effort"]; ok {
			b := &ceilingBody{out: out}
			b.set("reasoning_effort", nil)
			out = b.out
		}
	}
	return out, nil
}

// capNativeBody applies the ceiling to a native Messages, Responses or
// generateContent body.
func capNativeBody(capability string, body map[string]json.RawMessage, c *requestCeiling, fill int) (map[string]json.RawMessage, bool, error) {
	b := &ceilingBody{out: body}
	switch capability {
	case "messages":
		if c.maxOutput > 0 {
			if err := b.capLimits(c.maxOutput, fill, "max_tokens", "max_tokens"); err != nil {
				return body, false, err
			}
		}
		if c.effort != "" {
			messagesThinkingCeiling(b, c)
		}
	case "responses":
		if c.maxOutput > 0 {
			if err := b.capLimits(c.maxOutput, fill, "max_output_tokens", "max_output_tokens"); err != nil {
				return body, false, err
			}
		}
		if c.effort != "" {
			if raw, ok := b.out["reasoning"]; ok {
				if obj, did := editObject(raw, func(o map[string]any) bool { return lowerEffortMember(o, "effort", c) }); did {
					b.set("reasoning", obj)
				}
			}
		}
	case "generate_content":
		raw, ok := b.out["generationConfig"]
		name := "generationConfig"
		if snake, snakeOK := b.out["generation_config"]; !ok && snakeOK {
			raw, ok, name = snake, true, "generation_config"
		}
		var gen map[string]any
		if ok && json.Unmarshal(raw, &gen) != nil {
			return body, false, errors.New(name + " must be an object")
		}
		if gen == nil {
			gen = map[string]any{}
		}
		changed := false
		if c.maxOutput > 0 {
			limitName := "maxOutputTokens"
			if _, snake := gen["max_output_tokens"]; snake {
				limitName = "max_output_tokens"
			}
			switch v := gen[limitName].(type) {
			case nil:
				if fill > 0 {
					gen[limitName], changed = fill, true
				}
			case float64:
				if v > float64(c.maxOutput) {
					gen[limitName], changed = c.maxOutput, true
				}
			default:
				return body, false, errors.New(limitName + " must be a positive whole number")
			}
		}
		if c.effort != "" {
			for _, field := range []string{"thinkingConfig", "thinking_config"} {
				if tc, ok := gen[field].(map[string]any); ok {
					changed = geminiThinkingControls(tc, c) || changed
				}
			}
		}
		if changed {
			b.set(name, gen)
		}
	}
	return b.out, b.changed, nil
}

// messagesThinkingCeiling lowers Claude's thinking: a budget is capped, an
// adaptive effort or an output_config effort lowered; a ceiling below low
// turns thinking off (Claude has no lower effort).
func messagesThinkingCeiling(b *ceilingBody, c *requestCeiling) {
	off := c.effortRank <= 1
	if raw, ok := b.out["thinking"]; ok {
		var thinking map[string]any
		if json.Unmarshal(raw, &thinking) == nil && thinking != nil {
			kind, _ := thinking["type"].(string)
			switch {
			case off && (kind == "enabled" || kind == "adaptive"):
				b.set("thinking", map[string]any{"type": "disabled"})
			case kind == "enabled" && capBudgetMember(thinking, "budget_tokens", thinkingBudgetCap(c.effortRank, claudeThinkingBudget)):
				b.set("thinking", thinking)
			}
		}
	}
	if raw, ok := b.out["output_config"]; ok {
		if obj, did := editObject(raw, func(o map[string]any) bool {
			word, isWord := o["effort"].(string)
			if !isWord {
				return false
			}
			if off {
				if rank, known := config.ReasoningEffortRank(word); known && rank > 2 {
					o["effort"] = "low"
					return true
				}
				return false
			}
			return lowerEffortMember(o, "effort", c)
		}); did {
			b.set("output_config", obj)
		}
	}
}

// applyChatCeiling caps a chat call's body at admission (serveChat), so
// quota, guardrails and caches see the capped request.
func (s *Server) applyChatCeiling(w http.ResponseWriter, r *http.Request, k *config.Key, call *chatCall) bool {
	if !s.current(r).Features[config.RequestCeilingsFlag] {
		return true
	}
	ceiling, ok := s.requestCeilingFor(w, r, k, call.body)
	if !ok {
		return false
	}
	if !ceiling.caps() {
		return true
	}
	fill := ceiling.maxOutput
	if max := modelOutputMaximum(s.current(r), call.model); max > 0 && max < fill {
		fill = max
	}
	hadLimit := (&ceilingBody{out: call.body}).present("max_tokens") || (&ceilingBody{out: call.body}).present("max_completion_tokens")
	out, changed, err := capChatBody(call.body, ceiling, fill)
	if err != nil {
		problem(w, 400, "invalid_request", call.clientFields(err.Error()))
		return false
	}
	if !changed {
		return true
	}
	ceiling.injected = !hadLimit && ceiling.maxOutput > 0
	payload, err := marshalUnescaped(out)
	if err != nil {
		return true
	}
	call.body, call.quotaPayload, call.original = out, payload, nil
	w.Header().Set("X-Gateway-Request-Ceiling", ceilingHeader(ceiling))
	return true
}

// applyNativeCeiling caps a native Messages, Responses or generateContent
// body at admission and re-encodes its payload.
func (s *Server) applyNativeCeiling(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, capability string, body map[string]json.RawMessage, payload *[]byte) (map[string]json.RawMessage, bool) {
	if body == nil || !s.current(r).Features[config.RequestCeilingsFlag] {
		return body, true
	}
	ceiling, ok := s.requestCeilingFor(w, r, k, body)
	if !ok {
		return body, false
	}
	if !ceiling.caps() {
		return body, true
	}
	fill := ceiling.maxOutput
	if max := modelOutputMaximum(s.current(r), model); max > 0 && max < fill {
		fill = max
	}
	out, changed, err := capNativeBody(capability, body, ceiling, fill)
	if err != nil {
		problem(w, 400, "invalid_request", err.Error())
		return body, false
	}
	if !changed {
		return body, true
	}
	if encoded, err := json.Marshal(out); err == nil && payload != nil {
		*payload = encoded
	}
	w.Header().Set("X-Gateway-Request-Ceiling", ceilingHeader(ceiling))
	return out, true
}

// attemptNativeCeiling applies the ceiling to one native attempt's body.
func attemptNativeCeiling(c *config.Config, ceiling *requestCeiling, t config.Target, capability string, body map[string]json.RawMessage) map[string]json.RawMessage {
	if !ceiling.caps() {
		return body
	}
	fill := ceiling.maxOutput
	if max := targetOutputMaximum(c, t); max > 0 && max < fill {
		fill = max
	}
	out, _, err := capNativeBody(capability, body, ceiling, fill)
	if err != nil {
		return body
	}
	return out
}

func (s *Server) attemptCeiling(r *http.Request) *requestCeiling {
	if u := usageFor(r); u != nil {
		return u.ceiling
	}
	return nil
}

// ceilingHeader says which ceilings shaped the request.
func ceilingHeader(c *requestCeiling) string {
	out := ""
	if c.maxOutput > 0 {
		out = "max_output_tokens=" + strconv.Itoa(c.maxOutput)
	}
	if c.effort != "" {
		if out != "" {
			out += ", "
		}
		out += "reasoning_effort=" + c.effort
	}
	return out
}

// storeCeilingRow is a stored row as the admin API shows it.
type ceilingView struct {
	Scope           string   `json:"scope"`
	ID              string   `json:"id"`
	Organization    string   `json:"organization,omitempty"`
	Team            string   `json:"team,omitempty"`
	Key             string   `json:"key,omitempty"`
	EndUser         string   `json:"end_user,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	DefaultModel    string   `json:"default_model,omitempty"`
	Source          string   `json:"source"`
	Version         int64    `json:"version"`
	Effective       *effView `json:"effective,omitempty"`
	Enabled         bool     `json:"enabled"`
}

type effView struct {
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	DefaultModel    string   `json:"default_model,omitempty"`
	Levels          []string `json:"levels"`
}
