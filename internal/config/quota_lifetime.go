package config

func LifetimeQuotaBudgetPeriod(p string) bool { return p == "lifetime" }

// Keep the published V15 calendar descriptor's five-value helper unchanged.
func MoneyQuotaBudgetPeriods() []string { return append(QuotaBudgetPeriods(), "lifetime") }

type LifetimeBudgetPolicyDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Period              string   `json:"period"`
	Reset               string   `json:"reset"`
	Default             *string  `json:"default"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (LifetimeBudgetPolicyDefinition) parameterDescriptor()         {}
func (d LifetimeBudgetPolicyDefinition) bootSpec() (string, string) { return d.Key, "" }
func QuotaLifetimeMetadata() LifetimeBudgetPolicyDefinition {
	return LifetimeBudgetPolicyDefinition{Key: "quotas.policies[]", Group: "quota", Kind: "lifetime_budget_policy", Period: "lifetime", Reset: "never", Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV16() ParameterCatalogV2 {
	out := ParameterDefinitionsV15()
	out.Version = 16
	out.Parameters = append(out.Parameters, QuotaLifetimeMetadata())
	return out
}
