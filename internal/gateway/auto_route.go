package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Semantic auto routing: an alias with auto_route embeds the last
// user message and sends the request to the alias whose example utterances
// it resembles most. It never widens access: only routes whose target the
// key may call compete, and the embedding runs as the caller, so quotas and
// the ledger see it.

type autoRouteScore struct {
	Route     string  `json:"route"`
	Target    string  `json:"target"`
	Score     float64 `json:"score"`
	Threshold float64 `json:"threshold"`
	Permitted bool    `json:"permitted"`
	// passed is the unrounded score at or above the threshold.
	passed bool
}

type autoRouteDecision struct {
	Route  string           `json:"route"`
	Target string           `json:"target"`
	Score  float64          `json:"score"`
	Reason string           `json:"reason"`
	Scores []autoRouteScore `json:"scores"`
	// Tier and Signals explain a complexity decision.
	Tier    string   `json:"tier,omitempty"`
	Signals []string `json:"signals,omitempty"`
	// Classifier says whether the model classifier ran and what it said.
	Classifier *classifierOutcome `json:"classifier,omitempty"`
	// Dimensions are the complexity score's terms, one per dimension.
	Dimensions []complexityDimension `json:"dimensions,omitempty"`
	// Modality says what modality routing did with image, audio or file
	// input (auto_route.modality_routing).
	Modality *modalityOutcome `json:"modality,omitempty"`
	// Hold says what the session hold of a semantic or complexity router
	// did (auto_route.session).
	Hold *sessionHoldOutcome `json:"session_hold,omitempty"`
	// The rest explains a trajectory decision. Detail is why
	// nothing was decided, Override which override fired, Direction a move
	// to another tier, Transition what the turn did to the prompt cache.
	Strategy      string `json:"strategy,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Override      string `json:"override,omitempty"`
	Direction     string `json:"direction,omitempty"`
	Transition    string `json:"transition,omitempty"`
	HoldRemaining int    `json:"hold_remaining,omitempty"`
	WindowResults int    `json:"window_results,omitempty"`
	Stateless     bool   `json:"stateless,omitempty"`
}

// autoRouteInput is what a decision reads from one request, whatever the
// surface it came in on.
type autoRouteInput struct {
	history agentHistory
	// session is the request's session scope for trajectory holds, nil
	// without a usable identifier.
	session   *affinityKey
	requestID string
	// dryRun decides without writing session state (the routing test),
	// and testState stands for the session's record in that test.
	dryRun    bool
	testState *trajectoryState
	// testHold stands for the session's hold of a semantic or complexity
	// router in that test.
	testHold *sessionHoldState
	// modalities is the request's non-text input, read only when the
	// router has modality_routing on.
	modalities inputModalities
}

// complexityDecision scores the prompt, lets the classifier override the
// tier when one is configured and the score is not confident, escalates a
// stalled tool loop, then maps the tier to its alias. A tier the key may not
// call falls to the default, never to a more capable tier.
func (s *Server) complexityDecision(ctx context.Context, d autoRouteDecision, k *config.Key, model *config.Model, in autoRouteInput, permitted func(string) bool) autoRouteDecision {
	text, requestID := in.history.lastUserText, in.requestID
	a := model.AutoRoute
	r := scoreComplexity(text, a, in.dryRun)
	d.Tier, d.Signals, d.Score, d.Reason, d.Dimensions = r.Tier, r.Signals, math.Round(r.Score*10000)/10000, "complexity", r.Dimensions
	if r.Rule {
		// A keyword rule is the operator's explicit choice: no model call.
		d.Reason = "keyword_rule"
	} else if c := a.Classifier; c != nil {
		d.Classifier = &classifierOutcome{Mode: c.Mode, Outcome: "skipped"}
		if !classifierDecidesLocally(c, r, a.EffectiveBoundaries()) {
			tier, err := s.classifyTier(ctx, k, model, text, requestID+".classify")
			if err == nil {
				d.Tier, d.Reason, d.Classifier.Outcome, d.Classifier.Tier = tier, "classifier", "decided", tier
			} else {
				d.Classifier.Outcome, d.Classifier.Error, d.Reason = "failed", err.Error(), "classifier_fallback"
				if err.Error() != "circuit_open" {
					s.log.WarnContext(ctx, "auto_route_classifier_failed", "model", model.ID, "classifier", c.Model, "cause", err.Error())
				}
				if c.Fallback == "default" {
					// The operator chose the default alias over the local score.
					return d
				}
			}
		}
	}
	if st := a.StallEscalation; st != nil && historyStalled(in.history, st.EffectiveWindow(), st.EffectiveRepeatThreshold()) {
		if next := escalateTier(a, d.Tier); next != d.Tier {
			d.Tier = next
			d.Signals = append(d.Signals, "stalled tool loop")
		}
	}
	tier, alias := tierAlias(a, d.Tier)
	if alias == "" || !permitted(alias) {
		d.Reason = "tier_not_permitted"
		return d
	}
	d.Route, d.Target = tier, alias
	return d
}

// autoRouteIndex holds normalized utterance vectors, per route.
type autoRouteIndex struct {
	routes [][][]float64
}

const autoRouteEmbedBatch = 64

// autoRouteIndexKey identifies what the vectors depend on: the routes and
// also the embedding alias they were computed with, as it resolves now, and
// that alias's provider connections. Repointing the alias to another model
// or endpoint changes the vector space, so the old index must not be reused.
func autoRouteIndexKey(c *config.Config, m *config.Model) string {
	h := sha256.New()
	spec, _ := json.Marshal(m.AutoRoute)
	for _, part := range [][]byte{[]byte(m.ID), spec, autoRouteEmbedding(c, m)} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		h.Write(size[:])
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func autoRouteEmbedding(c *config.Config, m *config.Model) []byte {
	if m.AutoRoute == nil {
		return nil
	}
	e, _ := c.ResolveModel(m.AutoRoute.EmbeddingModel)
	if e == nil {
		return nil
	}
	model, _ := json.Marshal(e)
	return append(append(model, 0), targetConnections(c, e)...)
}

// embeddingStatusError is a refused in-process embeddings call; callers
// that answer a client (tool search) map its status, others log it.
type embeddingStatusError struct{ status int }

func (e embeddingStatusError) Error() string { return fmt.Sprintf("embedding status %d", e.status) }

// embedAs runs /v1/embeddings through the gateway as caller and returns
// unit vectors in input order.
func (s *Server) embedAs(ctx context.Context, caller *config.Key, alias string, inputs []string, requestID string) ([][]float64, error) {
	out := make([][]float64, 0, len(inputs))
	dims := 0
	for start := 0; start < len(inputs); start += autoRouteEmbedBatch {
		batch := inputs[start:min(start+autoRouteEmbedBatch, len(inputs))]
		body, _ := json.Marshal(map[string]any{"model": alias, "input": batch, "encoding_format": "float"})
		rec := s.internalCall(ctx, "POST", "/v1/embeddings", body, caller, requestID)
		if rec.Code != http.StatusOK {
			return nil, embeddingStatusError{status: rec.Code}
		}
		var resp struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &resp) != nil || len(resp.Data) != len(batch) {
			return nil, errors.New("embedding response does not match the input")
		}
		vectors := make([][]float64, len(batch))
		for _, row := range resp.Data {
			if row.Index < 0 || row.Index >= len(batch) || vectors[row.Index] != nil || len(row.Embedding) == 0 || dims != 0 && len(row.Embedding) != dims {
				return nil, errors.New("embedding response has invalid vectors")
			}
			dims = len(row.Embedding)
			norm := 0.0
			for _, v := range row.Embedding {
				norm += v * v
			}
			if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
				return nil, errors.New("embedding response has a degenerate vector")
			}
			norm = math.Sqrt(norm)
			unit := make([]float64, dims)
			for i, v := range row.Embedding {
				unit[i] = v / norm
			}
			vectors[row.Index] = unit
		}
		out = append(out, vectors...)
	}
	return out, nil
}

// routeIndex embeds a model's utterances once per configuration of that
// model; concurrent first requests wait for one build instead of each
// paying for it.
func (s *Server) routeIndex(ctx context.Context, c *config.Config, m *config.Model, caller *config.Key, requestID string) (*autoRouteIndex, error) {
	key, conditional := autoRouteIndexConditionalKey(c, m, caller)
	if conditional && s.config.Load() != c.Snapshot() {
		return nil, errors.New("routing configuration changed")
	}
	if index, ok := s.autoRouteIndexes.Load(key); ok {
		return index.(*autoRouteIndex), nil
	}
	lock, _ := s.autoRouteBuilds.LoadOrStore(key, make(chan struct{}, 1))
	build := lock.(chan struct{})
	select {
	case build <- struct{}{}:
		defer func() {
			// The build lock lives only while a build runs: every
			// configuration ever seen used to leave its entry behind.
			// Waiters already holding this channel re-check the index
			// before building.
			s.autoRouteBuilds.CompareAndDelete(key, build)
			<-build
		}()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if index, ok := s.autoRouteIndexes.Load(key); ok {
		return index.(*autoRouteIndex), nil
	}
	var texts []string
	for _, r := range m.AutoRoute.Routes {
		texts = append(texts, r.Utterances...)
	}
	vectors, err := s.embedAs(ctx, caller, m.AutoRoute.EmbeddingModel, texts, requestID)
	if err != nil {
		return nil, err
	}
	if conditional {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.config.Load() != c.Snapshot() {
			return nil, errors.New("routing configuration changed")
		}
	}
	index := &autoRouteIndex{}
	for _, r := range m.AutoRoute.Routes {
		index.routes = append(index.routes, vectors[:len(r.Utterances)])
		vectors = vectors[len(r.Utterances):]
	}
	// Indexes of replaced configurations are dropped wholesale; rebuilding
	// the live ones costs one embedding call each.
	s.autoRouteCount.Add(1)
	if s.autoRouteCount.Load() > 64 {
		s.autoRouteIndexes.Clear()
		s.autoRouteCount.Store(1)
	}
	s.autoRouteIndexes.Store(key, index)
	return index, nil
}

// decideAutoRoute decides a request, then moves it off an alias that cannot
// take its image, audio or file input when modality routing is on. A
// request no alias of the router can serve is refused before any helper
// call; the trajectory strategy applies the move before it records the
// turn, so a move is never held.
func (s *Server) decideAutoRoute(ctx context.Context, c *config.Config, k *config.Key, m *config.Model, in autoRouteInput) autoRouteDecision {
	a := m.AutoRoute
	permitted := func(alias string) bool {
		target, _ := c.ResolveModel(alias)
		return target != nil && !target.Disabled && allowed(k, alias)
	}
	if in.modalities != 0 {
		if refused := s.modalityPrecheck(c, a, in.modalities, permitted); refused != nil {
			return autoRouteDecision{Route: "default", Reason: "modality_unsupported", Scores: []autoRouteScore{}, Modality: refused}
		}
	}
	d := s.decideStrategy(ctx, c, k, m, in, permitted)
	if d.Strategy != config.AutoRouteTrajectory {
		s.gateModality(c, a, &d, in.modalities, permitted)
	}
	return d
}

func (s *Server) decideStrategy(ctx context.Context, c *config.Config, k *config.Key, m *config.Model, in autoRouteInput, permitted func(string) bool) autoRouteDecision {
	a := m.AutoRoute
	d := autoRouteDecision{Route: "default", Target: a.Default, Scores: []autoRouteScore{}}
	if !permitted(a.Default) {
		d.Target = ""
	}
	if a.Strategy == config.AutoRouteTrajectory {
		// The trajectory reads tool results, not the prompt: a turn with
		// no user text of its own is still routed.
		if !c.Features["tool_aware_routing"] {
			d.Reason = "feature_disabled"
			return d
		}
		return s.trajectoryDecision(ctx, d, c, k, m, in, permitted)
	}
	hold := s.sessionHoldTurn(c, m, in, permitted)
	if hold != nil && hold.pinned(&d) {
		return d
	}
	d = s.decideRequest(ctx, d, c, k, m, in, permitted)
	if hold != nil {
		hold.apply(&d)
	}
	return d
}

// decideRequest decides a semantic or complexity request on what it carries
// alone.
func (s *Server) decideRequest(ctx context.Context, d autoRouteDecision, c *config.Config, k *config.Key, m *config.Model, in autoRouteInput, permitted func(string) bool) autoRouteDecision {
	a := m.AutoRoute
	text, requestID := in.history.lastUserText, in.requestID
	if text == "" {
		d.Reason = "no_text"
		return d
	}
	if a.Strategy == "complexity" {
		return s.complexityDecision(ctx, d, k, m, in, permitted)
	}
	caller := routingCaller(k, a.EmbeddingModel, "route:embeddings")
	// Both embeddings are the router's classification,
	// billed to the caller's team: the index's build too, paid once by the
	// request that finds it missing.
	// Part of the client's request, which is counted once.
	helper := withCountedContext(asHelper(ctx, helperClassifier, requestIDFrom(ctx)), ctx)
	index, err := s.routeIndex(helper, c, m, caller, requestID+".route-index")
	var query [][]float64
	if err == nil {
		query, err = s.embedAs(helper, caller, a.EmbeddingModel, []string{text}, requestID+".route")
	}
	if _, conditional := autoRouteIndexConditionalKey(c, m, caller); conditional && s.config.Load() != c.Snapshot() {
		err = errors.New("routing configuration changed")
	}
	if err != nil || len(query) != 1 || len(index.routes) != len(a.Routes) {
		s.log.WarnContext(ctx, "auto_route_embedding_failed", "model", m.ID, "error", err)
		d.Reason = "embedding_unavailable"
		return d
	}
	best := -1
	for i, r := range a.Routes {
		score := -1.0
		for _, u := range index.routes[i] {
			if len(u) != len(query[0]) {
				continue
			}
			dot := 0.0
			for j := range u {
				dot += u[j] * query[0][j]
			}
			score = max(score, dot)
		}
		item := autoRouteScore{Route: r.Name, Target: r.Target, Score: math.Round(score*10000) / 10000, Threshold: r.EffectiveThreshold(), Permitted: permitted(r.Target), passed: score >= r.EffectiveThreshold()}
		d.Scores = append(d.Scores, item)
		if item.Permitted && item.passed && (best < 0 || score > d.Scores[best].Score) {
			best = i
		}
	}
	if best < 0 {
		d.Reason = "below_threshold"
		return d
	}
	d.Route, d.Target, d.Score, d.Reason = a.Routes[best].Name, a.Routes[best].Target, d.Scores[best].Score, "matched"
	return d
}

// routeAutoModel resolves an auto-routed alias for a request on one of the
// surfaces it serves (chat, messages, responses). It writes the problem and
// returns false when no route the key may use exists.
func (s *Server) routeAutoModel(w http.ResponseWriter, r *http.Request, k *config.Key, model *config.Model, capability string, body map[string]json.RawMessage) (string, *config.Model, bool) {
	c := s.current(r)
	if !c.Features["auto_routing"] {
		problem(w, 404, "feature_disabled", "Auto routing is disabled")
		return "", nil, false
	}
	if !model.AutoRouteServes(capability) || body == nil {
		problem(w, 422, "capability_unsupported", "This auto-routed model does not serve this operation; it serves the chat, messages and responses capabilities it declares")
		return "", nil, false
	}
	a := model.AutoRoute
	if route, ok := r.Context().Value(shadowRouteKey{}).(shadowRoute); ok {
		// A canary shadow copy repeats a request that was already routed:
		// it goes to the alias that served the original, without deciding
		// again, so it cannot land on another tier, call the judge twice or
		// count as a turn.
		routed, _ := c.ResolveModel(route.alias)
		if routed == nil || routed.Disabled || routed.AutoRoute != nil || !allowed(k, route.alias) || !routed.Supports(capability) {
			problem(w, 404, "model_not_found", "Unknown model")
			return "", nil, false
		}
		return route.alias, routed, true
	}
	in := autoRouteInput{history: requestHistory(capability, body, a.EffectiveMaxInputChars()), requestID: requestIDOf(r)}
	if a.ModalityRouting {
		in.modalities = requestModalities(capability, body)
	}
	trajectory := a.Strategy == config.AutoRouteTrajectory && c.Features["tool_aware_routing"]
	if trajectory {
		in.session = s.trajectorySession(r, k, model)
	}
	sessionHold, holdsSessions := sessionHoldAlias(c, model)
	if holdsSessions {
		in.session = s.routerSession(r, k, model, "routing-session-hold-v1", sessionHold.Header)
	}
	started := time.Now()
	d := s.decideAutoRoute(r.Context(), c, k, model, in)
	elapsed := time.Since(started)
	if refused := d.Modality; refused != nil && refused.Refused != "" {
		kinds := strings.Join(refused.Input, " and ")
		if refused.Refused == "not_permitted" {
			problem(w, 403, "model_forbidden", "No route of this auto-routed model that takes "+kinds+" input is allowed for this key")
			return "", nil, false
		}
		problem(w, 422, "modality_unsupported", "No alias this auto-routed model can move the request to takes "+kinds+" input; declare input_modalities on an alias that takes it, or send the request without that content")
		return "", nil, false
	}
	if d.Target == "" {
		problem(w, 403, "model_forbidden", "No route of this auto-routed model is allowed for this key")
		return "", nil, false
	}
	routed, _ := c.ResolveModel(d.Target)
	if routed == nil || routed.Disabled {
		problem(w, 404, "model_not_found", "Unknown model")
		return "", nil, false
	}
	strategy := a.Strategy
	if strategy == "" {
		strategy = "semantic"
	}
	facts := &autoRouteFacts{alias: model.ID, strategy: strategy, route: d.Route, reason: d.Reason, detail: d.Detail, override: d.Override, direction: d.Direction, transition: d.Transition, target: d.Target, confidence: d.Score, holdRemaining: d.HoldRemaining, windowResults: d.WindowResults, stateless: d.Stateless, scored: trajectory}
	facts.baseline = s.autoRouteBaseline(c, k, a)
	w.Header().Set("X-Gateway-Auto-Route", d.Route)
	if !trajectory && (d.Reason == "modality_escalation" || d.Reason == "session_hold") {
		// The other strategies say their reason only when the input or the
		// session's hold moved the request: a fixed word.
		w.Header().Set("X-Gateway-Auto-Route-Reason", d.Reason)
	}
	if holdsSessions && in.session == nil {
		// Counted, so a hold that silently does nothing is visible.
		s.trajectory.stateless(c, model.ID, sessionHold.Capacity())
	}
	if trajectory {
		// The reason and the cache transition are fixed words; nothing of
		// the conversation, the tools or the session goes into a header.
		w.Header().Set("X-Gateway-Auto-Route-Reason", d.Reason)
		if d.Transition != "" {
			w.Header().Set("X-Gateway-Auto-Route-Transition", d.Transition)
		}
		if d.Stateless {
			hold := a.EffectiveTrajectory().EffectiveHold()
			s.trajectory.stateless(c, model.ID, hold.Capacity())
		}
	}
	s.trajectory.metrics.decided(facts, elapsed)
	if u := usageFor(r); u != nil {
		u.autoRoute = model.ID
		u.autoRouteBaseline = facts.baseline
		u.routeFacts = facts
	}
	return d.Target, routed, true
}

// routeAutoIngress routes a Messages or Responses request of an auto-routed
// alias, in the order the chat route uses: the router alias's own rate
// limit, the customer trust check before a helper can call a provider, the
// decision, then the chosen alias's body limit and feature rights. The
// caller goes on with the chosen alias, whose own rate limit it admits.
func (s *Server) routeAutoIngress(w http.ResponseWriter, r *http.Request, k *config.Key, alias string, model *config.Model, capability string, body map[string]json.RawMessage, size int) (string, *config.Model, bool) {
	if !model.AutoRouteServes(capability) || body == nil {
		// Refused before the router's rate slot is spent, as before this change.
		problem(w, 422, "capability_unsupported", "This auto-routed model does not serve this operation; it serves the chat, messages and responses capabilities it declares")
		return "", nil, false
	}
	if capability == "responses" && (responseFieldPresent(body["previous_response_id"]) || responseFieldPresent(body["conversation"])) {
		// Stored state lives at one provider under one model: the router
		// cannot read it and another tier could not continue it.
		problem(w, 422, "stateful_route_unsupported", "Auto-routed models serve stateless Responses: send the conversation in input, without previous_response_id or conversation")
		return "", nil, false
	}
	if !s.admitModelRate(w, r, k, alias) || !s.captureCustomer(w, r) {
		return "", nil, false
	}
	target, routed, ok := s.routeAutoModel(w, r, k, model, capability, body)
	if !ok {
		return "", nil, false
	}
	if !s.withinModelBodyLimit(w, r, routed, false, size) || !s.requireModelFeatures(w, r, k, routed, capability) {
		return "", nil, false
	}
	return target, routed, true
}

// autoRouteBaseline is the most expensive candidate the key may use, at the
// current automatic price: what the request would have cost without the
// router. Empty when no candidate has a price.
func (s *Server) autoRouteBaseline(c *config.Config, k *config.Key, a *config.AutoRoute) string {
	candidates := []string{a.Default}
	for _, r := range a.Routes {
		candidates = append(candidates, r.Target)
	}
	for _, alias := range a.Tiers {
		candidates = append(candidates, alias)
	}
	sort.Strings(candidates[1:])
	prices := s.routePrices(c)
	best, bestPrice := "", -1.0
	for _, alias := range candidates {
		m, _ := c.ResolveModel(alias)
		if m == nil || m.Disabled || len(m.Targets) == 0 || !allowed(k, alias) {
			continue
		}
		if price, ok := prices[priceKey(m.Targets[0].Provider, m.Targets[0].Model)]; ok && price > bestPrice {
			best, bestPrice = alias, price
		}
	}
	return best
}

// testAutoRoute shows the decision and every route score for a sample
// prompt, as an admin would see it with full access.
func (s *Server) testAutoRoute(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	c := s.current(r)
	if !c.Features["auto_routing"] {
		problem(w, 404, "feature_disabled", "Auto routing is disabled")
		return
	}
	var input struct {
		Model string `json:"model"`
		Text  string `json:"text"`
		Team  string `json:"team"`
		// Messages is a Chat Completions conversation, for the decisions
		// that read tool calls and results (trajectory, stall escalation).
		Messages json.RawMessage `json:"messages"`
		// Position and Hold place the test on a tier of the session, as a
		// hold would; without them the conversation is judged from the
		// default tier.
		Position string `json:"position"`
		Hold     int    `json:"hold"`
		// Modalities stands for non-text input (image, audio, file)
		// without sending it; content parts in messages count as well.
		Modalities []string `json:"modalities"`
		// SessionHold is the tier or route a session of a router with
		// auto_route.session holds, to test a request as that session.
		SessionHold string `json:"session_hold"`
	}
	if !decodeAdminJSON(w, r, &input, 1<<20) {
		return
	}
	model, _ := c.ResolveModel(input.Model)
	if model == nil || model.AutoRoute == nil {
		problem(w, 404, "model_not_found", "Unknown auto-routed model")
		return
	}
	a := model.AutoRoute
	text := strings.TrimSpace(input.Text)
	if utf8.RuneCountInString(text) > 20000 || len(input.Team) > 128 || text == "" && len(input.Messages) == 0 || text != "" && len(input.Messages) > 0 {
		problem(w, 400, "invalid_request", "Send text (up to 20000 characters) or messages, not both")
		return
	}
	in := autoRouteInput{requestID: requestIDOf(r), dryRun: true}
	if len(input.Messages) > 0 {
		in.history = chatHistory(input.Messages, a.EffectiveMaxInputChars())
		if !in.history.parsed {
			problem(w, 400, "invalid_request", "messages must be an array of Chat Completions messages")
			return
		}
	} else {
		if utf8.RuneCountInString(text) > a.EffectiveMaxInputChars() {
			text = string([]rune(text)[:a.EffectiveMaxInputChars()])
		}
		in.history = agentHistory{parsed: true, lastUserText: text}
	}
	if a.ModalityRouting {
		if len(input.Messages) > 0 {
			in.modalities = scanModalities(input.Messages)
		}
		for _, name := range input.Modalities {
			bit := modalityBit(name)
			if bit == 0 {
				problem(w, 400, "invalid_request", "modalities takes image, audio and file")
				return
			}
			in.modalities |= bit
		}
	} else if len(input.Modalities) > 0 {
		problem(w, 400, "invalid_request", "modalities needs auto_route.modality_routing on this model")
		return
	}
	if input.SessionHold != "" {
		// The session's hold as a request would find it: a configured tier
		// of a complexity router or a route of a semantic one.
		held := sessionHoldState{valid: true, tier: -1, route: aliasHash(input.SessionHold)}
		known := slices.ContainsFunc(a.Routes, func(r config.AutoRouteRoute) bool { return r.Name == input.SessionHold })
		if a.Strategy == "complexity" {
			held = sessionHoldState{valid: true, tier: slices.Index(config.ComplexityTiers, input.SessionHold)}
			known = a.Tiers[input.SessionHold] != ""
		}
		if _, ok := sessionHoldAlias(c, model); !ok || !known {
			problem(w, 400, "invalid_request", "session_hold is a configured tier or route of a router with auto_route.session")
			return
		}
		in.testHold = &held
	}
	if input.Position != "" || input.Hold != 0 {
		position := slices.Index(config.ComplexityTiers, input.Position)
		if a.Strategy != config.AutoRouteTrajectory || position < 0 || a.Tiers[input.Position] == "" || input.Hold < 0 || input.Hold > config.MaxTrajectoryHoldTurns {
			problem(w, 400, "invalid_request", "position is a configured tier of a trajectory router and hold is 0 to 50")
			return
		}
		// A scope of its own, never a real session's: the test reads the
		// state it describes and writes nothing.
		key := affinityKey(s.routingDigest([]byte("routing-trajectory-test\x00" + requestIDOf(r))))
		in.session = &key
		in.testState = &trajectoryState{valid: true, position: position, hold: input.Hold}
	}
	session, _ := s.readSession(r)
	tester := &config.Key{ID: "auto-route-test", Principal: "auto-route-test:" + session.UserID, Kind: "service_account", Team: input.Team, AllowedModels: []string{"*"}}
	corekit.WriteManagedJSON(w, 200, s.decideAutoRoute(r.Context(), c, tester, model, in))
}

// routingCaller is the caller's key narrowed to one helper alias and route,
// for the calls auto routing makes on the caller's behalf (embeddings, the
// classifier). It keeps the owner, so that spend is attributed to the same
// user or workload as the request it serves.
func routingCaller(k *config.Key, model, scope string) *config.Key {
	return &config.Key{ID: k.ID, Principal: k.Principal, Kind: k.Kind, Team: k.Team, Owner: config.CloneKeyOwner(k.Owner), AllowedModels: []string{model}, Scopes: []string{scope}}
}
