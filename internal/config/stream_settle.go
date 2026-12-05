package config

import "fmt"

// Settle-on-disconnect overrides (features.stream_settle_overrides).
//
// stream_settle_on_disconnect is one global switch: on, every abandoned
// measured stream is read to its end and billed in full. A key or a model
// alias can override it with on or off, so a client that always cancels (a
// coding agent that opens a last call on exit) settles while everyone else
// keeps cutting the provider at once. inherit (the default, also the empty
// value) follows the next level.
//
// Precedence: the key's own value, then the alias's, then the global flag.
// The overrides are read only while stream_settle_overrides is on; an on
// override does not need the global flag (that is the point: on for one
// client, off for the rest), but every value needs stream_usage, since only
// a measured stream has a usage to settle.
const (
	StreamSettleInherit = "inherit"
	StreamSettleOn      = "on"
	StreamSettleOff     = "off"

	// StreamSettleOverridesFlag gates the overrides.
	StreamSettleOverridesFlag = "stream_settle_overrides"
)

// Sources of the applied setting, as the request log and the stream_usage
// log line name them.
const (
	StreamSettleSourceKey    = "key"
	StreamSettleSourceAlias  = "alias"
	StreamSettleSourceGlobal = "global"
)

// ValidStreamSettle reports whether v is a value of a
// stream_settle_on_disconnect override.
func ValidStreamSettle(v string) bool {
	switch v {
	case "", StreamSettleInherit, StreamSettleOn, StreamSettleOff:
		return true
	}
	return false
}

// NormalizeStreamSettle stores inherit as the empty value, so an untouched
// key or alias and one set to inherit are the same.
func NormalizeStreamSettle(v string) string {
	if v == StreamSettleInherit {
		return ""
	}
	return v
}

// StreamSettleDecision is the setting that applies to one stream.
type StreamSettleDecision struct {
	On     bool
	Source string
}

// Value is on or off.
func (d StreamSettleDecision) Value() string {
	if d.On {
		return StreamSettleOn
	}
	return StreamSettleOff
}

// ResolveStreamSettle decides whether a measured stream of this key and
// alias is read to its end after its client disconnects. Without
// stream_usage nothing is measured, so it is off from the global level.
// key or alias may be nil.
func (c *Config) ResolveStreamSettle(key *Key, alias *Model) StreamSettleDecision {
	global := StreamSettleDecision{On: c.Features["stream_settle_on_disconnect"] && c.Features["stream_usage"], Source: StreamSettleSourceGlobal}
	if !c.Features["stream_usage"] || !c.Features[StreamSettleOverridesFlag] {
		return global
	}
	if key != nil {
		switch key.StreamSettleOnDisconnect {
		case StreamSettleOn:
			return StreamSettleDecision{On: true, Source: StreamSettleSourceKey}
		case StreamSettleOff:
			return StreamSettleDecision{On: false, Source: StreamSettleSourceKey}
		}
	}
	if alias != nil {
		switch alias.StreamSettleOnDisconnect {
		case StreamSettleOn:
			return StreamSettleDecision{On: true, Source: StreamSettleSourceAlias}
		case StreamSettleOff:
			return StreamSettleDecision{On: false, Source: StreamSettleSourceAlias}
		}
	}
	return global
}

// validateModelStreamSettle checks models[].stream_settle_on_disconnect
// whatever the flags say, so turning them on never activates a value that
// was never valid.
func validateModelStreamSettle(m Model) error {
	if !ValidStreamSettle(m.StreamSettleOnDisconnect) {
		return fmt.Errorf("model %q: stream_settle_on_disconnect must be inherit, on or off", m.ID)
	}
	if NormalizeStreamSettle(m.StreamSettleOnDisconnect) == "" {
		return nil
	}
	// An auto route serves each request from the alias it chooses, whose
	// own value applies; a value here would apply to nothing.
	if m.AutoRoute != nil {
		return fmt.Errorf("model %q: stream_settle_on_disconnect applies to the aliases an auto route chooses, not to the auto route itself", m.ID)
	}
	return nil
}

func validateKeyStreamSettle(k Key) error {
	if !ValidStreamSettle(k.StreamSettleOnDisconnect) {
		return fmt.Errorf("key %q: stream_settle_on_disconnect must be inherit, on or off", k.ID)
	}
	return nil
}
