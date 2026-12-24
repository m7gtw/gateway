package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Exact chat cache (exact_chat_cache). The chat answer cache without
// an embedding model already answers identical conversations; this flag
// adds these rules to it instead of a second cache:
//   - the key always begins with the caller's organization and team, then
//     the key itself for scope key; sharing wider (the policy's share:
//     organization or all) also needs chat_cache_cross_tenant;
//   - the key covers the whole normalized request: every parameter that
//     reaches the provider, every message (the last one's fields besides
//     its text included), JSON key order and whitespace normalized;
//   - a client may ask for a shorter lifetime (X-Gateway-Cache-TTL or the
//     body field cache.ttl), never a longer one than the alias's ttl;
//   - a hit is valued as known with zero provider cost (reason cache_hit)
//     and logged, besides the cache kind already in usage and analytics.

// cacheHitZeroCost is the valuation reason of any served chat cache hit:
// evaluateUsage turns it into a known zero.
const cacheHitZeroCost = "cache_hit_zero_cost"
const providerErrorNotBilled = "provider_error_not_billed"

// evaluateUsage is store.EvaluateUsage, with any chat cache hit valued as
// known at zero: no provider was called.
func evaluateUsage(e store.UsageEvent, rate *store.RateSnapshot, reason string) store.UsageValuation {
	if reason == cacheHitZeroCost {
		zero := "0"
		return store.UsageValuation{State: "known", Reason: "cache_hit", AmountUSD: &zero, InputAmountUSD: &zero, OutputAmountUSD: &zero}
	}
	if reason == providerErrorNotBilled {
		zero := "0"
		return store.UsageValuation{State: "known", Reason: providerErrorNotBilled, AmountUSD: &zero}
	}
	if reason == subscriptionCoveredIndeterminate {
		return store.UsageValuation{State: usagerepo.ValuationCovered, Reason: usagerepo.ReasonCoveredBySubscription,
			Basis: []string{usagerepo.DurableOutcomeIndeterminate + ": admission selected the caller's provider plan"}}
	}
	if reason == subscriptionCovered || reason == subscriptionCoveredUnpriced {
		// A person's own provider plan paid: an answered request
		// is covered, with tokens and no amount. A refused one is valued
		// like any refused request.
		if e.Status < 200 || e.Status >= 300 {
			return store.EvaluateUsage(e, nil, "")
		}
		covered := store.UsageValuation{State: usagerepo.ValuationCovered, Reason: usagerepo.ReasonCoveredBySubscription}
		if reason == subscriptionCovered {
			// What it would have cost per token, when the usage proves it.
			if priced := store.EvaluateUsage(e, rate, ""); priced.State == "known" && priced.AmountUSD != nil {
				covered.ListPriceUSD, covered.Rate = priced.AmountUSD, priced.Rate
			}
		}
		return covered
	}
	return store.EvaluateUsage(e, rate, reason)
}

// canonicalCacheJSON re-encodes v with object keys sorted at every level and no
// insignificant whitespace; numbers keep their exact text. A value with a
// repeated member name, or a string that is not valid UTF-8 once decoded,
// keeps its exact bytes behind a marker: a provider may read either
// duplicate, so normalizing could merge requests it treats differently.
func canonicalCacheJSON(raw []byte) []byte {
	if repeatsMember(raw) || !utf8.Valid(raw) || bytes.Contains(raw, []byte(`\u`)) && unsafeEscapes(raw) {
		return append([]byte("raw:"), raw...)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	out, err := json.Marshal(v) // maps marshal with sorted keys
	if err != nil {
		return raw
	}
	return out
}

// exactCacheScope is the tenant prefix of a v3 key. ok is false when the
// request has no key identity.
func exactCacheScope(c *config.Config, u *usageState, k *config.Key, p *config.SemanticCachePolicy) []string {
	org, team := u.organization, k.Team
	if c.Features["chat_cache_cross_tenant"] && eehooks.SharedCacheScope != nil {
		// Sharing beyond the scope is the Enterprise module's (ee/cachesharing).
		if shared := eehooks.SharedCacheScope(p.Share, org); shared != nil {
			return shared
		}
	}
	return chatCacheTenantScope(u, team, p)
}

func chatCacheTenantScope(u *usageState, team string, p *config.SemanticCachePolicy) []string {
	scope := []string{"org:" + u.organization, "team:" + team}
	if p.EffectiveScope() == "team" && team != "" {
		return scope
	}
	if u.projectID != "" {
		scope = append(scope, "project:"+u.projectID)
	}
	return append(scope, "key:"+u.keyID)
}

// lastMessageMeta is the part of the last message the exact key covers
// besides the question text: every other field (role, name, ...) and, for
// an exact-only policy, the content itself in canonical form, so text parts
// joined by a newline never collide with one string. With an embedding
// model the content stays out: it is what is compared by meaning.
func lastMessageMeta(last json.RawMessage, withContent bool) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(last, &m) != nil {
		return last
	}
	if !withContent {
		delete(m, "content")
	}
	b, _ := json.Marshal(m)
	return canonicalCacheJSON(b)
}

// requestedCacheTTL reads the client's lifetime for the answer it is about
// to store: X-Gateway-Cache-TTL (seconds or a Go duration) or the body
// field cache.ttl (seconds or a duration string). Zero when absent or
// unreadable: the alias ttl applies.
func requestedCacheTTL(r *http.Request, opts map[string]any) time.Duration {
	parse := func(s string) time.Duration {
		s = strings.TrimSpace(s)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 && n <= 86400 {
			return time.Duration(n) * time.Second
		}
		if d, err := time.ParseDuration(s); err == nil && d >= time.Second {
			return d
		}
		return 0
	}
	if v := r.Header.Get("X-Gateway-Cache-TTL"); v != "" {
		return parse(v)
	}
	switch v := opts["ttl"].(type) {
	case float64:
		if v >= 1 && v <= 86400 {
			return time.Duration(v) * time.Second
		}
	case string:
		return parse(v)
	}
	return 0
}

// cacheTTL is the stored answer's lifetime: the client's, capped by the
// alias's.
func (sess *semanticSession) cacheTTL() time.Duration {
	limit := sess.policy.Duration()
	if sess.ttl > 0 && sess.ttl < limit {
		return sess.ttl
	}
	return limit
}

// unsafeEscapes reports a \u escape decoding would replace (a lone
// surrogate becomes U+FFFD, colliding with a real U+FFFD).
func unsafeEscapes(raw []byte) bool {
	for i := 0; i+6 <= len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if raw[i+1] == '\\' {
			i++
			continue
		}
		if raw[i+1] != 'u' {
			continue
		}
		if v, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 32); err == nil && (v >= 0xd800 && v <= 0xdfff || v == 0xfffd) {
			return true
		}
	}
	return false
}
