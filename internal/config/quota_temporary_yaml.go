package config

import (
	"errors"
	"go.yaml.in/yaml/v3"
)

func validateQuotaTemporaryYAML(doc *yaml.Node) error {
	bad := func() error { return errors.New("invalid temporary budget increase YAML") }
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return bad()
	}
	quota, ok := root["quotas"]
	if !ok || quota.node == nil || quota.node.Tag == "!!null" {
		return nil
	}
	var fields map[string]promptYAMLField
	if quota.node.Decode(&fields) != nil {
		return bad()
	}
	policies, ok := fields["policies"]
	if !ok || policies.node == nil || policies.node.Kind != yaml.SequenceNode {
		return nil
	}
	for _, row := range policies.node.Content {
		var policy map[string]promptYAMLField
		if row.Decode(&policy) != nil {
			return bad()
		}
		raw, exists := policy["temporary_budget_increase"]
		if !exists || raw.node == nil || raw.node.Tag == "!!null" {
			continue
		}
		if raw.node.Kind != yaml.MappingNode {
			return bad()
		}
		var values map[string]promptYAMLField
		if raw.node.Decode(&values) != nil || len(values) != 2 {
			return bad()
		}
		for name, value := range values {
			n := value.node
			if n == nil || n.Kind != yaml.ScalarNode {
				return bad()
			}
			switch name {
			case "amount_usd":
				if n.Tag != "!!str" {
					return bad()
				}
			case "expires_at":
				if n.Tag != "!!str" && n.Tag != "!!timestamp" {
					return bad()
				}
				if _, err := QuotaTemporaryExpiry(n.Value); err != nil {
					return bad()
				}
			default:
				return bad()
			}
		}
	}
	return nil
}
