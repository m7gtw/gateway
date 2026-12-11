package gateway

import (
	"bytes"
	"encoding/binary"
	"slices"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Session hold of semantic and complexity auto routes
// (auto_route.session, auto_route_session_hold). A session's requests are
// decided one by one, so a short follow-up to a hard conversation would be
// sent to a cheaper model and leave the provider's prompt cache, which is
// per model, behind. The hold keeps the session where it was served: on the
// highest tier it reached (hold_highest) or on the first tier or route
// decided for it (pin_first). It never routes down while it lives and never
// widens access: a held alias the key may no longer call is not served.
//
// A hold is one record of the trajectory router's tables: per alias, in a
// bounded LRU on each replica, under the same keyed digest of organization,
// team, key, alias and session, and carried by the shared routing state.

const sessionHoldVersion = 2

// sessionHoldState is what a session holds: a tier of a complexity router
// (its index in config.ComplexityTiers, -1 otherwise) or the short hash of a
// semantic route's name.
type sessionHoldState struct {
	valid bool
	tier  int
	route uint32
}

func (h sessionHoldState) encode() affinityTarget {
	var out affinityTarget
	out[0], out[1] = sessionHoldVersion, byte(h.tier+1) // #nosec G115 -- a tier index of -1 to 3; decode rejects anything else
	binary.BigEndian.PutUint32(out[4:8], h.route)
	return out
}

// decodeSessionHold reads a record; anything out of bounds is no hold,
// since a row may come from the shared store.
func decodeSessionHold(raw affinityTarget) sessionHoldState {
	if raw[0] != sessionHoldVersion || int(raw[1]) > len(config.ComplexityTiers) {
		return sessionHoldState{}
	}
	h := sessionHoldState{valid: true, tier: int(raw[1]) - 1, route: binary.BigEndian.Uint32(raw[4:8])}
	if (h.tier < 0) == (h.route == 0) {
		return sessionHoldState{}
	}
	return h
}

// mergeSessionHold is what a session holds after a request that decided
// next met the record current: the higher tier under hold_highest, the
// record that was there first otherwise. Two replicas can each have pinned
// a session before they heard of each other, and neither was first for
// both: a pin from another replica (remote) is settled by the records
// themselves, so every replica ends on the same one.
func mergeSessionHold(mode string, current, next sessionHoldState, remote bool) sessionHoldState {
	switch {
	case !current.valid:
		return next
	case !next.valid:
		return current
	case mode == config.SessionHoldHighest:
		if next.tier > current.tier {
			return next
		}
	case remote:
		a, b := current.encode(), next.encode()
		if bytes.Compare(b[:], a[:]) < 0 {
			return next
		}
	}
	return current
}

// sessionHoldAlias is the alias's session policy when it holds sessions.
func sessionHoldAlias(c *config.Config, m *config.Model) (config.AutoRouteSession, bool) {
	if m == nil || m.Disabled || m.AutoRoute == nil || m.AutoRoute.Session == nil || m.AutoRoute.Strategy == config.AutoRouteTrajectory || !c.Features["auto_route_session_hold"] || !c.Features["auto_routing"] {
		return config.AutoRouteSession{}, false
	}
	return *m.AutoRoute.Session, true
}

// mergeHold merges what a request decided, or what another replica holds
// (remote), into the session's record under the lock, so two requests of
// one session can never lower it, and returns the record stored. A live
// record equal to discard is dropped first: it names a tier or route the
// router no longer has. Nothing is stored for a session that holds nothing.
func (t *trajectoryRouter) mergeHold(c *config.Config, model *config.Model, key affinityKey, next sessionHoldState, expires time.Time, discard affinityTarget, remote bool) (affinityEntry, bool) {
	policy, ok := sessionHoldAlias(c, model)
	if !ok {
		return affinityEntry{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconcileLocked(c)
	table := t.tableLocked(model.ID, policy.Capacity())
	entry := affinityEntry{key: key, expires: expires}
	element := table.entries[key]
	if element != nil {
		current := element.Value.(*affinityEntry)
		if t.now().Before(current.expires) && current.target != discard {
			next = mergeSessionHold(model.AutoRoute.EffectiveSessionMode(), decodeSessionHold(current.target), next, remote)
			if current.expires.After(entry.expires) {
				entry.expires = current.expires
			}
		}
	}
	if !next.valid {
		if element != nil {
			delete(table.entries, key)
			table.order.Remove(element)
		}
		return affinityEntry{}, false
	}
	entry.target = next.encode()
	if element != nil {
		*element.Value.(*affinityEntry) = entry
		table.order.MoveToFront(element)
		return entry, true
	}
	stored := entry
	table.entries[key] = table.order.PushFront(&stored)
	table.trimLocked()
	return entry, true
}

// sessionHoldOutcome explains what the hold did to one decision.
type sessionHoldOutcome struct {
	Mode string `json:"mode"`
	// Held is the tier or route the session held before this request.
	Held string `json:"held,omitempty"`
	// Applied is true when the hold, not the request's own decision,
	// chose the alias.
	Applied bool `json:"applied"`
	// Stateless is a request without a usable session identifier, judged
	// alone.
	Stateless bool `json:"stateless,omitempty"`
}

// sessionHoldTurn is one request of a router that holds sessions.
type sessionHoldTurn struct {
	s         *Server
	c         *config.Config
	model     *config.Model
	in        autoRouteInput
	permitted func(string) bool
	out       *sessionHoldOutcome
	held      sessionHoldState
	raw       affinityTarget
	// name and alias are the held tier or route as the router has it now,
	// empty when the hold names one it no longer has.
	name, alias string
}

// sessionHoldTurn reads the session's hold for a request; nil when the
// router holds no sessions.
func (s *Server) sessionHoldTurn(c *config.Config, m *config.Model, in autoRouteInput, permitted func(string) bool) *sessionHoldTurn {
	if _, ok := sessionHoldAlias(c, m); !ok {
		return nil
	}
	t := &sessionHoldTurn{s: s, c: c, model: m, in: in, permitted: permitted, out: &sessionHoldOutcome{Mode: m.AutoRoute.EffectiveSessionMode()}}
	switch {
	case in.testHold != nil:
		t.held = *in.testHold
	case in.session == nil:
		t.out.Stateless = true
		return t
	default:
		t.raw = s.trajectory.loadRecord(c, m.ID, *in.session)
		t.held = decodeSessionHold(t.raw)
	}
	if !t.held.valid {
		return t
	}
	if t.name, t.alias = t.resolve(t.held); t.alias == "" {
		// The router changed under the hold: this request decides again.
		t.name, t.held = "", sessionHoldState{}
	}
	t.out.Held = t.name
	return t
}

// resolve is the tier or route a record names and its alias, as the router
// has them now; empty when the router no longer has it.
func (t *sessionHoldTurn) resolve(h sessionHoldState) (name, alias string) {
	a := t.model.AutoRoute
	switch {
	case !h.valid:
	case h.tier >= 0:
		if a.Strategy == "complexity" {
			name = config.ComplexityTiers[h.tier]
			alias = a.Tiers[name]
		}
	default:
		if i := slices.IndexFunc(a.Routes, func(r config.AutoRouteRoute) bool { return aliasHash(r.Name) == h.route }); i >= 0 {
			name, alias = a.Routes[i].Name, a.Routes[i].Target
		}
	}
	if alias == "" {
		return "", ""
	}
	return name, alias
}

// serve puts a held tier or route on the decision.
func (t *sessionHoldTurn) serve(d *autoRouteDecision, name, alias string) {
	d.Route, d.Target, d.Reason = name, alias, "session_hold"
	t.out.Applied = true
}

// pinned answers a request of a session whose hold nothing can move
// (pin_first), before the router scores, embeds or classifies anything.
func (t *sessionHoldTurn) pinned(d *autoRouteDecision) bool {
	d.Hold = t.out
	if !t.held.valid || t.out.Mode != config.SessionHoldPinFirst || !t.permitted(t.alias) {
		return false
	}
	t.serve(d, t.name, t.alias)
	t.record(sessionHoldState{})
	return true
}

// apply records what the request decided, then holds the request on what
// the session holds now when that is not what the request decided alone:
// a higher tier, or the session's pin. The record is merged before it is
// read, under the table's lock, so of two requests of one session that
// arrive together the second is served as the first left the session.
func (t *sessionHoldTurn) apply(d *autoRouteDecision) {
	d.Hold = t.out
	if t.out.Stateless {
		return
	}
	var fresh sessionHoldState
	if d.Route != "default" && d.Target != "" {
		if t.model.AutoRoute.Strategy == "complexity" {
			fresh = sessionHoldState{valid: true, tier: slices.Index(config.ComplexityTiers, d.Route)}
		} else {
			fresh = sessionHoldState{valid: true, tier: -1, route: aliasHash(d.Route)}
		}
	}
	holds := t.record(fresh)
	if name, alias := t.resolve(holds); alias != "" && holds != fresh && name != d.Route && t.permitted(alias) {
		t.serve(d, name, alias)
	}
}

// record merges the request's decision into the session's record, renews
// its lifetime and returns what the session holds after it. The routing
// test writes nothing: it merges with the hold it was given.
func (t *sessionHoldTurn) record(fresh sessionHoldState) sessionHoldState {
	if t.in.dryRun || t.in.session == nil {
		return mergeSessionHold(t.out.Mode, t.held, fresh, false)
	}
	var discard affinityTarget
	if !t.held.valid {
		discard = t.raw
	}
	router := t.s.trajectory
	entry, ok := router.mergeHold(t.c, t.model, *t.in.session, fresh, router.now().Add(t.model.AutoRoute.Session.TTLDuration()), discard, false)
	if !ok {
		return sessionHoldState{}
	}
	if router.publish != nil {
		router.publish(t.model.ID, entry)
	}
	return decodeSessionHold(entry.target)
}

type sessionHoldStatus struct {
	Alias             string `json:"alias"`
	Strategy          string `json:"strategy"`
	Mode              string `json:"mode"`
	Header            string `json:"header"`
	TTLSeconds        int64  `json:"ttl_seconds"`
	MaxEntries        int    `json:"max_entries"`
	Sessions          int    `json:"sessions"`
	StatelessRequests uint64 `json:"stateless_requests"`
	Evictions         uint64 `json:"evictions"`
	Expired           uint64 `json:"expired"`
}

// sessionHoldStatuses lists every alias holding sessions with what this
// replica tracks for it; no session, key or scope digest is shown.
func (s *Server) sessionHoldStatuses(c *config.Config) []sessionHoldStatus {
	out := []sessionHoldStatus{}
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
		hold, ok := sessionHoldAlias(c, m)
		if !ok {
			continue
		}
		strategy := m.AutoRoute.Strategy
		if strategy == "" {
			strategy = "semantic"
		}
		row := sessionHoldStatus{Alias: m.ID, Strategy: strategy, Mode: m.AutoRoute.EffectiveSessionMode(), Header: hold.HeaderName(), TTLSeconds: int64(hold.TTLDuration().Seconds()), MaxEntries: hold.Capacity()}
		if table := t.tables[m.ID]; table != nil {
			for e := table.order.Front(); e != nil; e = e.Next() {
				if entry := e.Value.(*affinityEntry); decodeSessionHold(entry.target).valid && now.Before(entry.expires) {
					row.Sessions++
				}
			}
			row.StatelessRequests, row.Evictions, row.Expired = table.counters.Stateless, table.counters.Evictions, table.counters.Expired
		}
		out = append(out, row)
	}
	return out
}
