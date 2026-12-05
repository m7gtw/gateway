package identityrepo

import (
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var (
	ErrConflict               = controlrepo.ErrConflict
	ErrTeamForbidden          = controlrepo.ErrTeamForbidden
	ErrAuthorityUnavailable   = controlrepo.ErrAuthorityUnavailable
	ErrActionNotDelegated     = fmt.Errorf("%w: key action not delegated to team members", ErrTeamForbidden)
	ErrConsoleUserNotFound    = errors.New("console user not found")
	ErrEntitlementLimit       = errors.New("entitlement catalog capacity exhausted")
	ErrEntitlementReferenced  = errors.New("plan is referenced by a team binding")
	ErrEntitlementUnavailable = errors.New("active entitlement plan unavailable")
	ErrIdentityDeclared       = errors.New("identity is YAML-owned")
	ErrIdentityExists         = errors.New("identity already exists")
	ErrIdentityNotFound       = errors.New("identity not found")
	ErrInventoryFilter        = errors.New("invalid identity inventory filter")
	ErrInvitationInvalid      = errors.New("invitation is invalid, used, revoked or expired")
	ErrInvitationRoleDisabled = errors.New("invited role is no longer enabled")
	ErrOIDCLogoutInvalid      = errors.New("invalid federated session operation")
	ErrOIDCLogoutReplay       = errors.New("logout event was already consumed")
	ErrOIDCSessionCapacity    = errors.New("federated session storage capacity exceeded")
	ErrOIDCSessionRevoked     = errors.New("federated session was revoked or superseded by logout")
	ErrOrganizationInUse      = errors.New("organization still has active teams")
	ErrOrganizationProtected  = errors.New("the default organization cannot be deleted")
	ErrOwnerInvalid           = errors.New("owner is missing, inactive or outside the key team")
	ErrRotationInactive       = errors.New("key or current credential is inactive")
	ErrRotationInput          = errors.New("invalid rotation interval or expiry")
	ErrRotationPending        = errors.New("previous credential is still in its overlap window")
	ErrRotationPrimary        = errors.New("current credential must be revoked through its key identity")
	ErrSCIMConflict           = errors.New("SCIM userName or externalId already exists")
	ErrSCIMGroupConflict      = errors.New("scim group already exists")
	ErrSCIMGroupNotFound      = errors.New("scim group not found")
	ErrSCIMMemberUnknown      = errors.New("scim group member is not a provisioned user")
	ErrSCIMNotReactivatable   = errors.New("only users disabled through SCIM can be reactivated by SCIM")
	ErrTeamPolicyNotFound     = errors.New("team policy override not found")
	ErrTeamPolicyRequired     = errors.New("team policy is required for team administrator")
	ErrWorkloadInUse          = errors.New("workload owns active managed keys")
)
