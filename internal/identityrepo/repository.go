package identityrepo

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"time"
)

// Repository defines current typed identity operations; it exposes no SQL or untyped writer.
type Repository interface {
	AcceptInvitation(ctx context.Context, inviteDigest, userDigest []byte, roleEnabled func(string) bool, requestID string) (ConsoleUser, error)
	ApplyOIDCLogout(ctx context.Context, event OIDCLogoutEvent) error
	BindSCIMGroup(ctx context.Context, id, teamID, requestID string) (SCIMGroup, error)
	CreateConsoleUser(ctx context.Context, name, role string, teamIDs []string, digest []byte, actor, requestID string) (ConsoleUser, error)
	CreateConsoleUserWithRoles(ctx context.Context, name, role string, teamIDs []string, roles map[string]string, digest []byte, actor, requestID string) (ConsoleUser, error)
	CreateInvitation(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, actor, requestID string) (Invitation, error)
	CreateInvitationInBatch(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, digest []byte, expires time.Time, batchKey string, batchRow int, actor, requestID string) (Invitation, bool, error)
	CreateManagedKey(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, scopedUserID ...string) error
	CreateManagedKeyWithTeamPolicy(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, userID string, basePolicy *config.TeamPolicy, policyEnabled bool) error
	CreateOIDCFederatedSession(ctx context.Context, session OIDCFederatedSession) error
	CreateOrganization(ctx context.Context, name string, restricted bool, models []string, requestID string) (Organization, error)
	CreateSCIMGroup(ctx context.Context, displayName, externalID string, members []string, requestID string, sync *SCIMTeamSync) (SCIMGroup, error)
	CreateSCIMUser(ctx context.Context, userName, externalID string, digest []byte, requestID string) (SCIMUser, error)
	CreateTeam(ctx context.Context, name, requestID string) (Team, error)
	CreateTeamInOrganization(ctx context.Context, name, organizationID, requestID string) (Team, error)
	CreateWorkload(ctx context.Context, id, teamID string, in WorkloadInput, requestID string) (WorkloadRecord, error)
	DeleteManagedKey(ctx context.Context, id, requestID string, scopedUserID ...string) error
	DeleteOrganization(ctx context.Context, id string, version int64, requestID string) error
	DeleteSCIMGroup(ctx context.Context, id, requestID string, sync *SCIMTeamSync) error
	DeleteTeam(ctx context.Context, id, requestID string) error
	DeleteTeamPolicyOverride(ctx context.Context, teamID string, expectedVersion int64, requestID string) (int64, error)
	DeleteWorkload(ctx context.Context, id, requestID string) error
	DisableConsoleUser(ctx context.Context, id, actor, requestID string) error
	EnsureDeclaredOrganizations(ctx context.Context, orgs []config.Organization) error
	EnsureDeclaredTeams(ctx context.Context, keys []config.Key) error
	EnsureDeclaredWorkloads(ctx context.Context, c *config.Config) error
	Entitlements(ctx context.Context, base config.PlanEntitlementsConfig) (EntitlementCatalog, error)
	GetActiveConsoleUser(ctx context.Context, id string) (*ConsoleUser, error)
	GetOrganization(ctx context.Context, id string) (Organization, error)
	IdentityDetail(ctx context.Context, f IdentityDetailRead) (IdentityDetailSnapshot, error)
	JWTBindings(ctx context.Context, fingerprint string, base []config.JWTSubjectBinding) ([]JWTBinding, error)
	ListConsoleUserInventory(ctx context.Context, f InventoryFilter) (InventoryPage[ConsoleUser], error)
	ListConsoleUsers(ctx context.Context) ([]ConsoleUser, error)
	ListInvitations(ctx context.Context, includeClosed bool) ([]Invitation, error)
	ListManagedKeyInventory(ctx context.Context, f InventoryFilter, teamIDs []string) (InventoryPage[KeyInventoryItem], error)
	ListManagedKeys(ctx context.Context) ([]ManagedKey, error)
	ListManagedKeysInScope(ctx context.Context, teamIDs []string) ([]ManagedKey, error)
	ListOrganizations(ctx context.Context) ([]Organization, error)
	ListSCIMGroups(ctx context.Context, displayName, externalID string, offset, limit int) ([]SCIMGroup, int, error)
	ListSCIMUsers(ctx context.Context, userName, externalID string, offset, limit int) ([]SCIMUser, int, error)
	ListTeamInventory(ctx context.Context, f InventoryFilter, teamIDs []string) (InventoryPage[TeamInventoryItem], error)
	ListTeams(ctx context.Context) ([]Team, error)
	ListTeamsInScope(ctx context.Context, teamIDs []string) ([]Team, error)
	ListWorkloads(ctx context.Context, f WorkloadFilter) (WorkloadPage, error)
	LookupConsoleUserByToken(ctx context.Context, digest []byte) (*ConsoleUser, error)
	LookupJWTIdentity(ctx context.Context, fingerprint, subject, baseKeyID string) (*config.Key, error)
	LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error)
	ManagedKeyActive(ctx context.Context, keyID string) (bool, error)
	ManagedKeyCredentials(ctx context.Context, keyID string, teamIDs []string, limit int, before *int64) (KeyCredentialHistory, error)
	MemberKeyActions(ctx context.Context, userID string) (map[string][]string, error)
	MoveTeam(ctx context.Context, teamID, organizationID string, version int64, requestID string) (Team, error)
	OIDCFederatedSessionUser(ctx context.Context, sessionHash, issuerKey, fingerprint string) (string, error)
	OIDCSessionClock(ctx context.Context) (time.Time, error)
	OrganizationCeiling(ctx context.Context, teamID string) ([]string, bool, error)
	ReactivateSCIMUser(ctx context.Context, id, requestID string) error
	RetireManagedCredential(ctx context.Context, keyID, credentialID string, version int64, userID, requestID string) error
	RevokeInvitation(ctx context.Context, id, actor, requestID string) error
	RevokeManagedKey(ctx context.Context, id, requestID string, scopedUserID ...string) error
	RevokeWorkloadKeys(ctx context.Context, id, requestID string) ([]string, error)
	RotateManagedKey(ctx context.Context, in RotateManagedKeyInput) (KeyRotationResult, error)
	SCIMGroupByID(ctx context.Context, id string) (SCIMGroup, error)
	SCIMUserByID(ctx context.Context, id string) (SCIMUser, error)
	SCIMUserIDByExternalID(ctx context.Context, externalID string) (string, error)
	// JIT provisioning: a verified federated identity, its one
	// local user, and the administrator's decision on a pending one.
	FederatedUser(ctx context.Context, protocol, issuer, subject string) (string, string, error)
	FederatedSessionUser(ctx context.Context, protocol, userID string) (bool, error)
	CreateFederatedUser(ctx context.Context, protocol, issuer, subject, name, email string, approval bool, maxPending int, requestID string) (string, bool, error)
	DecideFederatedUser(ctx context.Context, userID string, approve bool, actor, requestID string) error
	SetEntitlementPlan(ctx context.Context, base config.PlanEntitlementsConfig, in config.EntitlementPlan, expected int64, revert bool, userID, requestID string) (int64, error)
	SetJWTBinding(ctx context.Context, fingerprint string, in JWTBinding, revert bool, userID, requestID string, base []config.JWTSubjectBinding) (JWTBinding, error)
	SetManagedKeyOwner(ctx context.Context, keyID string, owner *config.KeyOwner, version int64, refuse []string, requestID string) (ManagedKey, error)
	SetTeamEntitlement(ctx context.Context, base config.PlanEntitlementsConfig, in config.TeamPlanBinding, expected int64, revert bool, userID, requestID string) (int64, error)
	SetTeamMemberPermissions(ctx context.Context, teamID string, actions []string, requestID, scopedUserID string) error
	SetTeamPolicy(ctx context.Context, p config.TeamPolicy, expectedVersion int64, requestID string) (int64, error)
	TeamActive(ctx context.Context, team string) (bool, error)
	TeamEntitled(ctx context.Context, base config.PlanEntitlementsConfig, teamID, right string) (bool, error)
	TeamMemberPermissions(ctx context.Context, teamID string) ([]string, error)
	TeamPolicyOverride(ctx context.Context, teamID string) (*config.TeamPolicy, error)
	TeamPolicyOverrides(ctx context.Context, teamIDs []string) (map[string]config.TeamPolicy, error)
	UpdateConsoleUser(ctx context.Context, id, name, role string, teamIDs []string, expectedVersion int64, actor, requestID string) (ConsoleUser, error)
	UpdateConsoleUserWithRoles(ctx context.Context, id, name, role string, teamIDs []string, roles map[string]string, expectedVersion int64, actor, requestID string) (ConsoleUser, error)
	UpdateOrganization(ctx context.Context, id, name string, restricted bool, models []string, version int64, requestID string) (Organization, error)
	UpdateSCIMGroup(ctx context.Context, id string, displayName *string, members []string, add, remove []string, requestID string, sync *SCIMTeamSync) (SCIMGroup, error)
	UpdateTeam(ctx context.Context, id, name string, version int64, requestID string) (Team, error)
	UpdateWorkload(ctx context.Context, id string, in WorkloadInput, version int64, requestID string) (WorkloadRecord, error)
	Workload(ctx context.Context, id string, teamIDs []string) (WorkloadRecord, []ManagedKey, error)
}
