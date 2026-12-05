package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

// Cost adjustments, provider discounts and margins:
// a negotiated discount lowers what a provider costs, then a margin (a
// percentage, a fixed fee per request, or both) is added for internal
// billing. Keys are provider connection IDs or "global"; a provider entry
// replaces the global one. Fractions: 0.05 is 5%.
type CostAdjustments struct {
	Discounts map[string]float64    `yaml:"discounts" json:"discounts,omitempty"`
	Margins   map[string]CostMargin `yaml:"margins" json:"margins,omitempty"`
}

type CostMargin struct {
	Percent  float64 `yaml:"percent" json:"percent,omitempty"`
	FixedUSD float64 `yaml:"fixed_usd" json:"fixed_usd,omitempty"`
}

func (c *Config) ValidateCostAdjustments() error {
	known := map[string]bool{"global": true}
	for _, p := range c.Providers {
		known[p.ID] = true
	}
	for id, d := range c.CostAdjustments.Discounts {
		if !known[id] {
			return fmt.Errorf("cost_adjustments.discounts: %q is neither global nor a provider", id)
		}
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 || d >= 1 {
			return fmt.Errorf("cost_adjustments.discounts.%s must be at least 0 and below 1", id)
		}
	}
	for id, m := range c.CostAdjustments.Margins {
		if !known[id] {
			return fmt.Errorf("cost_adjustments.margins: %q is neither global nor a provider", id)
		}
		if math.IsNaN(m.Percent) || math.IsInf(m.Percent, 0) || math.IsNaN(m.FixedUSD) || math.IsInf(m.FixedUSD, 0) || m.Percent < 0 || m.Percent > 10 || m.FixedUSD < 0 || m.FixedUSD > 10 {
			return fmt.Errorf("cost_adjustments.margins.%s: percent 0 to 10, fixed_usd 0 to 10", id)
		}
	}
	if (len(c.CostAdjustments.Discounts) > 0 || len(c.CostAdjustments.Margins) > 0) && c.Features["cost_adjustments"] && !c.Features["usage_valuation"] {
		return errors.New("cost_adjustments requires usage_valuation")
	}
	return nil
}

// KnownCostAdjustments keeps the entries for global and the given providers
// and names the others: a stored override that outlived a provider keeps
// applying to the rest instead of being set aside whole.
func KnownCostAdjustments(a CostAdjustments, providers []Provider) (CostAdjustments, []string) {
	known := map[string]bool{"global": true}
	for _, p := range providers {
		known[p.ID] = true
	}
	out := CostAdjustments{Discounts: map[string]float64{}, Margins: map[string]CostMargin{}}
	var dropped []string
	for id, d := range a.Discounts {
		if known[id] {
			out.Discounts[id] = d
		} else {
			dropped = append(dropped, id)
		}
	}
	for id, m := range a.Margins {
		if known[id] {
			out.Margins[id] = m
		} else if !slices.Contains(dropped, id) {
			dropped = append(dropped, id)
		}
	}
	slices.Sort(dropped)
	return out, dropped
}

// For returns the decimal strings captured in a rate snapshot, empty when
// nothing applies.
func (c *Config) CostAdjustmentsFor(provider string) (discount, marginPercent, marginFixed string) {
	if !c.Features["cost_adjustments"] {
		return "", "", ""
	}
	format := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	if d, ok := c.CostAdjustments.Discounts[provider]; ok {
		discount = format(d)
	} else if d, ok := c.CostAdjustments.Discounts["global"]; ok {
		discount = format(d)
	}
	m, ok := c.CostAdjustments.Margins[provider]
	if !ok {
		m, ok = c.CostAdjustments.Margins["global"]
	}
	if ok {
		if m.Percent > 0 {
			marginPercent = format(m.Percent)
		}
		if m.FixedUSD > 0 {
			marginFixed = format(m.FixedUSD)
		}
	}
	if discount == "0" {
		discount = ""
	}
	return discount, marginPercent, marginFixed
}

// DecodeCostAdjustments rejects noncanonical member names and null numeric
// values. The administrative envelope already enforces unique keys and bounds;
// persisted JSONB is canonicalized by PostgreSQL before this same reader.
func DecodeCostAdjustments(raw []byte) (CostAdjustments, error) {
	invalid := errors.New("invalid cost adjustments object")
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return CostAdjustments{}, invalid
	}
	out := CostAdjustments{Discounts: map[string]float64{}, Margins: map[string]CostMargin{}}
	number := func(raw json.RawMessage) (float64, error) {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil {
			return 0, invalid
		}
		n, ok := value.(json.Number)
		if !ok {
			return 0, invalid
		}
		v, err := n.Float64()
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, invalid
		}
		return v, nil
	}
	for key, raw := range root {
		if key != "discounts" && key != "margins" {
			return CostAdjustments{}, invalid
		}
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values == nil {
			return CostAdjustments{}, invalid
		}
		for id, raw := range values {
			if key == "discounts" {
				v, err := number(raw)
				if err != nil {
					return CostAdjustments{}, invalid
				}
				out.Discounts[id] = v
				continue
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || fields == nil {
				return CostAdjustments{}, invalid
			}
			var margin CostMargin
			for field, raw := range fields {
				if field != "percent" && field != "fixed_usd" {
					return CostAdjustments{}, invalid
				}
				v, err := number(raw)
				if err != nil {
					return CostAdjustments{}, invalid
				}
				if field == "percent" {
					margin.Percent = v
				} else {
					margin.FixedUSD = v
				}
			}
			out.Margins[id] = margin
		}
	}
	return out, nil
}
