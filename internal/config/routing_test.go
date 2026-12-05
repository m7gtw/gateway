package config

import "testing"

func TestRoutingValidationBoundsAndSharedAliasPolicy(t *testing.T) {
	weight := 2
	c := &Config{Models: []Model{{ID: "a", Targets: []Target{{Provider: "p", Model: "upstream", Weight: &weight, Admission: &TargetAdmission{MaxConcurrency: 2, QueueCapacity: 1, QueueTimeout: "10ms"}}}}}}
	if err := c.ValidateRouting(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int{0, -1, 10001} {
		weight = invalid
		if c.ValidateRouting() == nil {
			t.Fatalf("accepted weight %d", invalid)
		}
	}
	weight = 2
	for _, policy := range []TargetAdmission{{MaxConcurrency: 0}, {MaxConcurrency: 1025}, {MaxConcurrency: 1, QueueCapacity: -1}, {MaxConcurrency: 1, QueueCapacity: 1025}, {MaxConcurrency: 1, QueueTimeout: "wrong"}, {MaxConcurrency: 1, QueueTimeout: "31s"}, {MaxConcurrency: 1, QueueTimeout: "1us"}} {
		c.Models[0].Targets[0].Admission = &policy
		if c.ValidateRouting() == nil {
			t.Fatalf("accepted %+v", policy)
		}
	}
	c.Models[0].Targets[0].Admission = &TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1}
	c.Models = append(c.Models, Model{ID: "b", Targets: []Target{{Provider: "p", Model: "upstream"}}})
	if err := c.ValidateRouting(); err != nil {
		t.Fatalf("unlimited alias must inherit shared policy: %v", err)
	}
	c.Models[1].Targets[0].Admission = &TargetAdmission{MaxConcurrency: 1, QueueCapacity: 1, QueueTimeout: "1000ms"}
	if err := c.ValidateRouting(); err != nil {
		t.Fatalf("equivalent policy rejected: %v", err)
	}
}

func TestTargetAdmissionRegistryZeroQueueAndTimeoutDefault(t *testing.T) {
	if (TargetAdmission{}).Timeout() != 1000000000 {
		t.Fatal("queue default changed")
	}
	if !validManagedInteger(targetQueuePolicy, 0) || validManagedInteger(targetConcurrencyPolicy, 0) || validManagedInteger(targetQueuePolicy, 1025) {
		t.Fatal("admission sentinel confusion")
	}
	if (TargetAdmission{QueueTimeout: "0"}).Timeout() != 0 {
		t.Fatal("explicit timeout zero became fallback")
	}
}
