package config

import (
	"errors"
	"go.yaml.in/yaml/v3"
)

func validateTargetWhenYAML(doc *yaml.Node) error {
	bad := func() error { return errors.New("invalid target when YAML") }
	var root map[string]promptYAMLField
	if doc.Decode(&root) != nil {
		return bad()
	}
	models, ok := root["models"]
	if !ok || models.node == nil || models.node.Kind != yaml.SequenceNode {
		return nil
	}
	for _, model := range models.node.Content {
		var m map[string]promptYAMLField
		if model.Decode(&m) != nil {
			return bad()
		}
		targets := m["targets"].node
		if targets == nil || targets.Kind != yaml.SequenceNode {
			continue
		}
		for _, target := range targets.Content {
			var t map[string]promptYAMLField
			if target.Decode(&t) != nil {
				return bad()
			}
			raw, exists := t["when"]
			if !exists {
				continue
			}
			if raw.node == nil || raw.node.Kind != yaml.MappingNode {
				return bad()
			}
			var fields map[string]promptYAMLField
			if raw.node.Decode(&fields) != nil || len(fields) == 0 {
				return bad()
			}
			for name, value := range fields {
				n := value.node
				if n == nil {
					return bad()
				}
				switch name {
				case "key_ids", "team_ids":
					if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
						return bad()
					}
					for _, item := range n.Content {
						if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
							return bad()
						}
					}
				case "tags":
					if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
						return bad()
					}
					for i := 0; i < len(n.Content); i += 2 {
						if n.Content[i].Kind != yaml.ScalarNode || n.Content[i].Tag != "!!str" {
							return bad()
						}
						values := n.Content[i+1]
						if values.Kind != yaml.SequenceNode || len(values.Content) == 0 {
							return bad()
						}
						for _, item := range values.Content {
							if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
								return bad()
							}
						}
					}
				default:
					return bad()
				}
			}
		}
	}
	return nil
}
