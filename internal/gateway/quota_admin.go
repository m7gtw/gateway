package gateway

import (
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (s *Server) registerQuotaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/quota-policies/temporary-increases/history", s.quotaTemporaryHistory)
	mux.HandleFunc("GET /api/admin/quota-policies", s.quotaCatalog)
	mux.HandleFunc("GET /api/admin/quota-policies/status", s.quotaStatus)
	mux.HandleFunc("GET /api/admin/quota-policies/ledger", s.quotaLedger)
	mux.HandleFunc("GET /api/admin/quota-policies/{id}/children", s.quotaChildren)
	mux.HandleFunc("PUT /api/admin/quota-policies/{id}", s.quotaPolicyUpsert)
	mux.HandleFunc("DELETE /api/admin/quota-policies/{id}", s.quotaPolicyDelete)
	mux.HandleFunc("PUT /api/admin/quota-rates", s.quotaRatesReplace)
	mux.HandleFunc("DELETE /api/admin/quota-rates", s.quotaRatesRevert)
	mux.HandleFunc("PUT /api/admin/quota-settings", s.quotaSettingsReplace)
	mux.HandleFunc("DELETE /api/admin/quota-settings", s.quotaSettingsRevert)
	mux.HandleFunc("POST /api/admin/quota-policies/adopt-base", s.quotaBaseAdopt)
}
func (s *Server) quotaReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	c := s.current(r)
	if write && !c.Features["quota_management"] {
		problem(w, 404, "feature_disabled", "Quota management is disabled")
		return false
	}
	if !write && !c.Features["quota_management"] && !c.Features["budget_limits"] && !c.Features["tpm_limits"] {
		problem(w, 404, "feature_disabled", "Quotas are disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Quota storage unavailable", errNoStorage)
		return false
	}
	return true
}
func (s *Server) quotaError(w http.ResponseWriter, r *http.Request, e error) {
	if organizationBudgetProblem(w, e) {
		return
	}
	switch {
	case errors.Is(e, store.ErrConflict):
		problem(w, 409, "version_conflict", "Quota version or base changed; reload before saving")
	case errors.Is(e, store.ErrQuotaBaseMismatch):
		s.fail(w, r, 503, "quota_base_mismatch", "Quota YAML changed; administrator must explicitly adopt the base", e)
	case errors.Is(e, store.ErrQuotaPolicyNotFound):
		problem(w, 404, "quota_policy_not_found", "No console override exists")
	case errors.Is(e, store.ErrEntitlementLicense):
		problem(w, 403, "license_read_only", "Calendar budget configuration is read only; activate a valid license")
	case errors.Is(e, store.ErrQuotaPolicyInvalid):
		problem(w, 422, "invalid_quota_policy", "Quota policy is invalid after preserving omitted temporary configuration; clear the temporary increase explicitly before removing its USD budget")
	case errors.Is(e, store.ErrTeamForbidden):
		problem(w, 403, "forbidden", "Global administrator required")
	case errors.Is(e, store.ErrQuotaGroupUnknown):
		problem(w, 422, "unknown_quota_subject", "The attribution group is not defined in the effective rule set")
	default:
		s.failAs(w, r, "quota_storage_failed", 503, "storage_unavailable", "Quota storage unavailable", e)
	}
}
func (s *Server) quotaCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, configurationVersion := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaCatalog(ctx, c.Quotas)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	if org := sessionOrganization(r); org != "" {
		// An organization admin lists only the policies on its
		// organization's subjects, and none of the gateway's prices or
		// settings.
		subjects, e := s.store.OrganizationPolicySubjects(ctx, org)
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		own := []config.QuotaPolicy{}
		for _, p := range v.Policies {
			if subjects.ContainsPolicy(p) {
				own = append(own, p)
			}
		}
		adminJSONResponse(w, map[string]any{"configuration_version": configurationVersion, "organization_id": org, "version": v.Version, "base_fingerprint": v.BaseFingerprint, "base_mismatch": v.BaseMismatch, "policies": own, "rates": []any{}, "connections": []any{}})
		return
	}
	connections := []map[string]string{}
	for _, p := range c.Providers {
		connections = append(connections, map[string]string{"provider_id": p.ID, "connection": config.QuotaConnection(p), "protocol": p.Protocol, "base_url": sanitizedURL(p.BaseURL), "api_version": p.APIVersion})
	}
	// The agents and MCP servers a per-call rate can approve.
	for _, a := range c.Agents {
		connections = append(connections, map[string]string{"provider_id": a.ID, "unit": config.QuotaUnitAgentCall, "connection": config.QuotaAgentConnection(a), "protocol": a.EffectiveProtocol(), "base_url": sanitizedURL(a.URL), "api_version": ""})
	}
	servers := slices.Clone(s.base.MCPExecution.Servers)
	if c.Features["mcp_connect"] {
		managed, e := s.store.ListMCPManaged(ctx)
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		for _, m := range managed {
			if m.Status == "active" && !slices.ContainsFunc(servers, func(b config.MCPExecutionServer) bool { return b.ID == m.ID }) {
				servers = append(servers, *managedTrust(m))
			}
		}
	}
	// The gateway's own server: its tools are priced like any server's
	// (gatewayToolNames).
	if gatewayToolsOn(c) && !slices.ContainsFunc(servers, func(b config.MCPExecutionServer) bool { return b.ID == config.GatewayMCPServerID }) {
		servers = append(servers, *gatewayToolsTrust())
	}
	for _, trust := range servers {
		kind := trust.Kind
		if kind == "" {
			kind = "mcp"
		}
		connections = append(connections, map[string]string{"provider_id": trust.ID, "unit": config.QuotaUnitToolCall, "connection": config.QuotaToolConnection(trust), "protocol": kind, "base_url": sanitizedURL(trust.EndpointURL), "api_version": ""})
	}
	adminJSONResponse(w, map[string]any{"configuration_version": configurationVersion, "quota_base_access": s.quotaBaseAccessView(r, c, v), "version": v.Version, "base_fingerprint": v.BaseFingerprint, "stored_base_fingerprint": v.StoredBaseFingerprint, "base_mismatch": v.BaseMismatch, "policies": v.Policies, "rates": v.Rates, "settings": effectiveQuotaSettingsResponse(v.Settings), "settings_source": v.SettingsSource, "connections": connections, "rates_source": func() string {
		if v.RatesSource != "" {
			return v.RatesSource
		}
		return "yaml"
	}()})
}
func (s *Server) quotaStatus(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	version, ok := quotaStatusVersion(r.URL.RawQuery)
	if !ok {
		problem(w, 400, "invalid_request", "status_version must be 1, 2, 3 or 4 and appear once")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	c := s.current(r)
	if version == 5 {
		v, e := s.store.QuotaStatusV5(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"], c.Features["calendar_budget_periods"], c.Features["lifetime_budget_limits"], c.Features["temporary_budget_increases"], c.Features["global_budget_limits"], c.Features["provider_budget_limits"])
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		adminJSONResponse(w, v)
		return
	}
	if version == 4 {
		v, e := s.store.QuotaStatusV4(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"], c.Features["calendar_budget_periods"], c.Features["lifetime_budget_limits"], c.Features["temporary_budget_increases"])
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		adminJSONResponse(w, v)
		return
	}
	if version == 3 {
		v, e := s.store.QuotaStatusV3(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"], c.Features["calendar_budget_periods"], c.Features["lifetime_budget_limits"])
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		adminJSONResponse(w, v)
		return
	}
	if version == 2 {
		v, e := s.store.QuotaStatusV2(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"], c.Features["calendar_budget_periods"])
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		adminJSONResponse(w, v)
		return
	}
	v, e := s.store.QuotaStatus(ctx, c.Quotas, c.Features["tpm_limits"], c.Features["budget_limits"])
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}

// quotaChildren lists the per-child counters of one template policy:
// the parent status shows the cumulative ceiling only.
func (s *Server) quotaChildren(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	if !s.current(r).Features["hierarchical_quotas"] {
		problem(w, 404, "feature_disabled", "Per-child quota templates are disabled")
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil || v < 1 || v > 1000 {
			problem(w, 400, "invalid_page", "Limit must be 1–1000")
			return
		}
		limit = v
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.QuotaChildStatus(ctx, s.current(r).Quotas, r.PathValue("id"), limit)
	if errors.Is(e, store.ErrQuotaPolicyNotFound) {
		problem(w, 404, "quota_policy_not_found", "No per-child template policy has this ID")
		return
	}
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
func (s *Server) quotaLedger(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	limit, offset := 50, 0
	var e error
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, e = strconv.Atoi(raw)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid quota ledger page")
			return
		}
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, e = strconv.Atoi(raw)
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid quota ledger page")
			return
		}
	}
	if limit < 1 || limit > 100 || offset < 0 || offset > 10000 {
		problem(w, 400, "invalid_page", "Limit must be 1–100 and offset 0–10000")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, e := s.store.QuotaLedger(ctx, limit, offset)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"items": items, "limit": limit, "offset": offset})
}

type quotaVersionInput struct {
	Version         *int64 `json:"version"`
	BaseFingerprint string `json:"base_fingerprint"`
}

func quotaVersionValid(w http.ResponseWriter, input quotaVersionInput) bool {
	if input.Version == nil || *input.Version < 0 || len(input.BaseFingerprint) != 64 {
		problem(w, 400, "invalid_version", "Nonnegative version and base fingerprint required")
		return false
	}
	return true
}

// errQuotaSubjectAnswered: the subject check already answered the request.
var errQuotaSubjectAnswered = errors.New("quota subject check answered")

func (s *Server) quotaPolicyUpsert(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	raw, ok := readAdminJSONObject(w, r, 32<<10)
	if !ok {
		return
	}
	// Fx_display: a budget entered in another currency becomes
	// budget_usd here, once, at the latest fresh rate.
	raw, conversion, ok := s.takeBudgetEntered(w, r, raw)
	if !ok {
		return
	}
	input, ok := decodeQuotaPolicyInput(w, raw)
	if !ok || !quotaVersionValid(w, quotaVersionInput{input.Version, input.BaseFingerprint}) {
		return
	}
	if input.Policy.ID != r.PathValue("id") || input.Policy.Source != "" {
		problem(w, 400, "invalid_quota_policy", "Matching policy ID required; source is computed")
		return
	}
	if e := config.ValidateQuotaConfig(config.QuotaConfig{Policies: []config.QuotaPolicy{input.Policy}}); e != nil {
		problem(w, 422, "invalid_quota_policy", e.Error())
		return
	}
	snapshot, ok := s.quotaCalendarWriteContext(w, r)
	if !ok {
		return
	}
	defer snapshot.Cancel()
	ctx := store.WithQuotaTemporaryIncreaseInput(store.WithQuotaTemporaryHistoryTrace(snapshot.Context, telemetry.FromContext(r.Context()).TraceID), input.temporaryProvided)
	if !snapshot.Config.Features["quota_management"] {
		problem(w, 404, "feature_disabled", "Quota management is disabled")
		return
	}
	if input.Policy.Child != nil && !input.Policy.Disabled && !snapshot.Config.Features["hierarchical_quotas"] {
		problem(w, 422, "feature_disabled", "Per-child quota templates require hierarchical_quotas")
		return
	}
	if len(input.Policy.Clients) > 0 && !snapshot.Config.Features[config.AIToolBudgetsFlag] {
		problem(w, 422, "feature_disabled", "A quota policy with clients requires ai_tool_budgets")
		return
	}
	if input.Policy.Subject == config.QuotaSubjectListSubject && !snapshot.Config.Features["quota_subject_lists"] {
		problem(w, 422, "feature_disabled", "Budget policies over a subject list require quota_subject_lists")
		return
	}
	if config.QuotaPolicyUsesSubject(input.Policy, config.MembershipSubject) && !snapshot.Config.Features["membership_budgets"] {
		problem(w, 422, "feature_disabled", "Membership budgets require membership_budgets")
		return
	}
	if len(input.Policy.BudgetFallbacks) > 0 {
		if !input.Policy.Disabled && !snapshot.Config.Features[config.BudgetFallbacksFlag] {
			problem(w, 422, "feature_disabled", "Budget fallbacks require budget_fallbacks")
			return
		}
		if e := snapshot.Config.ValidateBudgetFallbackModels([]config.QuotaPolicy{input.Policy}); e != nil {
			problem(w, 422, "invalid_quota_policy", e.Error())
			return
		}
	}
	if sessionOrganization(r) != "" {
		// An organization admin names only its organization's teams, keys
		// and users; the store checks the subject's stored organization,
		// before and after, and the tenant ceilings.
		for _, r := range config.QuotaPolicySubjects(input.Policy) {
			if !scopedQuotaSubject(r.Subject) {
				problem(w, 403, "organization_forbidden", "An organization admin sets budgets only on its organization's teams, keys, users and memberships")
				return
			}
		}
		v, e := s.store.UpsertQuotaPolicy(ctx, snapshot.Config.Quotas, input.Policy, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		s.quotaPolicySaved(w, r, v, input.Policy, conversion)
		return
	}
	// Every subject must exist: the one subject, or each listed one.
	subjectExists := func(subject, subjectID string) (bool, error) {
		exists := subject == "global" && subjectID == "gateway"
		if subject == "provider" {
			for _, p := range snapshot.Config.Providers {
				if p.ID == subjectID {
					exists = true
					break
				}
			}
		}
		for _, k := range snapshot.Config.Keys {
			if subject == "key" && k.ID == subjectID || subject == "team" && k.Team == subjectID {
				exists = true
				break
			}
		}
		var e error
		if subject == config.QuotaGroupSubject {
			// A group budget needs the governed attribution flag and a group
			// of the effective rule set.
			if !input.Policy.Disabled && !snapshot.Config.Features["attribution_groups"] {
				problem(w, 422, "feature_disabled", "Group budgets require attribution_groups")
				return false, errQuotaSubjectAnswered
			}
			if snapshot.Config.Features["attribution_groups"] {
				set, err := s.attributionRuleSet(ctx)
				if err != nil {
					return false, err
				}
				exists = set.Policy.GroupTeam(subjectID) != ""
			}
		} else if !exists && !config.ScopedQuotaSubject(subject) {
			if subject == "model" {
				for _, m := range snapshot.Config.Models {
					// Budgets name canonical models, which count their aliases'
					// requests; an alias would never match.
					if m.ID == subjectID && !m.IsAlias() {
						exists = true
						break
					}
				}
			} else {
				exists, e = s.store.QuotaSubjectExists(ctx, subject, subjectID)
			}
		}
		return exists, e
	}
	exists := true
	for _, ref := range config.QuotaPolicySubjects(input.Policy) {
		one, e := subjectExists(ref.Subject, ref.ID)
		if errors.Is(e, errQuotaSubjectAnswered) {
			return
		}
		if e != nil {
			s.quotaError(w, r, e)
			return
		}
		if !one {
			exists = false
			break
		}
	}
	if !exists && !input.Policy.Disabled {
		problem(w, 422, "unknown_quota_subject", "Quota subject must identify the gateway installation, a configured provider, or an active identity/model")
		return
	}
	v, e := s.store.UpsertQuotaPolicy(ctx, snapshot.Config.Quotas, input.Policy, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	s.quotaPolicySaved(w, r, v, input.Policy, conversion)
}
func (s *Server) quotaPolicyDelete(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input quotaVersionInput
	if !decodeAdminJSON(w, r, &input, 4096) || !quotaVersionValid(w, input) {
		return
	}
	snapshot, ok := s.quotaCalendarWriteContext(w, r)
	if !ok {
		return
	}
	defer snapshot.Cancel()
	if !snapshot.Config.Features["quota_management"] {
		problem(w, 404, "feature_disabled", "Quota management is disabled")
		return
	}
	_, e := s.store.DeleteQuotaPolicy(store.WithQuotaTemporaryHistoryTrace(snapshot.Context, telemetry.FromContext(r.Context()).TraceID), snapshot.Config.Quotas, r.PathValue("id"), *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) quotaRatesReplace(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input struct {
		Version         *int64          `json:"version"`
		BaseFingerprint string          `json:"base_fingerprint"`
		Rates           json.RawMessage `json:"rates"`
	}
	if !decodeAdminJSON(w, r, &input, 128<<10) || !quotaVersionValid(w, quotaVersionInput{input.Version, input.BaseFingerprint}) {
		return
	}
	var rates []config.QuotaRate
	if string(input.Rates) == "null" || len(input.Rates) == 0 {
		problem(w, 400, "invalid_quota_rates", "A rates array is required")
		return
	}
	if !decodeAdminJSONBytes(w, []byte(`{"rates":`+string(input.Rates)+`}`), &struct {
		Rates *[]config.QuotaRate `json:"rates"`
	}{&rates}) {
		return
	}
	if e := config.ValidateQuotaConfig(config.QuotaConfig{Rates: rates}); e != nil {
		problem(w, 422, "invalid_quota_rates", e.Error())
		return
	}
	for _, rate := range rates {
		valid := s.quotaRateCaller(r, rate)
		for _, p := range s.current(r).Providers {
			if p.ID == rate.ProviderID && quotaRateProviderProfile(p, rate) && rate.Connection == config.QuotaConnection(p) {
				valid = true
				break
			}
		}
		if !valid {
			problem(w, 422, "invalid_quota_rates", "Rate must approve the current exact supported provider connection")
			return
		}
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.ReplaceQuotaRates(ctx, s.current(r).Quotas, rates, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"version": v, "rates": rates})
}

// quotaSettingsReplace stores the console's quota settings (limits on
// protected requests, overrun alert tolerance and dedupe) in place of the
// YAML base's; a zero field takes its default.
func (s *Server) quotaSettingsReplace(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input struct {
		Version         *int64                `json:"version"`
		BaseFingerprint string                `json:"base_fingerprint"`
		Settings        *config.QuotaSettings `json:"settings"`
	}
	if !decodeAdminJSON(w, r, &input, 4096) || !quotaVersionValid(w, quotaVersionInput{input.Version, input.BaseFingerprint}) {
		return
	}
	if input.Settings == nil {
		problem(w, 400, "invalid_quota_settings", "A settings object is required")
		return
	}
	if e := config.ValidateQuotaSettings(*input.Settings); e != nil {
		problem(w, 422, "invalid_quota_settings", e.Error())
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.ReplaceQuotaSettings(ctx, s.current(r).Quotas, *input.Settings, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"version": v, "settings": effectiveQuotaSettingsResponse(*input.Settings)})
}

// quotaSettingsRevert returns the quota settings to the YAML base.
func (s *Server) quotaSettingsRevert(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input quotaVersionInput
	if !decodeAdminJSON(w, r, &input, 4096) || !quotaVersionValid(w, input) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.RevertQuotaSettings(ctx, s.current(r).Quotas, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"version": v})
}

func (s *Server) quotaBaseAdopt(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input quotaVersionInput
	if !decodeAdminJSON(w, r, &input, 4096) || !quotaVersionValid(w, input) {
		return
	}
	snapshot, ok := s.quotaCalendarWriteContext(w, r)
	if !ok {
		return
	}
	defer snapshot.Cancel()
	if !snapshot.Config.Features["quota_management"] {
		problem(w, 404, "feature_disabled", "Quota management is disabled")
		return
	}
	v, e := s.store.AdoptQuotaBase(store.WithQuotaTemporaryHistoryTrace(snapshot.Context, telemetry.FromContext(r.Context()).TraceID), snapshot.Config.Quotas, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"version": v, "base_fingerprint": input.BaseFingerprint})
}

func (s *Server) quotaRatesRevert(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, true) {
		return
	}
	var input quotaVersionInput
	if !decodeAdminJSON(w, r, &input, 4096) || !quotaVersionValid(w, input) {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, e := s.store.RevertQuotaRates(ctx, s.current(r).Quotas, *input.Version, input.BaseFingerprint, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, map[string]any{"version": v})
}

// quotaRateCaller approves a per-call rate of an agent or an MCP tool: the
// agent of that ID and protocol, a trusted server of that ID granting that
// tool, at its current endpoint, or a tool the gateway's own server serves.
func (s *Server) quotaRateCaller(r *http.Request, rate config.QuotaRate) bool {
	switch rate.Unit {
	case config.QuotaUnitAgentCall:
		for _, a := range s.current(r).Agents {
			if a.ID == rate.ProviderID && a.EffectiveProtocol() == rate.Variant && rate.Connection == config.QuotaAgentConnection(a) {
				return true
			}
		}
	case config.QuotaUnitToolCall:
		if c := s.current(r); rate.ProviderID == config.GatewayMCPServerID && gatewayToolsOn(c) {
			return rate.Connection == config.QuotaToolConnection(*gatewayToolsTrust()) && slices.Contains(gatewayToolNames(c), rate.Model)
		}
		var trust *config.MCPExecutionServer
		for i := range s.base.MCPExecution.Servers {
			if s.base.MCPExecution.Servers[i].ID == rate.ProviderID {
				trust = &s.base.MCPExecution.Servers[i]
			}
		}
		if trust == nil {
			trust = s.activeManagedTrust(r.Context(), r, rate.ProviderID)
		}
		if trust == nil || rate.Connection != config.QuotaToolConnection(*trust) {
			return false
		}
		for _, grant := range trust.Tools {
			if grant.Name == rate.Model {
				return true
			}
		}
	}
	return false
}

// Approval is restricted to profiles implemented by quota admission. Registering
// a provider never proves that its other protocols or billing units are covered.
func quotaRateProviderProfile(provider config.Provider, rate config.QuotaRate) bool {
	if provider.VertexGemini() && strings.Contains(rate.Model, "embedding") && vertexCharacterBilled(rate.Model) {
		// Billed per 1,000 characters: no token rate is the right unit.
		return false
	}
	switch provider.Protocol {
	case "cohere":
		// Text rates (providerMeter), and Cohere v2 rerank search units,
		// settled from the same billed_units as on an openai passthrough.
		return rate.Unit == "" || rate.Unit == "rerank_search" && rate.Variant == "cohere_v2"
	case "anthropic", "gemini", "bedrock":
		// Text rates for the protocols whose chat adapter proves the
		// provider's own usage (providerMeter).
		return rate.Unit == ""
	case "runway":
		return provider.APIVersion == "2024-11-06" && rate.Unit == "video_second" && rate.Model == "gen4.5" && rate.Variant == "runway_gen45_mp4"
	case "openai":
		switch rate.Unit {
		case "":
			return true
		case "audio_second":
			return rate.Model == "whisper-1" && rate.Variant == "whisper_duration"
		case "rerank_search":
			return rate.Variant == "cohere_v2"
		case config.QuotaUnitFineTuningJob, config.QuotaUnitContainer:
			// The native fine-tuning and Containers APIs; the variants
			// are the methods and memory limits the provider documents.
			return true
		case "image":
			variants := map[string]bool{}
			if rate.Model == "dall-e-3" {
				for _, size := range []string{"1024x1024", "1024x1792", "1792x1024"} {
					variants[size+"_standard"] = true
					variants[size+"_hd"] = true
				}
			}
			if rate.Model == "dall-e-2" {
				for _, size := range []string{"256x256", "512x512", "1024x1024"} {
					variants[size+"_standard"] = true
				}
			}
			return variants[rate.Variant]
		}
	}
	return false
}
