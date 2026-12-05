package config

import "errors"

func ScopedQuotaSubject(subject string) bool { return subject == "global" || subject == "provider" }
func QuotaProviderIDs(providers []Provider) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.ID)
	}
	return out
}
func ValidateQuotaProviderReferences(q QuotaConfig, providers []Provider) error {
	known := map[string]bool{}
	for _, p := range providers {
		known[p.ID] = true
	}
	for _, p := range q.Policies {
		if p.Subject == "provider" && !known[p.SubjectID] {
			return errors.New("quota provider subject requires an existing configured provider")
		}
	}
	return nil
}

type MoneyBudgetSubjectDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Values              []string `json:"values"`
	GlobalSubjectID     string   `json:"global_subject_id"`
	ProviderReference   string   `json:"provider_reference"`
	MoneyOnly           bool     `json:"money_only"`
	Default             *string  `json:"default"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (MoneyBudgetSubjectDefinition) parameterDescriptor()         {}
func (d MoneyBudgetSubjectDefinition) bootSpec() (string, string) { return d.Key, "" }
func QuotaMoneySubjectMetadata() MoneyBudgetSubjectDefinition {
	return MoneyBudgetSubjectDefinition{Key: "quotas.policies[].subject", Group: "quota", Kind: "money_budget_subject", Values: []string{"global", "provider"}, GlobalSubjectID: "gateway", ProviderReference: "configured_provider_id", MoneyOnly: true, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV18() ParameterCatalogV2 {
	out := ParameterDefinitionsV17()
	out.Version = 18
	out.Parameters = append(out.Parameters, QuotaMoneySubjectMetadata())
	return out
}
