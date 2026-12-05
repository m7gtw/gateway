package config

import "fmt"

// QuotaChildTemplate applies an independent ceiling to each child of a
// quota policy's subject: every key of a team, every team of an
// organization. Each child gets its own counters, reserved in the same
// transaction as the parent's cumulative ceiling, so a child can never use
// another child's room and the parent total still caps all of them.
type QuotaChildTemplate struct {
	// Selector names the child kind: key, user or team.
	Selector string `yaml:"selector" json:"selector"`
	TPM      int64  `yaml:"tpm,omitempty" json:"tpm,omitempty"`
	TPD      int64  `yaml:"tpd,omitempty" json:"tpd,omitempty"`
	// BudgetUSD is each child's USD ceiling for BudgetPeriod (day or month;
	// week, quarter, year or lifetime under their own flags). An empty
	// period takes the parent policy's budget_period.
	BudgetUSD    string `yaml:"budget_usd,omitempty" json:"budget_usd,omitempty"`
	BudgetPeriod string `yaml:"budget_period,omitempty" json:"budget_period,omitempty"`
}

// QuotaChildSelectors lists the child kinds each parent subject admits. A
// child must be identified by server-owned request identity: the key, its
// team, or the user bound to the key by financial attribution.
var QuotaChildSelectors = map[string][]string{
	"team":         {"key", "user"},
	"project":      {"team", "key", "user"},
	"organization": {"team", "key", "user"},
}

// QuotaChildSubject is the counter subject of every child counter. Its
// subject_id names the parent and the child, so two parents or two
// children never share a counter.
const QuotaChildSubject = "child"

// QuotaChildCounterID is the counter subject_id of one child of p.
func QuotaChildCounterID(p QuotaPolicy, childID string) string {
	return p.Subject + ":" + p.SubjectID + "/" + p.Child.Selector + ":" + childID
}

// EffectiveBudgetPeriod is the period of the child USD ceiling.
func (t QuotaChildTemplate) EffectiveBudgetPeriod(parent string) string {
	if t.BudgetPeriod != "" {
		return t.BudgetPeriod
	}
	return parent
}

// QuotaPolicyTPM, QuotaPolicyTPD and QuotaPolicyBudget say whether the
// policy limits that dimension at the parent or per child.
func QuotaPolicyTPM(p QuotaPolicy) bool { return p.TPM > 0 || p.Child != nil && p.Child.TPM > 0 }
func QuotaPolicyTPD(p QuotaPolicy) bool { return p.TPD > 0 || p.Child != nil && p.Child.TPD > 0 }
func QuotaPolicyBudget(p QuotaPolicy) bool {
	return p.BudgetUSD != "" || p.Child != nil && p.Child.BudgetUSD != ""
}

// QuotaPolicyBudgetPeriods lists the USD periods a policy limits, parent
// first, so flag checks cover the child period too.
func QuotaPolicyBudgetPeriods(p QuotaPolicy) []string {
	out := []string{}
	if p.BudgetUSD != "" {
		out = append(out, p.BudgetPeriod)
	}
	if p.Child != nil && p.Child.BudgetUSD != "" {
		out = append(out, p.Child.EffectiveBudgetPeriod(p.BudgetPeriod))
	}
	return out
}

// QuotaPolicyExtendedPeriod and QuotaPolicyLifetimePeriod say whether the
// parent or the child template names a week/quarter/year or lifetime
// period, so license and flag checks cover the child period too.
func QuotaPolicyExtendedPeriod(p QuotaPolicy) bool {
	if ExtendedQuotaBudgetPeriod(p.BudgetPeriod) {
		return true
	}
	return p.Child != nil && p.Child.BudgetUSD != "" && ExtendedQuotaBudgetPeriod(p.Child.EffectiveBudgetPeriod(p.BudgetPeriod))
}
func QuotaPolicyLifetimePeriod(p QuotaPolicy) bool {
	if LifetimeQuotaBudgetPeriod(p.BudgetPeriod) {
		return true
	}
	return p.Child != nil && p.Child.BudgetUSD != "" && LifetimeQuotaBudgetPeriod(p.Child.EffectiveBudgetPeriod(p.BudgetPeriod))
}

// QuotaChildEnforced says whether the admission enforces any dimension the
// child template limits.
func QuotaChildEnforced(t *QuotaChildTemplate, tpm, tpd, budget bool) bool {
	return t != nil && (tpm && t.TPM > 0 || tpd && t.TPD > 0 || budget && t.BudgetUSD != "")
}

func validateQuotaChild(p QuotaPolicy) error {
	t := p.Child
	if t == nil {
		return nil
	}
	allowed := false
	for _, s := range QuotaChildSelectors[p.Subject] {
		allowed = allowed || s == t.Selector
	}
	if !allowed {
		return fmt.Errorf("quota child selector must be key or user for a team, and team, key or user for a project or organization")
	}
	if t.TPM < 0 || t.TPM > 100_000_000 || t.TPD < 0 || t.TPD > 100_000_000_000 {
		return fmt.Errorf("quota child tpm must be 0–100000000 and tpd 0–100000000000")
	}
	if t.TPM == 0 && t.TPD == 0 && t.BudgetUSD == "" {
		return fmt.Errorf("quota child requires tpm, tpd or budget_usd")
	}
	if t.BudgetUSD == "" {
		if t.BudgetPeriod != "" {
			return fmt.Errorf("quota child budget_period requires budget_usd")
		}
	} else {
		v, e := QuotaDecimalUnits(t.BudgetUSD)
		if e != nil || v <= 0 {
			return fmt.Errorf("quota child budget_usd must be positive bounded USD")
		}
		if !ValidQuotaBudgetPeriod(t.EffectiveBudgetPeriod(p.BudgetPeriod)) {
			return fmt.Errorf("quota child budget requires budget_period day, week, month, quarter, year or lifetime")
		}
	}
	// A child ceiling above its parent's same-dimension ceiling can never be
	// reached; reject it rather than show a limit that does not apply.
	if p.TPM > 0 && t.TPM > p.TPM || p.TPD > 0 && t.TPD > p.TPD {
		return fmt.Errorf("quota child token ceiling exceeds the parent ceiling")
	}
	if p.BudgetUSD != "" && t.BudgetUSD != "" && t.EffectiveBudgetPeriod(p.BudgetPeriod) == p.BudgetPeriod && !p.SoftBudget && p.TemporaryBudgetIncrease == nil {
		parent, _ := QuotaDecimalUnits(p.BudgetUSD)
		child, _ := QuotaDecimalUnits(t.BudgetUSD)
		if child > parent {
			return fmt.Errorf("quota child budget exceeds the parent budget")
		}
	}
	return nil
}
