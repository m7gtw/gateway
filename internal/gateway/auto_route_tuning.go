package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Tuning an auto route from logged prompts (auto_route_tuning). Two console
// reads over the captured requests a semantic or complexity alias routed:
//
//   - suggest proposes changes from what the sample shows: prompts that fell
//     to the default just under a route's threshold, as examples for that
//     route (semantic), and words that mark the requests where the
//     classifier's recorded answer differed from the local score, as keyword
//     rules (complexity);
//   - replay decides the same sample again under the saved policy and under
//     a draft, says which requests would be served by another alias and
//     prices the difference at the route price cache.
//
// Neither writes anything: a suggestion is text for the editor and goes live
// only when the model is saved, through the model API and its audit. The
// replay calls no provider. The sample is read through the content capture
// reader scope, per record's team, and audited as a content read.

const (
	tuningDefaultWindow = 7 * 24 * time.Hour
	tuningMaxWindow     = 31 * 24 * time.Hour
	tuningDefaultLimit  = 200
	tuningMaxLimit      = 500
	// tuningDefaultMargin is how far under its threshold a prompt may score
	// and still count as a near miss of a route.
	tuningDefaultMargin = 0.1
	// tuningDefaultSupport is how many requests must back a suggestion.
	tuningDefaultSupport = 3
	// tuningKeywordPrecision is the share of the sample's requests carrying
	// a word that must agree with the tier a keyword rule would force.
	tuningKeywordPrecision = 0.9
	// tuningClusterSimilarity groups near misses that say the same thing.
	tuningClusterSimilarity = 0.85
	tuningMaxSuggestions    = 20
	// tuningReadBound is how long reading and decrypting a sample may take
	// in all; each record's own read has the bound of an admin step.
	tuningReadBound = 60 * time.Second
	// tuningMaxRequestIDs is how many request IDs a move lists.
	tuningMaxRequestIDs = 20
)

// tuningVectors keeps the unit vectors a suggest run paid for, so the
// replay that follows scores a draft without an embeddings call. It is per
// replica and holds no text: a key is the digest of the reader, the
// embedding alias's identity and the text. The reader is part of the key so
// that a replay can only find vectors of its own suggest runs: a shared key
// would let one reader learn, from which draft examples have a vector,
// what another reader's sample held. Bounded by tuningVectorFloats numbers
// (96 MiB, the largest policy and sample at 3072 dimensions) and
// tuningVectorTTL; expired entries go at the next write, then the least
// recently written.
type tuningVectors struct {
	mu     sync.Mutex
	items  map[[sha256.Size]byte]tuningVector
	order  [][sha256.Size]byte
	floats int
	// limit replaces tuningVectorFloats when set.
	limit int
}

type tuningVector struct {
	vector []float64
	at     time.Time
}

const (
	tuningVectorFloats = 12 << 20
	tuningVectorTTL    = 30 * time.Minute
)

func tuningVectorKey(reader string, embedding []byte, text string) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(reader))
	h.Write([]byte{0})
	h.Write(embedding)
	h.Write([]byte{0})
	h.Write([]byte(text))
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

func (t *tuningVectors) put(key [sha256.Size]byte, vector []float64, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.items == nil {
		t.items = map[[sha256.Size]byte]tuningVector{}
	}
	if old, ok := t.items[key]; ok {
		// Same reader, alias and text: the same vector. It is renewed and
		// becomes the newest, so a run never evicts what it just wrote.
		t.floats -= len(old.vector)
		t.order = slices.DeleteFunc(t.order, func(k [sha256.Size]byte) bool { return k == key })
	}
	t.items[key] = tuningVector{vector: vector, at: now}
	t.order = append(t.order, key)
	t.floats += len(vector)
	limit := tuningVectorFloats
	if t.limit > 0 {
		limit = t.limit
	}
	for len(t.order) > 0 && (t.floats > limit || now.Sub(t.items[t.order[0]].at) > tuningVectorTTL) {
		oldest := t.order[0]
		t.order = t.order[1:]
		t.floats -= len(t.items[oldest].vector)
		delete(t.items, oldest)
	}
}

func (t *tuningVectors) get(key [sha256.Size]byte, now time.Time) []float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	item, ok := t.items[key]
	if !ok || now.Sub(item.at) > tuningVectorTTL {
		return nil
	}
	return item.vector
}

type tuningInput struct {
	Model string     `json:"model"`
	Team  string     `json:"team"`
	From  *time.Time `json:"from"`
	To    *time.Time `json:"to"`
	Limit int        `json:"limit"`
	// Margin (suggest, semantic) is how far under a route's threshold a
	// prompt may score and still be proposed as an example of it.
	Margin *float64 `json:"margin"`
	// MinSupport (suggest) is how many requests must back a suggestion.
	MinSupport *int `json:"min_support"`
	// Draft (replay) is the auto_route policy to replay the sample under.
	Draft *config.AutoRoute `json:"draft"`
}

type tuningWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Limit is the most records read, Records how many the range held up
	// to it, Read how many had a prompt this reader may see and Truncated
	// whether the range held more than Limit.
	Limit      int  `json:"limit"`
	Records    int  `json:"records"`
	Read       int  `json:"read"`
	Unreadable int  `json:"unreadable"`
	Truncated  bool `json:"truncated"`
}

// tuningPrompt is what the tuning keeps of one sampled request: the prompt
// text the router reads and the tool call signatures stall escalation
// counts, never the body.
type tuningPrompt struct {
	// record and team name the capture, and view the copy that was read
	// (received or sent), for the audit of a prompt handed to the reader.
	record, team, view string
	requestID          string
	history            agentHistory
	// draft is the same request read with the draft's max_input_chars,
	// when that differs.
	draft          agentHistory
	choice, reason string
	in, out        *int64
}

type tuningSuggestion struct {
	// Kind is utterance (an example for a semantic route) or keyword_rule
	// (a keyword for a complexity tier).
	Kind string `json:"kind"`
	// Reason is weak_match (prompts just under the route's threshold) or
	// different_tier (the classifier's recorded answer differed from the
	// local score).
	Reason   string `json:"reason"`
	Route    string `json:"route,omitempty"`
	Text     string `json:"text,omitempty"`
	Tier     string `json:"tier,omitempty"`
	Keyword  string `json:"keyword,omitempty"`
	Requests int    `json:"requests"`
	// Score and Threshold place an utterance suggestion: the best
	// similarity among the requests it stands for, and the route's bar.
	Score     float64 `json:"score,omitempty"`
	Threshold float64 `json:"threshold,omitempty"`
	// Precision is the share of the sample's requests carrying the keyword
	// that the suggested tier agrees with.
	Precision float64 `json:"precision,omitempty"`
	// source is the sampled request an utterance suggestion quotes.
	source int
}

type tuningMove struct {
	FromRoute  string `json:"from_route"`
	FromTarget string `json:"from_target"`
	ToRoute    string `json:"to_route"`
	ToTarget   string `json:"to_target"`
	Requests   int    `json:"requests"`
	// Priced is how many of them had tokens and a price for both aliases;
	// the two costs sum those only.
	Priced        int      `json:"priced_requests"`
	CostBeforeUSD float64  `json:"cost_before_usd"`
	CostAfterUSD  float64  `json:"cost_after_usd"`
	RequestIDs    []string `json:"request_ids"`
}

// tuningReady admits a tuning read and returns the alias and its policy.
func (s *Server) tuningReady(w http.ResponseWriter, r *http.Request, input *tuningInput) (*config.Config, adminSession, *config.Model, bool) {
	if !s.requireSession(w, r, true) {
		return nil, adminSession{}, nil, false
	}
	c := s.current(r)
	switch {
	case !c.Features["auto_routing"]:
		problem(w, 404, "feature_disabled", "Auto routing is disabled")
		return nil, adminSession{}, nil, false
	case !c.Features["auto_route_tuning"]:
		problem(w, 404, "feature_disabled", "Auto route tuning is disabled")
		return nil, adminSession{}, nil, false
	case !c.Features["content_capture"]:
		problem(w, 404, "feature_disabled", "Content capture is disabled")
		return nil, adminSession{}, nil, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Content capture storage unavailable", errNoStorage)
		return nil, adminSession{}, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	if !decodeAdminJSON(w, r, input, 1<<20) {
		return nil, adminSession{}, nil, false
	}
	model, _ := c.ResolveModel(input.Model)
	if model == nil || model.AutoRoute == nil {
		problem(w, 404, "model_not_found", "Unknown auto-routed model")
		return nil, adminSession{}, nil, false
	}
	if model.AutoRoute.Strategy == config.AutoRouteTrajectory {
		problem(w, 422, "strategy_unsupported", "Tuning reads the prompt; a trajectory route decides on tool results")
		return nil, adminSession{}, nil, false
	}
	now := time.Now().UTC()
	if input.To == nil {
		input.To = &now
	}
	if input.From == nil {
		from := input.To.Add(-tuningDefaultWindow)
		input.From = &from
	}
	if input.Limit == 0 {
		input.Limit = tuningDefaultLimit
	}
	if !input.From.Before(*input.To) || input.To.Sub(*input.From) > tuningMaxWindow || input.Limit < 1 || input.Limit > tuningMaxLimit || len(input.Team) > 128 {
		problem(w, 400, "invalid_request", "from must precede to by at most 31 days and limit is 1 to 500")
		return nil, adminSession{}, nil, false
	}
	session, _ := s.readSession(r)
	return c, session, model, true
}

// tuningSample reads the sample: the newest captured requests the alias
// routed in the window, each decrypted, reduced to what the router reads
// and dropped. A record of a team whose request this reader may not read
// in a copy the record keeps, or that cannot be decoded, counts as
// unreadable.
func (s *Server) tuningSample(w http.ResponseWriter, r *http.Request, c *config.Config, session adminSession, model *config.Model, input tuningInput) ([]tuningPrompt, tuningWindow, bool) {
	window := tuningWindow{From: input.From.UTC(), To: input.To.UTC(), Limit: input.Limit}
	grant, ok := s.contentReader(w, r, session)
	if !ok {
		return nil, window, false
	}
	all, teams := contentTeams(c, session, grant, func(a contentAccess) bool { return a.Sent || a.Received && a.Raw() })
	if !all && len(teams) == 0 {
		problem(w, 403, "content_read_forbidden", "Tuning reads logged prompts: it needs content_sent:read of at least one team, or a content:read grant")
		return nil, window, false
	}
	// The audit row names the widest copy this run may read.
	view := "sent"
	if whole, some := contentTeams(c, session, grant, func(a contentAccess) bool { return a.Received && a.Raw() }); whole || len(some) > 0 {
		view = "received+sent"
	}
	// A capture names the alias the client asked for or the one that
	// served: only those of this router are looked at.
	a := model.AutoRoute
	aliases := []string{model.ID, a.Default}
	for _, route := range a.Routes {
		aliases = append(aliases, route.Target)
	}
	for _, alias := range a.Tiers {
		aliases = append(aliases, alias)
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", errContentKeyMissing)
		return nil, window, false
	}
	limit := model.AutoRoute.EffectiveMaxInputChars()
	draftLimit := limit
	if input.Draft != nil {
		draftLimit = input.Draft.EffectiveMaxInputChars()
	}
	// A record is one sealed document, the answer included, of up to a few
	// megabytes. One tuning read at a time per organization (the sessions
	// that are not of one share a slot), with one record in memory at a
	// time, keeps what a read holds to that, and one organization's read
	// never makes another's wait.
	slot, _ := s.tuningReads.LoadOrStore(session.OrganizationID, &sync.Mutex{})
	reading := slot.(*sync.Mutex)
	if !reading.TryLock() {
		w.Header().Set("Retry-After", "5")
		problem(w, 429, "tuning_busy", "Another tuning read of your organization is running on this replica; try again in a few seconds")
		return nil, window, false
	}
	defer reading.Unlock()
	filter := store.ContentCaptureFilter{All: all, Teams: teams, Limit: input.Limit}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	// The listing commits the audit row of the read and returns no content.
	records, truncated, err := s.store.AutoRouteTuningSample(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), filter, model.ID, aliases, window.From, window.To, view, requestIDOf(r))
	cancel()
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Content captures unavailable", err)
		return nil, window, false
	}
	window.Records, window.Truncated = len(records), truncated
	// Then each record is read on its own, decrypted, reduced to what the
	// router reads and dropped: no transaction is open meanwhile, each
	// read has the bound of one admin step, and the whole has its own.
	started := time.Now()
	prompts := make([]tuningPrompt, 0, len(records))
	for _, rec := range records {
		if err := r.Context().Err(); err != nil {
			// The reader left: stop decrypting what nobody will read.
			s.fail(w, r, 503, "request_cancelled", "The tuning read was cancelled", err)
			return nil, window, false
		}
		if time.Since(started) > tuningReadBound {
			// gateway:problem-policy the read's own bound, with what to do
			problem(w, 503, "tuning_read_timeout", "Reading the sample took more than 60 seconds; ask for fewer requests (limit) or a shorter window")
			return nil, window, false
		}
		// The record's own team decides, as in a reveal.
		access := contentAccessFor(c, session, grant, rec.Capture.TeamID)
		if !access.Sent && !access.Received {
			continue
		}
		step, done := s.adminStoreContext(r.Context(), 5*time.Second)
		wrapped, sealed, found, err := s.store.AutoRouteTuningEnvelope(step, filter, rec.Capture.ID)
		done()
		if err != nil {
			s.fail(w, r, 503, "storage_unavailable", "Content captures unavailable", err)
			return nil, window, false
		}
		if !found {
			continue
		}
		rec.Capture.WrappedKey, rec.Capture.Ciphertext = wrapped, sealed
		p := tuningPrompt{record: rec.Capture.ID, team: rec.Capture.TeamID, requestID: rec.Capture.RequestID, choice: rec.Choice, reason: rec.Reason, in: rec.InputTokens, out: rec.OutputTokens}
		if readTuningPrompt(keys, rec.Capture, access, limit, draftLimit, &p) {
			prompts = append(prompts, p)
		}
	}
	window.Read, window.Unreadable = len(prompts), window.Records-len(prompts)
	return prompts, window, true
}

// readTuningPrompt decrypts one record and keeps the router's view of its
// request: the last user text and the tool call signatures. It reads the
// request as received, which is what the router decided on, when the record
// keeps that copy and the reader may be handed it (the received view and
// the raw permissions, as in a reveal); else the copy sent after the
// guardrails masked it, when the record keeps one and the reader reads the
// sent view.
func readTuningPrompt(keys []config.ContentKey, rec store.ContentCapture, access contentAccess, limit, draftLimit int, p *tuningPrompt) bool {
	if !access.Sent && !access.Received {
		return false
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		return false
	}
	defer clear(plain)
	var doc contentPlain
	if json.Unmarshal(plain, &doc) != nil {
		return false
	}
	side := doc.Request
	p.view = "received"
	if !access.Received || !access.Raw() || side == nil {
		p.view = "sent"
		side = doc.Sent
		if side != nil && side.SameAsReceived && doc.Request != nil {
			same := *doc.Request
			same.Dialect = side.Dialect
			side = &same
		}
		if !access.Sent {
			side = nil
		}
	}
	// A truncated copy is not the request the router read.
	if side == nil || side.Truncated {
		return false
	}
	raw, err := sideBytes(side)
	if err != nil {
		return false
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return false
	}
	// A received copy has the request's own shape; a sent view names its.
	dialect := side.Dialect
	if dialect == "" {
		dialect = rec.Operation
	}
	view := func(textLimit int) agentHistory {
		h := requestHistory(dialect, body, textLimit)
		// The tool results carry output; the tuning reads none of it.
		return agentHistory{parsed: h.parsed, lastUserText: h.lastUserText, calls: h.calls}
	}
	p.history = view(limit)
	p.draft = p.history
	if draftLimit != limit {
		p.draft = view(draftLimit)
	}
	return p.history.parsed && p.history.lastUserText != ""
}

// routeSimilarity is the best cosine similarity of a unit query vector
// with a route's unit example vectors, -1 with none of its dimension.
func routeSimilarity(examples [][]float64, query []float64) float64 {
	score := -1.0
	for _, u := range examples {
		if len(u) != len(query) {
			continue
		}
		dot := 0.0
		for j := range u {
			dot += u[j] * query[j]
		}
		score = max(score, dot)
	}
	return score
}

// semanticChoice is the route a unit query vector wins: the best score at
// or above its route's threshold, else the default. near is the best
// scoring route whatever its threshold.
func semanticChoice(a *config.AutoRoute, examples [][][]float64, query []float64) (route int, near int, nearScore float64) {
	route, near, nearScore = -1, -1, -1.0
	best := -1.0
	for i, r := range a.Routes {
		score := routeSimilarity(examples[i], query)
		if score > nearScore {
			near, nearScore = i, score
		}
		if score >= r.EffectiveThreshold() && score > best {
			route, best = i, score
		}
	}
	return route, near, nearScore
}

// recordedTier is the tier the classifier named for a logged request.
func recordedTier(p tuningPrompt) string {
	if p.reason == "classifier" && slices.Contains(config.ComplexityTiers, p.choice) {
		return p.choice
	}
	return ""
}

// replayOutcome is where one request lands under a policy. basis says what
// decided it; classifier_not_called marks a request the policy would send
// to the classifier, for which the log holds no answer: it is shown with
// the local score.
type replayOutcome struct {
	route, target, basis string
}

func replayComplexity(a *config.AutoRoute, h agentHistory, recorded string) replayOutcome {
	r := scoreComplexity(h.lastUserText, a, false)
	tier, basis := r.Tier, "score"
	if r.Rule {
		basis = "keyword_rule"
	} else if c := a.Classifier; c != nil && !classifierDecidesLocally(c, r, a.EffectiveBoundaries()) {
		if recorded != "" {
			tier, basis = recorded, "recorded_classifier"
		} else {
			basis = "classifier_not_called"
		}
	}
	// The tier the log recorded already went through stall escalation.
	if st := a.StallEscalation; st != nil && basis != "recorded_classifier" && historyStalled(h, st.EffectiveWindow(), st.EffectiveRepeatThreshold()) {
		tier = escalateTier(a, tier)
	}
	name, alias := tierAlias(a, tier)
	if alias == "" {
		return replayOutcome{"default", a.Default, basis}
	}
	return replayOutcome{name, alias, basis}
}

// suggestAutoRouteTuning proposes changes to a semantic or complexity
// policy from its logged prompts. A semantic run embeds the sample as the
// routing test does (metered, as the session's test key on the given
// team); a complexity run calls nothing.
func (s *Server) suggestAutoRouteTuning(w http.ResponseWriter, r *http.Request) {
	var input tuningInput
	c, session, model, ok := s.tuningReady(w, r, &input)
	if !ok {
		return
	}
	a := model.AutoRoute
	// Left out, the default; a number out of range is refused, zero too.
	support := tuningDefaultSupport
	if input.MinSupport != nil {
		support = *input.MinSupport
	}
	margin := tuningDefaultMargin
	if input.Margin != nil {
		margin = *input.Margin
	}
	// A suggestion backed by one request would be that request's prompt or
	// one of its words: at least two must agree.
	if support < 2 || support > 50 || math.IsNaN(margin) || margin < 0.01 || margin > 0.5 || input.Draft != nil {
		problem(w, 400, "invalid_request", "min_support is 2 to 50, margin is 0.01 to 0.5 and draft belongs to the replay")
		return
	}
	semantic := a.Strategy != "complexity"
	if input.Team != "" && (!semantic || !s.sessionTeamAllowed(w, r, session, input.Team)) {
		// The embeddings are metered to this team: it must exist and be
		// one this session may spend as. Refused before any record is read.
		if !semantic {
			problem(w, 400, "invalid_request", "team names who pays for the embeddings of a semantic route; a complexity route calls nothing")
		}
		return
	}
	prompts, window, ok := s.tuningSample(w, r, c, session, model, input)
	if !ok {
		return
	}
	out := map[string]any{"model": model.ID, "sample": window, "suggestions": []tuningSuggestion{}}
	if !semantic {
		summary, suggestions, backing := complexitySuggestions(a, prompts, support)
		// A suggested keyword is a word of the requests behind it, and a
		// word can be a name or a token: each of those records is audited
		// as read before the answer leaves.
		if !s.auditTuningPrompts(w, r, session, prompts, backing) {
			return
		}
		out["strategy"], out["summary"], out["suggestions"] = "complexity", summary, suggestions
		corekit.WriteManagedJSON(w, 200, out)
		return
	}
	out["strategy"] = "semantic"
	if len(prompts) == 0 {
		out["summary"] = map[string]int{"matched": 0, "default": 0, "near_miss": 0, "agrees_with_log": 0}
		corekit.WriteManagedJSON(w, 200, out)
		return
	}
	tester := &config.Key{ID: "auto-route-test", Principal: "auto-route-test:" + session.UserID, Kind: "service_account", Team: input.Team, AllowedModels: []string{"*"}}
	caller := routingCaller(tester, a.EmbeddingModel, "route:embeddings")
	if _, conditional := autoRouteIndexConditionalKey(c, model, caller); conditional {
		// Which upstream model embeds then depends on the caller, and the
		// replay could not tell two vector spaces apart.
		problem(w, 422, "embedding_alias_conditional", "This router's embedding alias has conditional targets; a semantic route can be tuned only with an unconditional embedding alias")
		return
	}
	helper := withCountedContext(asHelper(r.Context(), helperClassifier, requestIDOf(r)), r.Context())
	index, err := s.routeIndex(helper, c, model, caller, requestIDOf(r)+".route-index")
	var vectors [][]float64
	texts := make([]string, len(prompts))
	for i, p := range prompts {
		texts[i] = p.history.lastUserText
	}
	if err == nil {
		vectors, err = s.embedAs(helper, caller, a.EmbeddingModel, texts, requestIDOf(r)+".tuning")
	}
	if err != nil || len(vectors) != len(prompts) || len(index.routes) != len(a.Routes) {
		s.fail(w, r, 502, "embedding_unavailable", "The embedding alias did not answer; nothing was suggested", err)
		return
	}
	// The replay that follows scores drafts from these, without a call.
	reader, identity, now := corekit.ConsoleActor(session), autoRouteEmbedding(c, model), time.Now()
	for i, text := range texts {
		s.tuningVectors.put(tuningVectorKey(reader, identity, text), vectors[i], now)
	}
	// Last, so the saved examples are the newest entries of this run.
	for i, route := range a.Routes {
		for j, text := range route.Utterances {
			s.tuningVectors.put(tuningVectorKey(reader, identity, text), index.routes[i][j], now)
		}
	}
	summary, suggestions := semanticSuggestions(a, index.routes, prompts, vectors, margin, support)
	// A suggested example is one request's prompt, handed over verbatim:
	// each is audited as a read of its record before the answer leaves.
	quoted := make([]int, len(suggestions))
	for i, suggestion := range suggestions {
		quoted[i] = suggestion.source
	}
	if !s.auditTuningPrompts(w, r, session, prompts, quoted) {
		return
	}
	out["summary"], out["suggestions"] = summary, suggestions
	corekit.WriteManagedJSON(w, 200, out)
}

// auditTuningPrompts records, one row per record, the sampled requests
// whose text a suggestion hands the reader (shown indexes prompts; a
// repeated index is written once). It answers the failure itself: nothing
// is suggested from a read that could not be audited.
func (s *Server) auditTuningPrompts(w http.ResponseWriter, r *http.Request, session adminSession, prompts []tuningPrompt, shown []int) bool {
	records := []store.ContentCapture{}
	views := map[string]string{}
	for _, at := range shown {
		p := prompts[at]
		if _, seen := views[p.record]; !seen {
			records = append(records, store.ContentCapture{ID: p.record, RequestID: p.requestID, TeamID: p.team})
			views[p.record] = p.view
		}
	}
	ctx, done := s.adminStoreContext(context.WithoutCancel(r.Context()), 3*time.Second)
	defer done()
	if err := s.store.AuditTuningDisclosures(store.WithAuditActor(ctx, corekit.ConsoleActor(session)), records, views, requestIDOf(r)); err != nil {
		s.fail(w, r, 503, "storage_unavailable", "The read could not be audited; nothing was suggested", err)
		return false
	}
	return true
}

// semanticSuggestions groups the prompts that fell to the default within
// margin of a route's threshold and proposes, for each group of at least
// support requests, one of its prompts as an example of that route.
func semanticSuggestions(a *config.AutoRoute, examples [][][]float64, prompts []tuningPrompt, vectors [][]float64, margin float64, support int) (map[string]int, []tuningSuggestion) {
	summary := map[string]int{"matched": 0, "default": 0, "near_miss": 0, "agrees_with_log": 0}
	type cluster struct {
		route   int
		center  []float64
		text    string
		source  int
		best    float64
		members int
	}
	type miss struct {
		at    int
		route int
		score float64
	}
	var misses []miss
	for i := range prompts {
		route, near, nearScore := semanticChoice(a, examples, vectors[i])
		name := "default"
		if route >= 0 {
			name = a.Routes[route].Name
			summary["matched"]++
		} else {
			summary["default"]++
			if near >= 0 && nearScore >= a.Routes[near].EffectiveThreshold()-margin {
				summary["near_miss"]++
				misses = append(misses, miss{i, near, nearScore})
			}
		}
		if name == prompts[i].choice {
			summary["agrees_with_log"]++
		}
	}
	// Best score first, so a group is named by its closest prompt.
	sort.SliceStable(misses, func(i, j int) bool { return misses[i].score > misses[j].score })
	var clusters []*cluster
	for _, m := range misses {
		text := prompts[m.at].history.lastUserText
		var home *cluster
		for _, c := range clusters {
			if c.route == m.route && routeSimilarity([][]float64{c.center}, vectors[m.at]) >= tuningClusterSimilarity {
				home = c
				break
			}
		}
		if home == nil {
			home = &cluster{route: m.route, center: vectors[m.at], best: m.score}
			clusters = append(clusters, home)
		}
		home.members++
		// An example is at most 500 characters: the first member that fits
		// names the group, so its vector is one the replay already holds.
		if home.text == "" && utf8.RuneCountInString(text) <= config.MaxAutoRouteUtteranceChars {
			home.text, home.source = text, m.at
		}
	}
	suggestions := []tuningSuggestion{}
	for _, c := range clusters {
		route := a.Routes[c.route]
		if c.members < support || c.text == "" || len(route.Utterances) >= config.MaxAutoRouteUtterances || slices.Contains(route.Utterances, c.text) {
			continue
		}
		suggestions = append(suggestions, tuningSuggestion{Kind: "utterance", Reason: "weak_match", Route: route.Name, Text: c.text, Requests: c.members, Score: math.Round(c.best*10000) / 10000, Threshold: route.EffectiveThreshold(), source: c.source})
	}
	sort.SliceStable(suggestions, func(i, j int) bool { return suggestions[i].Requests > suggestions[j].Requests })
	if len(suggestions) > tuningMaxSuggestions {
		suggestions = suggestions[:tuningMaxSuggestions]
	}
	return summary, suggestions
}

// tuningWords are the distinct words of a prompt a keyword rule could
// name: letters and digits, 4 to 40 characters, not a number.
func tuningWords(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		n := utf8.RuneCountInString(word)
		if n < 4 || n > 40 || seen[word] || strings.IndexFunc(word, unicode.IsLetter) < 0 {
			continue
		}
		seen[word] = true
		out = append(out, word)
	}
	return out
}

// complexitySuggestions proposes keyword rules from the requests where the
// classifier's recorded answer differed from the local score: a word that
// at least support of them carry, that the policy does not read yet, and
// that almost always comes with the same tier across the whole sample. The
// reference tier of a request is the classifier's answer when the log has
// one, else the tier the router recorded. The third value indexes the
// requests behind the returned keywords, for the audit of their records.
func complexitySuggestions(a *config.AutoRoute, prompts []tuningPrompt, support int) (map[string]int, []tuningSuggestion, []int) {
	summary := map[string]int{"classifier_decided": 0, "different_tier": 0, "keyword_rule": 0, "no_evidence": 0, "stalled": 0}
	type count struct {
		backing      []int
		agree, total int
	}
	counts := map[string]map[string]*count{}
	for at, p := range prompts {
		if st := a.StallEscalation; st != nil && historyStalled(p.history, st.EffectiveWindow(), st.EffectiveRepeatThreshold()) {
			// Stall escalation moved this request a tier up: the tier the
			// log recorded says nothing about its prompt.
			summary["stalled"]++
			continue
		}
		r := scoreComplexity(p.history.lastUserText, a, false)
		reference := recordedTier(p)
		differs := reference != "" && reference != r.Tier
		switch {
		case r.Rule:
			summary["keyword_rule"]++
		case !r.Evidence:
			summary["no_evidence"]++
		}
		if reference != "" {
			summary["classifier_decided"]++
		} else if slices.Contains(config.ComplexityTiers, p.choice) {
			reference = p.choice
		}
		if differs {
			summary["different_tier"]++
		}
		if reference == "" {
			continue
		}
		for _, word := range tuningWords(p.history.lastUserText) {
			byTier := counts[word]
			if byTier == nil {
				byTier = map[string]*count{}
				counts[word] = byTier
			}
			for _, tier := range config.ComplexityTiers {
				n := byTier[tier]
				if n == nil {
					n = &count{}
					byTier[tier] = n
				}
				n.total++
				if tier == reference {
					n.agree++
					if differs {
						n.backing = append(n.backing, at)
					}
				}
			}
		}
	}
	suggestions := []tuningSuggestion{}
	for word, byTier := range counts {
		for tier, n := range byTier {
			if len(n.backing) < support || float64(n.agree)/float64(n.total) < tuningKeywordPrecision {
				continue
			}
			// A word a rule or a keyword list already reads changes nothing.
			if known := scoreComplexity(word, a, false); known.Rule || known.Evidence {
				continue
			}
			suggestions = append(suggestions, tuningSuggestion{Kind: "keyword_rule", Reason: "different_tier", Tier: tier, Keyword: word, Requests: len(n.backing), Precision: math.Round(float64(n.agree)/float64(n.total)*100) / 100})
		}
	}
	sort.Slice(suggestions, func(i, j int) bool {
		if suggestions[i].Requests != suggestions[j].Requests {
			return suggestions[i].Requests > suggestions[j].Requests
		}
		return suggestions[i].Keyword < suggestions[j].Keyword
	})
	if len(suggestions) > tuningMaxSuggestions {
		suggestions = suggestions[:tuningMaxSuggestions]
	}
	backing := []int{}
	for _, suggestion := range suggestions {
		backing = append(backing, counts[suggestion.Keyword][suggestion.Tier].backing...)
	}
	return summary, suggestions, backing
}

// replayAutoRouteTuning decides the sample again under the saved policy and
// under the draft and reports the requests another alias would serve, with
// the cost of each side at the route price cache and the logged token
// counts. It calls no provider: a semantic draft is scored from the vectors
// the last suggest run on this replica left, and a request the policy would
// send to the classifier keeps the classifier's recorded answer, or the
// local score when the log has none.
func (s *Server) replayAutoRouteTuning(w http.ResponseWriter, r *http.Request) {
	var input tuningInput
	c, session, model, ok := s.tuningReady(w, r, &input)
	if !ok {
		return
	}
	saved := model.AutoRoute
	if input.Draft == nil || input.Margin != nil || input.MinSupport != nil {
		problem(w, 400, "invalid_request", "The replay takes draft, the auto_route policy to try; margin and min_support belong to suggest")
		return
	}
	draftStrategy, savedStrategy := input.Draft.Strategy, saved.Strategy
	if draftStrategy == "" {
		draftStrategy = "semantic"
	}
	if savedStrategy == "" {
		savedStrategy = "semantic"
	}
	if draftStrategy != savedStrategy {
		problem(w, 422, "strategy_unsupported", "The draft must keep the saved strategy: the sample was routed by it")
		return
	}
	// The draft is checked as a save would check it, on a copy.
	candidate, err := cloneConfig(c)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Configuration could not be copied", err)
		return
	}
	var draftModel *config.Model
	for i := range candidate.Models {
		if candidate.Models[i].ID == model.ID {
			candidate.Models[i].AutoRoute = input.Draft
			draftModel = &candidate.Models[i]
		}
	}
	if draftModel == nil {
		problem(w, 422, "invalid_draft", "The draft replays an alias this configuration declares, not an alias of another")
		return
	}
	if err := candidate.ValidateCandidate(); err != nil {
		problem(w, 422, "invalid_draft", err.Error())
		return
	}
	draft := draftModel.AutoRoute
	notes := map[string]any{"classifier_not_called": 0, "prompts_not_embedded": 0, "utterances_not_embedded": []string{}, "prices_unavailable": false}
	var before, after func(p tuningPrompt) (replayOutcome, bool)
	if savedStrategy == "complexity" {
		before = func(p tuningPrompt) (replayOutcome, bool) {
			return replayComplexity(saved, p.history, recordedTier(p)), true
		}
		after = func(p tuningPrompt) (replayOutcome, bool) {
			return replayComplexity(draft, p.draft, recordedTier(p)), true
		}
	} else {
		reader, now := corekit.ConsoleActor(session), time.Now()
		examples := func(cfg *config.Config, m *config.Model) ([]byte, [][][]float64, []string) {
			identity, missing := autoRouteEmbedding(cfg, m), []string{}
			out := make([][][]float64, len(m.AutoRoute.Routes))
			for i, route := range m.AutoRoute.Routes {
				for _, text := range route.Utterances {
					if v := s.tuningVectors.get(tuningVectorKey(reader, identity, text), now); v != nil {
						out[i] = append(out[i], v)
					} else if len(missing) < 100 {
						missing = append(missing, text)
					}
				}
			}
			return identity, out, missing
		}
		savedIdentity, savedExamples, savedMissing := examples(c, model)
		if len(savedMissing) > 0 {
			// Without every example of the saved policy the "before" side
			// would be another policy and the moves would be invented.
			// Refused before any record is read.
			problem(w, 409, "tuning_vectors_missing", "This replica holds no vectors of a suggest run of yours for the saved examples (they are kept 30 minutes); run suggest again, then the replay")
			return
		}
		draftIdentity, draftExamples, draftMissing := examples(candidate, draftModel)
		notes["utterances_not_embedded"] = draftMissing
		side := func(a *config.AutoRoute, identity []byte, examples [][][]float64, text string) (replayOutcome, bool) {
			v := s.tuningVectors.get(tuningVectorKey(reader, identity, text), now)
			if v == nil {
				return replayOutcome{}, false
			}
			if route, _, _ := semanticChoice(a, examples, v); route >= 0 {
				return replayOutcome{a.Routes[route].Name, a.Routes[route].Target, "matched"}, true
			}
			return replayOutcome{"default", a.Default, "below_threshold"}, true
		}
		before = func(p tuningPrompt) (replayOutcome, bool) {
			return side(saved, savedIdentity, savedExamples, p.history.lastUserText)
		}
		after = func(p tuningPrompt) (replayOutcome, bool) {
			return side(draft, draftIdentity, draftExamples, p.draft.lastUserText)
		}
	}
	prompts, window, ok := s.tuningSample(w, r, c, session, model, input)
	if !ok {
		return
	}
	// The prices auto_route_baseline is chosen with, from the route price
	// cache: nothing is fetched here. Until the cache's first refresh after
	// a start it has none, and every request is reported unpriced.
	items := s.heldRoutePriceItems(c)
	if !c.Features["automatic_price_catalog"] {
		// Manual prices resolve on the spot, from the configuration.
		items = s.routePriceItems(c)
	}
	notes["prices_unavailable"] = items == nil
	type pair struct{ fromRoute, fromTarget, toRoute, toTarget string }
	moves := map[pair]*tuningMove{}
	replayed, agrees, moved, notEmbedded, notCalled := 0, 0, 0, 0, 0
	priced, unpriced := 0, 0
	costBefore, costAfter := 0.0, 0.0
	for _, p := range prompts {
		was, okBefore := before(p)
		next, okAfter := after(p)
		if !okBefore || !okAfter {
			notEmbedded++
			continue
		}
		replayed++
		if next.basis == "classifier_not_called" {
			notCalled++
		}
		if was.route == p.choice {
			agrees++
		}
		var costs [2]float64
		known := p.in != nil && p.out != nil
		if known {
			for i, alias := range []string{was.target, next.target} {
				rate := s.rateOf(c, alias, items, p.in)
				known = known && rate.Known
				costs[i] = cost(*p.in, rate.Input) + cost(*p.out, rate.Output)
			}
		}
		if known {
			priced++
			costBefore += costs[0]
			costAfter += costs[1]
		} else {
			unpriced++
		}
		if was.target == next.target {
			continue
		}
		moved++
		key := pair{was.route, was.target, next.route, next.target}
		m := moves[key]
		if m == nil {
			m = &tuningMove{FromRoute: was.route, FromTarget: was.target, ToRoute: next.route, ToTarget: next.target, RequestIDs: []string{}}
			moves[key] = m
		}
		m.Requests++
		if known {
			m.Priced++
			m.CostBeforeUSD += costs[0]
			m.CostAfterUSD += costs[1]
		}
		if len(m.RequestIDs) < tuningMaxRequestIDs {
			m.RequestIDs = append(m.RequestIDs, p.requestID)
		}
	}
	notes["classifier_not_called"], notes["prompts_not_embedded"] = notCalled, notEmbedded
	list := make([]tuningMove, 0, len(moves))
	for _, m := range moves {
		list = append(list, *m)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Requests != list[j].Requests {
			return list[i].Requests > list[j].Requests
		}
		return list[i].FromRoute+"\x00"+list[i].ToRoute < list[j].FromRoute+"\x00"+list[j].ToRoute
	})
	corekit.WriteManagedJSON(w, 200, map[string]any{
		"model": model.ID, "strategy": savedStrategy, "sample": window,
		"replayed": replayed, "moved": moved, "agrees_with_log": agrees,
		"moves": list,
		"cost":  map[string]any{"before_usd": costBefore, "after_usd": costAfter, "delta_usd": costAfter - costBefore, "priced_requests": priced, "unpriced_requests": unpriced},
		"notes": notes,
	})
}
