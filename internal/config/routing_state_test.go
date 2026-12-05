package config

import (
	"testing"
	"time"
)

func TestRoutingStateValidation(t *testing.T) {
	c := &Config{}
	if err := c.ValidateRoutingState(); err != nil {
		t.Fatal(err)
	}
	if c.RoutingState.SyncIntervalDuration() != time.Second || c.RoutingState.TimeoutDuration() != 500*time.Millisecond || c.RoutingState.ReplicaTTLDuration() != 10*time.Second {
		t.Fatal("defaults")
	}
	for _, ok := range []RoutingStateConfig{{SyncInterval: "250ms", Timeout: "50ms", ReplicaTTL: "2s"}, {SyncInterval: "60s", Timeout: "10s", ReplicaTTL: "10m"}} {
		c.RoutingState = ok
		if err := c.ValidateRoutingState(); err != nil {
			t.Fatalf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []RoutingStateConfig{{SyncInterval: "100ms"}, {SyncInterval: "2m"}, {Timeout: "10ms"}, {Timeout: "11s"}, {ReplicaTTL: "1s"}, {ReplicaTTL: "11m"}, {SyncInterval: "10s", ReplicaTTL: "15s"}, {SyncInterval: "soon"}} {
		c.RoutingState = bad
		if err := c.ValidateRoutingState(); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
}
