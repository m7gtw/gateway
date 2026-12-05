package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Customer portal. An operator that sells AI usage to its own
// customers registers customer organizations, customer teams and members
// under one of its gateway teams. Its backend calls the gateway with one of
// that team's keys plus customer identity headers; the gateway honors the
// headers only for keys an administrator marked as trusted to assert
// customer identity, and charges every level (organization, team, member)
// in the same quota reservation as every other budget.
//
// The YAML holds only the trust list: customer records are data, owned by
// PostgreSQL and managed through the API and the console, as managed teams
// and keys are.

const (
	// Quota subjects of the customer levels. Their counter identities are
	// "<team>/<org>", "<team>/<org>/<customer team>" and
	// "<team>/<org>/<member>"; neither team nor customer IDs contain "/".
	QuotaCustomerOrgSubject    = "customer_org"
	QuotaCustomerTeamSubject   = "customer_team"
	QuotaCustomerMemberSubject = "customer_member"
	// QuotaCustomerModelSubject counts one level's per-model allowance:
	// "<level counter>#<org|team|member>#<model alias>".
	QuotaCustomerModelSubject = "customer_model"
	// MaxCustomerAllowances bounds the per-model allowances of one record.
	MaxCustomerAllowances = 16

	MaxCustomerTrustedKeys = 256

	// Request headers. They are read only from a trusted key.
	CustomerOrgHeader    = "X-Gateway-Customer-Org"
	CustomerTeamHeader   = "X-Gateway-Customer-Team"
	CustomerMemberHeader = "X-Gateway-Customer-Member"
)

// CustomerPortalConfig is the YAML block customer_portal.
type CustomerPortalConfig struct {
	// TrustedKeys lists the keys (YAML or managed key IDs) whose requests
	// may carry customer identity headers. More can be added through the
	// API and the console; YAML entries are read-only there.
	TrustedKeys []CustomerTrustedKey `yaml:"trusted_keys,omitempty" json:"trusted_keys"`
	// RequireOverrideApproval: team administrators and customer
	// credentials cannot set or clear a member override directly; they file
	// an approval request that another person decides. Global
	// administrators keep the direct write. Default false.
	RequireOverrideApproval bool `yaml:"require_override_approval,omitempty" json:"require_override_approval"`
	// OverrideRequestTTLHours is how long a pending approval request may be
	// decided: 1-8784 hours, default 168 (7 days).
	OverrideRequestTTLHours int `yaml:"override_request_ttl_hours,omitempty" json:"override_request_ttl_hours"`
	// AutoRegisterMembers: a trusted key's request naming an
	// unknown member of a registered, enabled organization registers it
	// from the default profile of its customer team, else of the
	// organization; without a default profile it stays unknown. Default
	// false.
	AutoRegisterMembers bool `yaml:"auto_register_members,omitempty" json:"auto_register_members"`
	// ViewTokenMaxMinutes bounds the lifetime of a self-service
	// customer view token: 1-10080 minutes, default 1440 (one day).
	ViewTokenMaxMinutes int `yaml:"view_token_max_minutes,omitempty" json:"view_token_max_minutes"`
	// AutoRegisterOrganizations: a trusted key's request naming an
	// unknown organization (of the key's own team, as always) registers it
	// with the default member profile below, while the team holds fewer
	// than MaxAutoOrganizations auto-registered organizations. A request
	// that would still not resolve (it names a customer team, or a member
	// while auto_register_members is off) registers nothing. Default false.
	AutoRegisterOrganizations bool `yaml:"auto_register_organizations,omitempty" json:"auto_register_organizations"`
	// MaxAutoOrganizations bounds the auto-registered organizations of one
	// operator team: 1-10000, default 100. Past it the organization stays
	// unknown and the request is refused.
	MaxAutoOrganizations int `yaml:"max_auto_organizations,omitempty" json:"max_auto_organizations"`
	// AutoOrganizationProfile is the default member profile every
	// auto-registered organization gets.
	AutoOrganizationProfile CustomerAutoProfile `yaml:"auto_organization_profile,omitempty" json:"auto_organization_profile"`
}

// CustomerAutoProfile is the default member profile of an auto-registered
// organization: its ID in that organization and its ceiling.
type CustomerAutoProfile struct {
	// ID of the profile record: a customer ID, default "default".
	ID string `yaml:"id,omitempty" json:"id"`
	// BudgetUSD is required while auto_register_organizations is on: a
	// positive decimal with up to six places. No default: a ceiling is the
	// operator's decision.
	BudgetUSD string `yaml:"budget_usd,omitempty" json:"budget_usd"`
	// BudgetPeriod: day or month; week, quarter and year need
	// calendar_budget_periods, lifetime needs lifetime_budget_limits.
	// Default month.
	BudgetPeriod string `yaml:"budget_period,omitempty" json:"budget_period"`
	// OrganizationBudgetUSD is the auto-registered organization's own
	// ceiling, over all of its members together: a positive decimal with up
	// to six places. Required while auto_register_organizations is on,
	// whatever auto_register_members says: an organization a request
	// creates is never without a ceiling.
	OrganizationBudgetUSD string `yaml:"organization_budget_usd,omitempty" json:"organization_budget_usd"`
	// OrganizationBudgetPeriod: as BudgetPeriod. Default month.
	OrganizationBudgetPeriod string `yaml:"organization_budget_period,omitempty" json:"organization_budget_period"`
}

const (
	// DefaultCustomerMaxAutoOrganizations is the default per-team cap.
	DefaultCustomerMaxAutoOrganizations = 100
	// MaxCustomerAutoOrganizations is the largest configurable cap.
	MaxCustomerAutoOrganizations = 10000
	// DefaultCustomerAutoProfileID names the default member profile.
	DefaultCustomerAutoProfileID = "default"
)

// MaxAutoOrganizationsOrDefault is the effective per-team cap.
func (c CustomerPortalConfig) MaxAutoOrganizationsOrDefault() int {
	if c.MaxAutoOrganizations <= 0 {
		return DefaultCustomerMaxAutoOrganizations
	}
	return c.MaxAutoOrganizations
}

// AutoProfile is the effective default member profile.
func (c CustomerPortalConfig) AutoProfile() CustomerAutoProfile {
	p := c.AutoOrganizationProfile
	if p.ID == "" {
		p.ID = DefaultCustomerAutoProfileID
	}
	if p.BudgetPeriod == "" {
		p.BudgetPeriod = "month"
	}
	if p.OrganizationBudgetPeriod == "" {
		p.OrganizationBudgetPeriod = "month"
	}
	return p
}

// CustomerViewTokenDefaultMaxMinutes is the default view token ceiling.
const CustomerViewTokenDefaultMaxMinutes = 1440

// ViewTokenMaxMinutesOrDefault is the effective view token ceiling.
func (c CustomerPortalConfig) ViewTokenMaxMinutesOrDefault() int {
	if c.ViewTokenMaxMinutes <= 0 {
		return CustomerViewTokenDefaultMaxMinutes
	}
	return c.ViewTokenMaxMinutes
}

// DefaultCustomerOverrideRequestTTLHours is the default request lifetime.
const DefaultCustomerOverrideRequestTTLHours = 168

// OverrideRequestTTL is the effective lifetime of a pending request.
func (c CustomerPortalConfig) OverrideRequestTTL() time.Duration {
	if c.OverrideRequestTTLHours <= 0 {
		return DefaultCustomerOverrideRequestTTLHours * time.Hour
	}
	return time.Duration(c.OverrideRequestTTLHours) * time.Hour
}

// CustomerTrustedKey marks one key as allowed to assert customer identity
// for customers of its own team. RequireIdentity refuses that key's
// inference requests that carry no customer organization header.
type CustomerTrustedKey struct {
	KeyID           string `yaml:"key_id" json:"key_id"`
	RequireIdentity bool   `yaml:"require_identity,omitempty" json:"require_identity"`
}

var customerID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._@:-]{0,63}$`)

// ValidCustomerID: operator-chosen customer organization, team, member and
// profile IDs. They never contain "/" so counter identities stay unique.
func ValidCustomerID(id string) bool { return customerID.MatchString(id) }

// ValidCustomerKeyID bounds a trusted key reference.
func ValidCustomerKeyID(id string) bool {
	return id != "" && len(id) <= 128 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, " \t\r\n/")
}

// CustomerQuotaSubject reports the three customer quota subjects; they are
// synthesized from customer records, never written as quota policies.
func CustomerQuotaSubject(subject string) bool {
	return subject == QuotaCustomerOrgSubject || subject == QuotaCustomerTeamSubject || subject == QuotaCustomerMemberSubject
}

func ValidateCustomerPortal(c CustomerPortalConfig) error {
	if len(c.TrustedKeys) > MaxCustomerTrustedKeys {
		return fmt.Errorf("customer_portal.trusted_keys exceeds %d entries", MaxCustomerTrustedKeys)
	}
	if c.ViewTokenMaxMinutes < 0 || c.ViewTokenMaxMinutes > 10080 {
		return fmt.Errorf("customer_portal.view_token_max_minutes must be 1-10080 (0 or omitted: 1440)")
	}
	if c.OverrideRequestTTLHours < 0 || c.OverrideRequestTTLHours > 8784 {
		return fmt.Errorf("customer_portal.override_request_ttl_hours must be 1-8784 (0 or omitted: 168)")
	}
	if c.MaxAutoOrganizations < 0 || c.MaxAutoOrganizations > MaxCustomerAutoOrganizations {
		return fmt.Errorf("customer_portal.max_auto_organizations must be 1-%d (0 or omitted: %d)", MaxCustomerAutoOrganizations, DefaultCustomerMaxAutoOrganizations)
	}
	profile := c.AutoProfile()
	if !ValidCustomerID(profile.ID) || !ValidQuotaBudgetPeriod(profile.BudgetPeriod) || !ValidQuotaBudgetPeriod(profile.OrganizationBudgetPeriod) {
		return fmt.Errorf("customer_portal.auto_organization_profile needs an id of 1-64 characters (A-Z a-z 0-9 . _ @ : -) and a budget_period and organization_budget_period of day, week, month, quarter, year or lifetime")
	}
	if profile.OrganizationBudgetUSD != "" || c.AutoRegisterOrganizations {
		if n, err := QuotaDecimalUnits(profile.OrganizationBudgetUSD); err != nil || n <= 0 {
			return fmt.Errorf("customer_portal.auto_organization_profile.organization_budget_usd must be a positive decimal with up to six places (required with auto_register_organizations: an auto-registered organization always has a ceiling)")
		}
	}
	if profile.BudgetUSD != "" || c.AutoRegisterOrganizations {
		if n, err := QuotaDecimalUnits(profile.BudgetUSD); err != nil || n <= 0 {
			return fmt.Errorf("customer_portal.auto_organization_profile.budget_usd must be a positive decimal with up to six places (required with auto_register_organizations)")
		}
	}
	seen := map[string]bool{}
	for _, k := range c.TrustedKeys {
		if !ValidCustomerKeyID(k.KeyID) || seen[k.KeyID] {
			return fmt.Errorf("customer_portal.trusted_keys[].key_id must be a unique key ID of 1-128 characters")
		}
		seen[k.KeyID] = true
	}
	return nil
}

func CloneCustomerPortal(c CustomerPortalConfig) CustomerPortalConfig {
	out := c
	out.TrustedKeys = nil
	if c.TrustedKeys != nil {
		out.TrustedKeys = append([]CustomerTrustedKey(nil), c.TrustedKeys...)
	}
	return out
}

// TrustedKey returns the YAML trust entry of a key.
func (c CustomerPortalConfig) TrustedKey(keyID string) (CustomerTrustedKey, bool) {
	for _, k := range c.TrustedKeys {
		if k.KeyID == keyID {
			return k, true
		}
	}
	return CustomerTrustedKey{}, false
}
