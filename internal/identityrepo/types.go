package identityrepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/usagemodel"
	"time"
)

type Membership struct {
	TeamID string `json:"team_id"`
	Role   string `json:"role"`
	// Source is where a listed membership comes from: manual, idp:<group>
	// (idp_team_sync) or scim_group (a bound SCIM group). Inputs never
	// carry it.
	Source string `json:"source,omitempty"`
}

type Invitation struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Role           string       `json:"role"`
	TeamIDs        []string     `json:"team_ids"`
	Memberships    []Membership `json:"memberships"`
	CreatedBy      string       `json:"created_by"`
	CreatedAt      time.Time    `json:"created_at"`
	ExpiresAt      time.Time    `json:"expires_at"`
	AcceptedAt     *time.Time   `json:"accepted_at,omitempty"`
	AcceptedUserID string       `json:"accepted_user_id,omitempty"`
	RevokedAt      *time.Time   `json:"revoked_at,omitempty"`
	Status         string       `json:"status"`
	// Email, SSOOnly and EmailedAt belong to e-mail delivery
	// (invitation_email). An SSO-only invitation pre-provisions the user,
	// who signs in through SSO instead of receiving a console token.
	Email     string     `json:"email,omitempty"`
	SSOOnly   bool       `json:"sso_only,omitempty"`
	EmailedAt *time.Time `json:"emailed_at,omitempty"`
	// OrganizationID is the organization the invited user joins
	// (organization_admins); empty for a gateway-wide invitation.
	OrganizationID string `json:"organization_id,omitempty"`
}

type OIDCFederatedSession struct {
	SessionHash, IssuerKey, TrustFingerprint, UserID, SubjectHash, SIDHash string
	TokenIssuedAt, CallbackStartedAt, ExpiresAt                            time.Time
}

type OIDCLogoutEvent struct {
	IssuerKey, SubjectHash, SIDHash, JTIHash string
	IssuedAt, ExpiresAt                      time.Time
}

type IdentityDetailRead struct {
	Kind, ID               string
	TeamIDs                []string
	From, To               time.Time
	Summary, Recent, Audit bool
	// OwnerUsage enables user usage through captured key ownership only; a
	// user's name, principal or membership never attributes inference.
	OwnerUsage bool
}

type IdentityDetailSnapshot struct {
	Key        *KeyInventoryItem
	Team       *TeamInventoryItem
	User       *ConsoleUser
	TeamPolicy *config.TeamPolicy
	Summary    *usagemodel.Summary
	Recent     []usagemodel.UsageEvent
	RecentMore bool
	Audit      []usagemodel.AuditEvent
	AuditMore  bool
}

type InventoryFilter struct {
	OrganizationID string
	ProjectID      string
	OwnerID        string
	CreatedBy      string
	Limit          int
	Offset         int
	Search         string
	TeamID         string
	Status         string
	Kind           string
	Source         string
	Role           string
	Sort           string
	Order          string
}

type InventoryPage[T any] struct {
	Items     []T   `json:"items"`
	Total     int64 `json:"total"`
	Limit     int   `json:"limit"`
	Offset    int   `json:"offset"`
	Truncated bool  `json:"truncated"`
}

type TeamInventoryItem struct {
	Team
	Status    string     `json:"status"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	// LeftAt is set, with status "left", for a team that moved out of the
	// reader's organization: what the reader gets is what the team
	// recorded there.
	LeftAt *time.Time `json:"left_at,omitempty"`
}

type KeyInventoryItem struct {
	ManagedKey
	Status    string     `json:"status"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

type EntitlementPlanView struct {
	config.EntitlementPlan
	Version int64  `json:"version"`
	Source  string `json:"source"`
}

type TeamEntitlementView struct {
	config.TeamPlanBinding
	Version int64  `json:"version"`
	Source  string `json:"source"`
}

type OrganizationEntitlementView struct {
	config.OrganizationPlanBinding
	Version int64  `json:"version"`
	Source  string `json:"source"`
}

type EntitlementCatalog struct {
	FeatureCatalog       []config.FeaturePlanDefinition `json:"feature_catalog,omitempty"`
	OrganizationBindings []OrganizationEntitlementView  `json:"organization_bindings,omitempty"`
	BaseFingerprint      string                         `json:"base_fingerprint"`
	Rights               []string                       `json:"rights"`
	Plans                []EntitlementPlanView          `json:"plans"`
	TeamBindings         []TeamEntitlementView          `json:"team_bindings"`
}

type JWTBinding struct {
	Subject  string `json:"subject"`
	KeyID    string `json:"key_id"`
	Disabled bool   `json:"disabled"`
	Version  int64  `json:"version"`
	Source   string `json:"source"`
}

// SCIMTeamSync makes a SCIM group change reconcile, in its own transaction,
// the idp: team memberships of every user it touches (IdP team sync
// with source scim). A failed sync then rolls the group change back, so the IdP's
// retry does the whole work again instead of finding the group already
// changed and syncing nobody.
type SCIMTeamSync struct {
	// Desired maps the SCIM group identities a user is in (externalId, or
	// displayName without one) to team ID -> the group that maps it.
	Desired func(groups []string) map[string]string
	// Origin names the sync in the audit trail (idp:<group>@<origin>).
	Origin string
	// Mapping names the mapping Desired applies (64 hex digits): a group
	// last synced under another one has every member synced.
	Mapping string
	// Added and Removed count, once the change committed, the memberships
	// the sync added and removed.
	Added, Removed int
}

type SCIMGroup struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"displayName"`
	ExternalID  string    `json:"externalId,omitempty"`
	TeamID      string    `json:"team_id,omitempty"`
	Members     []string  `json:"members"`
	CreatedAt   time.Time `json:"created"`
	UpdatedAt   time.Time `json:"lastModified"`
}

type SCIMUser struct {
	ID         string     `json:"id"`
	UserName   string     `json:"userName"`
	ExternalID string     `json:"externalId,omitempty"`
	CreatedAt  time.Time  `json:"created"`
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
	DisabledBy string     `json:"disabled_by,omitempty"`
}

type KeyCredential struct {
	ID         string     `json:"id"`
	Version    int64      `json:"version"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RetireAt   *time.Time `json:"retire_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	ReplacesID string     `json:"replaces_id,omitempty"`
	Status     string     `json:"status"`
	RequestID  string     `json:"request_id,omitempty"`
}

type KeyCredentialHistory struct {
	KeyID             string          `json:"key_id"`
	Version           int64           `json:"version"`
	Items             []KeyCredential `json:"items"`
	HasMore           bool            `json:"has_more"`
	NextBeforeVersion *int64          `json:"next_before_version,omitempty"`
}

type RotateManagedKeyInput struct {
	ExpiresIn      string
	KeyID          string
	Version        int64
	OverlapSeconds int
	ExpiresAt      time.Time
	Digest         []byte
	UserID         string
	RequestID      string
	BasePolicies   []config.TeamPolicy
	PolicyEnabled  bool
	// RefuseScopes are the scopes a key may not hold for this actor to
	// rotate it (GatewayToolScopeError), checked once the actor's reach
	// was: nil for a global administrator.
	RefuseScopes []string
}

type KeyRotationResult struct {
	KeyID                string        `json:"key_id"`
	Version              int64         `json:"version"`
	Credential           KeyCredential `json:"credential"`
	PreviousCredentialID string        `json:"previous_credential_id"`
	PreviousRetireAt     time.Time     `json:"previous_retire_at"`
}

type WorkloadRecord struct {
	ID               string `json:"id"`
	Team             string `json:"team"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Responsible      string `json:"responsible,omitempty"`
	ResponsibleState string `json:"responsible_state,omitempty"`
	Status           string `json:"status"`
	// Disabled is the workloads[].disabled of the YAML under its own name; Status
	// stays for the list filter.
	Disabled   bool       `json:"disabled"`
	Source     string     `json:"source"`
	Version    int64      `json:"version"`
	ActiveKeys int64      `json:"active_keys"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
}

type WorkloadFilter struct {
	TeamIDs []string // trusted scope: nil is global
	Team    string
	Status  string // active, disabled, all
	Search  string
	Limit   int
	Offset  int
}

type WorkloadPage struct {
	Items  []WorkloadRecord `json:"items"`
	Total  int64            `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

type WorkloadInput struct {
	Name        string
	Description string
	Responsible string
	Disabled    bool
}

type Organization struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Source        string    `json:"source"`
	Restricted    bool      `json:"restricted"`
	AllowedModels []string  `json:"allowed_models"`
	Version       int64     `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	Teams         int       `json:"teams"`
	// JITEmailDomains routes new JIT users to this organization.
	JITEmailDomains []string `json:"jit_email_domains"`
}

type ConsoleUser struct {
	CustomRoleID      string   `json:"custom_role_id,omitempty"`
	CustomPermissions []string `json:"-"`
	CustomRoleChecked bool     `json:"-"`
	CustomRoleValid   bool     `json:"-"`
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Role              string   `json:"role"`
	TeamIDs           []string `json:"team_ids"`
	// AdminTeamIDs are memberships whose role is admin. They only narrow a
	// team administrator under membership_roles; they never grant a role.
	AdminTeamIDs []string     `json:"admin_team_ids"`
	Memberships  []Membership `json:"memberships"`
	// OrganizationID is the one organization the user belongs to
	// (organization_admins); empty for a gateway-wide user.
	OrganizationID string     `json:"organization_id,omitempty"`
	Version        int64      `json:"version"`
	CreatedAt      time.Time  `json:"created_at"`
	DisabledAt     *time.Time `json:"disabled_at,omitempty"`
	// Provisioning is "scim" when the identity provider owns the lifecycle,
	// or "jit" when a first federated login created the user.
	Provisioning string `json:"provisioning,omitempty"`
	// Approval is the JIT decision: "pending", "approved" or "rejected".
	Approval string `json:"approval,omitempty"`
	// Federation is the protocol of a JIT user's identity: "oidc" or "saml".
	Federation string `json:"federation,omitempty"`
	// SessionsNotBefore rejects sessions issued before the last disable, so a
	// reactivation never revives an old cookie.
	SessionsNotBefore *time.Time `json:"-"`
}

type Team struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Source    string          `json:"source"`
	Version   int64           `json:"version"`
	CreatedAt time.Time       `json:"created_at"`
	Policy    *TeamPolicyView `json:"policy,omitempty"`
	// Require is the stored attribution requirement of a console team;
	// YAMLRequire is the team_requirements entry naming it, if any.
	// Every key of the team gets their union.
	Require     config.AttributionRequirement  `json:"require"`
	YAMLRequire *config.AttributionRequirement `json:"yaml_require,omitempty"`
	// OrganizationID is the team's tenant; org_default until moved.
	OrganizationID string `json:"organization_id"`
	// DisabledAt is set while the team is disabled: none of its keys
	// authenticate.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
}

type TeamPolicyView struct {
	AllowedModels []string `json:"allowed_models"`
	Scopes        []string `json:"scopes"`
	Source        string   `json:"source"`
}

type ManagedKey struct {
	OrganizationID     string            `json:"organization_id,omitempty"`
	OrganizationName   string            `json:"organization_name,omitempty"`
	TeamName           string            `json:"team_name,omitempty"`
	ProjectID          string            `json:"project_id,omitempty"`
	ProjectName        string            `json:"project_name,omitempty"`
	OwnerName          string            `json:"owner_name,omitempty"`
	CreatedBy          string            `json:"created_by,omitempty"`
	CreatedByName      string            `json:"created_by_name,omitempty"`
	Reason             string            `json:"reason,omitempty"`
	Tags               map[string]string `json:"tags"`
	TagsVersion        int64             `json:"tags_version"`
	AllowedSourceCIDRs []string          `json:"allowed_source_cidrs"`
	SourceCIDRVersion  int64             `json:"source_cidr_version"`
	ID                 string            `json:"id"`
	Alias              string            `json:"alias"`
	Kind               string            `json:"kind"`
	Principal          string            `json:"principal"`
	Team               string            `json:"team"`
	AllowedModels      []string          `json:"allowed_models"`
	Scopes             []string          `json:"scopes"`
	Source             string            `json:"source"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          *time.Time        `json:"updated_at"`
	ExpiresAt          *time.Time        `json:"expires_at,omitempty"`
	RevokedAt          *time.Time        `json:"revoked_at,omitempty"`
	// DisabledAt is set while the key is disabled; enabling it again
	// keeps the same secret.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
	// Owner is attribution only; OwnerVersion guards concurrent rebinding.
	Owner        *config.KeyOwner `json:"owner,omitempty"`
	OwnerVersion int64            `json:"owner_version"`
	// Require is the key's own attribution requirement; the team's
	// is added to it on every request. RequireVersion guards its edits.
	Require        config.AttributionRequirement `json:"require"`
	RequireVersion int64                         `json:"require_version"`
	// StreamSettleOnDisconnect is the key's settle-on-disconnect override:
	// empty (inherit), on or off. StreamSettleVersion guards its
	// edits.
	StreamSettleOnDisconnect string `json:"stream_settle_on_disconnect"`
	StreamSettleVersion      int64  `json:"stream_settle_version"`
	// CacheOnly makes every inference request of the key cache-only
	// (cache_only_requests); CacheOnlyVersion guards its edits.
	CacheOnly        bool  `json:"cache_only"`
	CacheOnlyVersion int64 `json:"cache_only_version"`
	// CacheGroup is the cache group of every chat request of the key
	// (cache_groups), empty when the request chooses; CacheGroupVersion
	// guards its edits.
	CacheGroup        string `json:"cache_group"`
	CacheGroupVersion int64  `json:"cache_group_version"`
}

// KeyTags is static administrative metadata; it never populates request tags.
type KeyTags struct {
	KeyID   string            `json:"key_id"`
	Version int64             `json:"version"`
	Tags    map[string]string `json:"tags"`
	Team    string            `json:"-"`
}
type KeyRotationSchedule struct {
	KeyID                   string     `json:"key_id"`
	Version                 int64      `json:"version"`
	CredentialID            string     `json:"credential_id"`
	CredentialVersion       int64      `json:"credential_version"`
	ParentCredentialVersion int64      `json:"parent_credential_version"`
	Status                  string     `json:"status"`
	ActivateAt              time.Time  `json:"activate_at"`
	OverlapSeconds          int        `json:"overlap_seconds"`
	ExpiresAt               *time.Time `json:"expires_at"`
	ExpiresIn               string     `json:"expires_in"`
	CreatedAt               time.Time  `json:"created_at"`
	ConfirmedAt             *time.Time `json:"confirmed_at"`
	ActivatedAt             *time.Time `json:"activated_at"`
	CancelledAt             *time.Time `json:"cancelled_at"`
	LastError               string     `json:"last_error"`
	RequestID               string     `json:"request_id"`
	TraceID                 string     `json:"trace_id"`
}
type KeyRotationScheduleView struct {
	KeyID             string               `json:"key_id"`
	Version           int64                `json:"version"`
	CredentialVersion int64                `json:"credential_version"`
	Schedule          *KeyRotationSchedule `json:"schedule"`
	Team              string               `json:"-"`
}
type PrepareManagedKeyRotationInput struct {
	KeyID                              string
	Version, CredentialVersion         int64
	ActivateAt                         time.Time
	OverlapSeconds                     int
	ExpiresAt                          time.Time
	ExpiresIn                          string
	Digest, ConfirmationDigest         []byte
	UserID, RequestID, TraceID, SpanID string
	// RefuseScopes is RotateManagedKeyInput's.
	RefuseScopes []string
}
type ConfirmManagedKeyRotationInput struct {
	KeyID                              string
	Version                            int64
	Digest                             []byte
	UserID, RequestID, TraceID, SpanID string
	// RefuseScopes is RotateManagedKeyInput's.
	RefuseScopes []string
}
