package config

import (
	"math"
	"testing"
)

func TestCostAdjustmentsPrecedenceAndValidation(t *testing.T) {
	c := &Config{Features: map[string]bool{"cost_adjustments": true, "usage_valuation": true}, Providers: []Provider{{ID: "openai"}, {ID: "anthropic"}},
		CostAdjustments: CostAdjustments{
			Discounts: map[string]float64{"global": 0.05, "openai": 0.1},
			Margins:   map[string]CostMargin{"global": {Percent: 0.2}, "anthropic": {FixedUSD: 0.001}},
		}}
	if err := c.ValidateCostAdjustments(); err != nil {
		t.Fatal(err)
	}
	if d, m, f := c.CostAdjustmentsFor("openai"); d != "0.1" || m != "0.2" || f != "" {
		t.Fatal("openai", d, m, f)
	}
	// A provider margin replaces the global one entirely.
	if d, m, f := c.CostAdjustmentsFor("anthropic"); d != "0.05" || m != "" || f != "0.001" {
		t.Fatal("anthropic", d, m, f)
	}
	c.Features["cost_adjustments"] = false
	if d, m, f := c.CostAdjustmentsFor("openai"); d+m+f != "" {
		t.Fatal("flag off")
	}
	c.Features["cost_adjustments"] = true
	for name, mutate := range map[string]func(*Config){
		"unknown provider": func(c *Config) { c.CostAdjustments.Discounts["ghost"] = 0.1 },
		"discount 100%":    func(c *Config) { c.CostAdjustments.Discounts["openai"] = 1 },
		"negative":         func(c *Config) { c.CostAdjustments.Discounts["openai"] = -0.1 },
		"huge margin":      func(c *Config) { c.CostAdjustments.Margins["global"] = CostMargin{Percent: 11} },
		"huge fee":         func(c *Config) { c.CostAdjustments.Margins["global"] = CostMargin{FixedUSD: 11} },
		"no valuation":     func(c *Config) { c.Features["usage_valuation"] = false },
	} {
		x := *c
		x.Features = map[string]bool{"cost_adjustments": true, "usage_valuation": true}
		x.CostAdjustments = CostAdjustments{Discounts: map[string]float64{"openai": 0.1}, Margins: map[string]CostMargin{"global": {Percent: 0.2}}}
		mutate(&x)
		if x.ValidateCostAdjustments() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestCostAdjustmentsRejectNonfinite(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, a := range []CostAdjustments{{Discounts: map[string]float64{"global": v}}, {Margins: map[string]CostMargin{"global": {Percent: v}}}, {Margins: map[string]CostMargin{"global": {FixedUSD: v}}}} {
			c := Config{CostAdjustments: a}
			if c.ValidateCostAdjustments() == nil {
				t.Fatal("nonfinite money parameter accepted")
			}
		}
	}
}

func TestCostAdjustmentsCanonicalJSON(t *testing.T) {
	for _, raw := range []string{`null`, `{"Discounts":{}}`, `{"discounts":null}`, `{"discounts":{"global":null}}`, `{"margins":{"global":null}}`, `{"margins":{"global":{"Percent":0.1}}}`, `{"margins":{"global":{"fixed_usd":"1"}}}`, `{"discounts":{"global":1e999}}`} {
		if _, err := DecodeCostAdjustments([]byte(raw)); err == nil {
			t.Fatal("invalid canonical money object accepted")
		}
	}
	for _, raw := range []string{`{}`, `{"discounts":{"constructor":0}}`, `{"margins":{"global":{}}}`} {
		if _, err := DecodeCostAdjustments([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
}
