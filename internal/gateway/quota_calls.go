package gateway

import (
	"errors"
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Per-call budgets. An agent call, an MCP tool call, a fine-tuning job and
// a container spend money no token measures: each is priced per call at
// an approved rate of the quota ledger (quotas.rates, unit agent_call,
// tool_call, fine_tuning_job or container), reserved before the upstream
// is called and settled once after it answered, like a media unit. A
// budget policy that applies with no approved rate refuses the call (422
// quota_profile_unsupported): an unpriced call is not free, since unknown
// cost is not zero; an operator declares a free call with a zero rate.
// Token ceilings do not apply: a call has no tokens.
//
// One request may make several calls (an MCP ingress session or a code
// mode program runs many tools), so a call's reservation is its own,
// apart from the request's inference reservation (usageState.quota).

// quotaCall is the approved rate a priced call reserves against.
type quotaCall struct {
	unit, providerID, model, variant, connection string
	// reason is set when the call is outside what a rate can price; it
	// refuses the call only when a policy applies.
	reason string
}

// callCharge is one priced call's reservation and what the upstream did
// with the call. A nil charge (no policy applies, budgets off) records
// nothing.
type callCharge struct {
	reservation *store.QuotaReservation
	sent        bool
	status      int
	complete    bool
	done        bool
}

// send records that the call is about to leave for the upstream: from
// here a call that ends without an answer is unknown, never released.
func (c *callCharge) send() {
	if c != nil {
		c.sent = true
	}
}

// unsent records that the send failed before anything left.
func (c *callCharge) unsent() {
	if c != nil {
		c.sent, c.status, c.complete = false, 0, false
	}
}

// answer records the upstream's answer: its status, and whether it was
// received whole (a body read to its end, a stream that completed).
func (c *callCharge) answer(status int, complete bool) {
	if c != nil {
		c.sent, c.status, c.complete = true, status, complete
	}
}

// reserveCall reserves one priced call before the upstream is called. It
// returns false when it answered the request: over a budget (429), a
// budget without an approved per-call rate (422), or the quota state
// unavailable (503); the upstream is then never called. The charge is nil
// when budgets are off or no policy applies; settleCall must run once the
// call ended, whatever happened. describe runs only with budgets on, so a
// gateway without them hashes no connection.
func (s *Server) reserveCall(w http.ResponseWriter, r *http.Request, describe func() quotaCall) (*callCharge, bool) {
	c := s.current(r)
	if !c.Features["budget_limits"] {
		return nil, true
	}
	u := usageFor(r)
	if u == nil || s.quotaRepository() == nil {
		s.fail(w, r, 503, "quota_unavailable", "Quota admission unavailable", errNoStorage)
		return nil, false
	}
	if !s.captureAttribution(w, r) {
		return nil, false
	}
	call := describe()
	a := store.QuotaAdmission{ID: corekit.RandomHex(16), Unit: call.unit, Variant: call.variant, UnitCount: config.QuotaCallMeasurement, ProviderID: call.providerID, UpstreamModel: call.model, Connection: call.connection, ProfileError: call.reason}
	s.quotaIdentity(r, u, nil, &a)
	if a.Model == "" {
		// The request names no model (an MCP tool, a container created
		// without one): a policy over a model sees the call's own name.
		a.Model = call.model
		if call.unit == config.QuotaUnitToolCall {
			a.Model = "mcp:" + call.providerID + "/" + call.model
		}
	}
	// Token ceilings protect a model's capacity; a call has no tokens.
	a.EnforceTPM, a.EnforceTPD = false, false
	ctx, cancel := s.admissionContext(r.Context())
	reservation, e := s.quotaRepository().ReserveQuota(ctx, c.Quotas, a)
	cancel()
	if e != nil {
		var exceeded *store.QuotaExceeded
		var limit *store.QuotaProfileLimit
		switch {
		case errors.As(e, &exceeded):
			s.logQuotaTemporaryDenial(r.Context(), exceeded)
			s.quotaRefused(w, r, exceeded, quotaRefusalMessageFor(exceeded, quotaCallReservation))
		case customerQuotaError(w, e):
		case errors.As(e, &limit):
			problem(w, 422, "quota_profile_unsupported", "Protected calls require an approved per-call rate (reason: "+limit.Reason+")")
		case errors.Is(e, store.ErrQuotaProfile):
			reason := call.reason
			if reason == "" {
				reason = "approved_" + call.unit + "_rate_required"
			}
			problem(w, 422, "quota_profile_unsupported", "Protected calls require an approved per-call rate (reason: "+reason+")")
		default:
			s.failAs(w, r, "quota_admission_failed", 503, "quota_unavailable", "Quota state unavailable or base changed; the call was not sent", e)
		}
		return nil, false
	}
	if reservation == nil {
		return nil, true
	}
	w.Header().Set("X-Gateway-Quota-Reservation", reservation.ID)
	setQuotaRemaining(w.Header(), reservation)
	return &callCharge{reservation: reservation}, true
}

// settleCall decides a priced call's reservation, once: released when
// nothing was sent; one call at the rate when the upstream answered with
// success and the answer was received whole; a known zero when the
// upstream refused before any work (a client error other than 408, 503
// or 529); unknown otherwise (no answer, a server error, an answer cut
// short), held at the reserved amount until an audited release or a
// reconciliation, never estimated.
func (s *Server) settleCall(r *http.Request, c *callCharge) {
	if c == nil || c.done {
		return
	}
	c.done = true
	charge := store.ChargeSettlement{ReservationID: c.reservation.ID, Unit: c.reservation.Unit, Tokens: &config.QuotaTokens{}}
	var units int64
	switch {
	case !c.sent:
		charge.NoAttempt = true
	case c.complete && c.status >= 200 && c.status < 300:
		units = config.QuotaCallMeasurement
		charge.Known, charge.Units = true, &units
	case usagerepo.RefusedBeforeWork(c.status):
		charge.Known, charge.Units = true, &units
	}
	s.settleQuotaSeparately(r, charge)
}
