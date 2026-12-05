package config

import (
	"math"
	"slices"
	"strconv"
)

// Existing policy constraints only: estimates, money formulas and references
// remain in their typed domain validators, never generic numeric settings.
type quotaSettingID uint8

const (
	quotaInputSetting quotaSettingID = iota
	quotaItemsSetting
	quotaToolsSetting
	quotaPartsSetting
	quotaToleranceSetting
	quotaDedupeSetting
)

type quotaSettingPolicy struct {
	key                        string
	fallback, minimum, maximum int64
	zeroDefault                bool
}

var quotaSettingPolicies = [...]quotaSettingPolicy{
	{"quotas.settings.max_input_tokens", DefaultQuotaMaxInputTokens, 1, QuotaMaxInputTokensBound, true},
	{"quotas.settings.max_items", DefaultQuotaMaxItems, 1, QuotaMaxItemsBound, true},
	{"quotas.settings.max_tools", DefaultQuotaMaxTools, 1, QuotaMaxListBound, true},
	{"quotas.settings.max_content_parts", DefaultQuotaMaxContentParts, 1, QuotaMaxListBound, true},
	{"quotas.settings.overrun_alert_tolerance_percent", 0, 0, 1000, false},
	{"quotas.settings.overrun_alert_dedupe_seconds", 0, 0, 86400, false},
}

func effectiveQuotaSetting(id quotaSettingID, value int64) int64 {
	p := quotaSettingPolicies[id]
	if value == 0 && p.zeroDefault {
		return p.fallback
	}
	return value
}
func validQuotaSetting(id quotaSettingID, value int64) bool {
	p := quotaSettingPolicies[id]
	return value == 0 && p.zeroDefault || value >= p.minimum && value <= p.maximum
}

const (
	defaultRoutingStrategy      = "ordered"
	defaultAutoRouteStrategy    = "semantic"
	defaultGuardrailFailureMode = "block"
)

type policyEnumID uint8

const (
	routingStrategyPolicy policyEnumID = iota
	autoStrategyPolicy
	guardrailModePolicy
	guardrailFailurePolicy
)

type policyEnumSpec struct {
	key, group, fallback string
	values               []string
}

var policyEnums = [...]policyEnumSpec{
	{"models[].routing_strategy", "routing", defaultRoutingStrategy, []string{"ordered", "cost", "least_busy"}},
	{"models[].auto_route.strategy", "routing", defaultAutoRouteStrategy, []string{"semantic", "complexity"}},
	{"guardrails[].mode", "guardrails", "", []string{"mask", "block"}},
	{"guardrails[].provider.on_error", "guardrails", defaultGuardrailFailureMode, []string{"block", "allow"}},
}

func validPolicyEnum(id policyEnumID, value string) bool {
	p := policyEnums[id]
	return value == "" && p.fallback != "" || slices.Contains(p.values, value)
}
func (g GuardrailProvider) FailureMode() string {
	if g.OnError == "" {
		return defaultGuardrailFailureMode
	}
	return g.OnError
}

// One finite predicate preserves the provider-specific meaning of zero.
func validPolicyProbability(value, maximum float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= maximum
}
func ParameterDefinitionsV10() ParameterCatalogV2 {
	out := ParameterDefinitionsV9()
	out.Version = 10
	for _, p := range quotaSettingPolicies {
		sources := []string{"default", "yaml", "console"}
		if p.zeroDefault {
			out.Parameters = append(out.Parameters, DefaultedIntegerParameterDefinition{Key: p.key, Group: "quota", Kind: "defaulted_integer", Default: strconv.FormatInt(p.fallback, 10), Minimum: strconv.FormatInt(p.minimum, 10), Maximum: strconv.FormatInt(p.maximum, 10), ZeroIsDefault: true, Sources: sources, RestartRequired: false, YAMLRequiresRestart: true})
		} else {
			out.Parameters = append(out.Parameters, ManagedIntegerParameterDefinition{Key: p.key, Group: "quota", Kind: "managed_integer", Default: nullablePolicyText(strconv.FormatInt(p.fallback, 10)), Minimum: strconv.FormatInt(p.minimum, 10), Maximum: strconv.FormatInt(p.maximum, 10), Presence: "default", Sources: sources, RestartRequired: false, YAMLRequiresRestart: true})
		}
	}
	for _, p := range policyEnums {
		d := schemaEnumDefinition{Key: p.key, Group: p.group, Kind: "schema_enum", Values: append([]string{}, p.values...), Presence: "required", Sources: []string{"yaml", "console"}, RestartRequired: false, YAMLRequiresRestart: true}
		if p.fallback != "" {
			d.Default = nullablePolicyText(p.fallback)
			d.Presence = "default"
			d.Sources = []string{"default", "yaml", "console"}
		}
		out.Parameters = append(out.Parameters, d)
	}
	return out
}
