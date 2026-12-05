package config

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// TrajectoryRouting (tool_aware_routing) tunes the trajectory
// strategy of an auto-routed alias: instead of the opening prompt, the
// router reads what the agent's tools have been returning (names, shell
// commands, result text, error flags) and moves the session one tier up or
// down across auto_route.tiers. A turn nothing decides is served by
// auto_route.default.
type TrajectoryRouting struct {
	// Window is how many of the newest tool results are scored (1..20;
	// default 3).
	Window int `yaml:"window,omitempty" json:"window,omitempty"`
	// ConfidenceThreshold is how far from zero the signed score must be to
	// move the tier (above 0, up to 1; default 0.5). Inside the band the
	// turn is ambiguous: the judge decides when one is configured, else
	// default serves.
	ConfidenceThreshold float64                `yaml:"confidence_threshold,omitempty" json:"confidence_threshold,omitempty"`
	Overrides           *TrajectoryOverrides   `yaml:"overrides,omitempty" json:"overrides,omitempty"`
	ToolClasses         *TrajectoryToolClasses `yaml:"tool_classes,omitempty" json:"tool_classes,omitempty"`
	Hold                *TrajectoryHold        `yaml:"hold,omitempty" json:"hold,omitempty"`
}

// TrajectoryOverrides move the tier up whatever the score says.
type TrajectoryOverrides struct {
	// RepeatedFailure: the newest failing tool result repeats inside the
	// window (default true).
	RepeatedFailure *bool `yaml:"repeated_failure,omitempty" json:"repeated_failure,omitempty"`
	// CriticalError: the newest result is a critical error (default true).
	CriticalError *bool `yaml:"critical_error,omitempty" json:"critical_error,omitempty"`
	// CompactionMarkers are operator strings a client writes into a user
	// message when it replaces the conversation with a summary; right
	// after one, the tier goes up. Empty turns the override off.
	CompactionMarkers []string `yaml:"compaction_markers,omitempty" json:"compaction_markers,omitempty"`
}

// TrajectoryToolClasses adds tool names to the built-in coding vocabulary.
// Names match exactly, ignoring case, with or without an mcp__server__
// prefix.
type TrajectoryToolClasses struct {
	// Observe tools read state (search, list, fetch).
	Observe []string `yaml:"observe,omitempty" json:"observe,omitempty"`
	// Mutate tools change state (write, edit, update).
	Mutate []string `yaml:"mutate,omitempty" json:"mutate,omitempty"`
	// Plan tools organize the work without touching state.
	Plan []string `yaml:"plan,omitempty" json:"plan,omitempty"`
	// Neutral tools carry no signal, also when the built-in list knows them.
	Neutral []string `yaml:"neutral,omitempty" json:"neutral,omitempty"`
}

// TrajectoryHold keeps a session on a tier across turns, so one noisy
// result does not bounce it between models and lose the provider's prompt
// cache each time. It needs a session identifier; without one every request
// is judged on its own history.
type TrajectoryHold struct {
	// EscalationTurns is how many of the session's next turns stay on the
	// tier an escalation reached (0..50; default 2; 0 turns it off).
	EscalationTurns *int `yaml:"escalation_turns,omitempty" json:"escalation_turns,omitempty"`
	// MinCheaperTurns is how many turns a session spends on a cheaper tier
	// before a signal may move it up again (0..50; default 0).
	MinCheaperTurns int `yaml:"min_cheaper_turns,omitempty" json:"min_cheaper_turns,omitempty"`
	// Header names the request header carrying the session identifier
	// (default X-Gateway-Session-Id), with the rules of affinity.header.
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
	// TTL is how long a session's state lives after its last turn
	// (1m..24h; default 1h).
	TTL string `yaml:"ttl,omitempty" json:"ttl,omitempty"`
	// MaxEntries bounds the sessions this alias tracks per replica
	// (100..100000; default 10000); past it the least recently used goes.
	MaxEntries int `yaml:"max_entries,omitempty" json:"max_entries,omitempty"`
}

const (
	AutoRouteTrajectory              = "trajectory"
	DefaultTrajectoryWindow          = 3
	DefaultTrajectoryThreshold       = 0.5
	DefaultTrajectoryEscalationTurns = 2
	MaxTrajectoryHoldTurns           = 50
	MaxTrajectoryToolNames           = 100
	MaxTrajectoryCompactionMarkers   = 16
	// ClassifierModeAmbiguous runs the judge only on a turn whose
	// trajectory score is inside the confidence band (trajectory only).
	ClassifierModeAmbiguous = "ambiguous"
)

// AutoRouteCapabilities are the surfaces an auto-routed alias may serve.
var AutoRouteCapabilities = []string{"chat", "messages", "responses"}

// EffectiveTrajectory is the block with a non-nil receiver for the
// Effective* readers.
func (a AutoRoute) EffectiveTrajectory() TrajectoryRouting {
	if a.Trajectory == nil {
		return TrajectoryRouting{}
	}
	return *a.Trajectory
}

func (t TrajectoryRouting) EffectiveWindow() int {
	if t.Window == 0 {
		return DefaultTrajectoryWindow
	}
	return t.Window
}

func (t TrajectoryRouting) EffectiveConfidenceThreshold() float64 {
	if t.ConfidenceThreshold == 0 {
		return DefaultTrajectoryThreshold
	}
	return t.ConfidenceThreshold
}

func (t TrajectoryRouting) RepeatedFailureOverride() bool {
	return t.Overrides == nil || t.Overrides.RepeatedFailure == nil || *t.Overrides.RepeatedFailure
}

func (t TrajectoryRouting) CriticalErrorOverride() bool {
	return t.Overrides == nil || t.Overrides.CriticalError == nil || *t.Overrides.CriticalError
}

func (t TrajectoryRouting) CompactionMarkers() []string {
	if t.Overrides == nil {
		return nil
	}
	return t.Overrides.CompactionMarkers
}

func (t TrajectoryRouting) EffectiveHold() TrajectoryHold {
	if t.Hold == nil {
		return TrajectoryHold{}
	}
	return *t.Hold
}

func (h TrajectoryHold) EffectiveEscalationTurns() int {
	if h.EscalationTurns == nil {
		return DefaultTrajectoryEscalationTurns
	}
	return *h.EscalationTurns
}

// HeaderName is the canonical session header.
func (h TrajectoryHold) HeaderName() string {
	return RoutingAffinityPolicy{Header: h.Header}.HeaderName()
}

// TTLDuration is the parsed TTL; validation guarantees the bounds.
func (h TrajectoryHold) TTLDuration() time.Duration {
	return RoutingAffinityPolicy{TTL: h.TTL}.TTLDuration()
}

// Capacity is the effective per-replica session bound.
func (h TrajectoryHold) Capacity() int {
	return RoutingAffinityPolicy{MaxEntries: h.MaxEntries}.Capacity()
}

// TrajectoryToolName folds a tool name for class lookups: lower case,
// without an mcp__server__ prefix.
func TrajectoryToolName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if i := strings.Index(rest, "__"); i >= 0 && i+2 < len(rest) {
			return rest[i+2:]
		}
	}
	return name
}

// AutoRouteServes reports whether an auto-routed alias serves a surface.
// With no capabilities declared it serves chat only, as before this change.
func (m Model) AutoRouteServes(capability string) bool {
	return m.AutoRoute != nil && slices.Contains(AutoRouteCapabilities, capability) && m.Supports(capability)
}

// validateTrajectory checks a trajectory alias. It shares tiers, classifier
// and stall_escalation with complexity; what only the prompt score reads
// (boundaries, keyword rules, max_input_chars for the embedding) stays out.
func validateTrajectory(id string, a *AutoRoute, candidate, plainChat func(string) bool) error {
	if a.EmbeddingModel != "" || len(a.Routes) > 0 || a.Boundaries != nil || len(a.KeywordRules) > 0 {
		return fmt.Errorf("auto-routed model %q: the trajectory strategy takes tiers and trajectory, not embedding_model, routes, boundaries or keyword_rules", id)
	}
	if a.MaxInputChars < 0 || a.MaxInputChars > 20000 {
		return fmt.Errorf("auto-routed model %q: max_input_chars is at most 20000", id)
	}
	if len(a.Tiers) < 2 {
		return fmt.Errorf("auto-routed model %q: trajectory needs at least two tiers (simple, medium, complex, reasoning) to move between", id)
	}
	onTier := false
	for tier, alias := range a.Tiers {
		if !slices.Contains(ComplexityTiers, tier) || !candidate(alias) {
			return fmt.Errorf("auto-routed model %q: tier %q must be simple, medium, complex or reasoning and point to an alias that is not auto-routed or a wildcard and serves every capability of the router", id, tier)
		}
		onTier = onTier || alias == a.Default
	}
	if !onTier {
		// The default is where a session starts and where every undecided
		// turn lands: without a place among the tiers "one tier up" from it
		// would mean nothing.
		return fmt.Errorf("auto-routed model %q: with the trajectory strategy, default %q must be the alias of one of the tiers", id, a.Default)
	}
	t := a.EffectiveTrajectory()
	if t.Window < 0 || t.Window > 20 {
		return fmt.Errorf("auto-routed model %q: trajectory window must be 1 to 20 tool results", id)
	}
	if math.IsNaN(t.ConfidenceThreshold) || math.IsInf(t.ConfidenceThreshold, 0) || t.ConfidenceThreshold < 0 || t.ConfidenceThreshold > 1 {
		return fmt.Errorf("auto-routed model %q: trajectory confidence_threshold must be above 0 and at most 1", id)
	}
	if markers := t.CompactionMarkers(); len(markers) > MaxTrajectoryCompactionMarkers {
		return fmt.Errorf("auto-routed model %q: at most %d compaction_markers", id, MaxTrajectoryCompactionMarkers)
	} else {
		for _, m := range markers {
			if n := utf8.RuneCountInString(strings.TrimSpace(m)); n < 8 || n > 200 {
				// A short marker would match ordinary prose and pin the
				// session to the top tier.
				return fmt.Errorf("auto-routed model %q: each compaction marker must be 8 to 200 characters", id)
			}
		}
	}
	if c := t.ToolClasses; c != nil {
		seen := map[string]string{}
		for _, class := range []struct {
			name  string
			tools []string
		}{{"observe", c.Observe}, {"mutate", c.Mutate}, {"plan", c.Plan}, {"neutral", c.Neutral}} {
			if len(class.tools) > MaxTrajectoryToolNames {
				return fmt.Errorf("auto-routed model %q: tool_classes.%s takes at most %d names", id, class.name, MaxTrajectoryToolNames)
			}
			for _, tool := range class.tools {
				folded := TrajectoryToolName(tool)
				if folded == "" || len(tool) > 128 || !utf8.ValidString(tool) {
					return fmt.Errorf("auto-routed model %q: tool_classes.%s has an empty or longer than 128 bytes tool name", id, class.name)
				}
				if other, dup := seen[folded]; dup {
					return fmt.Errorf("auto-routed model %q: tool %q is listed twice in tool_classes (%s and %s)", id, tool, other, class.name)
				}
				seen[folded] = class.name
			}
		}
	}
	if h := t.Hold; h != nil {
		if h.EscalationTurns != nil && (*h.EscalationTurns < 0 || *h.EscalationTurns > MaxTrajectoryHoldTurns) || h.MinCheaperTurns < 0 || h.MinCheaperTurns > MaxTrajectoryHoldTurns {
			return fmt.Errorf("auto-routed model %q: trajectory hold escalation_turns and min_cheaper_turns must be 0 to %d", id, MaxTrajectoryHoldTurns)
		}
		if h.Header != "" && !validAffinityHeader(h.Header) {
			return fmt.Errorf("auto-routed model %q: trajectory hold header must be 1..64 letters, digits or dashes and not a credential or hop-by-hop header", id)
		}
		if h.TTL != "" {
			if d, err := time.ParseDuration(h.TTL); err != nil || d < time.Minute || d > 24*time.Hour {
				return fmt.Errorf("auto-routed model %q: trajectory hold ttl must be a duration from 1m to 24h", id)
			}
		}
		if h.MaxEntries != 0 && (h.MaxEntries < 100 || h.MaxEntries > 100000) {
			return fmt.Errorf("auto-routed model %q: trajectory hold max_entries must be 100..100000", id)
		}
	}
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
	if c.Mode != ClassifierModeAmbiguous || c.MaxLocalTier != "" || c.BoundaryMargin != 0 {
		return fmt.Errorf("auto-routed model %q: with the trajectory strategy the classifier mode is ambiguous, without max_local_tier or boundary_margin", id)
	}
	if c.Model == "" || !plainChat(c.Model) {
		return fmt.Errorf("auto-routed model %q: classifier model %q must be a chat alias that is not auto-routed or a wildcard", id, c.Model)
	}
	if c.TimeoutMS < 0 || c.TimeoutMS > 0 && (c.TimeoutMS < 100 || c.TimeoutMS > 30000) {
		return fmt.Errorf("auto-routed model %q: classifier timeout_ms must be between 100 and 30000", id)
	}
	if c.Fallback != "" && c.Fallback != "default" {
		// A turn the judge cannot settle is a miss like any other.
		return fmt.Errorf("auto-routed model %q: with the trajectory strategy the classifier fallback is default", id)
	}
	return nil
}
