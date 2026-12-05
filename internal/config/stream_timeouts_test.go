package config

import (
	"encoding/json"
	"testing"
	"time"
)

// Each clock resolves model override, then network block, then default.
func TestStreamClocksResolution(t *testing.T) {
	c := &Config{}
	if got := c.StreamClocks(nil); got != (StreamClocks{FirstByte: time.Minute, Idle: 2 * time.Minute, MaxDuration: 30 * time.Minute, WriteStall: time.Minute}) {
		t.Fatalf("defaults: %+v", got)
	}
	if src := c.StreamClockSources(); src != [4]string{LimitFromDefault, LimitFromDefault, LimitFromDefault, LimitFromDefault} {
		t.Fatalf("default sources: %v", src)
	}
	c.Network.StreamIdleTimeout, c.Network.StreamMaxDuration = "45s", "2h"
	m := &Model{ID: "slow", StreamTimeouts: &StreamTimeouts{FirstByte: "5m", Idle: "0s"}}
	got := c.StreamClocks(m)
	if got.FirstByte != 5*time.Minute || got.Idle != 0 || got.MaxDuration != 2*time.Hour || got.WriteStall != time.Minute {
		t.Fatalf("model over network over default: %+v", got)
	}
	if src := c.StreamClockSources(); src[1] != LimitFromYAML || src[0] != LimitFromDefault {
		t.Fatalf("sources: %v", src)
	}
	c.StreamClocksOverride = &StreamTimeouts{Idle: "30s"}
	if src := c.StreamClockSources(); src[1] != LimitFromConsole || src[2] != LimitFromYAML {
		t.Fatalf("console source: %v", src)
	}
	for _, bad := range []*StreamTimeouts{nil, {}, {Idle: "40m"}, {FirstByte: "soon"}} {
		if ValidateStreamClockOverride(bad) == nil {
			t.Fatalf("override %+v accepted", bad)
		}
	}
	if err := ValidateStreamClockOverride(&StreamTimeouts{MaxDuration: "2h"}); err != nil {
		t.Fatal(err)
	}
}

// A clock that does not parse or falls outside its bounds is refused, in
// the network block and in a model, so a typo never turns a clock off.
func TestStreamClocksValidation(t *testing.T) {
	for _, tc := range []struct {
		network Network
		model   *StreamTimeouts
		ok      bool
	}{
		{Network{}, nil, true},
		{Network{StreamIdleTimeout: "0s", StreamMaxDuration: "24h", StreamFirstByteTimeout: "100ms", ClientWriteStallTimeout: "30m"}, nil, true},
		{Network{StreamIdleTimeout: "2 minutes"}, nil, false},
		{Network{StreamFirstByteTimeout: "0s"}, nil, false},
		{Network{StreamMaxDuration: "25h"}, nil, false},
		{Network{ClientWriteStallTimeout: "31m"}, nil, false},
		{Network{}, &StreamTimeouts{Idle: "5m", MaxDuration: "3h"}, true},
		{Network{}, &StreamTimeouts{FirstByte: "fast"}, false},
		{Network{}, &StreamTimeouts{MaxDuration: "500ms"}, false},
	} {
		c := &Config{Network: tc.network, Models: []Model{{ID: "m", StreamTimeouts: tc.model}}}
		if err := c.ValidateStreamClocks(); (err == nil) != tc.ok {
			t.Fatalf("%+v %+v: %v", tc.network, tc.model, err)
		}
	}
}

func TestStreamClockJSONRejectsNullAndUnknownMembers(t *testing.T) {
	for _, raw := range []string{`null`, `{"idle":null}`, `{"idle":false}`, `{"unknown":"1s"}`, `{"idle":[]}`} {
		var clocks StreamTimeouts
		if json.Unmarshal([]byte(raw), &clocks) == nil {
			t.Fatalf("invalid clock object accepted: %s", raw)
		}
	}
	var clocks StreamTimeouts
	if err := json.Unmarshal([]byte(`{"idle":"0s","first_byte":""}`), &clocks); err != nil || clocks.Idle != "0s" {
		t.Fatal("explicit zero/inheritance lost")
	}
}

func TestStreamClockRegistryUTF8ByteBoundaryAndZero(t *testing.T) {
	for _, value := range []string{"0", "+0", "-0", "0000000000001µs"} {
		if err := ValidateStreamClockOverride(&StreamTimeouts{Idle: value}); err != nil {
			t.Fatalf("valid idle %q: %v", value, err)
		}
	}
	if err := ValidateStreamClockOverride(&StreamTimeouts{Idle: "00000000000001µs"}); err == nil {
		t.Fatal("17 byte clock accepted")
	}
	if got := StreamClockDefaults(); got["first_byte"] != "1m" || got["idle"] != "2m" || got["max_duration"] != "30m" || got["write_stall"] != "1m" {
		t.Fatal("actual clock fallback changed")
	}
}
