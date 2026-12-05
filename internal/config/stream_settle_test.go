package config

import (
	"strings"
	"testing"
)

// The key's value wins over the alias's, the alias's over the global flag,
// and inherit falls through; nothing is read without the overrides flag,
// and nothing settles without stream_usage.
func TestResolveStreamSettlePrecedence(t *testing.T) {
	values := []string{"", StreamSettleInherit, StreamSettleOn, StreamSettleOff}
	for _, usage := range []bool{false, true} {
		for _, overrides := range []bool{false, true} {
			for _, global := range []bool{false, true} {
				c := &Config{Features: map[string]bool{"stream_usage": usage, StreamSettleOverridesFlag: overrides, "stream_settle_on_disconnect": global}}
				for _, kv := range values {
					for _, av := range values {
						got := c.ResolveStreamSettle(&Key{StreamSettleOnDisconnect: kv}, &Model{StreamSettleOnDisconnect: av})
						want := StreamSettleDecision{On: usage && global, Source: StreamSettleSourceGlobal}
						switch {
						case !usage || !overrides:
						case kv == StreamSettleOn || kv == StreamSettleOff:
							want = StreamSettleDecision{On: kv == StreamSettleOn, Source: StreamSettleSourceKey}
						case av == StreamSettleOn || av == StreamSettleOff:
							want = StreamSettleDecision{On: av == StreamSettleOn, Source: StreamSettleSourceAlias}
						}
						if got != want {
							t.Fatalf("usage=%v overrides=%v global=%v key=%q alias=%q: got %+v, want %+v", usage, overrides, global, kv, av, got, want)
						}
					}
				}
				if got := c.ResolveStreamSettle(nil, nil); got.Source != StreamSettleSourceGlobal || got.On != (usage && global) {
					t.Fatalf("nil key and alias: %+v", got)
				}
			}
		}
	}
	if (StreamSettleDecision{On: true, Source: "key"}).Value() != "on" || (StreamSettleDecision{}).Value() != "off" {
		t.Fatal("decision value")
	}
}

func TestStreamSettleOverrideValidation(t *testing.T) {
	for _, v := range []string{"yes", "true", "ON", "inherit "} {
		if validateModelStreamSettle(Model{ID: "m", StreamSettleOnDisconnect: v}) == nil {
			t.Fatalf("alias value %q accepted", v)
		}
		if validateKeyStreamSettle(Key{ID: "k", StreamSettleOnDisconnect: v}) == nil {
			t.Fatalf("key value %q accepted", v)
		}
	}
	for _, v := range []string{"", "inherit", "on", "off"} {
		if err := validateModelStreamSettle(Model{ID: "m", StreamSettleOnDisconnect: v}); err != nil {
			t.Fatal(v, err)
		}
		if err := validateKeyStreamSettle(Key{ID: "k", StreamSettleOnDisconnect: v}); err != nil {
			t.Fatal(v, err)
		}
	}
	if err := validateModelStreamSettle(Model{ID: "auto", StreamSettleOnDisconnect: "on", AutoRoute: &AutoRoute{}}); err == nil || !strings.Contains(err.Error(), "auto route") {
		t.Fatalf("auto route accepted: %v", err)
	}
	if err := validateModelStreamSettle(Model{ID: "auto", StreamSettleOnDisconnect: "inherit", AutoRoute: &AutoRoute{}}); err != nil {
		t.Fatalf("inherit on an auto route: %v", err)
	}
	c := &Config{Features: map[string]bool{StreamSettleOverridesFlag: true}}
	if err := c.ValidateQuotaExtensions(); err == nil || !strings.Contains(err.Error(), "stream_settle_overrides requires stream_usage") {
		t.Fatalf("overrides without stream_usage: %v", err)
	}
	if NormalizeStreamSettle("inherit") != "" || NormalizeStreamSettle("on") != "on" {
		t.Fatal("normalize")
	}
}
