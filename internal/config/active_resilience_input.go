package config

import (
	"encoding/json"
	"errors"
	"go.yaml.in/yaml/v3"
	"strconv"
)

var errActiveInput = errors.New("invalid active resilience policy")

func activeJSON(raw []byte, fields map[string]string) error {
	v, e := decodePromptJSON(raw)
	if e != nil {
		return errActiveInput
	}
	object, ok := v.(map[string]any)
	if !ok {
		return errActiveInput
	}
	for key, value := range object {
		switch fields[key] {
		case "string":
			if _, ok := value.(string); !ok {
				return errActiveInput
			}
		case "integer":
			number, ok := value.(json.Number)
			if !ok {
				return errActiveInput
			}
			n, e := strconv.Atoi(string(number))
			if e != nil || strconv.Itoa(n) != string(number) {
				return errActiveInput
			}
		case "statuses":
			a, ok := value.([]any)
			if !ok {
				return errActiveInput
			}
			for _, v := range a {
				n, ok := v.(json.Number)
				if !ok {
					return errActiveInput
				}
				x, e := strconv.Atoi(string(n))
				if e != nil || strconv.Itoa(x) != string(n) {
					return errActiveInput
				}
			}
		default:
			return errActiveInput
		}
	}
	return nil
}
func activeYAML(n *yaml.Node, fields map[string]string) ([]byte, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errActiveInput
	}
	out := map[string]any{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
			return nil, errActiveInput
		}
		if _, ok := out[k.Value]; ok {
			return nil, errActiveInput
		}
		switch fields[k.Value] {
		case "string":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
				return nil, errActiveInput
			}
			out[k.Value] = v.Value
		case "integer":
			if v.Kind != yaml.ScalarNode || v.Tag != "!!int" {
				return nil, errActiveInput
			}
			x, e := strconv.Atoi(v.Value)
			if e != nil || strconv.Itoa(x) != v.Value {
				return nil, errActiveInput
			}
			out[k.Value] = x
		case "statuses":
			if v.Kind != yaml.SequenceNode {
				return nil, errActiveInput
			}
			a := []int{}
			for _, x := range v.Content {
				if x.Kind != yaml.ScalarNode || x.Tag != "!!int" {
					return nil, errActiveInput
				}
				i, e := strconv.Atoi(x.Value)
				if e != nil || strconv.Itoa(i) != x.Value {
					return nil, errActiveInput
				}
				a = append(a, i)
			}
			out[k.Value] = a
		default:
			return nil, errActiveInput
		}
	}
	return json.Marshal(out)
}

var healthTargetFields = map[string]string{"method": "string", "path": "string", "success_statuses": "statuses"}
var healthGlobalFields = map[string]string{"interval": "string", "timeout": "string", "stale_after": "string", "max_concurrent": "integer", "failure_threshold": "integer", "success_threshold": "integer", "unknown_policy": "string"}
var sharedCircuitFields = map[string]string{"half_open_lease": "string"}

func (v *TargetHealthCheck) UnmarshalJSON(raw []byte) error {
	if e := activeJSON(raw, healthTargetFields); e != nil {
		return e
	}
	type plain TargetHealthCheck
	var p plain
	if json.Unmarshal(raw, &p) != nil {
		return errActiveInput
	}
	if e := ValidateTargetHealthCheck((*TargetHealthCheck)(&p)); e != nil {
		return e
	}
	*v = TargetHealthCheck(p)
	return nil
}
func (v *TargetHealthCheck) UnmarshalYAML(n *yaml.Node) error {
	raw, e := activeYAML(n, healthTargetFields)
	if e != nil {
		return e
	}
	return v.UnmarshalJSON(raw)
}
func (v *HealthChecksConfig) UnmarshalJSON(raw []byte) error {
	if e := activeJSON(raw, healthGlobalFields); e != nil {
		return e
	}
	type plain HealthChecksConfig
	var p plain
	if json.Unmarshal(raw, &p) != nil {
		return errActiveInput
	}
	c := Config{Resiliency: ResiliencyConfig{HealthChecks: (*HealthChecksConfig)(&p)}}
	if e := c.ValidateActiveResilience(); e != nil {
		return e
	}
	*v = HealthChecksConfig(p)
	return nil
}
func (v *HealthChecksConfig) UnmarshalYAML(n *yaml.Node) error {
	raw, e := activeYAML(n, healthGlobalFields)
	if e != nil {
		return e
	}
	return v.UnmarshalJSON(raw)
}
func (v *SharedCircuitConfig) UnmarshalJSON(raw []byte) error {
	if e := activeJSON(raw, sharedCircuitFields); e != nil {
		return e
	}
	type plain SharedCircuitConfig
	var p plain
	if json.Unmarshal(raw, &p) != nil {
		return errActiveInput
	}
	c := Config{Resiliency: ResiliencyConfig{SharedCircuit: (*SharedCircuitConfig)(&p)}}
	if e := c.ValidateActiveResilience(); e != nil {
		return e
	}
	*v = SharedCircuitConfig(p)
	return nil
}
func (v *SharedCircuitConfig) UnmarshalYAML(n *yaml.Node) error {
	raw, e := activeYAML(n, sharedCircuitFields)
	if e != nil {
		return e
	}
	return v.UnmarshalJSON(raw)
}
