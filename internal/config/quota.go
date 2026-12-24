package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// QuotaConfig is operator-approved admission accounting, separate from advisory prices.
type QuotaConfig struct {
	Policies []QuotaPolicy `yaml:"policies" json:"policies"`
	Rates    []QuotaRate   `yaml:"rates" json:"rates"`
	// Settings bound protected requests and the overrun alert; they are
	// not part of the approval fingerprint, so a YAML change applies at
	// the next rollout with no adoption.
	Settings *QuotaSettings `yaml:"settings,omitempty" json:"settings,omitempty"`
}
type QuotaPolicy struct {
	ID        string `yaml:"id" json:"id"`
	Subject   string `yaml:"subject" json:"subject"`
	SubjectID string `yaml:"subject_id" json:"subject_id"`
	// Subjects is the explicit list of a "subjects" policy
	// (quota_subject_lists); each listed subject has its own counter.
	// Omitted when empty, so existing fingerprints stay stable.
	Subjects []QuotaSubjectRef `yaml:"subjects,omitempty" json:"subjects,omitempty"`
	// Clients narrows the policy to the requests of the listed recognized
	// clients (ai_tool_budgets): a coding agent or IDE assistant as
	// agent_recognition names it; each listed client has its own counter.
	// Omitted when empty, so existing fingerprints stay stable.
	Clients []string `yaml:"clients,omitempty" json:"clients,omitempty"`
	TPM     int64    `yaml:"tpm,omitempty" json:"tpm,omitempty"`
	// TPD is a UTC-day token ceiling on the same reservation as TPM.
	TPD                     int64                         `yaml:"tpd,omitempty" json:"tpd,omitempty"`
	BudgetUSD               string                        `yaml:"budget_usd,omitempty" json:"budget_usd,omitempty"`
	BudgetPeriod            string                        `yaml:"budget_period,omitempty" json:"budget_period,omitempty"`
	TemporaryBudgetIncrease *QuotaTemporaryBudgetIncrease `yaml:"temporary_budget_increase,omitempty" json:"temporary_budget_increase,omitempty"`
	SoftBudget              bool                          `yaml:"soft_budget,omitempty" json:"soft_budget,omitempty"`
	AlertThresholds         []int                         `yaml:"alert_thresholds,omitempty" json:"alert_thresholds,omitempty"`
	// BudgetFallbacks (budget_fallbacks) switch requests to cheaper
	// aliases at percentages of the budget. Omitted when empty, so the
	// fingerprints of existing policies stay stable.
	BudgetFallbacks []QuotaBudgetFallback `yaml:"budget_fallbacks,omitempty" json:"budget_fallbacks,omitempty"`
	Disabled        bool                  `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	// Child is an optional per-child template (hierarchical_quotas):
	// the policy's own limits stay the cumulative parent ceiling. Omitted
	// when nil, so the fingerprints of existing policies stay stable.
	Child  *QuotaChildTemplate `yaml:"child,omitempty" json:"child,omitempty"`
	Source string              `yaml:"-" json:"source,omitempty"`
}
type QuotaRate struct {
	// Estimated is set only on a rate captured at admission.
	Estimated           bool     `yaml:"-" json:"estimated,omitempty"`
	ResponseModels      []string `yaml:"response_models,omitempty" json:"response_models,omitempty"`
	Unit                string   `yaml:"unit,omitempty" json:"unit,omitempty"`
	UnitUSD             string   `yaml:"unit_usd,omitempty" json:"unit_usd,omitempty"`
	Variant             string   `yaml:"variant,omitempty" json:"variant,omitempty"`
	ProviderID          string   `yaml:"provider_id" json:"provider_id"`
	Model               string   `yaml:"model" json:"model"`
	Connection          string   `yaml:"connection" json:"connection"`
	InputUSDPerMillion  string   `yaml:"input_usd_per_million" json:"input_usd_per_million"`
	OutputUSDPerMillion string   `yaml:"output_usd_per_million" json:"output_usd_per_million"`
	// Audio prices are optional and used only by realtime, where the
	// provider reports audio tokens separately from text tokens. Omitted
	// when empty, so the fingerprints of existing rates stay stable.
	AudioInputUSDPerMillion  string `yaml:"audio_input_usd_per_million,omitempty" json:"audio_input_usd_per_million,omitempty"`
	AudioOutputUSDPerMillion string `yaml:"audio_output_usd_per_million,omitempty" json:"audio_output_usd_per_million,omitempty"`
	// Prompt-cache prices are optional: without them a measured cache read
	// or write keeps the reservation instead of being charged as plain
	// input. Omitted when empty, so existing fingerprints stay stable.
	CacheReadUSDPerMillion  string `yaml:"cache_read_usd_per_million,omitempty" json:"cache_read_usd_per_million,omitempty"`
	CacheWriteUSDPerMillion string `yaml:"cache_write_usd_per_million,omitempty" json:"cache_write_usd_per_million,omitempty"`
	// CacheWrite1hUSDPerMillion prices one-hour cache writes, which bill at
	// a higher multiple than the five-minute writes CacheWriteUSDPerMillion
	// prices.
	CacheWrite1hUSDPerMillion string `yaml:"cache_write_1h_usd_per_million,omitempty" json:"cache_write_1h_usd_per_million,omitempty"`
	// LongContext prices a request whose input crosses a threshold, which
	// providers bill at a higher tier for the whole request.
	LongContext *QuotaLongContext `yaml:"long_context,omitempty" json:"long_context,omitempty"`
	// ServiceTiers approves the prices of the service tiers a request may
	// ask for or an answer may report: priority, flex or batch.
	// Omitted when empty, so existing fingerprints stay stable.
	ServiceTiers map[string]QuotaTierRate `yaml:"service_tiers,omitempty" json:"service_tiers,omitempty"`
	// ImageInputTokens is the operator's ceiling of input tokens one image
	// can bill on this model, from the provider's pricing rules; without it
	// a request with images is refused. MaxImages optionally caps how many
	// images one request may carry.
	ImageInputTokens int64 `yaml:"image_input_tokens,omitempty" json:"image_input_tokens,omitempty"`
	MaxImages        int64 `yaml:"max_images,omitempty" json:"max_images,omitempty"`
	// ImageURLs accepts image URLs on a connection whose provider does not
	// document that it bills a URL as an image only: the operator vouches
	// that ImageInputTokens bounds whatever such a URL bills.
	ImageURLs bool `yaml:"image_urls,omitempty" json:"image_urls,omitempty"`
	// ImageFloor "ceiling" reserves each image at ImageInputTokens alone,
	// overriding the provider's documented tokens for its size (for a
	// model whose provider changed its rule before a release follows).
	// Empty keeps the larger of the two.
	ImageFloor string `yaml:"image_floor,omitempty" json:"image_floor,omitempty"`
	// Reasoning marks a model that reasons by default: on an
	// OpenAI-compatible chat call, max_tokens may not bound its reasoning,
	// so a call must carry max_completion_tokens, which does.
	Reasoning bool `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	// Image token prices: a GPT Image rate prices the image
	// input and image output tokens its answers report apart from text,
	// both together. ImageOutputTokens is the operator's ceiling of output
	// tokens one generated image can bill, from the provider's pricing
	// rules; a GPT Image request reserves n times it. Omitted when empty,
	// so existing fingerprints stay stable.
	ImageInputUSDPerMillion  string `yaml:"image_input_usd_per_million,omitempty" json:"image_input_usd_per_million,omitempty"`
	ImageOutputUSDPerMillion string `yaml:"image_output_usd_per_million,omitempty" json:"image_output_usd_per_million,omitempty"`
	ImageOutputTokens        int64  `yaml:"image_output_tokens,omitempty" json:"image_output_tokens,omitempty"`
	// MaxOutputTokens is the most output tokens this model writes in one
	// answer, as the operator read it from the provider. A request
	// that asks for more is refused before the send: the provider would
	// refuse it after, and a call that went out keeps its reservation.
	// Omitted when empty, so existing fingerprints stay stable; without
	// it only quotas.settings.max_output_tokens bounds the limit.
	MaxOutputTokens int64  `yaml:"max_output_tokens,omitempty" json:"max_output_tokens,omitempty"`
	Revision        string `yaml:"revision" json:"revision"`
}

var quotaID = lazyregexp.New(`^[a-z][a-z0-9_-]{1,63}$`)
var quotaDecimal = lazyregexp.New(`^(0|[1-9][0-9]{0,6})(\.[0-9]{1,6})?$`)
var quotaConnection = lazyregexp.New(`^[a-f0-9]{64}$`)

func CloneQuotaConfig(q QuotaConfig) QuotaConfig {
	q.Policies = CloneQuotaPolicies(q.Policies)
	q.Rates = CloneQuotaRates(q.Rates)
	if q.Settings != nil {
		settings := *q.Settings
		q.Settings = &settings
	}
	return q
}
func QuotaBaseFingerprint(q QuotaConfig) string {
	q = CloneQuotaConfig(q)
	for i := range q.Policies {
		q.Policies[i].Source = ""
	}
	q.Settings = nil
	b, _ := json.Marshal(q)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func QuotaConnection(p Provider) string {
	h := sha256.Sum256([]byte(p.Protocol + "\x00" + p.BaseURL + "\x00" + p.APIVersion))
	return hex.EncodeToString(h[:])
}

// QuotaDecimalUnits parses at most six decimal USD places into exact 1e-12 USD units.
func QuotaDecimalUnits(s string) (int64, error) {
	if !quotaDecimal.MatchString(s) {
		return 0, fmt.Errorf("USD decimal must have 0–6 fractional digits")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid decimal")
	}
	r.Mul(r, big.NewRat(1_000_000_000_000, 1))
	if !r.IsInt() || !r.Num().IsInt64() {
		return 0, fmt.Errorf("decimal overflow")
	}
	n := r.Num().Int64()
	if n > 1_000_000_000_000_000_000 {
		return 0, fmt.Errorf("USD value exceeds 1000000")
	}
	return n, nil
}
func QuotaUSD(n int64) string {
	if n < 0 {
		return "0"
	}
	whole := n / 1_000_000_000_000
	frac := n % 1_000_000_000_000
	if frac == 0 {
		return fmt.Sprint(whole)
	}
	return fmt.Sprintf("%d.%s", whole, strings.TrimRight(fmt.Sprintf("%012d", frac), "0"))
}
func QuotaCost(rate QuotaRate, input, output int64) (int64, error) {
	return QuotaTokenCost(rate, QuotaTokens{Input: input, Output: output})
}

func ValidateQuotaConfig(q QuotaConfig) error {
	if len(q.Policies) > 128 || len(q.Rates) > 256 {
		return fmt.Errorf("quotas exceed 128 policies or 256 rates")
	}
	if q.Settings != nil {
		if err := ValidateQuotaSettings(*q.Settings); err != nil {
			return err
		}
	}
	ids := map[string]bool{}
	for _, p := range q.Policies {
		if !quotaID.MatchString(p.ID) || ids[p.ID] {
			return fmt.Errorf("quota policy ID must be unique canonical ID")
		}
		ids[p.ID] = true
		if err := validateQuotaSubjectList(p); err != nil {
			return err
		}
		if p.Subject == MembershipSubject {
			if _, _, ok := SplitMembership(p.SubjectID); !ok {
				return fmt.Errorf("quota policy %q: a membership subject is <user>/<team> with canonical IDs", p.ID)
			}
		}
		if p.Subject == "project" {
			if _, _, ok := SplitProject(p.SubjectID); !ok {
				return fmt.Errorf("quota policy %q: project subject_id must be <team>/<project>", p.ID)
			}
		}
		validSubject := p.Subject == QuotaSubjectListSubject || p.Subject == MembershipSubject || p.Subject == "key" || p.Subject == "team" || p.Subject == "model" || p.Subject == "user" || p.Subject == "project" || p.Subject == "organization" || p.Subject == "end_user" || p.Subject == QuotaGroupSubject || p.Subject == TenantSubject || ScopedQuotaSubject(p.Subject)
		if !validSubject || (p.Subject != "model" && p.Subject != QuotaSubjectListSubject && p.Subject != MembershipSubject && p.Subject != "project" && !quotaID.MatchString(p.SubjectID)) || (p.Subject == "model" && (p.SubjectID == "" || len(p.SubjectID) > 128 || strings.TrimSpace(p.SubjectID) != p.SubjectID)) {
			return fmt.Errorf("quota subject requires key, team, model, user, project, organization, end_user (team ID), group or tenant and canonical identity")
		}
		if ScopedQuotaSubject(p.Subject) && (p.BudgetUSD == "" || p.TPM != 0 || p.TPD != 0 || (p.Subject == "global" && p.SubjectID != "gateway")) {
			return fmt.Errorf("global/provider quota subjects require USD only and an exact scope identity")
		}
		if len(p.AlertThresholds) > 5 {
			return fmt.Errorf("at most five budget alert thresholds")
		}
		prev := 0
		for _, threshold := range p.AlertThresholds {
			if threshold <= prev || threshold > 100 {
				return fmt.Errorf("budget alert thresholds must be sorted unique percentages 1–100")
			}
			prev = threshold
		}
		if (p.SoftBudget || len(p.AlertThresholds) > 0) && p.BudgetUSD == "" {
			return fmt.Errorf("soft budget and alerts require budget_usd")
		}
		if err := ValidateQuotaBudgetFallbacks(p); err != nil {
			return err
		}
		if p.TPM < 0 || p.TPM > 100_000_000 {
			return fmt.Errorf("quota tpm must be 0–100000000")
		}
		if p.TPD < 0 || p.TPD > 100_000_000_000 {
			return fmt.Errorf("quota tpd must be 0–100000000000")
		}
		if p.BudgetUSD != "" {
			v, e := QuotaDecimalUnits(p.BudgetUSD)
			if e != nil || v <= 0 {
				return fmt.Errorf("quota budget_usd must be positive bounded USD")
			}
			if !ValidQuotaBudgetPeriod(p.BudgetPeriod) {
				return fmt.Errorf("quota budget period must be day, week, month, quarter, year or lifetime")
			}
		} else if p.BudgetPeriod != "" {
			return fmt.Errorf("budget_period requires budget_usd")
		}
		if err := ValidateQuotaTemporaryIncrease(p); err != nil {
			return err
		}
		if err := validateQuotaChild(p); err != nil {
			return err
		}
		if err := validateQuotaClients(p); err != nil {
			return err
		}
		if p.TPM == 0 && p.TPD == 0 && p.BudgetUSD == "" && p.Child == nil {
			return fmt.Errorf("quota policy requires tpm, tpd or budget")
		}
	}
	seen := map[string]bool{}
	for _, r := range q.Rates {
		k := r.ProviderID + "\x00" + r.Model + "\x00" + r.Unit + "\x00" + r.Variant
		if r.Estimated || !quotaID.MatchString(r.ProviderID) || r.Model == "" || len(r.Model) > 256 || seen[k] || !quotaConnection.MatchString(r.Connection) || !quotaID.MatchString(r.Revision) {
			return fmt.Errorf("quota rate requires unique provider/model, connection fingerprint and canonical revision")
		}
		seen[k] = true
		if err := ValidateQuotaResponseModels(r); err != nil {
			return err
		}
		if err := ValidateQuotaRateUnit(r); err != nil {
			return err
		}
		if r.Unit != "" {
			continue
		}
		for _, s := range []string{r.InputUSDPerMillion, r.OutputUSDPerMillion} {
			v, e := QuotaDecimalUnits(s)
			if e != nil || v > 10_000_000_000_000_000 {
				return fmt.Errorf("quota rate must be bounded decimal USD per million (max 10000)")
			}
		}
		if (r.AudioInputUSDPerMillion == "") != (r.AudioOutputUSDPerMillion == "") {
			return fmt.Errorf("quota audio rates require both audio_input_usd_per_million and audio_output_usd_per_million")
		}
		for _, s := range []string{r.AudioInputUSDPerMillion, r.AudioOutputUSDPerMillion} {
			if s == "" {
				continue
			}
			v, e := QuotaDecimalUnits(s)
			if e != nil || v > 10_000_000_000_000_000 {
				return fmt.Errorf("quota audio rate must be bounded decimal USD per million (max 10000)")
			}
		}
		if err := validateQuotaTokenPricing(r); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(q)
	if len(b) > 128<<10 {
		return fmt.Errorf("quota configuration exceeds 128KiB")
	}
	return nil
}
func (c *Config) ValidateQuotas() error {
	if e := ValidateQuotaConfig(c.Quotas); e != nil {
		return e
	}
	if e := validateQuotaSubjectFeatures(c.Quotas.Policies, c.Features); e != nil {
		return e
	}
	for _, flag := range []string{"budget_limits", "tpm_limits"} {
		if c.Features[flag] && !c.Features["durable_usage"] {
			return fmt.Errorf("%s requires durable_usage", flag)
		}
	}
	if c.Features["quota_management"] && !c.Features["ui"] {
		return fmt.Errorf("quota_management requires ui")
	}
	return nil
}
