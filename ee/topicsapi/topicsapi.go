package topicsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/ee/topics"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Topics (flag topics). Units of traffic (traces, sessions, agent
// runs) are described per facet by the operator's own summary model, the
// summaries are embedded, clustered in the gateway and named, and later
// units are assigned to the published topics as they arrive. Everything a
// reader sees of a topic that the gateway already measures (spend,
// latency, errors, evaluation results) is read from the spans, never
// instrumented again.
//
// The rules this file and its neighbours hold to:
//
//   - a model reads only the sent view of a unit's captured requests (the
//     request after the input guardrails masked it) and only when the
//     team's content capture policy keeps it for evaluation; a unit with
//     no such content gets no model call and is counted;
//   - a topic's name is written from summaries only, and no topic smaller
//     than min_topic_members is published;
//   - every model call is the owning team's own call (its service account,
//     its quotas and budgets), stamped with its helper kind, and bounded by
//     a daily budget per organization;
//   - a map reads the units of one team or of one organization; nothing is
//     shared across organizations.

const (
	topicsFlag             = "topics"
	topicsFindingsFlag     = "topics_findings"
	topicsCustomFacetsFlag = "topics_custom_facets"

	permTopicsRead   = "topics:read"
	permTopicsManage = "topics:manage"

	helperTopicSummary   = "topic_summary"
	helperTopicEmbedding = "topic_embedding"
	helperTopicNaming    = "topic_naming"
)

// topicsState is the worker's and the handlers' shared memory of Topics:
// the effective settings (read from the database at most every few
// seconds) and what each replica remembers between ticks.
type topicsState struct {
	mu       sync.Mutex
	loadedAt time.Time
	view     topicSettingsView
	// generation moves with each forgetTopicSettings: a read that started
	// before a forget does not store its older view.
	generation uint64
	// steps is the width of the selection window each map last read
	// without reaching its page bound.
	steps map[string]time.Duration
	// findingsAt and purgeAt are when this replica last ran each pass.
	findingsAt, purgeAt time.Time
	// passMu lets one pass of this replica run at a time: the worker's
	// and one an administrator asked for (run now).
	passMu sync.Mutex
	// mirrorSchema is set once the analytics store's mirror exists.
	mirrorSchema bool
	// shapes remembers, per model alias, the parameter shape its provider
	// takes (topicChatShape).
	shapes sync.Map
}

// topicSettingsView is the effective settings and where they come from.
type topicSettingsView struct {
	Applied config.AppliedTopics
	Raw     config.TopicsConfig
	// Source is yaml or api; Version the stored replacement's (0: none).
	Source  string
	Version int64
}

const topicSettingsTTL = 3 * time.Second

// topicSettings returns the effective settings for a console request:
// the settings API's stored replacement when there is one, else the YAML
// block. A failed read keeps the last view (the YAML block on a first
// failure), so a database blip never stops the worker on stale-but-valid
// bounds.
func (s *module) topicSettings(ctx context.Context) topicSettingsView {
	return s.loadTopicSettings(ctx, false)
}

// workerTopicSettings is topicSettings for the background worker: its read
// is a background step (background_timeout, the background share), never a
// console one.
func (s *module) workerTopicSettings(ctx context.Context) topicSettingsView {
	return s.loadTopicSettings(ctx, true)
}

// loadTopicSettings reads the settings at most every topicSettingsTTL. The
// state lock is never held across the database read: the console's
// handlers and the worker's other steps wait on it, and a read waits up to
// its bound when the database is slow.
func (s *module) loadTopicSettings(ctx context.Context, background bool) topicSettingsView {
	st := s.st()
	st.mu.Lock()
	if !st.loadedAt.IsZero() && time.Since(st.loadedAt) < topicSettingsTTL {
		view := st.view
		st.mu.Unlock()
		return view
	}
	last, loaded, generation := st.view, !st.loadedAt.IsZero(), st.generation
	st.mu.Unlock()
	view := topicSettingsView{Raw: s.Base().Topics, Source: "yaml"}
	if s.Store() != nil {
		var lctx context.Context
		var cancel context.CancelFunc
		if background {
			lctx, cancel = s.BackgroundStoreContext(ctx, 2*time.Second)
		} else {
			lctx, cancel = s.AdminStoreContext(ctx, 2*time.Second)
		}
		stored, version, err := s.Store().TopicSettings(lctx)
		cancel()
		switch {
		case err != nil && loaded:
			return last
		case err == nil && stored != nil:
			view = topicSettingsView{Raw: *stored, Source: "api", Version: version}
		case err == nil:
			// The YAML is in force; after a revert the version goes on.
			view.Version = version
		}
	}
	view.Applied = view.Raw.Applied()
	st.mu.Lock()
	if st.generation == generation {
		st.view, st.loadedAt = view, time.Now()
	}
	st.mu.Unlock()
	return view
}

func (s *module) forgetTopicSettings() {
	s.st().mu.Lock()
	s.st().loadedAt = time.Time{}
	s.st().generation++
	s.st().mu.Unlock()
}

// --- facets ---

// topicFacetKey is the pattern of a custom facet's key.
func validTopicFacetKey(key string) bool {
	if len(key) < 2 || len(key) > 32 || key[0] < 'a' || key[0] > 'z' {
		return false
	}
	for _, c := range key {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// facetOfRow is a team's own facet as the pipeline reads it.
func facetOfRow(f store.TopicFacetRow) topics.Facet {
	return topics.Facet{Key: f.Key, Name: f.Name, Version: f.Version, Prompt: f.Prompt, Labels: f.Labels}
}

// mapFacets resolves a map's facet keys: the built-ins, and for a team's
// map that team's own facets when topics_custom_facets is on. A key that
// names nothing (a custom facet since deleted, the flag turned off) is
// left out: the map summarises nothing more for it.
func (s *module) mapFacets(ctx context.Context, c *config.Config, m store.TopicMap) ([]topics.Facet, error) {
	var custom []store.TopicFacetRow
	out := []topics.Facet{}
	for _, key := range m.Facets {
		if f, ok := topics.BuiltinFacet(key); ok {
			out = append(out, f)
			continue
		}
		if m.Scope != store.TopicScopeTeam || !c.Features[topicsCustomFacetsFlag] {
			continue
		}
		if custom == nil {
			rows, err := s.Store().ListTopicFacets(ctx, false, []string{m.TeamID})
			if err != nil {
				return nil, err
			}
			custom = append([]store.TopicFacetRow{}, rows...)
		}
		for _, row := range custom {
			if row.Key == key {
				out = append(out, facetOfRow(row))
			}
		}
	}
	return out, nil
}

// --- model calls ---

// topicCallError is a helper call that did not answer.
type topicCallError struct {
	status int
	code   string
	// pause: retrying will not heal it (a credential, a refused model, an
	// exhausted quota); the map waits for a person.
	pause bool
	// unit: the provider refused this unit's input; the unit fails and the
	// map goes on.
	unit bool
}

func (e *topicCallError) Error() string {
	return fmt.Sprintf("model answered %d (%s)", e.status, e.code)
}

// topicCaller is the identity of a map's helper calls: a service account
// of the unit's own team, allowed one model and one route, so the team's
// quotas, budgets and ledger apply as to its own traffic.
func topicCaller(mapID, team, model, scope string) *config.Key {
	principal := store.TopicPrincipal(mapID)
	return &config.Key{ID: principal, Principal: principal, Kind: "service_account", Team: team, AllowedModels: []string{model}, Scopes: []string{scope}}
}

// topicUnitRefusals are the provider refusals that are about one unit's
// input (too long for the model, withheld by a content filter): the unit
// fails, the map goes on. Every other refusal is about the call itself and
// would repeat for every unit.
var topicUnitRefusals = []string{"context_length_exceeded", "string_above_max_length", "content_filter", "content_policy_violation", "request_too_large", "context_window_exceeded"}

// classifyTopicCall says what a failed helper call means for its map. A
// rate limit and a provider failure heal; a refused input fails the unit;
// anything else the provider refuses (a credential, a missing or retired
// model, an exhausted quota, a parameter the model does not take) pauses
// the map for a person, because it would be refused again for every unit
// and a map that fails every unit in silence looks like one that works.
func classifyTopicCall(status int, code string) *topicCallError {
	e := &topicCallError{status: status, code: code}
	switch {
	case status == 429 && code != "quota_exceeded" && code != "budget_exceeded", status >= 500, status == corekit.StatusClientClosedRequest:
	case status == 413, corekit.ContainsString(topicUnitRefusals, code):
		e.unit = true
	default:
		e.pause = true
	}
	return e
}

// topicChatShape is how a model takes the two parameters providers
// disagree on. Newer models refuse max_tokens (they take
// max_completion_tokens) and any temperature but their default.
type topicChatShape struct{ completionTokens, noTemperature bool }

// topicChat makes one structured chat call and returns the answer's text.
// A rate limit or a provider failure is retried with a short backoff; a
// model that refuses max_tokens or temperature is asked again in the shape
// it takes, and the shape is remembered for the model; the caller decides
// what a final failure means.
func (s *module) topicChat(ctx context.Context, caller *config.Key, kind, parent, requestID, model, system, user string, schema map[string]any, maxTokens int) (string, error) {
	shape, _ := s.st().shapes.Load(model)
	sh, _ := shape.(topicChatShape)
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		payload := map[string]any{
			"model":           model,
			"messages":        []any{map[string]string{"role": "system", "content": system}, map[string]string{"role": "user", "content": user}},
			"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "topics", "strict": true, "schema": schema}},
		}
		if sh.completionTokens {
			// These models spend the same budget on their reasoning.
			payload["max_completion_tokens"] = 4*maxTokens + 1000
		} else {
			payload["max_tokens"] = maxTokens
		}
		if !sh.noTemperature {
			payload["temperature"] = 0
		}
		body, _ := json.Marshal(payload)
		status, _, answer := s.InternalCall(s.HelperContext(ctx, kind, parent), "POST", "/v1/chat/completions", body, caller, requestID+"."+strconv.Itoa(attempt))
		if status == http.StatusOK {
			content, _, _ := s.ChatContent(answer)
			return content, nil
		}
		failure := classifyTopicCall(status, s.ProblemCode(answer))
		last = failure
		if status == http.StatusBadRequest {
			text := strings.ToLower(string(answer))
			next := sh
			if strings.Contains(text, "max_tokens") {
				next.completionTokens = true
			}
			if strings.Contains(text, "temperature") {
				next.noTemperature = true
			}
			if next != sh {
				sh = next
				s.st().shapes.Store(model, sh)
				continue
			}
		}
		if failure.pause || failure.unit {
			return "", failure
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
		if attempt >= 2 {
			break
		}
	}
	return "", last
}

// topicEmbed embeds texts in one call and returns unit vectors.
func (s *module) topicEmbed(ctx context.Context, caller *config.Key, parent, requestID, model string, dims int, inputs []string) ([][]float32, error) {
	payload := map[string]any{"model": model, "input": inputs, "encoding_format": "float"}
	if dims > 0 {
		payload["dimensions"] = dims
	}
	body, _ := json.Marshal(payload)
	status, _, answer := s.InternalCall(s.HelperContext(ctx, helperTopicEmbedding, parent), "POST", "/v1/embeddings", body, caller, requestID)
	if status != http.StatusOK {
		return nil, classifyTopicCall(status, s.ProblemCode(answer))
	}
	var resp struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if json.Unmarshal(answer, &resp) != nil || len(resp.Data) != len(inputs) {
		return nil, errors.New("embedding response does not match the input")
	}
	out := make([][]float32, len(inputs))
	width := 0
	for _, row := range resp.Data {
		if row.Index < 0 || row.Index >= len(inputs) || out[row.Index] != nil || len(row.Embedding) == 0 || width != 0 && len(row.Embedding) != width || dims > 0 && len(row.Embedding) != dims {
			return nil, errors.New("embedding response has invalid vectors")
		}
		width = len(row.Embedding)
		if !topics.Normalize(row.Embedding) {
			return nil, errors.New("embedding response has a degenerate vector")
		}
		out[row.Index] = row.Embedding
	}
	return out, nil
}

// --- who a map reads ---

// topicMapTeams lists the teams whose units a map reads: its own team, or
// the live teams of its organization.
func (s *module) topicMapTeams(ctx context.Context, m store.TopicMap) ([]string, error) {
	if m.Scope == store.TopicScopeTeam {
		return []string{m.TeamID}, nil
	}
	return s.Store().ActiveOrganizationTeams(ctx, m.OrganizationID)
}

// topicReadScope is the reader scope of the figures of a map once its
// reader may see it: the rows recorded in the map's organization, by its
// team for a team map (store.OrganizationTeamScope) or by any team for an
// organization map (store.OrganizationScope), so a map left behind by a
// team that moved reads what was recorded there and nothing the team
// records in its new organization. A map of a gateway without
// organizations reads its team.
func topicReadScope(m store.TopicMap) []string {
	switch {
	case m.OrganizationID == "":
		return []string{m.TeamID}
	case m.Scope == store.TopicScopeTeam:
		return []string{store.OrganizationTeamScope(m.OrganizationID, m.TeamID)}
	default:
		return []string{store.OrganizationScope(m.OrganizationID)}
	}
}

// topicBudgetTeams lists the teams whose helper spend counts against the
// budget a map draws on: every team of its organization, or its own team
// in a gateway without organizations.
func (s *module) topicBudgetTeams(ctx context.Context, m store.TopicMap) ([]string, error) {
	if m.OrganizationID == "" {
		return []string{m.TeamID}, nil
	}
	return s.Store().ActiveOrganizationTeams(ctx, m.OrganizationID)
}

// topicsModelFree reports whether every facet is derived without a model.
func topicsModelFree(facets []topics.Facet) bool {
	for _, f := range facets {
		if !f.ModelFree {
			return false
		}
	}
	return true
}

func unitRequestParent(requests []string) string {
	if len(requests) == 0 {
		return ""
	}
	return corekit.BoundText(requests[len(requests)-1], 256)
}

func lowerTrim(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

// topicModel finds a model alias in the configuration.
func topicModel(c *config.Config, alias string) *config.Model {
	for i := range c.Models {
		if c.Models[i].ID == alias {
			return &c.Models[i]
		}
	}
	return nil
}
