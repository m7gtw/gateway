package gateway

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Opt-in response headers of server.response_headers.
const (
	attemptsHeader    = "X-Gateway-Attempts"
	servedModelHeader = "X-Gateway-Served-Model"
	costHeader        = "X-Gateway-Cost-USD"
)

// quotaRemainingHeaders are the server.response_headers.quota_remaining
// headers, one per quota dimension, in the order of quotaRemainingDimensions.
var (
	quotaRemainingDimensions = [...]string{"tokens", "tokens_day", "day", "week", "month", "quarter", "year", "lifetime"}
	quotaRemainingHeaders    = [...]string{
		"X-Gateway-Quota-Remaining-Tokens-Minute", "X-Gateway-Quota-Remaining-Tokens-Day",
		"X-Gateway-Quota-Remaining-USD-Day", "X-Gateway-Quota-Remaining-USD-Week", "X-Gateway-Quota-Remaining-USD-Month",
		"X-Gateway-Quota-Remaining-USD-Quarter", "X-Gateway-Quota-Remaining-USD-Year", "X-Gateway-Quota-Remaining-USD-Lifetime",
	}
)

// setQuotaRemaining reports, per dimension, the least that the caller's own
// counters charged by this reservation have left, the reservation included:
// tokens as an integer, money as an exact US$ decimal. A counter of another
// subject (global, provider, model, organization, customer, a client of a
// clients policy) is the operator's inventory and never reported, nor is a
// soft budget's internal ceiling. The reservation carries counters only
// when the admission asked for them (server.response_headers.quota_remaining).
func setQuotaRemaining(h http.Header, reservation *store.QuotaReservation) {
	if len(reservation.Remaining) == 0 {
		return
	}
	for i, dimension := range quotaRemainingDimensions {
		least, found := int64(0), false
		for _, counter := range reservation.Remaining {
			if counter.Dimension != dimension || !quotarepo.OwnSubject(counter.Subject, false) || counter.Limit <= 0 || counter.Limit == math.MaxInt64 {
				continue
			}
			if left := max(counter.Limit-counter.Used, 0); !found || left < least {
				least, found = left, true
			}
		}
		switch {
		case !found:
		case i < 2:
			h.Set(quotaRemainingHeaders[i], strconv.FormatInt(least, 10))
		default:
			h.Set(quotaRemainingHeaders[i], config.QuotaUSD(least))
		}
	}
}

// rateLimitValue keeps a provider's budget value only when it looks like
// one (a count, a duration such as 6m0s, or a timestamp); anything else is
// dropped rather than relayed.
var rateLimitValue = lazyregexp.New(`^[0-9A-Za-z.:+-]{1,64}$`)

// servedModelName keeps a target model only when it is a plain model name.
// A path or an ARN (Vertex publishers/..., a Bedrock inference profile with
// its account number) stays inside the gateway.
var servedModelName = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)

// addResponseDetails sets the headers that describe the provider response
// being relayed: its rate-limit budget, the target that answered and the
// sends it took. Called where a route chooses the response, before its
// status is written.
func (s *Server) addResponseDetails(w http.ResponseWriter, r *http.Request, upstream *http.Response, target config.Target) {
	// A subscription answer keeps the provider's own headers,
	// whatever the operator's response header options.
	s.relaySubscriptionResponse(w, r, upstream)
	opt := s.current(r).Server.ResponseHeaders
	if !opt.Any() {
		return
	}
	h := w.Header()
	if opt.ProviderRateLimits && upstream != nil {
		for _, name := range config.ProviderRateLimitHeaders {
			if values := upstream.Header.Values(name); len(values) == 1 && rateLimitValue.MatchString(values[0]) {
				h.Set(name, values[0])
			}
		}
	}
	if opt.ServedTarget && servedModelName.MatchString(target.Model) {
		h.Set(servedModelHeader, target.Model)
	}
	if n := providerSends(usageFor(r)); opt.Attempts && n > 0 {
		h.Set(attemptsHeader, strconv.Itoa(n))
	}
}

// providerSends counts the request's provider sends as the request events
// do: the noted sends, or the attempts of a route that does not note them.
func providerSends(u *usageState) int {
	if u == nil {
		return 0
	}
	if u.sends > 0 {
		return u.sends
	}
	return u.attempts
}

// knownCost is the request's valued cost in USD, exactly as the request log
// and request events value it, earlier sends included, or false when it is
// not known: valuation off, no send, no price, usage not proven, a
// non-success answer or an indeterminate durable outcome. Unknown is never
// sent as zero.
func knownCost(c *config.Config, u *usageState, status int) (string, bool) {
	return costOf(c, u, status, true)
}

// lastSendCost is the cost of the request's last send on its own, which the
// per-provider cost metric labels with that send's provider and model: an
// earlier send to another provider whose outcome is unknown (attempt charge
// lines) does not hide the answering provider's known cost there.
func lastSendCost(c *config.Config, u *usageState, status int) (string, bool) {
	return costOf(c, u, status, false)
}

func costOf(c *config.Config, u *usageState, status int, request bool) (string, bool) {
	v, ok := valuationFor(c, u, status, request)
	if !ok {
		return "", false
	}
	return costAmount(v)
}

// valuationFor is the valuation costOf reads its amount from: the whole
// request's (request) or its last send's; false when valuation is off, no
// send was valued or the durable outcome is indeterminate.
func valuationFor(c *config.Config, u *usageState, status int, request bool) (store.UsageValuation, bool) {
	if u == nil || !c.Features["usage_valuation"] || u.valuation == nil {
		return store.UsageValuation{}, false
	}
	rate, reason, tokens := u.valuationInputs()
	if u.durable != nil && u.durable.indeterminate() {
		return store.UsageValuation{}, false
	}
	n := streamCounts{input: u.inputTokens, output: u.outputTokens, cached: u.cachedInput, tier: u.serviceTier}
	if !request {
		return sendValuationOf(status, n, u.mediaUnits, u.valuationImageTokens(), rate, reason, tokens), true
	}
	return u.valuationOf(status, n, u.mediaUnits, u.valuationImageTokens(), rate, reason, tokens), true
}

// valuationOf is the whole valuation the usage ledger records for these
// counters, the request's earlier sends included: the cost header and
// trailer read its amount.
func (u *usageState) valuationOf(status int, n streamCounts, media *string, images *store.ImageTokens, rate *store.RateSnapshot, reason string, tokens *config.QuotaTokens) store.UsageValuation {
	return u.composeLines(countsEvent(status, n, media, images, tokens), sendValuationOf(status, n, media, images, rate, reason, tokens))
}

// sendValuationOf is the valuation of one send's counters, without the
// request's earlier sends.
func sendValuationOf(status int, n streamCounts, media *string, images *store.ImageTokens, rate *store.RateSnapshot, reason string, tokens *config.QuotaTokens) store.UsageValuation {
	return evaluateUsage(countsEvent(status, n, media, images, tokens), rate, reason)
}

func countsEvent(status int, n streamCounts, media *string, images *store.ImageTokens, tokens *config.QuotaTokens) store.UsageEvent {
	return store.UsageEvent{Status: status, InputTokens: n.input, OutputTokens: n.output, CachedInputTokens: n.cached, ServiceTier: n.tier, MediaUnits: media, ImageTokens: images, Tokens: tokens}
}

// pricingCoverageOf is the pricing coverage status of an answered call,
// labelled with the provider and model that answered: its last
// send's valuation, classified. A call whose durable outcome is not settled
// yet is partial: its final usage is not known.
func pricingCoverageOf(u *usageState, status int) string {
	if u == nil || u.valuation == nil {
		return usagerepo.PricingUnavailable
	}
	rate, reason, tokens := u.valuationInputs()
	if u.durable != nil && u.durable.indeterminate() {
		return usagerepo.PricingPartial
	}
	return usagerepo.PricingCoverage(sendValuationOf(status, streamCounts{input: u.inputTokens, output: u.outputTokens, cached: u.cachedInput, tier: u.serviceTier}, u.mediaUnits, u.valuationImageTokens(), rate, reason, tokens))
}

// streamCounts are the reported counters a cost is valued from.
type streamCounts struct {
	input, output, cached *int64
	tier                  string
}

// costAmount is the exact valued amount, trailing zeros trimmed, or false
// when the valuation is not known.
func costAmount(v store.UsageValuation) (string, bool) {
	if v.State != "known" || v.AmountUSD == nil {
		return "", false
	}
	return trimAmount(*v.AmountUSD), true
}

// trimAmount is the same exact decimal without its trailing zeros.
func trimAmount(amount string) string {
	if strings.Contains(amount, ".") {
		amount = strings.TrimRight(strings.TrimRight(amount, "0"), ".")
	}
	return amount
}

// declareCostTrailer announces the cost trailer before any status is
// written: a streamed or passed-through answer is on its way before its cost
// is known, so the cost can only follow it.
func declareCostTrailer(c *config.Config, r *http.Request, h http.Header) bool {
	if !c.Server.ResponseHeaders.Cost || !inferencePath(r.URL.Path) || isInternalCall(r) {
		return false
	}
	h.Set("Trailer", costHeader)
	return true
}

// finishCost sends the known cost: as a header while the answer is still
// held (it then has a Content-Length, which carries no trailer), else as the
// declared trailer. Called once the handler has returned.
func finishCost(c *config.Config, rec *statusWriter, u *usageState) {
	amount, known := knownCost(c, u, rec.statusOrOK())
	if rec.holding || !rec.wrote {
		rec.Header().Del("Trailer")
	}
	if known {
		rec.Header().Set(costHeader, amount)
		// The same amount in the body of an answer still held.
		rec.addBodyCost(amount)
	}
}
