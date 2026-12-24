package gateway

import (
	"container/list"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Session state of trajectory routing. A session's tier, the turns
// left of its hold and the aliases it has used are one small record, kept
// like a routing affinity pin: per alias in a bounded LRU on each replica,
// scoped by organization, team, key and session through the same keyed
// digest, and carried across replicas and restarts by the shared routing
// state, whose pin rows hold 32 opaque bytes per scope. Nothing in a row
// names a session, a key or a model.

// trajectoryState is one session's record.
type trajectoryState struct {
	valid    bool
	position int
	hold     int
	// turn is the fingerprint of the last turn the state was advanced for
	// and servedDefault whether the default served it, so a repeat of that
	// turn is answered as it was.
	turn          uint32
	servedDefault bool
	// previous is the alias that served the session's last turn and
	// visited every alias that served it, as short hashes; transition is
	// how this turn's alias relates to them.
	previous   uint32
	visited    [trajectoryVisitedSlots]uint32
	transition string
}

// trajectoryVisitedSlots covers the four tiers and the default.
const trajectoryVisitedSlots = 5

const trajectoryStateVersion = 1

// Transitions name what a turn did to the provider's prompt cache, which is
// per model: kept the model of the previous turn, switched to one the
// session had not used, or went back to one it had.
const (
	transitionFirst    = "first"
	transitionKept     = "kept"
	transitionSwitched = "switched"
	transitionBack     = "back"
)

func aliasHash(alias string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(alias))
	if sum := h.Sum32(); sum != 0 {
		return sum
	}
	return 1
}

// visit records the alias serving this turn on top of the previous state.
func (t *trajectoryState) visit(prior trajectoryState, alias string) {
	id := aliasHash(alias)
	t.visited = prior.visited
	seen := false
	for _, v := range prior.visited {
		seen = seen || v == id
	}
	switch {
	case !prior.valid || prior.previous == 0:
		t.transition = transitionFirst
	case prior.previous == id:
		t.transition = transitionKept
	case seen:
		t.transition = transitionBack
	default:
		t.transition = transitionSwitched
	}
	if !seen {
		for i := range t.visited {
			if t.visited[i] == 0 {
				t.visited[i] = id
				break
			}
		}
	}
	t.previous = id
}

func (t trajectoryState) encode() affinityTarget {
	var out affinityTarget
	out[0], out[1], out[2] = trajectoryStateVersion, byte(t.position), byte(t.hold) // #nosec G115 -- a tier index (0-3) and a hold of at most config.MaxTrajectoryHoldTurns (50); decode rejects anything else
	if t.servedDefault {
		out[3] = 1
	}
	binary.BigEndian.PutUint32(out[28:32], t.turn)
	binary.BigEndian.PutUint32(out[4:8], t.previous)
	for i, v := range t.visited {
		binary.BigEndian.PutUint32(out[8+4*i:], v)
	}
	return out
}

// decodeTrajectoryState reads a record; anything out of bounds is no state,
// since a row may come from the shared store.
func decodeTrajectoryState(raw affinityTarget) trajectoryState {
	if raw[0] != trajectoryStateVersion || int(raw[1]) >= len(config.ComplexityTiers) || int(raw[2]) > config.MaxTrajectoryHoldTurns {
		return trajectoryState{}
	}
	t := trajectoryState{valid: true, position: int(raw[1]), hold: int(raw[2]), servedDefault: raw[3]&1 == 1, previous: binary.BigEndian.Uint32(raw[4:8]), turn: binary.BigEndian.Uint32(raw[28:32])}
	for i := range t.visited {
		t.visited[i] = binary.BigEndian.Uint32(raw[8+4*i:])
	}
	return t
}

type trajectoryCounters struct {
	// Stateless counts requests judged without a session identifier, so
	// holds that silently do nothing are visible.
	Stateless, Evictions, Expired uint64
}

type trajectoryTable struct {
	capacity int
	entries  map[affinityKey]*list.Element
	order    *list.List
	counters trajectoryCounters
}

type trajectoryRouter struct {
	mu       sync.Mutex
	snapshot *config.Config
	tables   map[string]*trajectoryTable
	now      func() time.Time
	// publish hands a record to the shared routing state; it must not
	// block.
	publish func(alias string, entry affinityEntry)
	metrics autoRouteMetrics
}

func newTrajectoryRouter(publish func(string, affinityEntry)) *trajectoryRouter {
	return &trajectoryRouter{tables: map[string]*trajectoryTable{}, now: time.Now, publish: publish, metrics: newAutoRouteMetrics()}
}

// trajectoryAlias is the alias's hold policy when it runs the strategy.
func trajectoryAlias(c *config.Config, m *config.Model) (config.TrajectoryHold, bool) {
	if m == nil || m.Disabled || m.AutoRoute == nil || m.AutoRoute.Strategy != config.AutoRouteTrajectory || !c.Features["tool_aware_routing"] || !c.Features["auto_routing"] {
		return config.TrajectoryHold{}, false
	}
	return m.AutoRoute.EffectiveTrajectory().EffectiveHold(), true
}

// reconcileLocked drops the tables of aliases that no longer run the
// strategy and applies a changed capacity.
func (t *trajectoryRouter) reconcileLocked(c *config.Config) {
	if t.snapshot == c.Snapshot() {
		return
	}
	t.snapshot = c.Snapshot()
	configured := map[string]int{}
	for i := range c.Models {
		if hold, ok := trajectoryAlias(c, &c.Models[i]); ok {
			configured[c.Models[i].ID] = hold.Capacity()
		}
		if hold, ok := sessionHoldAlias(c, &c.Models[i]); ok {
			configured[c.Models[i].ID] = hold.Capacity()
		}
	}
	for alias, table := range t.tables {
		capacity, ok := configured[alias]
		if !ok {
			delete(t.tables, alias)
			continue
		}
		table.capacity = capacity
		table.trimLocked()
	}
}

func (t *trajectoryTable) trimLocked() {
	for t.order.Len() > t.capacity {
		oldest := t.order.Back()
		delete(t.entries, oldest.Value.(*affinityEntry).key)
		t.order.Remove(oldest)
		t.counters.Evictions++
	}
}

func (t *trajectoryRouter) tableLocked(alias string, capacity int) *trajectoryTable {
	table := t.tables[alias]
	if table == nil {
		table = &trajectoryTable{capacity: capacity, entries: map[affinityKey]*list.Element{}, order: list.New()}
		t.tables[alias] = table
	}
	return table
}

// load returns the session's record, refreshing its recency; an expired one
// is removed.
func (t *trajectoryRouter) load(c *config.Config, alias string, key affinityKey) trajectoryState {
	return decodeTrajectoryState(t.loadRecord(c, alias, key))
}

// loadRecord is load for any record kept under a router alias; a session
// without a live record reads as the zero record, which no decoder accepts.
func (t *trajectoryRouter) loadRecord(c *config.Config, alias string, key affinityKey) affinityTarget {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconcileLocked(c)
	table := t.tables[alias]
	if table == nil {
		return affinityTarget{}
	}
	element := table.entries[key]
	if element == nil {
		return affinityTarget{}
	}
	entry := element.Value.(*affinityEntry)
	if !t.now().Before(entry.expires) {
		delete(table.entries, key)
		table.order.Remove(element)
		table.counters.Expired++
		return affinityTarget{}
	}
	table.order.MoveToFront(element)
	return entry.target
}

// save writes the session's record after a turn and publishes it.
func (t *trajectoryRouter) save(c *config.Config, model *config.Model, key affinityKey, state trajectoryState) {
	hold, ok := trajectoryAlias(c, model)
	if !ok {
		return
	}
	entry := affinityEntry{key: key, target: state.encode(), expires: t.now().Add(hold.TTLDuration())}
	if !t.put(c, model.ID, hold.Capacity(), entry, false) {
		return
	}
	if t.publish != nil {
		t.publish(model.ID, entry)
	}
}

// put stores a record and reports whether it did. One from another replica
// only replaces a local one that expires earlier, which is the older turn;
// a local one for the turn the table already holds is a parallel request of
// that turn, whose twin wrote first, and is dropped.
func (t *trajectoryRouter) put(c *config.Config, alias string, capacity int, entry affinityEntry, remote bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconcileLocked(c)
	table := t.tableLocked(alias, capacity)
	if element := table.entries[entry.key]; element != nil {
		current := element.Value.(*affinityEntry)
		if remote && !entry.expires.After(current.expires) {
			return false
		}
		if stored, next := decodeTrajectoryState(current.target), decodeTrajectoryState(entry.target); !remote && stored.valid && stored.turn != 0 && stored.turn == next.turn && t.now().Before(current.expires) {
			return false
		}
		*current = entry
		table.order.MoveToFront(element)
		return true
	}
	copied := entry
	table.entries[entry.key] = table.order.PushFront(&copied)
	table.trimLocked()
	return true
}

func (t *trajectoryRouter) stateless(c *config.Config, alias string, capacity int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconcileLocked(c)
	t.tableLocked(alias, capacity).counters.Stateless++
}

// applyRemoteTrajectory takes the records other replicas wrote out of a
// batch of shared pins and returns the rest, which are affinity pins. A
// record for an alias that does not run the strategy, or with a lifetime
// beyond the alias's, is ignored or clamped.
func (s *Server) applyRemoteTrajectory(c *config.Config, pins []store.RoutingPin) []store.RoutingPin {
	if s.trajectory == nil || len(pins) == 0 {
		return pins
	}
	policies := map[string]config.TrajectoryHold{}
	for i := range c.Models {
		if hold, ok := trajectoryAlias(c, &c.Models[i]); ok {
			policies[c.Models[i].ID] = hold
		}
	}
	// A router alias runs one strategy, so its records are of one kind:
	// session holds of semantic and complexity routers travel the same way.
	sessions := map[string]*config.Model{}
	for i := range c.Models {
		if _, ok := sessionHoldAlias(c, &c.Models[i]); ok {
			sessions[c.Models[i].ID] = &c.Models[i]
		}
	}
	if len(policies) == 0 && len(sessions) == 0 {
		return pins
	}
	rest := pins[:0:0]
	now := s.trajectory.now()
	for _, pin := range pins {
		hold, ok := policies[pin.Alias]
		model := sessions[pin.Alias]
		if !ok && model == nil {
			rest = append(rest, pin)
			continue
		}
		key, keyErr := hex.DecodeString(pin.ID)
		target, targetErr := hex.DecodeString(pin.Target)
		if keyErr != nil || targetErr != nil || len(key) != 32 || len(target) != 32 || pin.TTL <= 0 {
			continue
		}
		var entry affinityEntry
		copy(entry.key[:], key)
		copy(entry.target[:], target)
		if model != nil {
			if state := decodeSessionHold(entry.target); state.valid {
				s.trajectory.mergeHold(c, model, entry.key, state, now.Add(min(pin.TTL, model.AutoRoute.Session.TTLDuration())), affinityTarget{}, true)
			}
			continue
		}
		entry.expires = now.Add(min(pin.TTL, hold.TTLDuration()))
		if !decodeTrajectoryState(entry.target).valid {
			continue
		}
		s.trajectory.put(c, pin.Alias, hold.Capacity(), entry, true)
	}
	return rest
}

// trajectorySession is the request's session scope on one alias, or nil
// when it carries no usable identifier: one value of the hold header, up to
// MaxAffinitySessionBytes of visible ASCII, as affinity reads it. The scope
// is organization, team, key, alias and session, so the same session value
// under another key, team or organization is another session.
func (s *Server) trajectorySession(r *http.Request, k *config.Key, model *config.Model) *affinityKey {
	return s.routerSession(r, k, model, "routing-trajectory-v1", model.AutoRoute.EffectiveTrajectory().EffectiveHold().Header)
}

// routerSession is the keyed digest of a session of one router alias. The
// domain separates the kinds of record, so a session's scope under one
// strategy is never its scope under another.
func (s *Server) routerSession(r *http.Request, k *config.Key, model *config.Model, domain, header string) *affinityKey {
	if k == nil || k.ID == "" || shadowCall(r) {
		return nil
	}
	subject, ok := affinitySubject(r, k, &config.RoutingAffinityPolicy{Mode: config.AffinityModeSession, Header: header})
	if !ok {
		return nil
	}
	organization := ""
	if u := usageFor(r); u != nil {
		organization = u.organization
	}
	raw, _ := json.Marshal([]string{domain, organization, k.Team, k.ID, model.ID, subject})
	key := affinityKey(s.routingDigest(raw))
	return &key
}

type trajectoryStatus struct {
	Alias              string   `json:"alias"`
	Header             string   `json:"header"`
	TTLSeconds         int64    `json:"ttl_seconds"`
	MaxEntries         int      `json:"max_entries"`
	EscalationTurns    int      `json:"escalation_turns"`
	MinCheaperTurns    int      `json:"min_cheaper_turns"`
	Sessions           int      `json:"sessions"`
	HoldsActive        int      `json:"holds_active"`
	StatelessRequests  uint64   `json:"stateless_requests"`
	Evictions          uint64   `json:"evictions"`
	Expired            uint64   `json:"expired"`
	Tiers              []string `json:"tiers"`
	SessionsByPosition []int    `json:"sessions_by_tier"`
}

// trajectoryStatuses lists every alias running the strategy with what this
// replica tracks for it; no session, key or scope digest is shown.
func (s *Server) trajectoryStatuses(c *config.Config) []trajectoryStatus {
	out := []trajectoryStatus{}
	if s.trajectory == nil {
		return out
	}
	t := s.trajectory
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconcileLocked(c)
	now := t.now()
	for i := range c.Models {
		m := &c.Models[i]
		hold, ok := trajectoryAlias(c, m)
		if !ok {
			continue
		}
		row := trajectoryStatus{Alias: m.ID, Header: hold.HeaderName(), TTLSeconds: int64(hold.TTLDuration().Seconds()), MaxEntries: hold.Capacity(), EscalationTurns: hold.EffectiveEscalationTurns(), MinCheaperTurns: hold.MinCheaperTurns, Tiers: []string{}, SessionsByPosition: []int{}}
		byPosition := make([]int, len(config.ComplexityTiers))
		if table := t.tables[m.ID]; table != nil {
			for e := table.order.Front(); e != nil; e = e.Next() {
				entry := e.Value.(*affinityEntry)
				state := decodeTrajectoryState(entry.target)
				if !state.valid || !now.Before(entry.expires) {
					continue
				}
				row.Sessions++
				byPosition[state.position]++
				if state.hold > 0 {
					row.HoldsActive++
				}
			}
			row.StatelessRequests, row.Evictions, row.Expired = table.counters.Stateless, table.counters.Evictions, table.counters.Expired
		}
		for _, position := range configuredTiers(m.AutoRoute) {
			row.Tiers = append(row.Tiers, config.ComplexityTiers[position])
			row.SessionsByPosition = append(row.SessionsByPosition, byPosition[position])
		}
		out = append(out, row)
	}
	return out
}

// autoRouteFacts is what a routed request knows about its decision, for the
// response headers, the span, the request log and the metrics. It holds no
// tool name, argument, output or session value.
type autoRouteFacts struct {
	alias, strategy, route, reason, detail string
	override, direction, transition        string
	baseline, target                       string
	confidence                             float64
	holdRemaining, windowResults           int
	stateless, scored                      bool
}

// autoRouteMetrics are the routing series of this process. Labels are the
// router alias (a configured model ID), the strategy, the route (a tier, a
// configured route name or default) and fixed enumerations.
type autoRouteMetrics struct {
	mu        sync.Mutex
	decisions map[string]uint64
	switches  map[string]uint64
	cache     map[string]uint64
	tokens    map[string]int64
	cost      map[string]float64
	duration  map[string]*durationSeries
}

type durationSeries struct {
	buckets [len(autoRouteBuckets)]uint64
	count   uint64
	sum     float64
}

// autoRouteBuckets are in seconds: the local decision is sub-millisecond,
// the judge and the embedding are provider calls.
var autoRouteBuckets = [...]float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.025, 0.1, 0.5, 2.5}

// autoRouteSeriesLimit bounds each family; past it new label sets are not
// recorded, which only happens with thousands of aliases and routes.
const autoRouteSeriesLimit = 4096

func newAutoRouteMetrics() autoRouteMetrics {
	return autoRouteMetrics{decisions: map[string]uint64{}, switches: map[string]uint64{}, cache: map[string]uint64{}, tokens: map[string]int64{}, cost: map[string]float64{}, duration: map[string]*durationSeries{}}
}

func bump[V int64 | uint64 | float64](family map[string]V, key string, n V) {
	if _, ok := family[key]; !ok && len(family) >= autoRouteSeriesLimit {
		return
	}
	family[key] += n
}

// decided records one routing decision and how long it took.
func (m *autoRouteMetrics) decided(f *autoRouteFacts, elapsed time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bump(m.decisions, strings.Join([]string{f.alias, f.strategy, f.route, f.reason}, "\x00"), 1)
	if f.direction != "" {
		bump(m.switches, f.alias+"\x00"+f.direction, 1)
	}
	series := m.duration[f.strategy]
	if series == nil {
		series = &durationSeries{}
		m.duration[f.strategy] = series
	}
	seconds := elapsed.Seconds()
	series.count++
	series.sum += seconds
	for i, limit := range autoRouteBuckets {
		if seconds <= limit {
			series.buckets[i]++
		}
	}
}

// answered records what the routed request used, by what the turn did to
// the prompt cache. cached nil is a provider that reported no cache
// counter; actual and baseline are estimates at the current automatic
// price, recorded only when both aliases have one.
func (m *autoRouteMetrics) answered(f *autoRouteFacts, input, output, cached *int64, actual, baseline float64, priced bool) {
	transition := f.transition
	if transition == "" {
		transition = "unknown"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	result := "unreported"
	if cached != nil {
		result = "miss"
		if *cached > 0 {
			result = "hit"
		}
		bump(m.tokens, f.alias+"\x00"+transition+"\x00cached_input", *cached)
	}
	bump(m.cache, f.alias+"\x00"+transition+"\x00"+result, 1)
	if input != nil {
		bump(m.tokens, f.alias+"\x00"+transition+"\x00input", *input)
	}
	if output != nil {
		bump(m.tokens, f.alias+"\x00"+transition+"\x00output", *output)
	}
	if priced {
		bump(m.cost, f.alias+"\x00"+transition+"\x00actual", actual)
		bump(m.cost, f.alias+"\x00"+transition+"\x00baseline", baseline)
	}
}

// metricLabelEscaper escapes a label value as the exposition format asks:
// only the backslash, the quote and the line break.
var metricLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func sortedMetricKeys[V any](family map[string]V) []string {
	keys := make([]string, 0, len(family))
	for k := range family {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// writeAutoRouteMetrics publishes the routing series while auto routing is
// on. No tool name, key or session is a label.
func (s *Server) writeAutoRouteMetrics(w io.Writer, c *config.Config) {
	if s.trajectory == nil || !c.Features["auto_routing"] {
		return
	}
	m := &s.trajectory.metrics
	m.mu.Lock()
	labels := func(key string, names ...string) string {
		parts := strings.Split(key, "\x00")
		out := make([]string, len(names))
		for i, name := range names {
			out[i] = name + `="` + metricLabelEscaper.Replace(parts[i]) + `"`
		}
		return strings.Join(out, ",")
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_decisions_total Auto-routing decisions in this process by router alias, strategy, route served (a tier, a route name or default) and reason.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_decisions_total counter")
	for _, key := range sortedMetricKeys(m.decisions) {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_decisions_total{%s} %d\n", labels(key, "alias", "strategy", "route", "reason"), m.decisions[key])
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_switches_total Turns on which trajectory routing moved a session to another tier, by direction.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_switches_total counter")
	for _, key := range sortedMetricKeys(m.switches) {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_switches_total{%s} %d\n", labels(key, "alias", "direction"), m.switches[key])
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_decision_duration_seconds Time the routing decision took, by strategy; a strategy that calls a model (embedding, classifier) includes that call.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_decision_duration_seconds histogram")
	for _, strategy := range sortedMetricKeys(m.duration) {
		series := m.duration[strategy]
		for i, limit := range autoRouteBuckets {
			_, _ = fmt.Fprintf(w, "gateway_auto_route_decision_duration_seconds_bucket{strategy=%q,le=\"%g\"} %d\n", strategy, limit, series.buckets[i])
		}
		_, _ = fmt.Fprintf(w, "gateway_auto_route_decision_duration_seconds_bucket{strategy=%q,le=\"+Inf\"} %d\n", strategy, series.count)
		_, _ = fmt.Fprintf(w, "gateway_auto_route_decision_duration_seconds_sum{strategy=%q} %g\n", strategy, series.sum)
		_, _ = fmt.Fprintf(w, "gateway_auto_route_decision_duration_seconds_count{strategy=%q} %d\n", strategy, series.count)
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_cache_turns_total Answered turns of trajectory routing by what the turn did to the provider prompt cache (first, kept, switched, back, or unknown without a session) and whether the provider reported a cache read (hit, miss, unreported).")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_cache_turns_total counter")
	for _, key := range sortedMetricKeys(m.cache) {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_cache_turns_total{%s} %d\n", labels(key, "alias", "transition", "cache"), m.cache[key])
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_tokens_total Tokens of answered trajectory turns by transition and kind (input, cached_input, output), as the provider reported them.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_tokens_total counter")
	for _, key := range sortedMetricKeys(m.tokens) {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_tokens_total{%s} %d\n", labels(key, "alias", "transition", "kind"), m.tokens[key])
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_cost_usd_total Estimated USD of answered trajectory turns at the current automatic price: actual (the alias that served) and baseline (the most expensive candidate the key could use); only turns where both have a price.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_cost_usd_total counter")
	for _, key := range sortedMetricKeys(m.cost) {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_cost_usd_total{%s} %g\n", labels(key, "alias", "transition", "kind"), m.cost[key])
	}
	m.mu.Unlock()
	if !c.Features["tool_aware_routing"] {
		return
	}
	rows := s.trajectoryStatuses(c)
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_sessions Sessions trajectory routing tracks in this process, by router alias.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_sessions gauge")
	for _, row := range rows {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_sessions{alias=\"%s\"} %d\n", metricLabelEscaper.Replace(row.Alias), row.Sessions)
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_holds_active Sessions currently held on their tier by trajectory routing in this process, by router alias.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_holds_active gauge")
	for _, row := range rows {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_holds_active{alias=\"%s\"} %d\n", metricLabelEscaper.Replace(row.Alias), row.HoldsActive)
	}
	_, _ = fmt.Fprintln(w, "# HELP gateway_auto_route_stateless_total Trajectory requests judged without a session identifier, so without holds, by router alias.")
	_, _ = fmt.Fprintln(w, "# TYPE gateway_auto_route_stateless_total counter")
	for _, row := range rows {
		_, _ = fmt.Fprintf(w, "gateway_auto_route_stateless_total{alias=\"%s\"} %d\n", metricLabelEscaper.Replace(row.Alias), row.StatelessRequests)
	}
}

// applyAutoRoute writes the decision beside auto_route on the usage event
// and counts the answered turn. Only a success is a turn of the cache
// comparison, as in the savings report.
func (s *Server) applyAutoRoute(e *store.UsageEvent, c *config.Config, u *usageState) {
	f := u.routeFacts
	if f == nil || u.autoRoute == "" {
		return
	}
	e.AutoRouteChoice, e.AutoRouteReason, e.AutoRouteTransition = corekit.BoundText(f.route, 200), corekit.BoundText(f.reason, 64), f.transition
	if !f.scored || e.Status < 200 || e.Status > 299 || e.CacheKind != "" {
		return
	}
	actual, baseline, priced := 0.0, 0.0, false
	if items := s.routePriceItems(c); items != nil && e.InputTokens != nil && e.OutputTokens != nil {
		served, base := s.rateOf(c, f.target, items, e.InputTokens), s.rateOf(c, f.baseline, items, e.InputTokens)
		if served.Known && base.Known {
			actual = cost(*e.InputTokens, served.Input) + cost(*e.OutputTokens, served.Output)
			baseline = cost(*e.InputTokens, base.Input) + cost(*e.OutputTokens, base.Output)
			priced = true
		}
	}
	s.trajectory.metrics.answered(f, e.InputTokens, e.OutputTokens, e.CachedInputTokens, actual, baseline, priced)
}

// routePriceItems are the resolved prices the route price cache holds for
// this configuration, without fetching: nil until it has them.
func (s *Server) routePriceItems(c *config.Config) map[string]resolvedPrice {
	s.routePrices(c)
	return s.heldRoutePriceItems(c)
}

// heldRoutePriceItems reads what the route price cache holds for this
// configuration and starts nothing: no refresh, so no catalog fetch.
func (s *Server) heldRoutePriceItems(c *config.Config) map[string]resolvedPrice {
	cache := &s.routePriceCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.config != c.Snapshot() {
		return nil
	}
	return cache.items
}

// setAutoRouteAttrs puts the decision on the request span, under
// gateway.auto_route.*. Fixed words and numbers only: no tool name,
// argument, output or session value.
func setAutoRouteAttrs(attrs map[string]any, f *autoRouteFacts) {
	if f == nil {
		return
	}
	setAttr(attrs, "gateway.auto_route.strategy", f.strategy)
	// A semantic route is a name the operator gave, not a tier.
	if f.strategy == "semantic" {
		setAttr(attrs, "gateway.auto_route.route", f.route)
	} else {
		setAttr(attrs, "gateway.auto_route.tier", f.route)
	}
	setAttr(attrs, "gateway.auto_route.reason", f.reason)
	setAttr(attrs, "gateway.auto_route.baseline", f.baseline)
	if !f.scored {
		return
	}
	setAttr(attrs, "gateway.auto_route.detail", f.detail)
	setAttr(attrs, "gateway.auto_route.override", f.override)
	setAttr(attrs, "gateway.auto_route.direction", f.direction)
	setAttr(attrs, "gateway.auto_route.transition", f.transition)
	attrs["gateway.auto_route.confidence"] = f.confidence
	attrs["gateway.auto_route.hold_remaining"] = f.holdRemaining
	attrs["gateway.auto_route.window_results"] = f.windowResults
	attrs["gateway.auto_route.stateless"] = f.stateless
}
