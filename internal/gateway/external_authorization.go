package gateway

import (
	"math"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

// External authorization (Enterprise). The flag, the decision call and its
// reading live in ee/externalauthz; this is the call site and what it needs
// of the request: the typed input, the refusal and the request's record.
//
// It runs where a request is counted (countRequest), after the gateway's
// own authorization, concurrency caps and RPM counters admitted it. So it
// can only narrow, a refused request has already counted in the key's
// limits like any other, a request the gateway itself refuses is never sent
// to the service, and everything countRequest counts once is asked about
// once: a second admission of the same request and the calls the gateway
// makes inside it are not counted again, so they are not asked again.

// The outcomes a request records of its external decision.
const (
	externalAllowed uint8 = iota + 1
	externalDenied
	externalUnavailable
)

// externalDecisionNames are the outcomes as the request event names them.
var externalDecisionNames = [...]string{externalAllowed: "allowed", externalDenied: "denied", externalUnavailable: "unavailable"}

// externallyAuthorized asks the external authorization service about a
// request that was just counted and refuses the request unless the service
// allows it. With the feature off or the module not in the build it does
// nothing: one flag read, no allocation.
func (s *Server) externallyAuthorized(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	hooks := eehooks.ExternalAuthorization
	c := s.current(r)
	if hooks == nil || !hooks.Enabled(c) {
		return true
	}
	u := usageFor(r)
	in := eehooks.ExternalAuthorizationInput{RequestID: requestIDOf(r), KeyID: k.ID, KeyKind: k.Kind, Principal: k.Principal, Team: k.Team, Method: r.Method, Route: r.Pattern}
	if u != nil {
		in.Organization, in.Operation, in.Tags = u.organization, u.operation, config.CloneUsageTags(u.tags)
	}
	started := time.Now()
	allowed, err := hooks.Authorize(r.Context(), s.client, c, in)
	outcome := externalAllowed
	switch {
	case err != nil:
		outcome = externalUnavailable
	case !allowed:
		outcome = externalDenied
	}
	if u != nil {
		// Bounded by the decision's timeout, at most five seconds.
		u.externalAuthorization, u.externalAuthorizationMS = outcome, uint32(min(time.Since(started).Milliseconds(), math.MaxUint32)) // #nosec G115 -- clamped to the type's range on the line itself
	}
	switch outcome {
	case externalUnavailable:
		// Fail closed: without a decision the request does not go on.
		s.failAs(w, r, "external_authorization_failed", 503, "external_authorization_unavailable", "The external authorization service gave no decision; the request was refused", err)
		return false
	case externalDenied:
		problem(w, 403, "external_authorization_denied", "The external authorization service refused this request")
		return false
	}
	return true
}
