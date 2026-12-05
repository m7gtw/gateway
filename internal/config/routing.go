package config

import (
	"errors"
	"fmt"
	"time"
)

const MaxRoutingOwners = 4096

type TargetAdmission struct {
	MaxConcurrency int    `yaml:"max_concurrency" json:"max_concurrency"`
	QueueCapacity  int    `yaml:"queue_capacity" json:"queue_capacity"`
	QueueTimeout   string `yaml:"queue_timeout" json:"queue_timeout,omitempty"`
	// Fairness admits the waiters of a saturated queue fairly across
	// tenants (admission_fairness).
	Fairness *AdmissionFairness `yaml:"fairness,omitempty" json:"fairness,omitempty"`
}

// AdmissionFairness (admission_fairness) shares a destination queue
// among tenants: waiters are admitted by weighted round robin over the
// tenants that have waiters, first in first out within one tenant, and a
// full queue makes room for a tenant under its share by refusing the newest
// waiter of the tenant furthest over its own.
type AdmissionFairness struct {
	// By names the tenant: team (the key's team) or organization (the
	// team's organization, with organizations on).
	By string `yaml:"by" json:"by"`
	// Weights gives a tenant ID more turns per round (1..100; default 1).
	Weights map[string]int `yaml:"weights,omitempty" json:"weights,omitempty"`
}

const (
	FairnessByTeam         = "team"
	FairnessByOrganization = "organization"
	// MaxFairnessWeights bounds the weighted tenants of one policy.
	MaxFairnessWeights = 64
)

// WeightOf is the tenant's turns per round.
func (f *AdmissionFairness) WeightOf(tenant string) int {
	if f == nil {
		return 1
	}
	if w, ok := f.Weights[tenant]; ok && w > 0 {
		return w
	}
	return 1
}

func (f *AdmissionFairness) validate() error {
	if f.By != FairnessByTeam && f.By != FairnessByOrganization {
		return errors.New("admission fairness by must be team or organization")
	}
	if len(f.Weights) > MaxFairnessWeights {
		return fmt.Errorf("admission fairness accepts at most %d weights", MaxFairnessWeights)
	}
	for id, w := range f.Weights {
		if id == "" || len(id) > 128 || w < 1 || w > 100 {
			return errors.New("admission fairness weights need a tenant ID of 1..128 characters and a weight of 1..100")
		}
	}
	return nil
}

func (p TargetAdmission) Timeout() time.Duration {
	return managedDuration(targetTimeoutPolicy, p.QueueTimeout)
}

func (c *Config) ValidateRouting() error {
	owners := 0
	for _, model := range c.Models {
		for _, target := range model.Targets {
			owners++
			if owners > MaxRoutingOwners {
				return errors.New("routing configuration exceeds 4096 target owners")
			}
			if target.Weight != nil && (*target.Weight < 1 || *target.Weight > 10000) {
				return fmt.Errorf("model %q target weight must be 1..10000", model.ID)
			}
			if policy := target.Admission; policy != nil {
				if !validManagedInteger(targetConcurrencyPolicy, policy.MaxConcurrency) || !validManagedInteger(targetQueuePolicy, policy.QueueCapacity) || !validManagedDuration(targetTimeoutPolicy, policy.Timeout()) {
					return fmt.Errorf("model %q admission requires concurrency 1..1024, queue 0..1024 and timeout 1ms..30s", model.ID)
				}
				if policy.Fairness != nil {
					if err := policy.Fairness.validate(); err != nil {
						return fmt.Errorf("model %q: %w", model.ID, err)
					}
				}
			}
		}
	}
	return nil
}
