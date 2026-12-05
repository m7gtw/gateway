package sso

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

var (
	errNamedOIDCIATInvalid = errors.New("invalid named OIDC issued-at")
	errNamedOIDCIATOld     = errors.New("named OIDC issued-at outside past window")
	errNamedOIDCIATFuture  = errors.New("named OIDC issued-at outside future window")
)

// This named-only precheck mirrors the existing final SQL session admission
// window: five minutes plus thirty seconds of clock skew. State/nonce expiry
// remains independent, and the atomic database check is still authoritative.
func namedOIDCSessionIssuedAt(value any, now time.Time) (int64, error) {
	issued, ok := oidcNumericDate(value)
	if !ok {
		return 0, errNamedOIDCIATInvalid
	}
	if issued < now.Unix()-330 {
		return 0, errNamedOIDCIATOld
	}
	if issued > now.Unix()+30 {
		return 0, errNamedOIDCIATFuture
	}
	return issued, nil
}

// Stages and causes are finite local classifications, never endpoint text,
// claims, OAuth state/code, tokens or the error's Error() representation.
func namedOIDCCallbackStage(stage string) string {
	switch stage {
	case "mfa_authority", "control", "origin", "authorization_response", "callback_parameters", "flow", "runtime_capture", "authorization_issuer", "current_before_exchange", "session_clock", "current_before_token", "token_exchange", "token_response", "audience_claims", "identity_assertion", "local_user", "current_before_record", "session_record", "current_after_record":
		return stage
	default:
		return "unknown"
	}
}
func namedOIDCCallbackCause(err error) string {
	var expired *oidc.TokenExpiredError
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, errNamedOIDCIATInvalid):
		return "record_iat_invalid"
	case errors.Is(err, errNamedOIDCIATOld):
		return "record_iat_too_old"
	case errors.Is(err, errNamedOIDCIATFuture):
		return "record_iat_future"
	case errors.Is(err, store.ErrFederatedMFAProof):
		return "assurance_rejected"
	case errors.Is(err, store.ErrFederatedMFAAuthority), errors.Is(err, store.ErrFederatedMFABaseChanged):
		return "mfa_authority"
	case errors.Is(err, store.ErrFederatedMFARequired):
		return "mfa_disabled"
	case errors.Is(err, eehooks.ErrNotProvisioned):
		return "subject_unmapped"
	case errors.As(err, &expired):
		return "token_expired"
	case errors.Is(err, store.ErrConflict):
		return "configuration_conflict"
	case errors.Is(err, store.ErrOIDCProviderAuthority), errors.Is(err, store.ErrOIDCProviderBaseChanged), errors.Is(err, store.ErrOIDCProviderNotFound):
		return "authority_unavailable"
	case errors.Is(err, store.ErrIdentityNotFound), errors.Is(err, store.ErrCustomRoleDenied), errors.Is(err, store.ErrTeamForbidden):
		return "identity_unavailable"
	case errors.Is(err, store.ErrOIDCSessionRevoked):
		return "session_revoked"
	case errors.Is(err, store.ErrOIDCSessionCapacity):
		return "session_capacity"
	case errors.Is(err, store.ErrOIDCLogoutInvalid):
		return "session_invalid"
	default:
		return "rejected"
	}
}
func (m *module) logNamedOIDCFailure(r *http.Request, provider, stage string, err error) {
	stage = namedOIDCCallbackStage(stage)
	attrs := []any{"stage", stage, "cause", namedOIDCCallbackCause(err)}
	if config.ValidNamedOIDCID(provider) {
		attrs = append(attrs, "provider_id", provider)
	}
	if stage == "token_exchange" {
		attrs = append(attrs, oidcExchangeCause(err)...)
	}
	if errors.Is(err, context.Canceled) {
		m.h.Log().InfoContext(r.Context(), "oidc_login_failed", attrs...)
	} else {
		m.h.Log().WarnContext(r.Context(), "oidc_login_failed", attrs...)
	}
}
