package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
)

// routingSelection is the weighted state of one alias. pools holds the smooth weighted
// counters of each candidate set the alias was asked to choose from, keyed
// by the alias indices of the candidates (see aliasTargets).
type routingSelection struct {
	signature string
	pools     map[string][]int64
}

// maxRoutingPools bounds the candidate sets kept per alias. Tag routing
// makes at most one set per combination of matching tags; past the bound
// the counters start over, which only perturbs the short-term interleaving.
const maxRoutingPools = 64

// aliasTargets maps the targets of model, as handed to the router, onto
// the configured alias they come from. Tag routing passes a copy of the
// alias narrowed to the targets that serve the request's tags. Keying the
// state by that copy reset it every time the candidate set changed, and
// indexing it by position piled the picks onto the first target. The state
// belongs to the whole alias instead, and each request only competes among
// its candidates. ok is false when a candidate is not in the alias of c (an
// alias built outside the configuration, or one that changed under the
// request).
func aliasTargets(c *config.Config, model *config.Model) (*config.Model, []int, bool) {
	var alias *config.Model
	for i := range c.Models {
		if c.Models[i].ID == model.ID && !c.Models[i].Disabled {
			alias = &c.Models[i]
			break
		}
	}
	if alias == nil || len(model.Targets) > len(alias.Targets) {
		return nil, nil, false
	}
	encoded := make([]string, len(alias.Targets))
	for i, target := range alias.Targets {
		raw, _ := json.Marshal(target)
		encoded[i] = string(raw)
	}
	used := make([]bool, len(alias.Targets))
	positions := make([]int, len(model.Targets))
	for i, target := range model.Targets {
		raw, _ := json.Marshal(target)
		found := -1
		for j := range alias.Targets {
			if !used[j] && encoded[j] == string(raw) {
				found = j
				break
			}
		}
		if found < 0 {
			return nil, nil, false
		}
		used[found] = true
		positions[i] = found
	}
	return alias, positions, true
}

func routingPoolKey(positions []int) string {
	key := make([]byte, 0, len(positions)*3)
	for _, p := range positions {
		key = strconv.AppendInt(key, int64(p), 10)
		key = append(key, ',')
	}
	return string(key)
}

type routingManager struct {
	mu      sync.Mutex
	entries map[string]*routingSelection
	// firsts counts, per alias and alias target, the requests whose first
	// provider send went to that target: what routing status shows
	// as selected, whatever strategy ordered the targets. The counts belong
	// to one configuration snapshot and start over when it changes.
	firstsOf *config.Config
	firsts   map[string][]uint64
}

func newRoutingManager() *routingManager {
	return &routingManager{entries: map[string]*routingSelection{}}
}

func routingSignature(model *config.Model) string {
	raw, _ := json.Marshal(model.Targets)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func targetWeight(target config.Target) int64 {
	if target.Weight == nil {
		return 1
	}
	return int64(*target.Weight)
}

// targetOrder changes only the first selected target. Remaining fallback targets
// keep their original order. Stateful/Responses callers must pass allowWeighted=false.
func (s *Server) targetOrder(c *config.Config, model *config.Model, allowWeighted bool) []int {
	order := make([]int, len(model.Targets))
	for i := range order {
		order[i] = i
	}
	if allowWeighted && c.Features["routing_strategies"] && (model.RoutingStrategy == "cost" || model.RoutingStrategy == "least_busy") && len(order) > 1 {
		return s.strategyOrder(c, model, order)
	}
	weighted := false
	for _, target := range model.Targets {
		weighted = weighted || target.Weight != nil
	}
	if !allowWeighted || !c.Features["weighted_routing"] || !weighted || len(order) < 2 {
		return order
	}
	manager := s.routing
	if manager == nil {
		return order
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	// Bound keys by configured aliases. A removed alias cannot retain selection state.
	active := map[string]bool{}
	for _, entry := range s.config.Load().Models {
		if !entry.Disabled {
			active[entry.ID] = true
		}
	}
	for alias := range manager.entries {
		if !active[alias] {
			delete(manager.entries, alias)
		}
	}
	if !active[model.ID] {
		return order
	}
	alias, positions, ok := aliasTargets(c, model)
	if !ok {
		return order
	}
	signature := routingSignature(alias)
	entry := manager.entries[model.ID]
	if entry == nil || entry.signature != signature {
		if entry == nil && len(manager.entries) >= config.MaxRoutingOwners {
			return order
		}
		entry = &routingSelection{signature: signature, pools: map[string][]int64{}}
		manager.entries[model.ID] = entry
	}
	poolKey := routingPoolKey(positions)
	currents := entry.pools[poolKey]
	if currents == nil {
		if len(entry.pools) >= maxRoutingPools {
			clear(entry.pools)
		}
		currents = make([]int64, len(order))
		entry.pools[poolKey] = currents
	}
	var total int64
	selected := 0
	for i, target := range model.Targets {
		weight := targetWeight(target)
		currents[i] += weight
		total += weight
		if currents[i] > currents[selected] {
			selected = i
		}
	}
	currents[selected] -= total
	if selected != 0 {
		copy(order[1:selected+1], order[:selected])
		order[0] = selected
	}
	return order
}

// noteFirstChoice counts the target that received a request's first
// provider send. It is called once an attempt really went out, so a target
// skipped for an open circuit, a full destination or a missing credential
// is not counted, and a fallback or a retry is not a first choice. model is
// what the router was handed: the alias, or a copy narrowed by tag routing
// or health filtering, whose targets are mapped back onto the alias.
func (s *Server) noteFirstChoice(r *http.Request, c *config.Config, model *config.Model, target int) {
	u := usageFor(r)
	if u == nil || u.firstChoiceNoted || s.routing == nil || model == nil || target < 0 || target >= len(model.Targets) {
		return
	}
	u.firstChoiceNoted = true
	s.countFirstChoice(c, model, target)
}

// countFirstChoice adds one first choice to target of model, by the alias's
// own target index.
func (s *Server) countFirstChoice(c *config.Config, model *config.Model, target int) {
	var alias *config.Model
	for i := range c.Models {
		if c.Models[i].ID == model.ID && !c.Models[i].Disabled {
			alias = &c.Models[i]
			break
		}
	}
	if alias == nil || len(alias.Targets) < 2 {
		return
	}
	index := target
	if len(model.Targets) != len(alias.Targets) {
		_, positions, ok := aliasTargets(c, model)
		if !ok {
			return
		}
		index = positions[target]
	}
	m := s.routing
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.firstsOf != c.Snapshot() {
		m.firstsOf, m.firsts = c.Snapshot(), map[string][]uint64{}
	}
	counts := m.firsts[alias.ID]
	if len(counts) != len(alias.Targets) {
		if counts == nil && len(m.firsts) >= config.MaxRoutingOwners {
			return
		}
		counts = make([]uint64, len(alias.Targets))
		m.firsts[alias.ID] = counts
	}
	counts[index]++
}
