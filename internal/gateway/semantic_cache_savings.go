package gateway

import (
	"encoding/json"
	"math/big"
	"time"

	"github.com/m7gtw/gateway/internal/cachebackend"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Savings of a chat answer cache hit (cache_hit_savings). A hit calls no
// provider, so it has no usage of its own to value. What it saved is what
// the call that produced the stored answer measured and cost, and that is
// only known when it is kept: the answer is stored with a record of its
// call, and a hit copies the record into its usage event. Nothing is priced
// when the hit is served, so a later price change, an alias repointed to
// another model or a discount never moves a saving already made, and an
// answer stored without a record (before the flag, or by an earlier release)
// saves an unknown amount, never an estimate.
//
// A saving is not spend. It lives in its own fields of the usage event; the
// hit's valuation, the quota settlement, budgets, allowances and charges
// read none of them.

const cacheHitSavingsFlag = "cache_hit_savings"

// cachedCall is the record an entry keeps of the provider call that produced
// its answer. The field names are short because the record is sealed with
// every stored answer. A nil counter or an empty cost was unknown when the
// call ran and stays unknown.
type cachedCall struct {
	// At is when the call was valued, which is when it finished.
	At time.Time `json:"at"`
	// Organization is the organization the call was made in. An answer
	// shared across organizations (chat_cache_cross_tenant) is replayed in
	// another one, and what a call cost its organization is not shown there.
	Organization      string `json:"org,omitempty"`
	InputTokens       *int64 `json:"in,omitempty"`
	OutputTokens      *int64 `json:"out,omitempty"`
	CachedInputTokens *int64 `json:"cached,omitempty"`
	ReasoningTokens   *int64 `json:"reasoning,omitempty"`
	// CostUSD is the request's known valuation, the amount its usage event
	// recorded; PriceSource is the source of the rate that valued it.
	CostUSD     string `json:"cost,omitempty"`
	PriceSource string `json:"source,omitempty"`
	// DurationMS is the call's time to complete as its usage event records
	// it, and TTFBMS its time to the first byte when that was measured.
	DurationMS int64  `json:"ms"`
	TTFBMS     *int64 `json:"ttfb,omitempty"`
}

// cacheHitRecord is a chat cache hit served with cache_hit_savings on: the
// alias its metrics are labelled with and the record its entry kept, nil
// for an entry stored without one.
type cacheHitRecord struct {
	alias string
	call  *cachedCall
}

// noteCacheHit records the hit for settleCacheSavings. The tokens the hit
// avoided are the stored call's own measurement when the entry kept it: a
// streamed answer is stored reassembled, and may carry no usage block. The
// record of a call made in another organization is not this request's to
// read: its saving is unknown here.
func (u *usageState) noteCacheHit(alias string, origin []byte) {
	hit := &cacheHitRecord{alias: alias, call: decodeCachedCall(origin)}
	u.savingState().hit = hit
	if call := hit.call; call != nil && call.Organization != u.organization {
		hit.call = nil
	}
	if call := hit.call; call != nil {
		if call.InputTokens != nil {
			u.avoidedInput = call.InputTokens
		}
		if call.OutputTokens != nil {
			u.avoidedOutput = call.OutputTokens
		}
	}
}

// cachedCostDecimal is the shape of a valuation amount: plain decimal
// digits, as the ledger's NUMERIC prints them. Anything else a number
// parser would accept (a fraction, an exponent, a sign) is refused, because
// the amount goes to a NUMERIC column and to a counter as it is.
var cachedCostDecimal = lazyregexp.New(`^[0-9]{1,24}(\.[0-9]{1,24})?$`)

// The bounds of a record's counters: a week for a duration and 2^40 tokens,
// both far past any real call, so that a sum of savings cannot overflow.
const (
	cachedCallMaxMS     = 7 * 24 * 60 * 60 * 1000
	cachedCallMaxTokens = 1 << 40
)

// decodeCachedCall reads an entry's record. The cache is treated as
// untrusted even after authenticated decryption: a record that does not
// parse, or carries a counter outside its bounds or an amount that is not a
// plain non-negative decimal, is no record, and the saving is unknown.
func decodeCachedCall(origin []byte) *cachedCall {
	if len(origin) == 0 || len(origin) > cachebackend.SemanticOriginMax {
		return nil
	}
	var call cachedCall
	if json.Unmarshal(origin, &call) != nil || call.At.IsZero() || call.DurationMS < 0 || call.DurationMS > cachedCallMaxMS {
		return nil
	}
	if call.TTFBMS != nil && (*call.TTFBMS < 0 || *call.TTFBMS > cachedCallMaxMS) {
		return nil
	}
	for _, n := range []*int64{call.InputTokens, call.OutputTokens, call.CachedInputTokens, call.ReasoningTokens} {
		if n != nil && (*n < 0 || *n > cachedCallMaxTokens) {
			return nil
		}
	}
	if call.CostUSD != "" && !cachedCostDecimal.MatchString(call.CostUSD) {
		return nil
	}
	return &call
}

// cachedCallOf is the record of the request whose answer is about to be
// stored, read from the usage event the ledger is about to receive and the
// valuation it is recorded with: the cost is the request's known amount or
// nothing. A request the valuation did not price (usage_valuation off, no
// price, a plan that covered it, an earlier send of unknown outcome) keeps
// its tokens and latency and no cost. The amount is the whole request's:
// with attempt_charge_lines it includes the earlier sends of a retried or
// fallen-back request, which producing this answer also cost.
func cachedCallOf(c *config.Config, e *store.UsageEvent, u *usageState, status int) *cachedCall {
	call := &cachedCall{At: time.Now().UTC(), Organization: u.organization, InputTokens: e.InputTokens, OutputTokens: e.OutputTokens, CachedInputTokens: e.CachedInputTokens, ReasoningTokens: u.reasoningTokens, DurationMS: e.DurationMS, TTFBMS: e.TTFBMS}
	if v, ok := valuationFor(c, u, status, true); ok && v.State == "known" && v.AmountUSD != nil {
		call.CostUSD = *v.AmountUSD
		if v.Rate != nil {
			call.PriceSource = v.Rate.Source
		}
	}
	return call
}

// saving is what a hit recorded in e saved against this call. The latency
// saved is never negative: a hit slower than the call it replays saved no
// time.
func (call *cachedCall) saving(e *store.UsageEvent) *store.CacheSaving {
	latency := max(call.DurationMS-e.DurationMS, 0)
	out := &store.CacheSaving{CachedInputTokens: call.CachedInputTokens, ReasoningTokens: call.ReasoningTokens, LatencyMS: &latency}
	if call.TTFBMS != nil && e.TTFBMS != nil {
		first := max(*call.TTFBMS-*e.TTFBMS, 0)
		out.TTFBMS = &first
	}
	if call.CostUSD != "" {
		cost, at := call.CostUSD, call.At
		out.CostUSD, out.Currency, out.PricedAt, out.PriceSource = &cost, "USD", &at, call.PriceSource
	}
	return out
}

// cacheSavingState is a request's cache_hit_savings work: store is the
// answer waiting to be cached with the record of its call, hit the chat
// cache hit that served the request.
type cacheSavingState struct {
	store func(origin []byte)
	hit   *cacheHitRecord
}

// savingState returns the request's cache_hit_savings state, made on first
// use, so a request without the flag allocates nothing for it.
func (u *usageState) savingState() *cacheSavingState {
	if u.savings == nil {
		u.savings = &cacheSavingState{}
	}
	return u.savings
}

// settleCacheSavings runs once the request's usage event is built and
// before it is written. A request whose answer waits to be cached stores it
// now, with the record of this call; for a chat cache hit it returns what
// its entry kept, for the event, and counts it. It takes the event by value
// so the caller's event stays on the stack. Without cache_hit_savings neither is
// set and nothing happens.
func (s *Server) settleCacheSavings(c *config.Config, event store.UsageEvent, u *usageState, status int) *store.CacheSaving {
	e := &event
	st := u.savings
	if st == nil {
		return nil
	}
	if storeAnswer := st.store; storeAnswer != nil {
		st.store = nil
		origin, err := json.Marshal(cachedCallOf(c, e, u, status))
		if err != nil || len(origin) > cachebackend.SemanticOriginMax {
			// The answer is still worth caching; its saving is unknown.
			origin = nil
		}
		storeAnswer(origin)
	}
	hit := st.hit
	if hit == nil {
		return nil
	}
	var cost *float64
	var spared *int64
	if hit.call != nil {
		e.CacheSaving = hit.call.saving(e)
		if e.CacheSaving.CostUSD != nil {
			// A metric's value is the one float on this path; the event
			// keeps the exact decimal.
			if amount, ok := new(big.Rat).SetString(*e.CacheSaving.CostUSD); ok {
				usd, _ := amount.Float64()
				cost = &usd
			}
		}
		spared = e.CacheSaving.LatencyMS
	}
	s.metrics.SemanticCacheSaved(hit.alias, e.AvoidedInputTokens, e.AvoidedOutputTokens, cost, spared)
	return e.CacheSaving
}
