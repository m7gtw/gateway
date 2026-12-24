package gateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// serverHost is the gateway as the Enterprise modules see it: the
// narrow eehooks.Host, never the server's internals.
type serverHost struct{ s *Server }

var _ eehooks.Host = serverHost{}

func (h serverHost) Governance(w http.ResponseWriter, r *http.Request, write bool, feature, label string) bool {
	return h.s.governanceEnabled(w, r, write, feature, label)
}
func (h serverHost) Session(r *http.Request) (string, string, bool) {
	session, ok := h.s.readSession(r)
	return session.UserID, session.Role, ok
}
func (h serverHost) Config(r *http.Request) *config.Config { return h.s.current(r) }
func (h serverHost) Running() *config.Config               { return h.s.config.Load() }
func (h serverHost) Store() *store.Store                   { return h.s.store }
func (h serverHost) Log() *slog.Logger                     { return h.s.log }
func (h serverHost) Fail(w http.ResponseWriter, r *http.Request, status int, code, message string, err error) {
	h.s.fail(w, r, status, code, message, err)
}
func (h serverHost) Problem(w http.ResponseWriter, status int, code, message string) {
	// gateway:problem-policy an Enterprise module answers its client and policy refusals here; storage and server failures go through Fail, which logs them
	problem(w, status, code, message)
}
func (h serverHost) DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return decodeIdentity(w, r, dst)
}
func (h serverHost) RequestID(r *http.Request) string { return requestIDOf(r) }
func (h serverHost) JSON(w http.ResponseWriter, status int, body any) {
	// gateway:problem-policy an Enterprise module writes its successful bodies here; its failures go through Fail, which logs them
	corekit.WriteManagedJSON(w, status, body)
}
func (h serverHost) GovernanceText(v string, max int, required bool) (string, bool) {
	return governanceText(v, max, required)
}

var _ eehooks.PromptsHost = serverHost{}

func (h serverHost) PromptsEnabled(w http.ResponseWriter, r *http.Request, write, render bool) bool {
	return h.s.promptsEnabled(w, r, write, render)
}
func (h serverHost) PromptFailure(w http.ResponseWriter, r *http.Request, err error) {
	h.s.promptFailure(w, r, err)
}
func (h serverHost) PromptReadableTeam(ctx context.Context, r *http.Request, id string) (string, error) {
	return h.s.promptReadableTeam(ctx, r, id)
}
func (h serverHost) PromptWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	return h.s.promptWriteContext(w, r)
}
func (h serverHost) PromptEventContext(ctx context.Context, r *http.Request) (context.Context, func() []store.PromptEvent) {
	return h.s.promptEventContext(ctx, r)
}
func (h serverHost) PromptEventsRecorded(ctx context.Context, events []store.PromptEvent) {
	h.s.promptEventsRecorded(ctx, events)
}
func (h serverHost) PromptBase(r *http.Request, id, team string) (store.PromptBase, error) {
	return h.s.promptBase(r, id, team)
}
func (h serverHost) PromptAccess(ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error) {
	return h.s.promptAccess(ctx, r)
}
func (h serverHost) PromptID(w http.ResponseWriter, r *http.Request) (string, bool) {
	return promptIDFromRequest(w, r)
}
func (h serverHost) TeamFeatureEntitled(ctx context.Context, c *config.Config, team, flag string) (bool, error) {
	return h.s.teamFeatureEntitled(ctx, c, team, flag)
}
func (h serverHost) ConsoleActor(r *http.Request) string {
	session, _ := h.s.readSession(r)
	return corekit.ConsoleActor(session)
}
func (h serverHost) ReadJSONObject(w http.ResponseWriter, r *http.Request, maxBytes int64, maxDepth int) ([]byte, bool) {
	return readAdminJSONObjectDepth(w, r, maxBytes, maxDepth)
}
func (h serverHost) DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool {
	return decodeAdminJSONBytes(w, raw, out)
}
func (h serverHost) AdminJSON(w http.ResponseWriter, value any) { adminJSONResponse(w, value) }

var _ eehooks.OrganizationHost = serverHost{}

func (h serverHost) RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool {
	return h.s.requireSession(w, r, write)
}
func (h serverHost) SessionOrganization(r *http.Request) string {
	session, _ := h.s.readSession(r)
	return session.OrganizationID
}
func (h serverHost) ValidOrganizationID(id string) bool { return organizationRef.MatchString(id) }
func (h serverHost) DecodeAdminJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	return decodeAdminJSON(w, r, dst, maxBytes)
}
func (h serverHost) OrganizationProblem(w http.ResponseWriter, r *http.Request, err error) {
	h.s.organizationProblem(w, r, err)
}
func (h serverHost) OrganizationJSON(w http.ResponseWriter, status int, body any) {
	// gateway:problem-policy an organization module writes its successful bodies here; its failures go through Fail or OrganizationProblem
	writeOrganizationJSON(w, status, body)
}
func (h serverHost) AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return h.s.adminStoreContext(parent, own)
}
func (h serverHost) BackgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return h.s.backgroundStoreContext(parent, own)
}
func (h serverHost) RequestStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return h.s.requestStoreContext(parent, own)
}
func (h serverHost) AdmissionStepContext(parent context.Context, step string, own time.Duration) (context.Context, context.CancelFunc) {
	return h.s.admissionStepContext(parent, step, own)
}

var _ eehooks.AttributionHost = serverHost{}

func (h serverHost) ClientAttributionRequest(r *http.Request) bool {
	return clientAttributionRequest(r)
}
func (h serverHost) EndUser(r *http.Request) string {
	if u := usageFor(r); u != nil {
		return u.endUser
	}
	return ""
}
func (h serverHost) UsageTags(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	if !h.s.captureUsageTags(w, r) {
		return nil, false
	}
	if u := usageFor(r); u != nil {
		return u.tags, true
	}
	return nil, true
}
func (h serverHost) BatchTagDefaults(c *config.Config, k *config.Key) map[string]string {
	if !c.Features["usage_tags"] {
		return nil
	}
	defaults, _ := c.UsageTags.ResolveScoped(usageTagScopeOf(c, k.Team, k.ID, ""), nil, c.Features["usage_tag_defaults"])
	return defaults
}
func (h serverHost) AdmissionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return h.s.admissionContext(ctx)
}
func (h serverHost) FailAs(w http.ResponseWriter, r *http.Request, event string, status int, code, message string, err error) {
	h.s.failAs(w, r, event, status, code, message, err)
}
func (h serverHost) IdentityEnabled(w http.ResponseWriter, r *http.Request, feature string, write bool) bool {
	return h.s.identityEnabled(w, r, feature, write)
}
func (h serverHost) ValidIdentityID(id string) bool { return corekit.SafeIdentityID.MatchString(id) }
func (h serverHost) ForgetUnknownKeys()             { h.s.forgetUnknownKeys() }
func (h serverHost) WithYAMLRequire(c *config.Config, t *store.Team) {
	withYAMLRequire(c, t)
}

var _ eehooks.GuardrailHost = serverHost{}

func (h serverHost) ControlSnapshot() (*config.Config, int64) {
	h.s.controlMu.Lock()
	defer h.s.controlMu.Unlock()
	return h.s.config.Load(), h.s.version.Load()
}
func (h serverHost) CloneConfig(c *config.Config) (*config.Config, error) { return cloneConfig(c) }
func (h serverHost) GuardrailMutation(w http.ResponseWriter, ctx context.Context, err error) bool {
	return h.s.guardrailMutation(w, ctx, err)
}
func (h serverHost) DecodeCanonical(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool) bool {
	return decodeCanonical(w, r, dst, allowed)
}
func (h serverHost) RunGuardrails(r *http.Request, chosen []config.Guardrail, text string) (string, string, string, any) {
	session, _ := h.s.readSession(r)
	call := h.s.complianceCall(r, session, "gp"+corekit.RandomHex(15))
	return h.s.runGuardrailStack(r.Context(), chosen, text, call)
}

var _ eehooks.CustomRolesHost = serverHost{}

func (h serverHost) RefreshControl(ctx context.Context) error { return h.s.RefreshControl(ctx) }
func (h serverHost) Base() *config.Config                     { return h.s.baseView.Load() }
func (h serverHost) ControlVersion(c *config.Config) (int64, error) {
	return h.s.resilienceVersion(c)
}
func (h serverHost) LicenseAvailable(c *config.Config, feature string) bool {
	return keyPolicyLicenseAvailable(c, feature)
}
func (h serverHost) EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	return h.s.entitlementWriteContext(w, r)
}
func (h serverHost) ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool) {
	return readAdminJSONObject(w, r, maxBytes)
}
func (h serverHost) StrictFields(raw []byte) (map[string]json.RawMessage, error) {
	return strictManagedCacheFields(raw)
}

var _ eehooks.SCIMHost = serverHost{}

func (h serverHost) ConsoleUsers(w http.ResponseWriter, r *http.Request, write bool) bool {
	_, ok := h.s.consoleUsersEnabled(w, r, write)
	return ok
}
func (h serverHost) DecodeCanonicalLimit(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool, limit int64) bool {
	return decodeCanonicalLimit(w, r, dst, allowed, limit)
}
func (h serverHost) Interrupted(ctx context.Context) (error, bool) {
	if stoppedByPanic(ctx) {
		return errGatewayStopped, false
	}
	return nil, clientCanceled(ctx)
}

var _ eehooks.SSOHost = serverHost{}

func (h serverHost) SessionLookupFailed(r *http.Request, err error) { h.s.noteSessionStorage(r, err) }

func (h serverHost) IdentityRepository() identityrepo.Repository { return h.s.identityRepository() }
func (h serverHost) RefreshPromptControl(ctx context.Context) error {
	return h.s.refreshPromptControl(ctx)
}
func (h serverHost) CustomRoleContext(ctx context.Context) context.Context {
	return h.s.customRoleContext(ctx)
}
func (h serverHost) SAMLControlSnapshot() (*config.Config, int64, bool) {
	h.s.controlMu.Lock()
	defer h.s.controlMu.Unlock()
	return h.s.config.Load(), h.s.version.Load(), h.s.samlBootReady
}
func (h serverHost) AdminEnabled(w http.ResponseWriter, r *http.Request) bool {
	return h.s.adminEnabled(w, r)
}
func (h serverHost) SameOrigin(r *http.Request) bool { return h.s.sameOrigin(r) }
func (h serverHost) SignSession(payload string, c *config.Config) string {
	return h.s.signSession(payload, c)
}
func (h serverHost) NativeSSOHandoff(w http.ResponseWriter, r *http.Request, c *config.Config, login eehooks.SSOLogin) bool {
	return h.s.nativeSSOHandoff(w, r, c, nativeLoginStart{principal: login.Principal, subject: login.Subject, inner: login.Inner, expiry: login.Expiry, secure: login.Secure})
}
func (h serverHost) ClaimSSOInvitation(ctx context.Context, w http.ResponseWriter, r *http.Request, c *config.Config, protocol, issuer, subject, verifiedEmail string, emailAsserted bool) (string, bool, error) {
	return h.s.claimSSOInvitation(ctx, w, r, c, protocol, issuer, subject, verifiedEmail, emailAsserted)
}
func (h serverHost) ClearInvitationClaim(w http.ResponseWriter) { clearInvitationClaim(w) }
func (h serverHost) FederatedLinkUser(ctx context.Context, c *config.Config, protocol, issuer, subject string) (string, error) {
	return h.s.federatedLinkUser(ctx, c, protocol, issuer, subject)
}
func (h serverHost) FederatedLinks(c *config.Config) bool { return federatedLinks(c) }
func (h serverHost) FederatedOriginEnabled(c *config.Config, origin string) bool {
	return federatedOriginEnabled(c, origin)
}
func (h serverHost) CustomRoleUserAllowed(c *config.Config, u *identityrepo.ConsoleUser) bool {
	return corekit.CustomRoleUserAllowed(c, u)
}
func (h serverHost) ConsoleRoleEnabled(c *config.Config, role string) bool {
	return consoleRoleEnabled(c, role)
}
func (h serverHost) ScopedConsoleRole(role string) bool { return corekit.ScopedConsoleRole(role) }
func (h serverHost) OrganizationAdmins(c *config.Config) bool {
	return corekit.OrganizationAdminsEnabled(c)
}
func (h serverHost) ValidEnterpriseCatalog(c config.EnterpriseCatalog) error {
	return validateEnterpriseCatalog(c)
}

var _ eehooks.KeyRotationHost = serverHost{}

func (h serverHost) SessionTeams(r *http.Request) []string {
	session, _ := h.s.readSession(r)
	return session.TeamIDs
}
func (h serverHost) KeyExpiry(fields map[string]json.RawMessage) (*time.Time, string, error) {
	return decodeKeyExpiry(fields)
}
func (h serverHost) KeySecurityWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool) {
	return h.s.keySecurityWriteContext(w, r)
}
func (h serverHost) KeyLifecycleProblem(w http.ResponseWriter, r *http.Request, err error) bool {
	return h.s.keyLifecycleProblem(w, r, err)
}
func (h serverHost) NotDelegated(w http.ResponseWriter, err error) bool { return notDelegated(w, err) }
func (h serverHost) KeyTeamAction(r *http.Request, team, action string) bool {
	return h.s.keyTeamAction(r, team, action)
}
func (h serverHost) KeyTeamFeature(r *http.Request, team, feature string) bool {
	return h.s.keyTeamFeature(r, team, feature)
}
func (h serverHost) GatewayToolScopesRefused(r *http.Request) []string {
	return h.s.gatewayToolScopesRefused(r)
}

var _ eehooks.OrganizationAdminHost = serverHost{}

func (h serverHost) OrganizationBudgets(ctx context.Context, c *config.Config, org string, quotas []config.QuotaPolicy, quotaVersion int64, fingerprint string) (map[string]any, error) {
	return h.s.organizationBudgets(ctx, c, org, quotas, quotaVersion, fingerprint)
}
func (h serverHost) EntitlementsEnabled(w http.ResponseWriter, r *http.Request, write bool) bool {
	return h.s.entitlementsEnabled(w, r, write)
}
func (h serverHost) DecodeEntitlementResource(w http.ResponseWriter, r *http.Request, member string, allowed map[string]bool, revert bool) ([]byte, bool) {
	return decodeEntitlementResource(w, r, member, allowed, revert)
}

var _ eehooks.AuditExplorerHost = serverHost{}

func (h serverHost) AdminRange(r *http.Request) (time.Time, time.Time, error) {
	return parseAdminRange(r)
}
func (h serverHost) ValidRequestID(id string) bool { return safeRequestID.MatchString(id) }
func (h serverHost) CSVCell(v string) string       { return csvCell(v) }

var _ eehooks.PromptDelegationHost = serverHost{}

func (h serverHost) PromptDelegationCapabilities(c *config.Config, adoptRequiresPublish bool) map[string]bool {
	return promptDelegationCapabilities(c, adoptRequiresPublish)
}

var _ eehooks.ReplayHost = serverHost{}

func (h serverHost) TracingOn(c *config.Config) bool { return evaltypes.TracingOn(c) }
func (h serverHost) ReplayPermitted(r *http.Request) bool {
	session, _ := h.s.readSession(r)
	return !session.Bearer && session.CredentialID == "" && effectiveConsolePermissions(session)[permRequestReplay]
}
func (h serverHost) SentContentTeams(w http.ResponseWriter, r *http.Request) (bool, []string, bool) {
	session, _ := h.s.readSession(r)
	grant, ok := h.s.contentReader(w, r, session)
	if !ok {
		return false, nil, false
	}
	all, teams := contentTeams(h.s.current(r), session, grant, func(a contentAccess) bool { return a.Sent })
	return all, teams, true
}
func (h serverHost) SessionTeamAllowed(w http.ResponseWriter, r *http.Request, team string) bool {
	session, _ := h.s.readSession(r)
	return h.s.sessionTeamAllowed(w, r, session, team)
}
func (h serverHost) ReplaySent(w http.ResponseWriter, r *http.Request, all bool, teams []string, captureID string) (eehooks.ReplaySent, bool, bool) {
	return h.s.replaySent(w, r, all, teams, captureID)
}
func (h serverHost) ReplayDispatch(base context.Context, r *http.Request, team, original, route string, body []byte) (eehooks.ReplayResult, error) {
	out, err := h.s.replayDispatch(base, r, team, original, route, body)
	if err != nil {
		return eehooks.ReplayResult{}, err
	}
	return eehooks.ReplayResult{Status: out.Code, Header: out.Header(), Body: out.Body.Bytes()}, nil
}
func (h serverHost) AnswerText(operation string, body []byte) string {
	if operation == mcpReplayDialect {
		return mcpAnswerText(body)
	}
	return answerText(operation, body)
}
func (h serverHost) MCPReplayDispatch(base context.Context, r *http.Request, team, original string, op eehooks.MCPReplayOperation) (eehooks.ReplayResult, error) {
	out, err := h.s.mcpReplayDispatch(base, r, team, original, op)
	if err != nil {
		return eehooks.ReplayResult{}, err
	}
	return eehooks.ReplayResult{Status: out.Code, Header: out.Header(), Body: out.Body.Bytes()}, nil
}

var _ eehooks.MCPAuditHost = serverHost{}

var _ eehooks.AdaptiveHost = serverHost{}

func (h serverHost) LatencyAlias(c *config.Config, model *config.Model) (*config.Model, []int) {
	return latencyAlias(c, model)
}
func (h serverHost) LatencySignature(c *config.Config, m *config.Model) [32]byte {
	return latencySignature(c, m)
}
func (h serverHost) ProviderByID(c *config.Config, id string) *config.Provider {
	return h.s.providerByID(c, id)
}
func (h serverHost) DestinationInFlight(c *config.Config, target config.Target, p *config.Provider) (int64, int64) {
	key := h.s.destinationKey(target, p)
	return h.s.busy.get(key), h.s.remoteInflight(c, key)
}
func (h serverHost) ProviderCredentialsExhausted(c *config.Config, providerID string, now time.Time) bool {
	return h.s.providerCredentialsExhausted(c, providerID, now)
}
func (h serverHost) AttemptNotSent(err error) bool { return providerNotSent(err) }
func (h serverHost) AdaptiveApplies(c *config.Config, m *config.Model, capability string) bool {
	return adaptiveEnabled(c, m, capability)
}
func (h serverHost) AttemptFailure(response *http.Response, err error, pooled bool) (bool, bool) {
	return adaptiveFailure(response, err, pooled)
}

var _ eehooks.TraceLatencyHost = serverHost{}

func (h serverHost) TeamsWithPlanFeature(ctx context.Context, c *config.Config, flag string, teams []string) ([]string, error) {
	return h.s.teamsWithPlanFeature(ctx, c, flag, teams)
}
func (h serverHost) MonitorTraceBuckets(ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) ([]store.TraceBucket, string, error) {
	return h.s.monitorTraceBuckets(ctx, c, m, from, to)
}

var _ eehooks.ScopedPromptsHost = serverHost{}

func (h serverHost) PinRequestConfig(r *http.Request, ctx context.Context, c *config.Config) {
	pinRequestConfig(r, ctx, c)
}

var _ eehooks.TeamConsoleHost = serverHost{}

func (h serverHost) BaseTeamPolicy(c *config.Config, team string) *config.TeamPolicy {
	return baseTeamPolicy(c, team)
}

func evalScopeOf(scope evaltypes.Scope) eehooks.EvalScope {
	return eehooks.EvalScope{All: scope.All, Teams: scope.Teams}
}
func (h serverHost) EvalReady(w http.ResponseWriter, r *http.Request, write bool) (eehooks.EvalScope, bool) {
	_, scope, ok := h.s.evalReady(w, r, write)
	return evalScopeOf(scope), ok
}
func (h serverHost) EvalWritableTeam(w http.ResponseWriter, scope eehooks.EvalScope, team string) bool {
	return evalScopeWritableTeam(evaltypes.Scope{All: scope.All, Teams: scope.Teams, Store: h.s.store}, w, team)
}
func (h serverHost) EvalKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	return h.s.evalKey(w, r, scope)
}
func (h serverHost) EvalProblem(w http.ResponseWriter, r *http.Request, err error) {
	h.s.evalProblem(w, r, err)
}
func (h serverHost) InputProblem(w http.ResponseWriter, r *http.Request, err error, status int, code string) {
	h.s.inputProblem(w, r, err, status, code)
}
func (h serverHost) DecodeEvalBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	return decodeEvalBody(w, r, dst, limit)
}
func (h serverHost) NewEvalID(prefix string) string          { return evaltypes.EvalID(prefix) }
func (h serverHost) ValidEvalName(name string, max int) bool { return corekit.ValidName(name, max) }
func (h serverHost) ValidDatasetItemID(id string) bool {
	return evaltypes.DatasetItemIDPattern.MatchString(id)
}
func (h serverHost) ValidEvaluatorID(id string) bool {
	return evaltypes.EvaluatorIDPattern.MatchString(id)
}
func (h serverHost) RecordedOrganization(ctx context.Context, team string) (string, error) {
	return h.s.recordedOrganization(ctx, team)
}
func (h serverHost) AgentEvaluationsOn(c *config.Config) bool { return evaltypes.AgentEvaluationsOn(c) }

var _ eehooks.RouteExperimentHost = serverHost{}

func (h serverHost) ExplorerStats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error) {
	return h.s.explorerStats(ctx, q)
}
func (h serverHost) ExplorerFailure(w http.ResponseWriter, r *http.Request, err error) {
	h.s.explorerFailure(w, r, err)
}
func (h serverHost) EvaluationTraceIDs(ctx context.Context, f store.EvaluationTraceFilter) ([]string, error) {
	ids, err := h.s.store.EvaluationTraceIDs(ctx, f)
	if err != nil {
		return nil, err
	}
	if h.s.resultsInAnalyticsStore() {
		ch, err := h.s.resultSinkFor(ctx, f.Teams)
		if err != nil {
			return nil, err
		}
		more, err := ch.TraceIDs(ctx, f)
		if err != nil {
			return nil, &copyReadError{Err: err}
		}
		ids = corekit.UnionStrings(ids, more)
	}
	return ids, nil
}
func (h serverHost) ScopeWithFeature(r *http.Request, scope []string, feature string) []string {
	return h.s.scopeWithFeature(r, scope, feature)
}
func (h serverHost) RollBackCanary(c *config.Config, m *config.Model, reason string, now time.Time, started func(), done func(state string)) bool {
	return h.s.rollBackCanary(c, m, reason, now, started, done)
}
func (h serverHost) ExperimentTracesOn(c *config.Config) bool { return evaltypes.ExperimentTracesOn(c) }
func (h serverHost) BoundText(v string, max int) string       { return corekit.BoundText(v, max) }

func (h serverHost) InternalCall(ctx context.Context, method, path string, body []byte, caller *config.Key, requestID string, headers ...string) (int, http.Header, []byte) {
	rec := h.s.internalCall(ctx, method, path, body, caller, requestID, headers...)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}
func (h serverHost) ChatContent(body []byte) (string, int64, int64) {
	return evaltypes.ChatContent(body)
}
func (h serverHost) ProblemCode(body []byte) string { return evaltypes.ProblemCode(body) }
func (h serverHost) AddSimulationSpend(ctx context.Context, amount string) {
	simulationSpendOf(ctx).add(amount)
}
func (h serverHost) SimulationSpent(ctx context.Context) float64 {
	return simulationSpendOf(ctx).spent()
}
func (h serverHost) SessionPermissions(r *http.Request) []string {
	session, _ := h.s.readSession(r)
	return h.s.sessionPermissions(r.Context(), h.s.current(r), session)
}

func (h serverHost) EvalNamedScope(r *http.Request, scope eehooks.EvalScope, team string) ([]string, bool) {
	session, _ := h.s.readSession(r)
	return evalScopeNamed(evaltypes.Scope{All: scope.All, Teams: scope.Teams, Store: h.s.store}, session, team)
}
func (h serverHost) PromptTeam(ctx context.Context, r *http.Request, id, team string) (string, error) {
	entries, err := h.s.promptEntries(ctx, r)
	if err != nil {
		return "", err
	}
	entry, err := pickPromptEntry(entries, id, team)
	return entry.Team, err
}
func (h serverHost) ConsoleRoleHolds(c *config.Config, role, permission string) bool {
	return consoleRoleEnabled(c, role) && consolePermissions(role)[permission]
}

var _ eehooks.EvaluationMetricsHost = serverHost{}

func (h serverHost) EvaluationSeries() *telemetry.EvaluationMetrics { return h.s.evaluations }
func (h serverHost) MetricModel(c *config.Config, id string) string { return metricModel(c, id) }
func (h serverHost) EvaluationMetricsOn(c *config.Config) bool {
	return evaltypes.EvaluationMetricsOn(c)
}

var _ eehooks.ArtifactsHost = serverHost{}

func (h serverHost) ArtifactSession(r *http.Request) (eehooks.ArtifactActor, bool, error) {
	session, ok := h.s.readSession(r)
	if !ok {
		if u := usageFor(r); u != nil && u.sessionStorageUnavailable != nil {
			return eehooks.ArtifactActor{}, false, u.sessionStorageUnavailable
		}
		return eehooks.ArtifactActor{}, false, nil
	}
	return artifactActor(session, nil), true, nil
}
func (h serverHost) ClientAddress(r *http.Request) string { return bearerClient(r) }
func (h serverHost) PublicOrigin() string {
	return h.s.base.MCPExecution.Ingress.Effective().Origin()
}
func (h serverHost) Published() (*config.Config, int64) {
	h.s.controlMu.Lock()
	defer h.s.controlMu.Unlock()
	return h.s.config.Load(), h.s.version.Load()
}
func (h serverHost) ValidCandidate(change func(*config.Config) error) error {
	h.s.controlMu.Lock()
	base := h.s.config.Load()
	h.s.controlMu.Unlock()
	candidate, err := cloneConfig(base)
	if err != nil {
		return err
	}
	if err = change(candidate); err != nil {
		return err
	}
	return candidate.ValidateCandidate()
}
func (h serverHost) ArtifactView(access, outcome string) { h.s.metrics.ArtifactView(access, outcome) }
func (h serverHost) ArtifactObjects(pending, failed, orphaned int64) {
	h.s.metrics.ArtifactObjects(pending, failed, orphaned)
}
func (h serverHost) ArtifactsPolicyLoaded() time.Duration {
	if loaded := h.s.artifactsLoaded.Load(); loaded != nil {
		return time.Since(loaded.at)
	}
	return 0
}
