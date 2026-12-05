package quotarepo

import (
	"database/sql"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/durability"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

var ErrNotFound = sql.ErrNoRows
var ErrConflict = controlrepo.ErrConflict
var ErrIdentityNotFound = identityrepo.ErrIdentityNotFound
var ErrTeamForbidden = controlrepo.ErrTeamForbidden
var ErrRatePolicyNotFound = controlrepo.ErrRatePolicyNotFound
var ErrDurableUsageUnavailable = durability.ErrUnavailable
var ErrQuotaBaseMismatch = errors.New("quota base differs from committed fingerprint")
var ErrQuotaFinanceInvalid = errors.New("invalid finance operation")
var ErrQuotaFinanceProof = errors.New("reservation has no matching completed durable evidence")
var ErrQuotaGovernanceInvalid = errors.New("invalid quota attribution or account")
var ErrQuotaPolicyNotFound = errors.New("quota policy override not found")
var ErrQuotaProfile = errors.New("request is outside protected quota profile")
var ErrQuotaVideoBusy = errors.New("video observation already in progress or too frequent")
var ErrQuotaVideoNotFound = errors.New("video job not found")

var ErrRatePolicyInvalid = errors.New("invalid request rate policy")

var ErrQuotaCalendarDisabled = errors.New("calendar budget periods are disabled")

var ErrQuotaLifetimeDisabled = errors.New("lifetime budget profile is disabled")

// ErrQuotaHierarchyDisabled refuses a request covered by a per-child
// template while hierarchical_quotas is off.
var ErrQuotaHierarchyDisabled = errors.New("hierarchical quota templates are disabled")

// ErrQuotaClientsDisabled refuses a request covered by a clients policy
// while ai_tool_budgets is off.
var ErrQuotaClientsDisabled = errors.New("AI tool budgets are disabled while a clients policy applies to this request")

var ErrQuotaPolicyInvalid = errors.New("invalid quota policy")

// ErrQuotaAttributionGroupsDisabled refuses a request of a team that owns
// a group targeted by an enabled quota policy while attribution_groups is
// off: the group ceiling cannot be shown to hold.
// ErrQuotaGroupUnknown refuses a quota write whose enabled group policy
// names a group the effective attribution rule set does not define.
var ErrQuotaGroupUnknown = errors.New("quota policy names an attribution group the effective rule set does not define")

var ErrQuotaAttributionGroupsDisabled = errors.New("attribution groups are disabled while a group budget applies to this team")

var ErrQuotaGlobalDisabled = errors.New("global budget profile is disabled")
var ErrQuotaProviderDisabled = errors.New("provider budget profile is disabled")
