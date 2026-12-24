// Package eehooks is where the Enterprise Edition plugs into the gateway.
// The Community code calls these hooks and never imports ee/; the
// packages under ee/ set them when the binary links them in (cmd/gateway
// imports them). A hook left nil means the Enterprise feature is not in the
// build: the caller behaves as if the feature were off.
package eehooks

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"errors"
	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"time"
)

// CompressionStats describes one prompt compression.
type CompressionStats struct {
	OriginalBytes   int
	CompressedBytes int
	ChangedMessages int
	DroppedRepeats  int
}

// CompressChat compacts OpenAI Chat messages (prompt_compression); ok is
// false when nothing changed. Set by ee/promptcompression.
var CompressChat func(messages []json.RawMessage) (out []json.RawMessage, stats CompressionStats, ok bool)

// Host is what an Enterprise module may use of the running gateway: the
// session and its checks, the configuration, the store, the log and the
// shared response writers. internal/gateway implements it; modules never
// reach the server's internals.
type Host interface {
	// Governance runs the global-administrator checks of a governance
	// surface: session (write needs the CSRF token), role, the feature flag
	// and storage; false means the response is already written.
	Governance(w http.ResponseWriter, r *http.Request, write bool, feature, label string) bool
	// RequireSession checks the console session and the route's permission
	// (write needs the CSRF token); false means the response is already
	// written.
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	// Session is the caller's user ID and role.
	Session(r *http.Request) (userID, role string, ok bool)
	// Config is the configuration of this request; Running the newest one.
	Config(r *http.Request) *config.Config
	Running() *config.Config
	Store() *store.Store
	Log() *slog.Logger
	Fail(w http.ResponseWriter, r *http.Request, status int, code, message string, err error)
	Problem(w http.ResponseWriter, status int, code, message string)
	// DecodeJSON reads a bounded, strict JSON body into dst.
	DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool
	RequestID(r *http.Request) string
	JSON(w http.ResponseWriter, status int, body any)
	// GovernanceText trims and bounds an operator text field.
	GovernanceText(v string, max int, required bool) (string, bool)
	// AdminStoreContext bounds one database step of an administrative
	// request by its own budget, or by storage.database.admin_timeout when
	// that is larger; the step draws on the console's share of the pool.
	AdminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
	// BackgroundStoreContext bounds one database step of a background job
	// by its own budget, or by storage.database.background_timeout when
	// that is larger; the step draws on the background share of the pool.
	BackgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
	// AdmissionStepContext bounds one database step an inference request
	// takes before (or on the way to) its provider call by its own budget,
	// or by storage.database.admission_timeout when that is larger; a step
	// that takes more than half of its bound is logged under step.
	AdmissionStepContext(parent context.Context, step string, own time.Duration) (context.Context, context.CancelFunc)
	// RequestStoreContext bounds one database step of a request that is
	// neither an inference admission nor the console (an unauthenticated
	// sign-in page read, a key-authenticated read) by its own budget, or by
	// storage.database.admin_timeout when that is larger; the step draws on
	// the unreserved share of the pool with no class cap.
	RequestStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc)
}

// AdminRoute is an administrative route an Enterprise module serves.
type AdminRoute struct {
	Pattern string
	Handler func(Host) http.HandlerFunc
}

// AdminRoutes and BackgroundJobs are filled by the modules' init; the
// gateway mounts the routes and runs the jobs with its retention worker.
var (
	AdminRoutes    []AdminRoute
	BackgroundJobs []func(ctx context.Context, h Host)
)

// PromptsHost is the prompt-management part of the gateway an Enterprise
// prompt module needs (prompt labels): the checks, the team scope, the
// write context, events and the shared request and response helpers.
type PromptsHost interface {
	Host
	PromptsEnabled(w http.ResponseWriter, r *http.Request, write, render bool) bool
	PromptFailure(w http.ResponseWriter, r *http.Request, err error)
	PromptReadableTeam(ctx context.Context, r *http.Request, id string) (string, error)
	PromptWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	PromptEventContext(ctx context.Context, r *http.Request) (context.Context, func() []store.PromptEvent)
	PromptEventsRecorded(ctx context.Context, events []store.PromptEvent)
	PromptBase(r *http.Request, id, team string) (store.PromptBase, error)
	PromptAccess(ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error)
	PromptID(w http.ResponseWriter, r *http.Request) (string, bool)
	TeamFeatureEntitled(ctx context.Context, c *config.Config, team, flag string) (bool, error)
	ConsoleActor(r *http.Request) string
	ReadJSONObject(w http.ResponseWriter, r *http.Request, maxBytes int64, maxDepth int) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	AdminJSON(w http.ResponseWriter, value any)
}

// PromptRoutes are admin routes that need the prompt facet.
type PromptRoute struct {
	Pattern string
	Handler func(PromptsHost) http.HandlerFunc
}

var PromptRoutes []PromptRoute

// OrganizationHost adds what the organization modules need.
type OrganizationHost interface {
	Host
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	// SessionOrganization is the organization an organization admin's
	// session is bound to; empty for a global session.
	SessionOrganization(r *http.Request) string
	ValidOrganizationID(id string) bool
	DecodeAdminJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool
	OrganizationProblem(w http.ResponseWriter, r *http.Request, err error)
	OrganizationJSON(w http.ResponseWriter, status int, body any)
}

// OrganizationRoute is an admin route that needs the organization facet.
type OrganizationRoute struct {
	Pattern string
	Handler func(OrganizationHost) http.HandlerFunc
}

var OrganizationRoutes []OrganizationRoute

// Organization model aliases (organization_model_aliases), set by
// ee/orgmodelaliases. Nil: the aliases are not in the build and do nothing.
var (
	// OrganizationAliasConfig derives the configuration that holds an
	// organization's aliases, reused per published configuration.
	OrganizationAliasConfig func(c *config.Config, org string, aliases []config.OrganizationModelAlias) *config.Config
	// WithoutUngrantedOrganizationAliases drops an alias name from a key
	// that may not call its target.
	WithoutUngrantedOrganizationAliases func(c *config.Config, k *config.Key) *config.Key
	// OrganizationAliasViews renders stored aliases for the API.
	OrganizationAliasViews func(c *config.Config, aliases []store.OrganizationModelAlias) any
)

// AttributionHost is what attribution requirements need from the
// gateway: the request's declared attribution and the identity console's
// guards.
type AttributionHost interface {
	Host
	// ClientAttributionRequest reports whether r is checked: any network
	// request, and the first in-process request under an attribution ticket.
	ClientAttributionRequest(r *http.Request) bool
	// EndUser is the X-Gateway-End-User the request declared.
	EndUser(r *http.Request) string
	// UsageTags merges the request tags with the team defaults; ok=false
	// means the request was already answered.
	UsageTags(w http.ResponseWriter, r *http.Request) (tags map[string]string, ok bool)
	// BatchTagDefaults are the tags a batch line of k carries without
	// client headers.
	BatchTagDefaults(c *config.Config, k *config.Key) map[string]string
	AdmissionContext(ctx context.Context) (context.Context, context.CancelFunc)
	FailAs(w http.ResponseWriter, r *http.Request, event string, status int, code, message string, err error)
	IdentityEnabled(w http.ResponseWriter, r *http.Request, feature string, write bool) bool
	ValidIdentityID(id string) bool
	ForgetUnknownKeys()
	// WithYAMLRequire shows a team's YAML requirement next to its stored one.
	WithYAMLRequire(c *config.Config, t *store.Team)
}

type AttributionRoute struct {
	Pattern string
	Handler func(AttributionHost) http.HandlerFunc
}

var AttributionRoutes []AttributionRoute

// AdmitAttribution and AdmitBatchAttribution refuse a request or a batch
// that lacks the attribution its key and team require. Nil (no Enterprise
// module) admits everything.
var (
	AdmitAttribution      func(h AttributionHost, w http.ResponseWriter, r *http.Request, k *config.Key) bool
	AdmitBatchAttribution func(h AttributionHost, w http.ResponseWriter, r *http.Request, k *config.Key) bool
)

// GuardrailHost is what guardrail policies need from the
// gateway: the control configuration and the guardrail runtime.
type GuardrailHost interface {
	Host
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	// ControlSnapshot is the running configuration and its control version,
	// read together.
	ControlSnapshot() (*config.Config, int64)
	CloneConfig(c *config.Config) (*config.Config, error)
	// GuardrailMutation answers a failed guardrail store write, or refreshes
	// the configuration after a successful one; false means w was answered.
	GuardrailMutation(w http.ResponseWriter, ctx context.Context, err error) bool
	DecodeCanonical(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool) bool
	// RunGuardrails runs chosen on text as the console's compliance call.
	RunGuardrails(r *http.Request, chosen []config.Guardrail, text string) (verdict, triggeredBy, output string, results any)
}

type GuardrailRoute struct {
	Pattern string
	Handler func(GuardrailHost) http.HandlerFunc
}

var GuardrailRoutes []GuardrailRoute

// CustomRolesHost is what custom role management needs from the
// gateway: the YAML base, the control version and the licence guard.
type CustomRolesHost interface {
	Host
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	RefreshControl(ctx context.Context) error
	// Base is the configuration as YAML declares it, before console overrides.
	Base() *config.Config
	ControlVersion(c *config.Config) (int64, error)
	LicenseAvailable(c *config.Config, feature string) bool
	EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	StrictFields(raw []byte) (map[string]json.RawMessage, error)
	AdminJSON(w http.ResponseWriter, value any)
}

type CustomRolesRoute struct {
	Pattern string
	Handler func(CustomRolesHost) http.HandlerFunc
}

var CustomRolesRoutes []CustomRolesRoute

// RedactionReport says what the redaction of one stored record did:
// the level applied, the markers written per entity type, and
// whether part of the record could not be redacted (a binary body, or the
// strict level's service failing, in which case the essential level was
// still applied).
type RedactionReport struct {
	Level      string         `json:"level"`
	Counts     map[string]int `json:"counts,omitempty"`
	Incomplete bool           `json:"incomplete,omitempty"`
	Reason     string         `json:"reason,omitempty"`
}

// RedactStoredContent rewrites the plaintext document of a captured record
// before it is encrypted and stored (stored_content_redaction): the
// bodies, streamed text and reasoning it holds get typed markers numbered
// per record. Nil means the build has no Enterprise module.
var RedactStoredContent func(ctx context.Context, svc config.ContentRedactionService, policy config.ContentRedaction, doc []byte) ([]byte, RedactionReport, error)

// SCIMHost is what identity provisioning (SCIM users and groups, IdP team
// sync) needs from the gateway: the console user management guard, the YAML
// base and the key cache.
type SCIMHost interface {
	Host
	// ConsoleUsers runs the checks of console user management: session
	// (write needs the CSRF token), role, the console_users flag and
	// storage; false means the response is already written.
	ConsoleUsers(w http.ResponseWriter, r *http.Request, write bool) bool
	ConsoleActor(r *http.Request) string
	// Base is the configuration as YAML declares it, before console overrides.
	Base() *config.Config
	ForgetUnknownKeys()
	DecodeCanonical(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool) bool
	DecodeCanonicalLimit(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool, limit int64) bool
	// Interrupted says why a request context ended early: stopped is the
	// emergency stop's cause (nil when it did not cut ctx), and client is
	// true when the caller went away.
	Interrupted(ctx context.Context) (stopped error, client bool)
}

// SCIMRoute is a route identity provisioning serves: the SCIM protocol
// under /scim/v2 and its console side under /api/admin.
type SCIMRoute struct {
	Pattern string
	Handler func(SCIMHost) http.HandlerFunc
}

var SCIMRoutes []SCIMRoute

// Identity provisioning hooks, set by ee/scim. Nil: the module is not in
// the build.
var (
	// SyncLoginTeams reconciles a user's idp: team memberships at a
	// federated sign-in (idp_team_sync); groups reads the asserted groups
	// under the effective mapping. Nil syncs nothing.
	SyncLoginTeams func(h SCIMHost, ctx context.Context, c *config.Config, userID, origin string, groups func(config.IdPTeamSync) []string, requestID string) error
	// SCIMError writes a refusal in the SCIM error envelope.
	SCIMError func(w http.ResponseWriter, status int, scimType, detail string)
)

// AdminCookie is the console session cookie; InvitationClaimCookie marks
// the SSO-only invitation a browser opened before signing in.
const (
	AdminCookie           = "gateway_admin"
	InvitationClaimCookie = "gw_invite_claim"
)

// ErrNotProvisioned is the one answer for a verified identity that has no
// local user and may not get one; the login fails generically.
var ErrNotProvisioned = errors.New("identity is not provisioned")

// SSOLogin is a verified federated sign-in handed to the native MFA
// decision: the local user, its role, the session marker it would get and
// that session's expiry and cookie security.
type SSOLogin struct {
	Principal, Subject, Inner string
	Expiry                    time.Time
	Secure                    bool
}

// SSOHost is what single sign-on (OIDC, SAML, JIT provisioning, federated
// MFA) needs from the gateway: the identity repository, the control
// snapshot and its refresh, the session cookie's signature, and the
// console's own decisions about a user who signs in.
type SSOHost interface {
	SCIMHost
	RequireSession(w http.ResponseWriter, r *http.Request, write bool) bool
	// SessionLookupFailed hands the gateway a federated session lookup's
	// error: when the database did not answer, the request is refused with
	// 503 storage_unavailable instead of 401, so a slow database never
	// signs a person out. An answer (a revoked session, no such user)
	// keeps its 401.
	SessionLookupFailed(r *http.Request, err error)
	IdentityRepository() identityrepo.Repository
	RefreshControl(ctx context.Context) error
	// RefreshPromptControl refreshes the control snapshot without waiting
	// on a refresh already under way.
	RefreshPromptControl(ctx context.Context) error
	ControlVersion(c *config.Config) (int64, error)
	// ControlSnapshot is the running configuration and its control version,
	// read together; SAMLControlSnapshot adds whether this instance has
	// recorded its SAML baseline.
	ControlSnapshot() (*config.Config, int64)
	SAMLControlSnapshot() (c *config.Config, version int64, synced bool)
	CloneConfig(c *config.Config) (*config.Config, error)
	CustomRoleContext(ctx context.Context) context.Context
	EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	AdminJSON(w http.ResponseWriter, value any)
	FailAs(w http.ResponseWriter, r *http.Request, event string, status int, code, message string, err error)
	// AdminEnabled answers 404 when the console is off and sets its
	// response headers otherwise.
	AdminEnabled(w http.ResponseWriter, r *http.Request) bool
	SameOrigin(r *http.Request) bool
	SignSession(payload string, c *config.Config) string
	// NativeSSOHandoff runs the native MFA decision for a federated
	// callback; true means the callback is already answered.
	NativeSSOHandoff(w http.ResponseWriter, r *http.Request, c *config.Config, login SSOLogin) bool
	// ClaimSSOInvitation consumes the SSO-only invitation the browser
	// opened, if any; handled is false when the request carries no claim.
	ClaimSSOInvitation(ctx context.Context, w http.ResponseWriter, r *http.Request, c *config.Config, protocol, issuer, subject, verifiedEmail string, emailAsserted bool) (userID string, handled bool, err error)
	ClearInvitationClaim(w http.ResponseWriter)
	// FederatedLinkUser resolves an approved federated link whose origin is
	// enabled; "" otherwise.
	FederatedLinkUser(ctx context.Context, c *config.Config, protocol, issuer, subject string) (string, error)
	FederatedLinks(c *config.Config) bool
	FederatedOriginEnabled(c *config.Config, origin string) bool
	CustomRoleUserAllowed(c *config.Config, u *identityrepo.ConsoleUser) bool
	ConsoleRoleEnabled(c *config.Config, role string) bool
	ScopedConsoleRole(role string) bool
	OrganizationAdmins(c *config.Config) bool
	ValidEnterpriseCatalog(c config.EnterpriseCatalog) error
}

// SSORoute is a route single sign-on serves under /api/admin.
type SSORoute struct {
	Pattern string
	Handler func(SSOHost) http.HandlerFunc
}

var SSORoutes []SSORoute

// Single sign-on hooks, set by ee/sso. Nil: the module is not in the build
// and no federated session exists.
var (
	// SSOSession resolves the federated marker of a session cookie to the
	// local user it stands for (a marker of no provider passes through);
	// samlIssuedAt is set for a SAML session.
	SSOSession func(h SSOHost, r *http.Request, marker string) (role string, samlIssuedAt time.Time, ok bool)
	// SSOLogoutURL is where the browser ends the identity provider's
	// session after a local logout; empty when the session has none.
	SSOLogoutURL func(h SSOHost, w http.ResponseWriter, r *http.Request) string
	// CheckOIDCSessionEpoch and RecordOIDCSessionEpoch are the boot guard
	// of the legacy OIDC session epoch (oidc_epoch_guard).
	CheckOIDCSessionEpoch  func(ctx context.Context, db *store.Store, c *config.Config) error
	RecordOIDCSessionEpoch func(ctx context.Context, db *store.Store, c *config.Config, log *slog.Logger) error
)

// KeyRotationHost is what the rotation of managed credentials (key_rotation,
// scheduled_key_rotation) needs from the gateway: the identity console's
// guards, the key security write context and the key routes' shared answers.
type KeyRotationHost interface {
	Host
	IdentityEnabled(w http.ResponseWriter, r *http.Request, feature string, write bool) bool
	ValidIdentityID(id string) bool
	ForgetUnknownKeys()
	ScopedConsoleRole(role string) bool
	// SessionTeams are the teams the caller's session is scoped to.
	SessionTeams(r *http.Request) []string
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	StrictFields(raw []byte) (map[string]json.RawMessage, error)
	AdminJSON(w http.ResponseWriter, value any)
	// KeyExpiry reads the optional expires_at or expires_in of a key write.
	KeyExpiry(fields map[string]json.RawMessage) (at *time.Time, relative string, err error)
	// KeySecurityWriteContext is the context of a key write under the
	// current key policy and licence; false means w was answered.
	KeySecurityWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	// KeyLifecycleProblem and NotDelegated answer the refusals every key
	// route shares; false means err is not one of them.
	KeyLifecycleProblem(w http.ResponseWriter, r *http.Request, err error) bool
	NotDelegated(w http.ResponseWriter, err error) bool
	// KeyTeamAction and KeyTeamFeature say whether the session may take a
	// key action, or use a key feature, in a team.
	KeyTeamAction(r *http.Request, team, action string) bool
	KeyTeamFeature(r *http.Request, team, feature string) bool
	// GatewayToolScopesRefused are the scopes a key may not hold for the
	// session to rotate it, now or on a schedule: a key that holds a scope
	// only a global administrator grants (mcp:management, mcp:artifacts)
	// acts as its owner on the gateway's own tools, so only one rotates it.
	// The store refuses them after the session's reach
	// (store.GatewayToolScopeError); none for that administrator.
	GatewayToolScopesRefused(r *http.Request) []string
}

type KeyRotationRoute struct {
	Pattern string
	Handler func(KeyRotationHost) http.HandlerFunc
}

var KeyRotationRoutes []KeyRotationRoute

// OrganizationAdminHost is what the management of organizations and of
// their plan needs from the gateway beyond the organization facet.
type OrganizationAdminHost interface {
	OrganizationHost
	OrganizationAdmins(c *config.Config) bool
	// SessionTeams are the teams the caller's session is scoped to.
	SessionTeams(r *http.Request) []string
	// OrganizationBudgets is an organization admin's view of the quota and
	// rate policies whose subject belongs to its organization.
	OrganizationBudgets(ctx context.Context, c *config.Config, org string, quotas []config.QuotaPolicy, quotaVersion int64, fingerprint string) (map[string]any, error)
	// EntitlementsEnabled runs the checks of plan entitlement management;
	// false means the response is already written.
	EntitlementsEnabled(w http.ResponseWriter, r *http.Request, write bool) bool
	// DecodeEntitlementResource reads an entitlement mutation and returns
	// its raw body once its members are the expected ones.
	DecodeEntitlementResource(w http.ResponseWriter, r *http.Request, member string, allowed map[string]bool, revert bool) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
}

type OrganizationAdminRoute struct {
	Pattern string
	Handler func(OrganizationAdminHost) http.HandlerFunc
}

var OrganizationAdminRoutes []OrganizationAdminRoute

// AuditExplorerHost is what the audit explorer and its export need from
// the gateway: the session's organization and the console's shared request
// parsing.
type AuditExplorerHost interface {
	Host
	// SessionOrganization is the organization an organization admin's
	// session is bound to; empty for a global session.
	SessionOrganization(r *http.Request) string
	FailAs(w http.ResponseWriter, r *http.Request, event string, status int, code, message string, err error)
	// AdminRange reads the from and to of a console read, within 90 days.
	AdminRange(r *http.Request) (from, to time.Time, err error)
	ValidRequestID(id string) bool
	// CSVCell makes a value safe to open in a spreadsheet.
	CSVCell(v string) string
}

type AuditExplorerRoute struct {
	Pattern string
	Handler func(AuditExplorerHost) http.HandlerFunc
}

var AuditExplorerRoutes []AuditExplorerRoute

// PromptDelegationHost is what the management of prompt delegations needs
// from the gateway: the YAML base, the control version and its refresh, and
// the licence view of the policy.
type PromptDelegationHost interface {
	Host
	// Base is the configuration as YAML declares it, before console overrides.
	Base() *config.Config
	RefreshPromptControl(ctx context.Context) error
	ControlVersion(c *config.Config) (int64, error)
	EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	DecodeJSONBytes(w http.ResponseWriter, raw []byte, out any) bool
	AdminJSON(w http.ResponseWriter, value any)
	// PromptDelegationCapabilities says which policy changes the current
	// licence leaves open.
	PromptDelegationCapabilities(c *config.Config, adoptRequiresPublish bool) map[string]bool
}

type PromptDelegationRoute struct {
	Pattern string
	Handler func(PromptDelegationHost) http.HandlerFunc
}

var PromptDelegationRoutes []PromptDelegationRoute

// ReplaySent is the sent view of a captured request, as a replay resends
// it. Kept is false when the record keeps no sent view; MediaApart when its
// body cannot be rebuilt (images or audio kept apart from it).
type ReplaySent struct {
	Kept, Truncated, MediaApart bool
	// Redacted is set when the stored content redaction wrote a marker
	// into the record: what it keeps is not what was sent.
	Redacted bool
	Dialect  string
	Body     []byte
}

// ReplayResult is what the gateway answered a replay.
type ReplayResult struct {
	Status int
	Header http.Header
	Body   []byte
}

// ReplayHost is what request replay (request_replay) uses on top of Host.
type ReplayHost interface {
	Host
	// TracingOn says whether trace storage is on.
	TracingOn(c *config.Config) bool
	ValidRequestID(id string) bool
	ConsoleActor(r *http.Request) string
	// ReplayPermitted says whether the session may replay: a person's
	// console session with requests:replay, never the shared token or a
	// scoped customer credential.
	ReplayPermitted(r *http.Request) bool
	// SentContentTeams are the teams whose sent view the session reads;
	// ok is false when the response is already written.
	SentContentTeams(w http.ResponseWriter, r *http.Request) (all bool, teams []string, ok bool)
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	KeyTeamFeature(r *http.Request, team, feature string) bool
	// SessionTeamAllowed says whether the session may act in the team;
	// false means the response is already written.
	SessionTeamAllowed(w http.ResponseWriter, r *http.Request, team string) bool
	// ReplaySent reveals a record's sent view, audited as a replay; ok is
	// false when the response is already written, found when the record
	// is not the reader's or is gone.
	ReplaySent(w http.ResponseWriter, r *http.Request, all bool, teams []string, captureID string) (sent ReplaySent, found, ok bool)
	// ReplayDispatch sends the body to the route as the operator's own
	// new request in the team, linked to the original.
	ReplayDispatch(base context.Context, r *http.Request, team, original, route string, body []byte) (ReplayResult, error)
	RecordedOrganization(ctx context.Context, team string) (string, error)
	// AnswerText is the text of an answer of the operation.
	AnswerText(operation string, body []byte) string
	// MCPReplayDispatch runs a captured MCP operation (mcp_request_replay)
	// through the MCP execution path as the operator's own new request in
	// the team, linked to the original.
	MCPReplayDispatch(base context.Context, r *http.Request, team, original string, op MCPReplayOperation) (ReplayResult, error)
}

// MCPReplayOperation is the sent view of a captured MCP operation (dialect
// mcp): the server, the method and what was sent with it. Annotations are
// the called tool's, as the server listed it then; a call that never
// reached the listing records none.
type MCPReplayOperation struct {
	Server      string           `json:"server"`
	Method      string           `json:"method"`
	Tool        string           `json:"name,omitempty"`
	Arguments   json.RawMessage  `json:"arguments,omitempty"`
	URI         string           `json:"uri,omitempty"`
	Annotations *mcpclient.Hints `json:"annotations,omitempty"`
	// OmittedBytes names the arguments the record keeps only the size of,
	// in UTF-8 bytes: the page an artifact_publish carries, which the
	// record never holds. A call with one is never replayed.
	OmittedBytes map[string]int `json:"omitted_bytes,omitempty"`
}

// MCPReplayCheck is what a replayed tool call is checked against before
// it is sent: the tool's annotations recorded with the call, as the server
// lists it now and, for a console-managed server (Reviewed), as the
// snapshot its review approved pins them (Approved; nil when that snapshot
// does not list the tool).
type MCPReplayCheck struct {
	Captured, Live mcpclient.Hints
	Reviewed       bool
	Approved       *mcpclient.Hints
}

// MCPReplayRefusal says why a replayed tool call may not be sent, or
// empty when it may. Set by ee/requestreplay; nil refuses every one.
var MCPReplayRefusal func(MCPReplayCheck) string

// MCPReplayFlag names the flag of replay of MCP operations. Set by
// ee/requestreplay; empty means the feature is not in the build, and no
// MCP operation is captured for it nor annotation read.
var MCPReplayFlag string

// ReplayRoute is one request replay route.
type ReplayRoute struct {
	Pattern string
	Handler func(ReplayHost) http.HandlerFunc
}

// ReplayRoutes are set by ee/requestreplay.
var ReplayRoutes []ReplayRoute

// TraceReplays lists the replay links of a trace's requests for a reader
// of the trace. Set by ee/requestreplay.
var TraceReplays func(h ReplayHost, r *http.Request, spans []store.SpanRow) []store.RequestReplay

// MCPAuditOpenAfter is when a dispatched MCP execution record that was
// never closed reads as uncertain; it exceeds the 30-second operation bound.
const MCPAuditOpenAfter = time.Minute

// MCPExecutionStart is an authorized MCP operation about to run.
type MCPExecutionStart struct {
	Key    *config.Key
	Server *config.MCPExecutionServer
	// Operation is the MCP method the record names: tools/list, tools/call
	// (of Tool, with ArgumentsBytes), or the resources/list and
	// resources/read of MCP Apps.
	Operation      string
	Tool           string
	ArgumentsBytes int
	// Surface, SessionID and ProtocolVersion describe the client surface.
	Surface, SessionID, ProtocolVersion string
	TraceID                             string
}

// MCPExecutionRecord is the open record of one MCP operation
// (mcp_execution_audit).
type MCPExecutionRecord interface {
	SetUpstreamProtocol(version string)
	SetCredential(source string)
	SetSubject(issuer, subject string)
	SetToolError(isError bool)
	// Dispatch records that the call is about to be sent; on an error the
	// call must not be sent.
	Dispatch(ctx context.Context, schemaSHA256 string) error
	// Finish closes the record from what the operation answered: its
	// status, the size of its body and its problem code.
	Finish(ctx context.Context, status, bytes int, code string)
}

// MCPAuditHost is what the MCP execution trail uses on top of Host.
type MCPAuditHost interface {
	Host
	Base() *config.Config
}

// MCPAuditRoute is one MCP execution trail route.
type MCPAuditRoute struct {
	Pattern string
	Handler func(MCPAuditHost) http.HandlerFunc
}

// MCPAuditRoutes are set by ee/mcpaudit.
var MCPAuditRoutes []MCPAuditRoute

// BeginMCPExecution opens the record of an authorized MCP operation; ok is
// false when it already answered (a refused duplicate, or an unavailable
// required trail), and the record is nil when the trail is optional and
// unavailable. Set by ee/mcpaudit.
var BeginMCPExecution func(h MCPAuditHost, w http.ResponseWriter, r *http.Request, start MCPExecutionStart) (rec MCPExecutionRecord, ok bool)

// AdaptiveDecision is one recorded adaptive routing decision.
type AdaptiveDecision struct {
	At       time.Time `json:"at"`
	Target   int       `json:"target"`
	Reason   string    `json:"reason"`
	Eligible int       `json:"eligible"`
	Cooling  int       `json:"cooling"`
}

// AdaptiveTargetStatus and AdaptiveAliasStatus are the process-local view
// of adaptive routing (routing status).
type AdaptiveTargetStatus struct {
	Index              int        `json:"index"`
	ProviderID         string     `json:"provider_id"`
	ModelID            string     `json:"model_id"`
	Outcomes           int        `json:"outcomes"`
	Failures           int        `json:"failures"`
	FailureShare       float64    `json:"failure_share"`
	ConsecutiveFails   int        `json:"consecutive_failures"`
	CoolingUntil       *time.Time `json:"cooling_until"`
	KeysExhausted      bool       `json:"keys_exhausted"`
	InFlight           int64      `json:"in_flight"`
	HeaderLatencyMS    *float64   `json:"header_latency_ms"`
	Selected           uint64     `json:"selected"`
	RecoveryTrialUntil *time.Time `json:"recovery_trial_until"`
}
type AdaptiveAliasStatus struct {
	Alias            string                 `json:"alias"`
	History          int                    `json:"history"`
	FailureThreshold int                    `json:"failure_threshold"`
	Cooldown         string                 `json:"cooldown"`
	Decisions        uint64                 `json:"decisions"`
	Targets          []AdaptiveTargetStatus `json:"targets"`
	Recent           []AdaptiveDecision     `json:"recent_decisions"`
}

// AdaptiveHost is what adaptive routing reads of the gateway.
type AdaptiveHost interface {
	// Running is the configuration snapshot being served.
	Running() *config.Config
	// LatencyAlias is the configured alias of a (possibly narrowed) model
	// and the position of each of its targets in the alias.
	LatencyAlias(c *config.Config, model *config.Model) (*config.Model, []int)
	LatencySignature(c *config.Config, m *config.Model) [32]byte
	ProviderByID(c *config.Config, id string) *config.Provider
	// DestinationInFlight is the requests in flight to the target's
	// destination on this replica and, shared, on the others.
	DestinationInFlight(c *config.Config, target config.Target, p *config.Provider) (local, remote int64)
	ProviderCredentialsExhausted(c *config.Config, providerID string, now time.Time) bool
	// AttemptNotSent says whether the error is a refusal before send.
	AttemptNotSent(err error) bool
	// AdaptiveApplies is the gate of adaptive routing for an alias and a
	// capability (adaptive_routing, adaptive_routing_native).
	AdaptiveApplies(c *config.Config, m *config.Model, capability string) bool
	// AttemptFailure classifies an attempt for health: whether it counts
	// and whether it counts against the target.
	AttemptFailure(response *http.Response, err error, pooled bool) (counted, failure bool)
}

// AdaptiveRouter is the adaptive routing state of one gateway process
// (adaptive_routing). The callers check that the feature may apply.
type AdaptiveRouter interface {
	// Order reorders original (indexes into model.Targets) by health.
	Order(h AdaptiveHost, c *config.Config, model *config.Model, capability string, original []int) []int
	// Start runs immediately before a real forward; the returned function
	// records the attempt's outcome once.
	Start(h AdaptiveHost, ctx context.Context, c *config.Config, model *config.Model, capability string, target int) func(*http.Response, error)
	// Cooling reports whether the target is demoted right now.
	Cooling(h AdaptiveHost, c *config.Config, model *config.Model, capability string, index int) bool
	Statuses(h AdaptiveHost, c *config.Config) []AdaptiveAliasStatus
	// SetClock replaces the router's clock (tests).
	SetClock(now func() time.Time)
}

// NewAdaptiveRouter is set by ee/adaptiverouting.
var NewAdaptiveRouter func() AdaptiveRouter

// SharedCacheScope is the tenant prefix of a chat cache key shared beyond
// its own scope (chat_cache_cross_tenant): by the organization, or by every
// tenant. It is nil when the policy's share does not apply. Set by
// ee/cachesharing.
var SharedCacheScope func(share, organization string) []string

// ErrTraceLatencyOff says a monitor watches trace latency while
// trace_latency_monitors is off, or not in its team's plan.
var ErrTraceLatencyOff = errors.New("the monitor watches trace latency and trace_latency_monitors is off")

// TraceLatencyStep is one step of an average-latency monitor: its traces
// and the sum of their durations, in microseconds.
type TraceLatencyStep struct{ Traces, DurationUS int64 }

// TraceLatencyHost is what the average-latency monitor
// (trace_latency_monitors) reads of the gateway.
type TraceLatencyHost interface {
	// TeamsWithPlanFeature are the teams whose plan has the feature on.
	TeamsWithPlanFeature(ctx context.Context, c *config.Config, flag string, teams []string) ([]string, error)
	// MonitorTraceBuckets reads the traces the monitor watches, per step:
	// its query resolved over traces for its team, from the span engine.
	MonitorTraceBuckets(ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) (buckets []store.TraceBucket, readStore string, err error)
}

var (
	// TraceLatencySteps reads the per-step counts of an average-latency
	// monitor over [from, to), keyed by the step's Unix time. Set by
	// ee/latencymonitors.
	TraceLatencySteps func(h TraceLatencyHost, ctx context.Context, c *config.Config, m config.AppliedMonitor, from, to time.Time) (steps map[int64]TraceLatencyStep, readStore string, err error)
	// TraceLatencyValue is the value of a window of an average-latency
	// monitor, in milliseconds; nil when the window has no trace. Set by
	// ee/latencymonitors.
	TraceLatencyValue func(durationUS, traces int64) *float64
)

// PromptEntry is one prompt of a registry listing.
type PromptEntry struct {
	store.PromptState
	Actions     *store.PromptActions `json:"actions,omitempty"`
	Source      string               `json:"source"`
	Declared    bool                 `json:"declared"`
	BaseChanged bool                 `json:"base_changed"`
	// Requests7d counts the requests of the last seven days that recorded
	// the prompt (prompt_tracking), for a reader of analytics.
	Requests7d *int64 `json:"requests_7d,omitempty"`
}

// ScopedPromptsHost is what team-scoped prompt reading and delegated prompt
// authoring (prompt_scoped_read, prompt_scoped_write, prompt_scoped_publish,
// prompt_entitlements) use on top of PromptsHost.
type ScopedPromptsHost interface {
	PromptsHost
	Base() *config.Config
	SessionTeams(r *http.Request) []string
	ControlVersion(c *config.Config) (int64, error)
	RefreshPromptControl(ctx context.Context) error
	EntitlementWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc, bool)
	// PinRequestConfig makes c the configuration the rest of the request
	// reads, under ctx.
	PinRequestConfig(r *http.Request, ctx context.Context, c *config.Config)
}

// Set by ee/promptscoped.
var (
	// ScopedPromptEntries lists the registry as the teams see it.
	ScopedPromptEntries func(h ScopedPromptsHost, ctx context.Context, r *http.Request, teams []string) ([]PromptEntry, error)
	// ScopedPromptDetail answers a prompt, or one of its revisions, to a
	// team role.
	ScopedPromptDetail func(h ScopedPromptsHost, w http.ResponseWriter, r *http.Request, ctx context.Context, id string, revision int, historical bool)
	// ScopedPromptHistory answers the revisions of a prompt to a team role.
	ScopedPromptHistory func(h ScopedPromptsHost, w http.ResponseWriter, r *http.Request, ctx context.Context, id string)
	// PromptAccess is what the session's teams delegate to it; the caller
	// checked the flag and the role.
	PromptAccess func(h ScopedPromptsHost, ctx context.Context, r *http.Request) (store.PromptDelegatedAccess, error)
	// ScopedPromptWriteContext is the context of a team role's prompt
	// write, under budget; false means the response is already written.
	ScopedPromptWriteContext func(h ScopedPromptsHost, w http.ResponseWriter, r *http.Request, budget context.Context, cancelBudget context.CancelFunc) (context.Context, context.CancelFunc, bool)
)

// TeamConsoleHost is what the team console roles (team_admin_console,
// team_scoped_console, membership_roles) use on top of Host.
type TeamConsoleHost interface {
	Host
	SessionTeams(r *http.Request) []string
	IdentityRepository() identityrepo.Repository
	// BaseTeamPolicy is the team's policy as the configuration declares it.
	BaseTeamPolicy(c *config.Config, team string) *config.TeamPolicy
}

// Set by ee/teamconsole.
var (
	// MembershipRoles validates the explicit per-team roles of a user
	// write (membership_roles) and returns the role of each team.
	MembershipRoles func(role string, teamIDs []string, memberships []store.Membership) (roles map[string]string, ok bool)
	// TeamAdminModels lists the models a team administrator sees in its
	// configuration view (team_admin_console); false means the response
	// is already written.
	TeamAdminModels func(h TeamConsoleHost, w http.ResponseWriter, r *http.Request, base *config.Config) (models []map[string]any, ok bool)
)

// RevalueAccessPolicies attach optional role policies to the transaction's
// live authorization checks. Without the modules, builtin roles apply.
var RevalueAccessPolicies []func(*config.Config, *store.RevalueAccess)

// EvalInvalidInput is a validation failure of an evaluation route, written
// for the client as it is. Any other error of a check is a storage failure,
// whose text must never reach the client.
type EvalInvalidInput struct{ Msg string }

func (e EvalInvalidInput) Error() string { return e.Msg }

// EvalScope is the teams an evals session reads or writes: every team, or
// the listed ones.
type EvalScope struct {
	All   bool
	Teams []string
}

// EvalCoreHost is what the evaluation modules need from the gateway
// itself: its session and key checks, its problem bodies, the flags.
type EvalCoreHost interface {
	Host
	// EvalReady runs the checks of an evals console route (the evals flag,
	// storage, the session) and returns the session's scope; false means
	// the response is already written.
	EvalReady(w http.ResponseWriter, r *http.Request, write bool) (EvalScope, bool)
	// EvalWritableTeam checks that the scope may write objects of an
	// existing team; false means the response is already written.
	EvalWritableTeam(w http.ResponseWriter, scope EvalScope, team string) bool
	// EvalKey authenticates a team's key with a scope on the public evals
	// API; nil means the response is already written.
	EvalKey(w http.ResponseWriter, r *http.Request, scope string) *config.Key
	EvalProblem(w http.ResponseWriter, r *http.Request, err error)
	// InputProblem answers the error of an input check: an EvalInvalidInput
	// with its own message, anything else as EvalProblem.
	InputProblem(w http.ResponseWriter, r *http.Request, err error, status int, code string)
	// DecodeEvalBody decodes one strict JSON object of at most limit bytes.
	DecodeEvalBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool
	// NewEvalID is a new object ID with a prefix.
	NewEvalID(prefix string) string
	ValidEvalName(name string, max int) bool
	ValidDatasetItemID(id string) bool
	ValidEvaluatorID(id string) bool
	// RecordedOrganization is the organization a team's rows are recorded in.
	RecordedOrganization(ctx context.Context, team string) (string, error)
	// AgentEvaluationsOn says whether agent evaluations and what they
	// require are enabled.
	AgentEvaluationsOn(c *config.Config) bool
	KeyTeamFeature(r *http.Request, team, feature string) bool
	ConsoleActor(r *http.Request) string
	// SessionPermissions are the permissions the session holds.
	SessionPermissions(r *http.Request) []string
	ExperimentTracesOn(c *config.Config) bool
	BoundText(v string, max int) string
}

// EvalHost is what the evaluation modules built on ee/evals (agent
// evaluations, regression suites, alias evaluators) are handed: the core's
// share and what ee/evals itself answers.
type EvalHost interface {
	EvalCoreHost
	// PublicRunMaxItems is the item limit of a run of the public API.
	PublicRunMaxItems() int
	// TeamExperimentTraces and SessionExperimentTraces say whether a
	// team's runs are traced, for a key and for a console session.
	TeamExperimentTraces(ctx context.Context, team string) bool
	SessionExperimentTraces(r *http.Request, team string) bool
	// TeamFeatureOn is the tenant flag rule for one team outside a console
	// read: the flag, its licence class and the team's plan.
	TeamFeatureOn(ctx context.Context, c *config.Config, flag, team string) bool
	// EvaluatorSnapshot validates an evaluator and returns it as a run's
	// snapshot keeps it, and whether it has pass criteria.
	EvaluatorSnapshot(c *config.Config, ev store.EvalEvaluator) (snapshot json.RawMessage, hasPass bool, err error)
	// BooleanJudgeSnapshot is the snapshot of a judge that is not stored
	// as an evaluator: a boolean output, passing on true.
	BooleanJudgeSnapshot(ev store.EvalEvaluator) json.RawMessage
	// RunItemScoreID is the ID of the result a run's evaluator writes for
	// one of its items.
	RunItemScoreID(run store.EvalRun, itemID, evaluatorID string) string
	// DatasetItemOf is the dataset item of a run item (a trial of it).
	DatasetItemOf(runItem string) string
	// TeamPromptRevision resolves a team's prompt to the revision a run
	// would use.
	TeamPromptRevision(ctx context.Context, c *config.Config, team, id string, revision int) (int, error)
	// StartRun hands a created run to the run workers.
	StartRun(id string)
}

// Regression suites (regression_suites), set by ee/regressionsuites. Nil:
// the suites are not in the build, and a run of one cannot be executed.
var (
	// SuiteRunJudges reads a suite run's snapshot and returns, per run
	// item, the IDs of the run's evaluators that judge it.
	SuiteRunJudges func(ctx context.Context, h EvalHost, runID string) (func(runItem string) map[string]bool, error)
	// SuiteRunVerdict is the verdict of a suite run (passed, failed,
	// error, running).
	SuiteRunVerdict func(ctx context.Context, h EvalHost, run store.EvalRun) (string, error)
)

// EvalRoute is a route of an evaluation module, on the console or on the
// public API.
type EvalRoute struct {
	Pattern string
	Handler func(EvalHost) http.HandlerFunc
}

var EvalRoutes []EvalRoute

// RouteExperimentHost is what route experiments need beyond the evals
// facet: the trace explorer's statistics, the evaluator's results from
// both result engines, the plan rules and the canary rollback.
type RouteExperimentHost interface {
	EvalCoreHost
	// Base is the configuration as YAML declares it, before console overrides.
	Base() *config.Config
	DecodeCanonical(w http.ResponseWriter, r *http.Request, dst any, allowed map[string]map[string]bool) bool
	ExplorerStats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error)
	// ExplorerFailure answers the error of an explorer read.
	ExplorerFailure(w http.ResponseWriter, r *http.Request, err error)
	// EvaluationTraceIDs is the traces with a matching evaluation result,
	// from the database and, with an analytics store, from its copy.
	EvaluationTraceIDs(ctx context.Context, f store.EvaluationTraceFilter) ([]string, error)
	// TeamsWithPlanFeature is the teams whose plan includes a feature.
	TeamsWithPlanFeature(ctx context.Context, c *config.Config, flag string, teams []string) ([]string, error)
	// ScopeWithFeature is the part of a session's scope whose plans
	// include a feature.
	ScopeWithFeature(r *http.Request, scope []string, feature string) []string
	// RollBackCanary trips an alias's canary for a reason other than its
	// error rate and writes the rollback for every replica; false means it
	// did not start (no canary state, or a rollback already being
	// written). started runs before the write; done receives what was
	// written ("stored" when every replica follows it).
	RollBackCanary(c *config.Config, m *config.Model, reason string, now time.Time, started func(), done func(state string)) bool
}

type RouteExperimentRoute struct {
	Pattern string
	Handler func(RouteExperimentHost) http.HandlerFunc
}

var RouteExperimentRoutes []RouteExperimentRoute

// WatchRouteExperiments judges every running guarded route experiment
// once. Set by ee/routeexperiments; nil: the watcher does nothing.
var WatchRouteExperiments func(ctx context.Context, h RouteExperimentHost, c *config.Config, now time.Time)

// SimulationConfig is a run's agent simulation (agent_simulation), kept in
// the run's metadata.
type SimulationConfig struct {
	UserModel  string `json:"user_model"`
	UserPrompt string `json:"user_prompt,omitempty"`
	MaxTurns   int    `json:"max_turns"`
	// Temperature and Seed are sent with every simulated-user call and kept
	// with the run, so a rerun asks the simulator the same way.
	Temperature *float64 `json:"temperature,omitempty"`
	Seed        *int64   `json:"seed,omitempty"`
	// MaxCostUSD is the run's spend ceiling: once the valued cost of its
	// calls (both sides and the judges) reaches it, no conversation takes
	// another turn and the remaining items fail. 0 is no ceiling.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
	// Concurrency is how many conversations run at once (1-4, default 2).
	Concurrency int `json:"concurrency,omitempty"`
}

// SimulationHost is what agent simulation needs from the run executor: the
// gateway's own model calls, the run's agent endpoint and the spend of the
// run's calls in this process.
type SimulationHost interface {
	EvalHost
	// InternalCall sends a request through the gateway as caller; headers
	// are name, value pairs.
	InternalCall(ctx context.Context, method, path string, body []byte, caller *config.Key, requestID string, headers ...string) (status int, header http.Header, response []byte)
	// RunMessages renders a run's prompt for an item's input.
	RunMessages(prompt *config.PromptDefinition, input json.RawMessage) ([]map[string]string, error)
	// ChatContent reads the answer and the tokens of a chat completion;
	// ProblemCode the code of a problem body.
	ChatContent(body []byte) (content string, inputTokens, outputTokens int64)
	ProblemCode(body []byte) string
	// EvalCustomerMaxOutputTokens bounds the output of a customer's run.
	EvalCustomerMaxOutputTokens() int
	// AddSimulationSpend counts one call's valued cost on the run in this
	// process; SimulationSpent is their sum.
	AddSimulationSpend(ctx context.Context, amount string)
	SimulationSpent(ctx context.Context) float64
	// SimulationRemote says whether the agent under test is the team's
	// endpoint; RemoteAgentAnswer posts one item to it and reads that
	// item's output (found) or its error.
	SimulationRemote(ctx context.Context) bool
	RemoteAgentAnswer(ctx context.Context, run store.EvalRun, item store.EvalRunItem) (output string, found bool, itemError string, err error)
}

// SimulationHooks is agent simulation as the evals core calls it.
type SimulationHooks struct {
	// SessionAllowed says whether the session may start a simulation for
	// the team.
	SessionAllowed func(h SimulationHost, r *http.Request, team string) bool
	// Check validates a run's simulation and its scenarios at creation,
	// filling the defaults.
	Check func(c *config.Config, in *SimulationConfig, items []store.EvalDatasetItem) error
	// Ends counts a run's conversations by how they ended.
	Ends func(items []store.EvalRunItem) map[string]int
	// Converse runs one scenario and fills the item's result; it returns
	// the judges' input and whether the conversation could be held.
	Converse func(ctx, itemCtx context.Context, h SimulationHost, run store.EvalRun, prompt *config.PromptDefinition, sim *SimulationConfig, caller *config.Key, item store.EvalRunItem, requestID string, result *store.EvalRunItem) (json.RawMessage, bool)
}

// Simulation is set by ee/agentsimulation. Nil: agent simulation is not in
// the build, and no run can be one.
var Simulation *SimulationHooks

// ReviewHost is what the review modules need from the review queues, which
// still live in the gateway: the review session and its team rules, the
// results of both engines and the agreement figures.
type ReviewHost interface {
	EvalHost
	// ReviewSession runs the checks of a review route (the evals flag,
	// storage, the session); false means the response is already written.
	ReviewSession(w http.ResponseWriter, r *http.Request, write bool) bool
	// ReviewCovers says whether the session reviews a team, or administers
	// its reviews.
	ReviewCovers(r *http.Request, team string, administer bool) bool
	// ReviewOn says whether multi-annotator review is on for a team.
	ReviewOn(ctx context.Context, c *config.Config, team string) bool
	// EvaluationValueRows reads the counted results of one name of a team
	// within [from, to), from both engines when the analytics store holds
	// evaluation results; over says the period holds more than a figure
	// reads.
	EvaluationValueRows(ctx context.Context, team, name string, from, to time.Time) (rows []store.EvalScore, over bool, err error)
	// AgreementOf is the agreement figures of a set of result pairs.
	AgreementOf(pairs [][2]store.EvalScore) map[string]any
	// ResultProblem answers the error of a result read.
	ResultProblem(w http.ResponseWriter, r *http.Request, err error)
}

type ReviewRoute struct {
	Pattern string
	Handler func(ReviewHost) http.HandlerFunc
}

var ReviewRoutes []ReviewRoute

// EvalCommentsHost is what the comment threads of the evals need beyond
// the evals facet.
type EvalCommentsHost interface {
	EvalHost
	// EvalNamedScope is the read scope for one team named by the request;
	// false means the session may not name it.
	EvalNamedScope(r *http.Request, scope EvalScope, team string) ([]string, bool)
	// CheckEvalTarget checks that a score target exists for a team.
	CheckEvalTarget(ctx context.Context, team, targetType, targetID string) error
	// PromptTeam is the team of a prompt the session sees in the registry:
	// the prompt of the ID and, when team is given, of that team.
	PromptTeam(ctx context.Context, r *http.Request, id, team string) (string, error)
	// ConsoleRoleHolds says whether a console role is enabled and holds a
	// permission.
	ConsoleRoleHolds(c *config.Config, role, permission string) bool
	ValidIdentityID(id string) bool
}

type EvalCommentsRoute struct {
	Pattern string
	Handler func(EvalCommentsHost) http.HandlerFunc
}

var EvalCommentsRoutes []EvalCommentsRoute

// EvaluationMetricsHost is what the evaluation series need from the
// gateway: the series themselves and the bound on a model label.
type EvaluationMetricsHost interface {
	Host
	// EvaluationSeries is the evaluation series of this gateway.
	EvaluationSeries() *telemetry.EvaluationMetrics
	// MetricModel is a model as a metric label: a configured alias, or
	// the bounded name for anything else.
	MetricModel(c *config.Config, id string) string
	EvaluationMetricsOn(c *config.Config) bool
}

// Evaluation metrics (evaluation_metrics), set by ee/evaluationmetrics.
// Nil: no result is counted and the series are not written.
var (
	// ObserveEvaluationResult counts a newly written result.
	ObserveEvaluationResult func(ctx context.Context, h EvaluationMetricsHost, r store.EvalScore)
	// WriteEvaluationMetrics renders the series in the exposition format.
	WriteEvaluationMetrics func(ctx context.Context, h EvaluationMetricsHost, w io.Writer, c *config.Config)
)

// AlertSignal is an alert a feature raises through the alert rules, as the
// gateway's own AlertSignal reads it.
type AlertSignal struct {
	Source, MonitorID, Name string
	TeamID, OrganizationID  string
	Group, GroupPrefix      string
	Severity, Title         string
	Detail                  map[string]any
	Channels                []string
}

// ErrAlertRulesDisabled is the answer of RaiseAlertSignal when the alert
// rules are off.
var ErrAlertRulesDisabled = errors.New("alert rules are disabled")

// TopicsSession is a console session as Topics reads it: who it is, the
// permissions it holds and the teams it reads and administers.
type TopicsSession struct {
	UserID, Role, OrganizationID string
	TeamIDs                      []string
	// Global is a gateway-wide role; OrganizationReads an organization
	// administrator reading its organization on this route.
	Global, OrganizationReads bool
	Permissions               map[string]bool
	// ReaderScope is the reader scope of recorded rows (nil: the teams).
	ReaderScope []string
	// AdminTeams are the teams the session administers.
	AdminTeams []string
}

// TopicsHost is what Topics (topics, topics_findings, topics_custom_facets)
// needs from the gateway: the session as Topics reads it, the gateway's own
// model calls, the trace explorer and the span engines, the captured
// content a model may read, the alert rules and the evaluators that wait
// on a topic.
type TopicsHost interface {
	Host
	// Base is the configuration as YAML declares it, before console overrides.
	Base() *config.Config
	LicenseAvailable(c *config.Config, feature string) bool
	ValidIdentityID(id string) bool
	ReadAdminJSON(w http.ResponseWriter, r *http.Request, maxBytes int64) ([]byte, bool)
	// TopicsSession is the session of r for c.
	TopicsSession(c *config.Config, r *http.Request) TopicsSession
	// EvalCostVisible says whether the session of r sees cost figures.
	EvalCostVisible(r *http.Request) bool
	// ContentSentReader says of which teams the session of r reads the
	// sent view of captured content.
	ContentSentReader(c *config.Config, r *http.Request) (func(team string) bool, error)
	// InternalCall sends a request through the gateway as caller.
	InternalCall(ctx context.Context, method, path string, body []byte, caller *config.Key, requestID string, headers ...string) (status int, header http.Header, response []byte)
	// HelperContext marks ctx as a helper call of kind under parent.
	HelperContext(ctx context.Context, kind, parent string) context.Context
	ChatContent(body []byte) (content string, inputTokens, outputTokens int64)
	ProblemCode(body []byte) string
	// WorkOwner names this replica on a lease; Idle says the gateway is
	// stopping or stopped by a panic, so a worker does nothing.
	WorkOwner() string
	Idle() bool
	// LogWorkerPanic logs a recovered panic of a background goroutine.
	LogWorkerPanic(name string, p any)
	ExplorerStats(ctx context.Context, q store.TraceQuery) (store.TraceStats, error)
	ExplorerTraces(ctx context.Context, q store.TraceQuery) ([]store.TraceListRow, error)
	ExplorerSpans(ctx context.Context, q store.TraceQuery) ([]store.SpanRow, error)
	// EngineSpans is the analytics store's span engine; EngineSpansFor the
	// one that holds the rows of teams. CopyReadError marks a failed read
	// of the copy.
	EngineSpans() (clickhousestore.SpanSink, error)
	EngineSpansFor(ctx context.Context, teams []string) (clickhousestore.SpanSink, error)
	CopyReadError(err error) error
	RaiseAlertSignal(ctx context.Context, sig AlertSignal) (store.Alert, error)
	ResolveAlertSignal(ctx context.Context, sig AlertSignal, firing []string) error
	// QueueTopicEvaluators queues the evaluators that wait on a topic for
	// a unit a live map just assigned.
	QueueTopicEvaluators(ctx context.Context, m store.TopicMap, team, unitID string)
	// DatasetItemsFromCaptures serves the import of captured requests into
	// a dataset.
	DatasetItemsFromCaptures(w http.ResponseWriter, r *http.Request)
	// CaptureSentView opens a captured record and returns the sent view of
	// its input, and its output.
	CaptureSentView(c store.Capture) (input json.RawMessage, output string, err error)
	// SealTopicSummary and OpenTopicSummary encrypt and decrypt a summary's
	// text under the content keys; ErrContentKeyMissing is the answer when
	// no key opens a row.
	SealTopicSummary(kek config.ContentKey, r *store.TopicSummary, text string) error
	OpenTopicSummary(keys []config.ContentKey, r store.TopicSummary) (string, error)
	ErrContentKeyMissing() error
	// CountTopicUnits counts assigned units on the topic series.
	CountTopicUnits(facet, topic, origin string, n int)
	// Sampled is the deterministic sample of an ID; JobBackoff the wait
	// before a job's next attempt.
	Sampled(id, salt string, rate float64) bool
	JobBackoff(attempts int) time.Duration
	// ManualPrice is the manual price of an alias's first target.
	ManualPrice(c *config.Config, alias string) (input, output float64, ok bool)
}

// TopicsRoute is a route Topics serves under /api/admin.
type TopicsRoute struct {
	Pattern string
	Handler func(TopicsHost) http.HandlerFunc
}

var TopicsRoutes []TopicsRoute

// TopicsHooks is Topics as the core calls it.
type TopicsHooks struct {
	// Worker runs the Topics worker until ctx ends.
	Worker func(ctx context.Context, h TopicsHost)
	// ReadVisibility is what a session reads of Topics.
	ReadVisibility func(h TopicsHost, c *config.Config, session TopicsSession) store.TopicVisibility
	// ResolveTerm turns a topic term of the query language into the set an
	// engine reads, among the maps v sees.
	ResolveTerm func(ctx context.Context, h TopicsHost, t querylang.TopicTerm, v store.TopicVisibility) (*querylang.Expr, error)
	// UnitFacts are a unit's topics by facet, in every live map of its
	// team and of its organization.
	UnitFacts func(ctx context.Context, h TopicsHost, m store.TopicMap, team, unitID string) (map[string]querylang.UnitTopics, error)
}

// Topics is set by ee/topicsapi. Nil: Topics are not in the build; no
// route is served, the worker does nothing and a topic term names nothing.
var Topics *TopicsHooks

// ExternalAuthorizationInput is everything the external authorization
// service is told about a request (external_authorization): who asks and
// for which kind of operation. It is typed and holds no content: no prompt,
// body, header, credential, client address or model answer. What a client
// chose in it is bounded and already admitted: the request ID it sent (when
// it sent a valid one) and its usage tags.
type ExternalAuthorizationInput struct {
	RequestID    string `json:"request_id"`
	KeyID        string `json:"key_id"`
	KeyKind      string `json:"key_kind"`
	Principal    string `json:"principal"`
	Team         string `json:"team"`
	Organization string `json:"organization"`
	// Operation is the gateway's name for the request when it is counted:
	// an inference route's capability (chat, embeddings) or the family of
	// another scope (mcp, a2a); it may be empty. Method and Route are the
	// HTTP method and the route's pattern, never the path the client sent.
	Operation string `json:"operation"`
	Method    string `json:"method"`
	Route     string `json:"route"`
	// Tags are the request's admitted usage tags.
	Tags map[string]string `json:"tags"`
}

// ExternalAuthorizationHooks is external authorization as the core calls
// it.
type ExternalAuthorizationHooks struct {
	// Enabled reports whether the feature is on in c.
	Enabled func(c *config.Config) bool
	// Authorize asks the service of c about one request the gateway
	// already admitted and counted. allowed false is the service's refusal;
	// an error is a service that did not give a decision (a timeout, a
	// failed connection, a status other than 200, an answer that is not
	// JSON), which the caller treats as a refusal too. The error text names
	// a class, never anything the service sent.
	Authorize func(ctx context.Context, client *http.Client, c *config.Config, in ExternalAuthorizationInput) (allowed bool, err error)
}

// ExternalAuthorization is set by ee/externalauthz. Nil: the feature is not
// in the build and nothing is asked.
var ExternalAuthorization *ExternalAuthorizationHooks
