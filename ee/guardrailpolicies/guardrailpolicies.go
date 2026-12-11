// Package guardrailpolicies is the Enterprise guardrail policies
// (guardrail_policies), under the m7gtw Enterprise License:
// CRUD over console overrides, templates that create their guardrails and
// policy in one step, and a simulator that says which guardrails run for a
// team, key and model, and why. Which policies apply to a request is decided
// by the configuration itself, under the same flag.
package guardrailpolicies

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.GuardrailHost }

var errNoStorage = errors.New("no database configured")

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.GuardrailRoute {
		return eehooks.GuardrailRoute{Pattern: pattern, Handler: func(h eehooks.GuardrailHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.GuardrailRoutes = append(eehooks.GuardrailRoutes,
		route("GET /api/admin/guardrail-policies", func(m *module) http.HandlerFunc { return m.listGuardrailPolicies }),
		route("PUT /api/admin/guardrail-policies/{id}", func(m *module) http.HandlerFunc { return m.upsertGuardrailPolicy }),
		route("DELETE /api/admin/guardrail-policies/{id}", func(m *module) http.HandlerFunc { return m.deleteGuardrailPolicy }),
		route("POST /api/admin/guardrail-policies/simulate", func(m *module) http.HandlerFunc { return m.simulateGuardrailPolicies }),
		route("POST /api/admin/guardrail-policies/templates/{id}/apply", func(m *module) http.HandlerFunc { return m.applyPolicyTemplate }),
	)
}

type policyTemplate struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Guardrails  []config.Guardrail `json:"guardrails"`
	Available   bool               `json:"available"`
	Needs       string             `json:"needs,omitempty"`
}

func off() *bool { v := false; return &v }

func policyTemplates(c *config.Config) []policyTemplate {
	pii := config.Guardrail{ID: "tpl-pii-mask", Name: "PII mask (LGPD)", Mode: "mask", Detectors: []string{"email", "cpf", "cnpj", "credit_card", "phone"}, DefaultOn: off()}
	inj := config.Guardrail{ID: "tpl-injection-block", Name: "Prompt injection and secrets", Mode: "block", Detectors: []string{"prompt_injection", "private_key", "secret_key"}, DefaultOn: off()}
	moderation := ""
	for _, m := range c.Models {
		if !m.Disabled && slices.Contains(m.Capabilities, "moderations") {
			moderation = m.ID
			break
		}
	}
	safety := config.Guardrail{ID: "tpl-content-safety", Name: "Content safety (moderation)", Mode: "block", Provider: &config.GuardrailProvider{Type: "moderation", Model: moderation}, DefaultOn: off()}
	regulated := []config.Guardrail{pii, inj}
	if moderation != "" {
		regulated = append(regulated, safety)
	}
	// Presets named after a regulation select the local detectors for the
	// kinds of data that regulation is about. They are a starting point: no
	// set of patterns makes a deployment compliant, and the descriptions
	// say what each preset leaves out.
	gdpr := config.Guardrail{ID: "tpl-gdpr-personal-data-mask", Name: "Personal data mask (GDPR preset)", Mode: "mask", Detectors: []string{"email", "phone", "iban", "credit_card", "dni_nie", "ipv4", "ipv6"}, DefaultOn: off()}
	pci := config.Guardrail{ID: "tpl-pci-card-mask", Name: "Card number mask (PCI preset)", Mode: "mask", Detectors: []string{"credit_card"}, DefaultOn: off()}
	hipaa := config.Guardrail{ID: "tpl-hipaa-identifiers-mask", Name: "Identifier mask (HIPAA preset)", Mode: "mask", Detectors: []string{"email", "phone", "us_ssn", "credit_card", "iban", "ipv4", "ipv6"}, DefaultOn: off()}
	return []policyTemplate{
		{ID: "lgpd-pii", Name: "LGPD personal data", Description: "Masks e-mail, CPF, CNPJ, payment cards and phone numbers before they reach a provider.", Guardrails: []config.Guardrail{pii}, Available: true},
		{ID: "injection-secrets", Name: "Prompt injection and secrets", Description: "Blocks common prompt injection phrasings, private keys and API keys or tokens.", Guardrails: []config.Guardrail{inj}, Available: true},
		{ID: "content-safety", Name: "Content safety", Description: "Blocks harmful content through a moderation alias of this gateway.", Guardrails: []config.Guardrail{safety}, Available: moderation != "", Needs: "A moderations alias"},
		{ID: "regulated", Name: "Regulated workload", Description: "Personal data masking, injection and secret blocking and, when a moderation alias exists, content safety, for teams handling customer data.", Guardrails: regulated, Available: true},
		{ID: "gdpr-preset", Name: "GDPR preset: personal data", Description: "A detector preset, not a compliance statement. Masks e-mail, phone numbers, IBANs, payment cards, Spanish DNI and NIE numbers and IP addresses before they reach a provider. It does not find names, postal addresses or other national identifiers; add a detection service for those.", Guardrails: []config.Guardrail{gdpr}, Available: true},
		{ID: "pci-preset", Name: "PCI preset: card numbers", Description: "A detector preset, not a compliance statement. Masks payment card numbers that pass the Luhn check before they reach a provider. It does not find a security code, an expiry date or a cardholder name on their own.", Guardrails: []config.Guardrail{pci}, Available: true},
		{ID: "hipaa-preset", Name: "HIPAA preset: identifiers", Description: "A detector preset, not a compliance statement. Masks the identifiers a pattern can find: e-mail, phone numbers, US Social Security numbers, card and bank account numbers and IP addresses. It does not find names, dates, addresses or record numbers; add a detection service for those.", Guardrails: []config.Guardrail{hipaa}, Available: true},
	}
}

func (m *module) policiesReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	c := m.h.Config(r)
	if !c.Features["guardrails"] || !c.Features["guardrail_policies"] {
		m.h.Problem(w, 404, "feature_disabled", "Guardrail policies are disabled")
		return false
	}
	if write && m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return false
	}
	return true
}

func (m *module) listGuardrailPolicies(w http.ResponseWriter, r *http.Request) {
	if !m.policiesReady(w, r, false) {
		return
	}
	c, version := m.h.ControlSnapshot()
	items := []config.GuardrailPolicy{}
	for _, p := range c.GuardrailPolicies {
		if p.Source == "" {
			p.Source = "yaml"
		}
		items = append(items, p)
	}
	m.h.JSON(w, 200, map[string]any{"version": version, "data": items, "templates": policyTemplates(c)})
}

// savePolicies validates the whole configuration with the change, then
// stores it as one control mutation.
func (m *module) savePolicies(w http.ResponseWriter, r *http.Request, version int64, policies []config.GuardrailPolicy, guardrails []config.Guardrail) bool {
	c, err := m.h.CloneConfig(m.h.Running())
	if err != nil {
		m.h.Fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return false
	}
	for _, g := range guardrails {
		if !slices.ContainsFunc(c.Guardrails, func(x config.Guardrail) bool { return x.ID == g.ID }) {
			c.Guardrails = append(c.Guardrails, g)
		}
	}
	for _, p := range policies {
		i := slices.IndexFunc(c.GuardrailPolicies, func(x config.GuardrailPolicy) bool { return x.ID == p.ID })
		if i >= 0 {
			c.GuardrailPolicies[i] = p
		} else {
			c.GuardrailPolicies = append(c.GuardrailPolicies, p)
		}
	}
	if err = c.Validate(); err != nil {
		m.h.Problem(w, 422, "invalid_policy", err.Error())
		return false
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	next, err := m.h.Store().UpsertGuardrailPolicies(ctx, policies, guardrails, version, m.h.RequestID(r))
	if !m.h.GuardrailMutation(w, ctx, err) {
		return false
	}
	m.h.JSON(w, 200, map[string]any{"version": next, "policies": policies, "guardrails": guardrails})
	return true
}

var policyFields = map[string]map[string]bool{"version": nil, "policy": {"id": true, "name": true, "description": true, "inherit": true, "guardrails": true, "remove": true, "teams": true, "keys": true, "models": true}}

func (m *module) upsertGuardrailPolicy(w http.ResponseWriter, r *http.Request) {
	if !m.policiesReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64                 `json:"version"`
		Policy  config.GuardrailPolicy `json:"policy"`
	}
	if !m.h.DecodeCanonical(w, r, &input, policyFields) {
		return
	}
	input.Policy.Name, input.Policy.Source = strings.TrimSpace(input.Policy.Name), ""
	if input.Version == nil || input.Policy.ID != r.PathValue("id") {
		m.h.Problem(w, 400, "invalid_policy", "Version and matching policy ID are required")
		return
	}
	m.savePolicies(w, r, *input.Version, []config.GuardrailPolicy{input.Policy}, nil)
}

func (m *module) deleteGuardrailPolicy(w http.ResponseWriter, r *http.Request) {
	if !m.policiesReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !m.h.DecodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) || input.Version == nil {
		if input.Version == nil {
			m.h.Problem(w, 400, "invalid_policy", "Version is required")
		}
		return
	}
	id := r.PathValue("id")
	c, err := m.h.CloneConfig(m.h.Running())
	if err != nil {
		m.h.Fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	for _, p := range c.GuardrailPolicies {
		if p.Inherit == id {
			m.h.Problem(w, 409, "policy_in_use", "Policy "+p.ID+" inherits it; change that policy first")
			return
		}
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	next, err := m.h.Store().DeleteGuardrailPolicyOverride(ctx, id, *input.Version, m.h.RequestID(r))
	if errors.Is(err, store.ErrGuardrailPolicyNotFound) {
		m.h.Problem(w, 404, "not_found", "No console policy with this ID")
		return
	}
	if !m.h.GuardrailMutation(w, ctx, err) {
		return
	}
	m.h.JSON(w, 200, map[string]any{"version": next})
}

// applyPolicyTemplate creates the template's guardrails (keeping any that
// already exist) and a policy attached where the operator says.
func (m *module) applyPolicyTemplate(w http.ResponseWriter, r *http.Request) {
	if !m.policiesReady(w, r, true) {
		return
	}
	var input struct {
		Version *int64   `json:"version"`
		Teams   []string `json:"teams"`
		Keys    []string `json:"keys"`
		Models  []string `json:"models"`
	}
	if !m.h.DecodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil, "teams": nil, "keys": nil, "models": nil}) {
		return
	}
	if input.Version == nil || len(input.Teams)+len(input.Keys)+len(input.Models) == 0 {
		m.h.Problem(w, 400, "invalid_policy", "Version and at least one team, key or model (\"*\" for all) are required")
		return
	}
	c := m.h.Config(r)
	var tpl *policyTemplate
	for _, t := range policyTemplates(c) {
		if t.ID == r.PathValue("id") {
			tpl = &t
			break
		}
	}
	if tpl == nil {
		m.h.Problem(w, 404, "not_found", "Template not found")
		return
	}
	if !tpl.Available {
		m.h.Problem(w, 422, "template_unavailable", "This template needs: "+tpl.Needs)
		return
	}
	ids := []string{}
	for _, g := range tpl.Guardrails {
		ids = append(ids, g.ID)
	}
	policy := config.GuardrailPolicy{ID: tpl.ID, Name: tpl.Name, Description: tpl.Description, Guardrails: ids, Teams: input.Teams, Keys: input.Keys, Models: input.Models}
	m.savePolicies(w, r, *input.Version, []config.GuardrailPolicy{policy}, tpl.Guardrails)
}

// simulateGuardrailPolicies answers "which guardrails run for this team,
// key and model?", and with a text, runs them in order.
func (m *module) simulateGuardrailPolicies(w http.ResponseWriter, r *http.Request) {
	if !m.policiesReady(w, r, true) {
		return
	}
	var input struct {
		Team  string `json:"team"`
		KeyID string `json:"key_id"`
		Model string `json:"model"`
		Text  string `json:"text"`
	}
	if !m.h.DecodeCanonical(w, r, &input, map[string]map[string]bool{"team": nil, "key_id": nil, "model": nil, "text": nil}) {
		return
	}
	if input.Model == "" || len(input.Text) > 8<<10 || len(input.Team) > 128 || len(input.KeyID) > 128 {
		m.h.Problem(w, 400, "invalid_request", "A model is required; text is up to 8 KiB")
		return
	}
	c := m.h.Config(r)
	// A model alias is simulated as the canonical model that serves it.
	if resolved, _ := c.ResolveModel(input.Model); resolved != nil {
		input.Model = resolved.ID
	}
	active, steps, matched := c.ActiveGuardrails(input.Team, input.KeyID, input.Model)
	out := map[string]any{"steps": steps, "policies": matched}
	if input.Text != "" {
		var chosen []config.Guardrail
		for _, g := range c.Guardrails {
			if active[g.ID] && g.RunsAt("input") {
				chosen = append(chosen, g)
			}
		}
		if len(chosen) > 0 {
			verdict, triggered, text, results := m.h.RunGuardrails(r, chosen, input.Text)
			run := map[string]any{"verdict": verdict, "results": results}
			if triggered != "" {
				run["triggered_by"] = triggered
			}
			if verdict != "blocked" {
				run["output"] = text
			}
			out["run"] = run
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	m.h.JSON(w, 200, out)
}
