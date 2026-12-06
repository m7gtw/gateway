package sso

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"golang.org/x/oauth2"
)

func (m *module) federatedMFAControl(ctx context.Context, id string) (store.FederatedMFAAuthority, context.Context, error) {
	var zero store.FederatedMFAAuthority
	if m.h.Store() == nil {
		return zero, ctx, errNoStorage
	}
	for attempt := 0; attempt < 2; attempt++ {
		if e := ctx.Err(); e != nil {
			return zero, ctx, e
		}
		c := m.h.Running()
		v, e := m.h.ControlVersion(c)
		if e != nil {
			return zero, ctx, e
		}
		guarded := store.WithFederatedMFAContext(ctx, c, v, m.h.Base().Admin.FederatedMFA)
		a, e := m.h.Store().FederatedMFAAuthority(guarded, id)
		if e == nil {
			return a, guarded, nil
		}
		if !errors.Is(e, store.ErrConflict) {
			return zero, ctx, e
		}
		if e = m.refreshFederatedMFAControl(ctx); e != nil {
			return zero, ctx, e
		}
	}
	return zero, ctx, store.ErrConflict
}

// refreshFederatedMFAControl runs the refresh beside its caller. Signed
// session reads and sign-in starts consult the MFA authority with their own
// short budget; a snapshot load that outlives it must not hold them past it
// (the SAML shared refresh keeps the same bound).
func (m *module) refreshFederatedMFAControl(ctx context.Context) error {
	done := make(chan error, 1)
	go func() { done <- m.h.RefreshPromptControl(ctx) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case e := <-done:
		return e
	}
}
func (m *module) federatedMFAStart(w http.ResponseWriter, r *http.Request, id string) (store.FederatedMFAAuthority, bool) {
	a, _, e := m.federatedMFAControl(r.Context(), id)
	if e != nil {
		if errors.Is(e, store.ErrFederatedMFARequired) {
			// gateway:problem-policy a configured assurance requirement is never ignored when its operator switch is off
			m.h.Problem(w, 503, "federated_mfa_unavailable", "Configured federated assurance is unavailable")
		} else {
			m.h.Fail(w, r, 503, "federated_mfa_unavailable", "Federated assurance authority unavailable", e)
		}
		return a, false
	}
	return a, true
}
func mfaEpochPointer(a store.FederatedMFAAuthority) *int64 { v := a.Epoch; return &v }
func federatedMFAFlowMatches(epoch *int64, a store.FederatedMFAAuthority) bool {
	if epoch == nil {
		return a.Epoch == 0 && a.Policy == nil
	}
	return *epoch == a.Epoch
}
func oidcMFARequirement(a store.FederatedMFAAuthority) *config.OIDCMFAProof {
	if a.Policy == nil {
		return nil
	}
	return a.Policy.OIDC
}
func federatedMFAOptions(a store.FederatedMFAAuthority) []oauth2.AuthCodeOption {
	p := oidcMFARequirement(a)
	if p == nil {
		return nil
	}
	out := []oauth2.AuthCodeOption{}
	claims := map[string]any{}
	if len(p.AllowedACR) > 0 {
		claim := p.ContextClaim
		if claim == "" {
			claim = "acr"
		}
		hint := map[string]any{"essential": true, "values": p.AllowedACR}
		if claim == "acrs" {
			hint = map[string]any{"essential": true, "value": p.AllowedACR[0]}
		}
		claims[claim] = hint
		if claim == "acr" {
			out = append(out, oauth2.SetAuthURLParam("acr_values", strings.Join(p.AllowedACR, " ")))
		}
	}
	if len(p.RequiredAMR) > 0 {
		claims["amr"] = map[string]any{"essential": true}
	}
	if p.MaxAuthAgeSeconds != nil {
		out = append(out, oauth2.SetAuthURLParam("max_age", strconv.FormatInt(*p.MaxAuthAgeSeconds, 10)))
		claims["auth_time"] = map[string]any{"essential": true}
	}
	if len(claims) > 0 {
		raw, _ := json.Marshal(map[string]any{"id_token": claims})
		out = append(out, oauth2.SetAuthURLParam("claims", string(raw)))
	}
	return out
}
func verifyFederatedMFAAge(value any, age *int64, now time.Time) error {
	if age == nil {
		return nil
	}
	at, ok := oidcNumericDate(value)
	if !ok || at > now.Unix()+30 || at < now.Unix()-*age-30 {
		return store.ErrFederatedMFAProof
	}
	return nil
}
func mfaClaimStrings(value any) (map[string]bool, error) {
	values, ok := value.([]any)
	if !ok || len(values) > 32 {
		return nil, store.ErrFederatedMFAProof
	}
	out := map[string]bool{}
	for _, v := range values {
		s, ok := v.(string)
		if !ok || s == "" || len(s) > 256 || out[s] {
			return nil, store.ErrFederatedMFAProof
		}
		out[s] = true
	}
	return out, nil
}
func verifyOIDCMFAProof(raw string, p *config.OIDCMFAProof, now time.Time) error {
	if p == nil {
		return nil
	}
	claims, e := oidcLogoutPreflight(raw)
	if e != nil {
		return store.ErrFederatedMFAProof
	}
	if len(p.AllowedACR) > 0 {
		matches := false
		if p.ContextClaim == "acrs" {
			values, e := mfaClaimStrings(claims["acrs"])
			if e != nil {
				return e
			}
			for _, v := range p.AllowedACR {
				matches = matches || values[v]
			}
		} else {
			value, ok := claims["acr"].(string)
			if !ok {
				return store.ErrFederatedMFAProof
			}
			for _, v := range p.AllowedACR {
				matches = matches || value == v
			}
		}
		if !matches {
			return store.ErrFederatedMFAProof
		}
	}
	if len(p.RequiredAMR) > 0 {
		values, e := mfaClaimStrings(claims["amr"])
		if e != nil {
			return e
		}
		for _, v := range p.RequiredAMR {
			if !values[v] {
				return store.ErrFederatedMFAProof
			}
		}
	}
	return verifyFederatedMFAAge(claims["auth_time"], p.MaxAuthAgeSeconds, now)
}
func wrapFederatedMFAMarker(a store.FederatedMFAAuthority, inner string) string {
	return "mfav1:" + a.ProviderID + ":" + strconv.FormatInt(a.Epoch, 10) + ":" + base64.RawURLEncoding.EncodeToString([]byte(inner))
}
func federatedMarkerProvider(marker string) string {
	switch {
	case strings.HasPrefix(marker, "oidcn:"):
		p := strings.Split(marker, ":")
		if len(p) == 5 && config.ValidNamedOIDCID(p[1]) {
			return p[1]
		}
	case strings.HasPrefix(marker, "oidc:"), strings.HasPrefix(marker, "oidcs:"):
		return "oidc"
	case strings.HasPrefix(marker, "saml:"):
		return "saml"
	}
	return ""
}

// The outer admin cookie is verified before this helper. Its epoch guard is a
// live SQL read even for epoch-zero/no-policy sessions and old legacy markers.
func (m *module) unwrapFederatedMFAMarker(r *http.Request, marker string) (string, bool) {
	inner := marker
	epoch := int64(0)
	wrapped := strings.HasPrefix(marker, "mfav1:")
	provider := ""
	if wrapped {
		p := strings.Split(marker, ":")
		if len(p) != 4 || len(marker) > 4096 {
			return "", false
		}
		provider = p[1]
		var e error
		epoch, e = strconv.ParseInt(p[2], 10, 64)
		if e != nil || epoch < 0 || strconv.FormatInt(epoch, 10) != p[2] {
			return "", false
		}
		raw, e := base64.RawURLEncoding.DecodeString(p[3])
		if e != nil {
			return "", false
		}
		inner = string(raw)
		if provider != federatedMarkerProvider(inner) {
			return "", false
		}
	} else {
		provider = federatedMarkerProvider(inner)
	}
	if provider == "" {
		return marker, !wrapped
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 2*time.Second)
	defer cancel()
	a, _, e := m.federatedMFAControl(ctx, provider)
	if e != nil {
		// A database that did not answer is a 503, not a signed-out session.
		m.h.SessionLookupFailed(r, e)
		return "", false
	}
	if a.Epoch != epoch || !wrapped && a.Epoch != 0 {
		return "", false
	}
	return inner, true
}

func (m *module) finishFederatedMFAMarker(ctx context.Context, a store.FederatedMFAAuthority, inner string) (string, error) {
	if m.h.Store() == nil {
		return "", errNoStorage
	}
	if e := m.h.Store().CommitFederatedMFAProof(store.WithFederatedMFAProof(ctx, a, true)); e != nil {
		return "", e
	}
	return wrapFederatedMFAMarker(a, inner), nil
}
