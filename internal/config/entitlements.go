package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

const MaxEntitlementPlans = 100
const MaxEntitlementBindings = 5000

// OrganizationPlanEntitlementsFlag is also the identifier stored in legacy
// entitlement approvals before they recorded the effective ceiling policy.
const OrganizationPlanEntitlementsFlag = "organization_plan_entitlements"

var entitlementID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
var entitlementTeamID = lazyregexp.New(`^[A-Za-z0-9_-]{1,128}$`)

// Plan rights are an additional ceiling. They never supply identity or scopes.
type EntitlementPlan struct {
	ID       string   `yaml:"id" json:"id"`
	Name     string   `yaml:"name" json:"name"`
	Rights   []string `yaml:"rights" json:"rights"`
	Disabled bool     `yaml:"disabled" json:"disabled"`
}
type TeamPlanBinding struct {
	TeamID   string `yaml:"team_id" json:"team_id"`
	PlanID   string `yaml:"plan_id" json:"plan_id"`
	Disabled bool   `yaml:"disabled" json:"disabled"`
}
type OrganizationPlanBinding struct {
	OrganizationID string `yaml:"organization_id" json:"organization_id"`
	PlanID         string `yaml:"plan_id" json:"plan_id"`
	Disabled       bool   `yaml:"disabled" json:"disabled"`
}

type PlanEntitlementsConfig struct {
	OrganizationBindings []OrganizationPlanBinding `yaml:"organization_bindings,omitempty" json:"organization_bindings,omitempty"`
	// The request policy fields are never persisted or fingerprinted.
	UnboundPlansInert    bool              `yaml:"-" json:"-"`
	FeatureCeilings      bool              `yaml:"-" json:"-"`
	OrganizationCeilings bool              `yaml:"-" json:"-"`
	Plans                []EntitlementPlan `yaml:"plans" json:"plans"`
	TeamBindings         []TeamPlanBinding `yaml:"team_bindings" json:"team_bindings"`
}

var entitlementRights = [...]string{"mcp_execution", "exact_cache", "prompt_scoped_read", "skill_registry"}

func EntitlementRights() []string {
	out := append([]string{}, entitlementRights[:]...)
	for _, f := range FeatureCatalog {
		if !TenantPlanFeature(f.ID) {
			continue
		}
		legacy := false
		for _, id := range entitlementRights {
			legacy = legacy || f.ID == id
		}
		if !legacy {
			out = append(out, f.ID)
		}
	}
	return out
}
func ValidEntitlementRight(right string) bool {
	return TenantPlanFeature(right)
}
func ValidEntitlementID(id string) bool     { return entitlementID.MatchString(id) }
func ValidEntitlementTeamID(id string) bool { return entitlementTeamID.MatchString(id) }
func (p EntitlementPlan) Validate() error {
	if !ValidEntitlementID(p.ID) || !utf8.ValidString(p.Name) || strings.TrimSpace(p.Name) == "" || len(p.Name) > 120 || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 {
		return fmt.Errorf("plan requires a safe ID and a name of 1..120 UTF-8 bytes")
	}
	seen := map[string]bool{}
	for _, right := range p.Rights {
		if !ValidEntitlementRight(right) || seen[right] {
			return fmt.Errorf("unknown or duplicate entitlement right %q", right)
		}
		seen[right] = true
	}
	return nil
}
func (b TeamPlanBinding) Validate() error {
	if !ValidEntitlementTeamID(b.TeamID) || !ValidEntitlementID(b.PlanID) {
		return fmt.Errorf("team binding requires safe team and plan IDs")
	}
	return nil
}
func (b OrganizationPlanBinding) Validate() error {
	if !ValidEntitlementTeamID(b.OrganizationID) || !ValidEntitlementID(b.PlanID) {
		return fmt.Errorf("organization binding requires safe organization and plan IDs")
	}
	return nil
}

// EntitlementPolicy captures the operational switch without changing the base.
func (c *Config) EntitlementPolicy() PlanEntitlementsConfig {
	out := c.PlanEntitlements
	out.UnboundPlansInert = c.Features["plan_entitlements"]
	out.FeatureCeilings = c.Features["feature_plan_entitlements"]
	out.OrganizationCeilings = c.Features[OrganizationPlanEntitlementsFlag]
	return out
}

func (e PlanEntitlementsConfig) Validate() error {
	if len(e.Plans) > MaxEntitlementPlans || len(e.TeamBindings) > MaxEntitlementBindings || len(e.OrganizationBindings) > MaxEntitlementBindings {
		return fmt.Errorf("entitlement catalog exceeds bounded capacity")
	}
	plans, teams := map[string]bool{}, map[string]bool{}
	for _, p := range e.Plans {
		if err := p.Validate(); err != nil {
			return err
		}
		if plans[p.ID] {
			return fmt.Errorf("duplicate plan %q", p.ID)
		}
		plans[p.ID] = true
	}
	for _, b := range e.TeamBindings {
		if err := b.Validate(); err != nil {
			return err
		}
		if teams[b.TeamID] || !plans[b.PlanID] {
			return fmt.Errorf("duplicate team binding or missing plan for %q", b.TeamID)
		}
		teams[b.TeamID] = true
	}
	organizations := map[string]bool{}
	for _, b := range e.OrganizationBindings {
		if err := b.Validate(); err != nil {
			return err
		}
		if organizations[b.OrganizationID] || !plans[b.PlanID] {
			return fmt.Errorf("duplicate organization binding or missing plan for %q", b.OrganizationID)
		}
		organizations[b.OrganizationID] = true
	}
	return nil
}
func (e PlanEntitlementsConfig) Fingerprint() string {
	raw, _ := json.Marshal(e)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (c *Config) ValidatePlanEntitlements() error {
	if err := ValidateFeaturePlanCatalog(); err != nil {
		return err
	}
	if err := ValidateFeatureEditions(); err != nil {
		return err
	}
	if c.Features["feature_plan_entitlements"] && !c.Features["plan_entitlements"] {
		return fmt.Errorf("feature_plan_entitlements requires plan_entitlements")
	}
	if c.Features["organization_plan_entitlements"] && (!c.Features["plan_entitlements"] || !c.Features["organizations"]) {
		return fmt.Errorf("organization_plan_entitlements requires plan_entitlements and organizations")
	}
	if c.Features["entitlement_management"] && (!c.Features["plan_entitlements"] || !c.Features["ui"]) {
		return fmt.Errorf("entitlement_management requires plan_entitlements and ui")
	}
	return c.PlanEntitlements.Validate()
}
