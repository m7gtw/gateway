package quotarepo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxCharges is the reachable seven token/monetary subjects plus two monetary-only scope financial profile.
const MaxCharges = 68

// MaxHierarchicalCharges adds the per-child template counters: the
// parent kinds team, project and organization admit eight child selectors
// in all, each with at most two token and six money windows (8 × 8 = 64).
// Migration 135 installs it; MaxCharges stays the bound older migrations
// validated history against.
const MaxHierarchicalCharges = MaxCharges + 64

// MaxHierarchicalChargeBytes bounds the serialized charges of one
// reservation; a child counter ID names both parent and child.
const MaxHierarchicalChargeBytes = 65536

// MaxGroupCharges adds one governed attribution group subject:
// two token and six money windows. Migration 147 installs it.
const MaxGroupCharges = MaxHierarchicalCharges + 8

// MaxCustomerCharges adds the three customer levels, each with its
// six money windows. Migration 160 installs it.
const MaxCustomerCharges = MaxGroupCharges + 18

// MaxCapturedPolicies bounds the captured alert policies of one
// reservation: 128 quota policies plus the three customer levels.
const MaxCapturedPolicies = 131

// MaxCustomerModelCharges adds, for the three customer levels,
// their TPM and TPD windows and one per-model allowance each with its six
// money windows. Migration 162 installs it.
const MaxCustomerModelCharges = MaxCustomerCharges + 24

// MaxCustomerCapturedPolicies adds the three per-model allowances.
const MaxCustomerCapturedPolicies = MaxCapturedPolicies + 3

// MaxCustomerWindowCapturedPolicies adds the budget windows of the three
// customer levels: up to four policies a level instead of one.
// Their charges are the level's existing money windows, so the charge
// bound does not move. Migration 300 installs it.
const MaxCustomerWindowCapturedPolicies = MaxCustomerCapturedPolicies + 9

func Window(now time.Time, dimension string) (time.Time, time.Time) {
	now = now.UTC()
	switch dimension {
	case "lifetime":
		return time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}
	case "tokens":
		w := now.Truncate(time.Minute)
		return w, w.Add(time.Minute)
	case "day", "tokens_day":
		w := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		return w, w.AddDate(0, 0, 1)
	case "week":
		w := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		w = w.AddDate(0, 0, -(int(w.Weekday())+6)%7)
		return w, w.AddDate(0, 0, 7)
	case "quarter":
		month := time.Month((int(now.Month())-1)/3*3 + 1)
		w := time.Date(now.Year(), month, 1, 0, 0, 0, 0, time.UTC)
		return w, w.AddDate(0, 3, 0)
	case "year":
		w := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
		return w, w.AddDate(1, 0, 0)
	case "month":
		w := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		return w, w.AddDate(0, 1, 0)
	default:
		return time.Time{}, time.Time{}
	}
}

func TokenDimension(d string) bool { return d == "tokens" || d == "tokens_day" }

// Matching says whether the policy counts the admission: its subject is
// the admission's, and a clients policy lists the admission's
// recognized client. A request that names no client, or another one, is
// outside a clients policy and stays under every policy without clients.
func Matching(p config.QuotaPolicy, a QuotaAdmission, attribution QuotaAttribution) bool {
	if len(p.Clients) > 0 && !config.QuotaPolicyHasClient(p, a.Client) {
		return false
	}
	return MatchingSubject(p, a, attribution)
}

// MatchingSubject is Matching without the clients list: whether the
// policy's subject is the admission's.
func MatchingSubject(p config.QuotaPolicy, a QuotaAdmission, attribution QuotaAttribution) bool {
	if p.Disabled {
		return false
	}
	if p.Subject == "global" {
		return p.SubjectID == "gateway"
	}
	if p.Subject == "provider" {
		if a.ProviderID != "" {
			return p.SubjectID == a.ProviderID
		}
		for _, id := range a.ProviderCandidates {
			if id == p.SubjectID {
				return true
			}
		}
		return false
	}
	if p.Subject == "end_user" {
		// Each declared end user of the team has its own counter; requests
		// without a declared end user are not charged to this subject.
		return !p.Disabled && p.SubjectID != "" && a.EndUser != "" && a.TeamID == p.SubjectID
	}
	if p.Subject == "organization" && a.Tenant != "" && p.SubjectID == a.Tenant {
		return true
	}
	subjects := map[string]string{"key": a.KeyID, "team": a.TeamID, "model": a.Model, "user": attribution.UserID, "project": config.ProjectSubjectID(a.TeamID, attribution.ProjectID), "organization": a.Tenant, config.QuotaGroupSubject: a.AttributionGroup, config.TenantSubject: a.Tenant, config.MembershipSubject: config.MembershipCounterID(attribution.UserID, a.TeamID)}
	if config.CustomerQuotaSubject(p.Subject) {
		return !p.Disabled && p.SubjectID != "" && CustomerCounterID(p.Subject, a) == p.SubjectID
	}
	if p.Subject == config.QuotaCustomerModelSubject {
		// A per-model allowance is synthesized for one level of
		// the admission's customer and one alias: "<level counter>#<kind>#<alias>".
		scope := a.TeamID + "/" + a.CustomerOrg
		inScope := strings.HasPrefix(p.SubjectID, scope+"/") || strings.HasPrefix(p.SubjectID, scope+"#")
		model := strings.HasSuffix(p.SubjectID, "#"+a.Model) || a.CanonicalModel != "" && strings.HasSuffix(p.SubjectID, "#"+a.CanonicalModel)
		return !p.Disabled && a.CustomerOrg != "" && a.TeamID != "" && inScope && model
	}
	return !p.Disabled && p.SubjectID != "" && subjects[p.Subject] == p.SubjectID
}

func CounterKey(c Charge) string {
	return c.Subject + "\x00" + c.SubjectID + "\x00" + c.Dimension
}

func OverTolerance(measured, reserved int64, tolerance int) bool {
	if measured <= reserved {
		return false
	}
	excess := new(big.Int).Mul(big.NewInt(measured-reserved), big.NewInt(100))
	return excess.Cmp(new(big.Int).Mul(big.NewInt(reserved), big.NewInt(int64(tolerance)))) > 0
}

func OverrunSubjects(charges []Charge) string {
	seen := map[string]bool{}
	var subjects []string
	for _, c := range charges {
		key := c.Subject + "=" + c.SubjectID
		if !seen[key] {
			seen[key] = true
			subjects = append(subjects, key)
		}
	}
	sort.Strings(subjects)
	h := sha256.Sum256([]byte(strings.Join(subjects, "\x00")))
	return hex.EncodeToString(h[:8])
}

func FinanceDecimal(units string) string {
	neg := strings.HasPrefix(units, "-")
	units = strings.TrimPrefix(units, "-")
	for len(units) <= 12 {
		units = "0" + units
	}
	v := strings.TrimLeft(units[:len(units)-12], "0")
	if v == "" {
		v = "0"
	}
	f := strings.TrimRight(units[len(units)-12:], "0")
	if f != "" {
		v += "." + f
	}
	if neg && v != "0" {
		v = "-" + v
	}
	return v
}

func FinanceMeasurementValid(m QuotaMeasurement, rate *config.QuotaRate) bool {
	if !m.Tokens().Valid() || m.OverrunTokens < 0 || m.UnitCount < 0 || m.UnitCount > 1_000_000_000_000 {
		return false
	}
	if m.Unit == "" {
		if m.UnitCount != 0 || m.Variant != "" {
			return false
		}
	} else if !config.ValidQuotaUnit(m.Unit) || m.InputTokens != 0 || m.OutputTokens != 0 || m.CacheReadTokens != 0 || m.CacheWriteTokens != 0 || m.CacheWrite1hTokens != 0 || m.Variant == "" || m.ResponseModel != "" || m.ServiceTier != "" {
		return false
	}
	if m.ResponseModel != "" && (!config.ValidQuotaResponseModelID(m.ResponseModel) || !config.QuotaResponseModelAllowed(m.UpstreamModel, m.ResponseModel, rate)) {
		return false
	}
	if rate == nil {
		return m.Connection == "" && m.Unit == ""
	}
	if m.Connection != rate.Connection || m.ProviderID != rate.ProviderID || m.UpstreamModel != rate.Model || m.Unit != rate.Unit || m.Variant != rate.Variant {
		return false
	}
	_, err := config.QuotaMeasuredCost(*rate, m.Tokens(), m.Unit, m.UnitCount)
	return err == nil
}

func FinanceID(id string) bool {
	return len(id) >= 2 && len(id) <= 64 && regexp.MustCompile(`^[a-z][a-z0-9_-]{1,63}$`).MatchString(id)
}

func RateCounterID(policy config.RatePolicy) string {
	if policy.IsModelRatePolicy() {
		raw, _ := json.Marshal([]any{"model-request-rate-v1", policy.ID, policy.Subject, policy.SubjectID, policy.ModelID, policy.EffectiveRateWindow(), policy.RequestsPerWindow})
		digest := sha256.Sum256(raw)
		return hex.EncodeToString(digest[:])
	}

	digest := sha256.Sum256([]byte(policy.ID + "\x00" + policy.Subject + "\x00" + policy.SubjectID + "\x00" + strconv.Itoa(policy.RPM)))
	return hex.EncodeToString(digest[:16])
}

func RetentionFingerprint(v QuotaLedgerRetention, items []ArchiveCandidate) string {
	raw, _ := json.Marshal(struct {
		Version     int64
		Days, Limit int
		Cutoff      time.Time
		Items       []ArchiveCandidate
	}{v.Version, v.RetainDays, v.Limit, v.Cutoff, items})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// CustomerCounterID is the counter identity of one customer level of an
// admission, or "" when the admission does not name that level.
func CustomerCounterID(subject string, a QuotaAdmission) string {
	if a.CustomerOrg == "" || a.TeamID == "" {
		return ""
	}
	switch subject {
	case config.QuotaCustomerOrgSubject:
		return a.TeamID + "/" + a.CustomerOrg
	case config.QuotaCustomerTeamSubject:
		if a.CustomerTeam != "" {
			return a.TeamID + "/" + a.CustomerOrg + "/" + a.CustomerTeam
		}
	case config.QuotaCustomerMemberSubject:
		if a.CustomerMember != "" {
			return a.TeamID + "/" + a.CustomerOrg + "/" + a.CustomerMember
		}
	}
	return ""
}
