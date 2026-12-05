package config

func QuotaBudgetPeriods() []string            { return []string{"day", "week", "month", "quarter", "year"} }
func ExtendedQuotaBudgetPeriod(p string) bool { return p == "week" || p == "quarter" || p == "year" }
func ValidQuotaBudgetPeriod(p string) bool {
	return p == "day" || p == "month" || ExtendedQuotaBudgetPeriod(p) || LifetimeQuotaBudgetPeriod(p)
}

type CalendarBudgetPeriodDefinition struct {
	Key                 string   `json:"key"`
	Group               string   `json:"group"`
	Kind                string   `json:"kind"`
	Values              []string `json:"values"`
	Default             *string  `json:"default"`
	CreationPreset      string   `json:"creation_preset"`
	Timezone            string   `json:"timezone"`
	WeekStart           string   `json:"week_start"`
	QuarterStartMonths  []int    `json:"quarter_start_months"`
	YearStartMonth      int      `json:"year_start_month"`
	Sources             []string `json:"sources"`
	RestartRequired     bool     `json:"restart_required"`
	YAMLRequiresRestart bool     `json:"yaml_requires_restart"`
}

func (CalendarBudgetPeriodDefinition) parameterDescriptor()         {}
func (d CalendarBudgetPeriodDefinition) bootSpec() (string, string) { return d.Key, "" }
func QuotaCalendarMetadata() CalendarBudgetPeriodDefinition {
	return CalendarBudgetPeriodDefinition{Key: "quotas.policies[].budget_period", Group: "quota", Kind: "calendar_budget_period", Values: QuotaBudgetPeriods(), CreationPreset: "day", Timezone: "UTC", WeekStart: "monday", QuarterStartMonths: []int{1, 4, 7, 10}, YearStartMonth: 1, Sources: []string{"yaml", "console"}, YAMLRequiresRestart: true}
}
func ParameterDefinitionsV15() ParameterCatalogV2 {
	out := ParameterDefinitionsV14()
	out.Version = 15
	out.Parameters = append(out.Parameters, QuotaCalendarMetadata())
	return out
}
