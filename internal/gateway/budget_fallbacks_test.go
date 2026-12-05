package gateway

import (
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// TestCrossedBudgetTier: the highest tier the counter reached that
// lists the alias wins, thresholds round up like the budget alerts, a tier
// never switches its own model, and several policies compose.
func TestCrossedBudgetTier(t *testing.T) {
	tiers := []config.QuotaBudgetFallback{
		{AtPercent: 50, Model: "small", From: []string{"big"}},
		{AtPercent: 80, Model: "tiny", From: []string{"big", "small"}},
		{AtPercent: 90, Model: "mini-*-x"},
	}
	use := func(id string, used, limit int64, f ...config.QuotaBudgetFallback) quotarepo.QuotaBudgetUse {
		return quotarepo.QuotaBudgetUse{PolicyID: id, Used: used, Limit: limit, Fallbacks: f}
	}
	for _, tc := range []struct {
		name  string
		uses  []quotarepo.QuotaBudgetUse
		names []string
		want  string
	}{
		{"below every tier", []quotarepo.QuotaBudgetUse{use("p", 499, 1000, tiers...)}, []string{"big"}, ""},
		{"exactly the first", []quotarepo.QuotaBudgetUse{use("p", 500, 1000, tiers...)}, []string{"big"}, "small"},
		{"ceil of a fractional threshold", []quotarepo.QuotaBudgetUse{use("p", 1, 3, tiers[0])}, []string{"big"}, ""},
		{"ceil reached", []quotarepo.QuotaBudgetUse{use("p", 2, 3, tiers[0])}, []string{"big"}, "small"},
		{"the highest crossed tier", []quotarepo.QuotaBudgetUse{use("p", 850, 1000, tiers...)}, []string{"big"}, "tiny"},
		{"a tier that does not list the alias", []quotarepo.QuotaBudgetUse{use("p", 850, 1000, tiers[:1]...)}, []string{"other"}, ""},
		{"the second tier lists the first tier's model", []quotarepo.QuotaBudgetUse{use("p", 850, 1000, tiers...)}, []string{"small"}, "tiny"},
		{"a tier never switches its own model", []quotarepo.QuotaBudgetUse{use("p", 850, 1000, tiers...)}, []string{"tiny"}, ""},
		{"an empty from switches every alias", []quotarepo.QuotaBudgetUse{use("p", 950, 1000, tiers...)}, []string{"anything"}, "mini-*-x"},
		{"wildcard from", []quotarepo.QuotaBudgetUse{use("p", 600, 1000, config.QuotaBudgetFallback{AtPercent: 60, Model: "cheap", From: []string{"openai/*"}})}, []string{"openai/gpt-5"}, "cheap"},
		{"the requested name counts", []quotarepo.QuotaBudgetUse{use("p", 600, 1000, tiers[0])}, []string{"big", "canonical-big"}, "small"},
		{"several policies: the highest percentage", []quotarepo.QuotaBudgetUse{use("team", 600, 1000, tiers[0]), use("org", 850, 1000, tiers[1])}, []string{"big"}, "tiny"},
		{"an empty limit is never crossed", []quotarepo.QuotaBudgetUse{use("p", 10, 0, tiers...)}, []string{"big"}, ""},
	} {
		got, found := crossedBudgetTier(tc.uses, tc.names...)
		if found != (tc.want != "") || found && got.tier.Model != tc.want {
			t.Errorf("%s: got %q found=%v, want %q", tc.name, got.tier.Model, found, tc.want)
		}
	}
}

// TestBudgetFallbackValidation: tiers need a budget, ascending
// percentages below 100, an alias, distinct from lists, a subject the
// switch cannot leave, and an alias the configuration serves.
func TestBudgetFallbackValidation(t *testing.T) {
	base := config.QuotaPolicy{ID: "pol", Subject: "team", SubjectID: "team_a", BudgetUSD: "1", BudgetPeriod: "day"}
	with := func(edit func(*config.QuotaPolicy)) config.QuotaPolicy {
		p := base
		edit(&p)
		return p
	}
	good := with(func(p *config.QuotaPolicy) {
		p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50, Model: "small", From: []string{"big"}}, {AtPercent: 99, Model: "tiny"}}
	})
	if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{good}}); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]config.QuotaPolicy{
		"no budget": with(func(p *config.QuotaPolicy) {
			p.BudgetUSD, p.BudgetPeriod, p.TPM, p.BudgetFallbacks = "", "", 10, good.BudgetFallbacks
		}),
		"100%": with(func(p *config.QuotaPolicy) {
			p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 100, Model: "small"}}
		}),
		"not ascending": with(func(p *config.QuotaPolicy) {
			p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 80, Model: "a"}, {AtPercent: 80, Model: "b"}}
		}),
		"no model": with(func(p *config.QuotaPolicy) { p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50}} }),
		"from itself": with(func(p *config.QuotaPolicy) {
			p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50, Model: "a", From: []string{"a"}}}
		}),
		"repeated from": with(func(p *config.QuotaPolicy) {
			p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50, Model: "a", From: []string{"b", "b"}}}
		}),
		"model subject": with(func(p *config.QuotaPolicy) {
			p.Subject, p.SubjectID, p.BudgetFallbacks = "model", "big", good.BudgetFallbacks
		}),
		"six tiers": with(func(p *config.QuotaPolicy) {
			for i := 1; i <= 6; i++ {
				p.BudgetFallbacks = append(p.BudgetFallbacks, config.QuotaBudgetFallback{AtPercent: i * 10, Model: "a"})
			}
		}),
	} {
		if err := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{p}}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := &config.Config{Models: []config.Model{{ID: "small", Targets: []config.Target{{Provider: "p", Model: "m"}}}, {ID: "off", Disabled: true, Targets: []config.Target{{Provider: "p", Model: "m"}}}}}
	if err := c.ValidateBudgetFallbackModels([]config.QuotaPolicy{with(func(p *config.QuotaPolicy) {
		p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50, Model: "small"}}
	})}); err != nil {
		t.Error(err)
	}
	for _, model := range []string{"missing", "off"} {
		if err := c.ValidateBudgetFallbackModels([]config.QuotaPolicy{with(func(p *config.QuotaPolicy) {
			p.BudgetFallbacks = []config.QuotaBudgetFallback{{AtPercent: 50, Model: model}}
		})}); err == nil {
			t.Errorf("tier model %q accepted", model)
		}
	}
}
