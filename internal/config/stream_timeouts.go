package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// StreamTimeouts overrides, for one model, the stream clocks of the network
// block; an empty field inherits it.
type StreamTimeouts struct {
	FirstByte   string `yaml:"first_byte,omitempty" json:"first_byte,omitempty"`
	Idle        string `yaml:"idle,omitempty" json:"idle,omitempty"`
	MaxDuration string `yaml:"max_duration,omitempty" json:"max_duration,omitempty"`
	WriteStall  string `yaml:"write_stall,omitempty" json:"write_stall,omitempty"`
}

// UnmarshalJSON keeps model/API/store contracts identical: clock members are
// strings, never null, and unknown members cannot silently become inheritance.
func (t *StreamTimeouts) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return fmt.Errorf("stream_timeouts must be an object")
	}
	var value StreamTimeouts
	for key, rawValue := range fields {
		var text string
		if bytes.Equal(bytes.TrimSpace(rawValue), []byte("null")) || json.Unmarshal(rawValue, &text) != nil {
			return fmt.Errorf("stream_timeouts clocks must be strings")
		}
		switch key {
		case "first_byte":
			value.FirstByte = text
		case "idle":
			value.Idle = text
		case "max_duration":
			value.MaxDuration = text
		case "write_stall":
			value.WriteStall = text
		default:
			return fmt.Errorf("stream_timeouts contains an unknown clock")
		}
	}
	*t = value
	return nil
}

// StreamClocks bound a streamed answer. A total deadline alone either cuts
// long healthy generations or holds a hung one for minutes, so a stream has
// four clocks instead:
//   - FirstByte: from the provider's headers to its first body byte. It
//     runs before anything reaches the client, so the next target can
//     still be tried.
//   - Idle: the longest wait for the next byte from the provider (any
//     byte, keepalive comments included); zero turns it off.
//   - MaxDuration: the whole stream's life.
//   - WriteStall: the longest a single write to the client may block.
type StreamClocks struct {
	FirstByte, Idle, MaxDuration, WriteStall time.Duration
}

// Network and model clocks share the existing bounds; only their presence differs.
var streamClockPolicyIDs = [4]managedPolicyID{streamFirstBytePolicy, streamIdlePolicy, streamMaxPolicy, streamWritePolicy}
var modelClockPolicyIDs = [4]managedPolicyID{modelFirstBytePolicy, modelIdlePolicy, modelMaxPolicy, modelWritePolicy}

var (
	networkClockNames = [4]string{"stream_first_byte_timeout", "stream_idle_timeout", "stream_max_duration", "client_write_stall_timeout"}
	modelClockNames   = [4]string{"first_byte", "idle", "max_duration", "write_stall"}
)

// StreamClockDefaults returns a fresh safe projection of the existing bounds;
// callers cannot mutate the defaults used by operation snapshots.
func StreamClockDefaults() map[string]string {
	names := [4]string{"first_byte", "idle", "max_duration", "write_stall"}
	out := make(map[string]string, len(names))
	for i, name := range names {
		out[name] = managedPolicies[streamClockPolicyIDs[i]].fallback
	}
	return out
}

func (n Network) streamClockValues() [4]string {
	return [4]string{n.StreamFirstByteTimeout, n.StreamIdleTimeout, n.StreamMaxDuration, n.ClientWriteStallTimeout}
}

func (t *StreamTimeouts) values() [4]string {
	if t == nil {
		return [4]string{}
	}
	return [4]string{t.FirstByte, t.Idle, t.MaxDuration, t.WriteStall}
}

// StreamClocks resolves the clocks of a stream to model m: the model's
// override, else the network block, else the defaults.
func (c *Config) StreamClocks(m *Model) StreamClocks {
	network := c.Network.streamClockValues()
	var model [4]string
	if m != nil {
		model = m.StreamTimeouts.values()
	}
	var d [4]time.Duration
	for i := range d {
		d[i] = DurationOr(network[i], managedDuration(streamClockPolicyIDs[i], ""))
		if model[i] != "" {
			d[i] = DurationOr(model[i], d[i])
		}
	}
	return StreamClocks{FirstByte: d[0], Idle: d[1], MaxDuration: d[2], WriteStall: d[3]}
}

// Where a network stream clock came from when the console set it.
const LimitFromConsole = "console"

// StreamClockSources names where each network clock came from, in
// StreamClocks order: console when the override sets it, yaml when the
// network block does, default otherwise.
func (c *Config) StreamClockSources() [4]string {
	var out [4]string
	override := c.StreamClocksOverride.values()
	for i, v := range c.Network.streamClockValues() {
		switch {
		case override[i] != "":
			out[i] = LimitFromConsole
		case v != "":
			out[i] = LimitFromYAML
		default:
			out[i] = LimitFromDefault
		}
	}
	return out
}

// ValidateStreamClockOverride checks a console override: at least one
// clock, each within its bounds.
func ValidateStreamClockOverride(t *StreamTimeouts) error {
	if t == nil || t.values() == [4]string{} {
		return fmt.Errorf("stream_timeouts needs at least one clock")
	}
	return validStreamClocks(t.values(), "stream_timeouts.", modelClockNames, streamClockPolicyIDs)
}

// validStreamClocks refuses a clock that does not parse or falls outside
// its bounds; a typo must not parse as zero and turn a clock off.
func validStreamClocks(values [4]string, prefix string, names [4]string, policies [4]managedPolicyID) error {
	for i, v := range values {
		if v == "" {
			continue
		}
		spec := managedPolicies[policies[i]]
		minimum, _ := time.ParseDuration(spec.minimum)
		maximum, _ := time.ParseDuration(spec.maximum)
		d, err := time.ParseDuration(v)
		if err != nil || len(v) > spec.maxBytes || !validManagedDuration(policies[i], d) {
			return fmt.Errorf("%s%s must be a duration between %s and %s", prefix, names[i], minimum, maximum)
		}
	}
	return nil
}

// ValidateStreamClocks checks the network block's clocks and every model's
// overrides.
func (c *Config) ValidateStreamClocks() error {
	if err := validStreamClocks(c.Network.streamClockValues(), "network.", networkClockNames, streamClockPolicyIDs); err != nil {
		return err
	}
	for _, m := range c.Models {
		if err := validStreamClocks(m.StreamTimeouts.values(), "model "+m.ID+" stream_timeouts.", modelClockNames, modelClockPolicyIDs); err != nil {
			return err
		}
	}
	return nil
}
