package config

import "testing"

func TestCircuitBreakerConfigurationBoundsEvenWhileDisabled(t *testing.T) {
	c := &Config{}
	if err := c.ValidateResiliency(); err != nil {
		t.Fatal(err)
	}
	for _, threshold := range []int{0, -1, 101} {
		c.Resiliency.CircuitBreaker.FailureThreshold = &threshold
		if c.ValidateResiliency() == nil {
			t.Fatalf("accepted threshold %d", threshold)
		}
	}
	threshold := 1
	c.Resiliency.CircuitBreaker.FailureThreshold = &threshold
	for _, duration := range []string{"bad", "0s", "500ms", "11m", "-1s"} {
		c.Resiliency.CircuitBreaker.OpenDuration = duration
		if c.ValidateResiliency() == nil {
			t.Fatalf("accepted duration %s", duration)
		}
	}
	c.Resiliency.CircuitBreaker.OpenDuration = "1s"
	c.Models = []Model{{Targets: make([]Target, MaxBreakerDestinations+1)}}
	if c.ValidateResiliency() == nil {
		t.Fatal("unbounded targets accepted")
	}
	if !RuntimeMutableFeature("circuit_breaker") {
		t.Fatal("flag must be runtime mutable")
	}
}
