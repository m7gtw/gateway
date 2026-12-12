package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// Savings of a chat answer cache hit (cache_hit_savings). The oracles are
// what PostgreSQL holds: the usage event and valuation of the call that
// produced a stored answer (its tokens, its amount, the source of the rate
// that priced it, its duration), which a hit must copy to the digit and
// never recompute, and the quota counters, which a saving must never move.
// The stand-in upstream reports 3 prompt tokens and, per answer, as many
// completion tokens as it has answered (4 on a stream), and the price book
// charges 1 USD per million input tokens and 2 per million output tokens.

const savingsFlag = "cache_hit_savings"

// newCacheSavingsFixture is the cache-only fixture (the chat answer cache
// on PostgreSQL, scoped to the team, both declared keys in one team, so one
// key records what the other replays) with usage valued from a price book
// and cache_hit_savings set to flag.
func newCacheSavingsFixture(t *testing.T, flag bool) *cacheOnlyFixture {
	t.Helper()
	f := newCacheOnlyFixture(t, true)
	c := f.s.config.Load()
	for _, name := range []string{"usage_valuation", "manual_price_catalog", "request_timing"} {
		c.Features[name] = true
	}
	c.Features[savingsFlag] = flag
	for _, provider := range []string{"a", "b"} {
		c.PriceBook = append(c.PriceBook, config.ManualPrice{ProviderID: provider, ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return f
}

// savingsRow is the usage event of one request with its valuation.
type savingsRow struct {
	kind                                 string
	input, output, avoidedIn, avoidedOut *int64
	duration                             int64
	ttfb                                 *int64
	savedCost                            *string
	savedLatency                         *int64
	saving                               *store.CacheSaving
	state, reason                        string
	amount, source                       *string
}

// event waits for the usage event of the request ID and reads it.
func (f *cacheOnlyFixture) event(t *testing.T, requestID string) savingsRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var row savingsRow
	var saving []byte
	read := func() error {
		return f.conn.QueryRow(ctx, `SELECT coalesce(e.cache_kind,''),e.input_tokens,e.output_tokens,e.avoided_input_tokens,e.avoided_output_tokens,e.duration_ms,e.ttfb_ms,trim_scale(e.saved_cost_usd)::text,e.saved_latency_ms,e.cache_saving::text,coalesce(v.state,''),coalesce(v.reason,''),trim_scale(v.amount_usd)::text,r.body->>'source'
FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id LEFT JOIN gateway_usage_rate_snapshots r ON r.id=v.rate_snapshot_id WHERE e.request_id=$1`, requestID).Scan(
			&row.kind, &row.input, &row.output, &row.avoidedIn, &row.avoidedOut, &row.duration, &row.ttfb, &row.savedCost, &row.savedLatency, &saving, &row.state, &row.reason, &row.amount, &row.source)
	}
	var err error
	waitUntil(t, "the usage event of "+requestID, 10*time.Second, func() bool {
		err = read()
		return err == nil
	})
	if saving != nil {
		row.saving = &store.CacheSaving{}
		if err := json.Unmarshal(saving, row.saving); err != nil {
			t.Fatalf("cache_saving of %s: %v: %s", requestID, err, saving)
		}
	}
	return row
}

func decimalOf(v *string) string {
	if v == nil {
		return "<null>"
	}
	return *v
}

func count64(v *int64) string {
	if v == nil {
		return "<null>"
	}
	return fmt.Sprint(*v)
}

// spared is the latency a hit saved: the stored call's duration minus the
// hit's own, never negative.
func spared(origin, hit savingsRow) int64 {
	return max(origin.duration-hit.duration, 0)
}

// assertHitSpentNothing checks what a hit records about itself, which
// cache_hit_savings never changes: the cache kind, no tokens of its own,
// and the valuation exact_chat_cache gives it (a known zero, reason
// cache_hit).
func assertHitSpentNothing(t *testing.T, name string, hit savingsRow) {
	t.Helper()
	if hit.kind != "exact" || hit.input != nil || hit.output != nil || hit.state != "known" || hit.reason != "cache_hit" || decimalOf(hit.amount) != "0" {
		t.Fatalf("%s: kind=%q tokens=%s/%s valuation=%s/%s amount=%s", name, hit.kind, count64(hit.input), count64(hit.output), hit.state, hit.reason, decimalOf(hit.amount))
	}
}

// A hit records what the call that produced its stored answer cost, as that
// call's own usage event was valued, and what it measured; the hit itself
// spends nothing; and a price that changes afterwards does not change what
// a later hit on the same answer saves.
func TestCacheHitRecordsWhatItsStoredCallCostPostgres(t *testing.T) {
	f := newCacheSavingsFixture(t, true)
	started := time.Now()
	question := chatBody(user("what did the stored call cost"))
	f.record(t, question, "X-Request-Id", "savings-origin")
	origin := f.event(t, "savings-origin")
	// 3 input tokens at 1 USD and 1 output token at 2 USD per million.
	if origin.kind != "" || count64(origin.input) != "3" || count64(origin.output) != "1" || origin.state != "known" || decimalOf(origin.amount) != "0.000005" || origin.savedCost != nil || origin.savedLatency != nil || origin.saving != nil {
		t.Fatalf("the call that produced the answer: kind=%q tokens=%s/%s valuation=%s amount=%s saved=%s/%s", origin.kind, count64(origin.input), count64(origin.output), origin.state, decimalOf(origin.amount), decimalOf(origin.savedCost), count64(origin.savedLatency))
	}
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "savings-hit-1"), "")
	hit := f.event(t, "savings-hit-1")
	assertHitSpentNothing(t, "first hit", hit)
	if decimalOf(hit.savedCost) != decimalOf(origin.amount) || count64(hit.avoidedIn) != "3" || count64(hit.avoidedOut) != "1" || count64(hit.savedLatency) != fmt.Sprint(spared(origin, hit)) {
		t.Fatalf("first hit saved cost=%s tokens=%s/%s latency=%s; the stored call cost %s and took %d ms, the hit %d ms", decimalOf(hit.savedCost), count64(hit.avoidedIn), count64(hit.avoidedOut), count64(hit.savedLatency), decimalOf(origin.amount), origin.duration, hit.duration)
	}
	s := hit.saving
	if s == nil || s.CostUSD == nil || trimDecimal(*s.CostUSD) != "0.000005" || s.Currency != "USD" || s.PriceSource == "" || s.PriceSource != decimalOf(origin.source) || s.PricedAt == nil || s.PricedAt.Before(started.Add(-time.Second)) || s.PricedAt.After(time.Now().Add(time.Second)) || count64(s.LatencyMS) != count64(hit.savedLatency) {
		t.Fatalf("the hit's record: %+v (the stored call's price source is %s)", s, decimalOf(origin.source))
	}
	// The stored call's time to first byte minus the hit's, never negative.
	if origin.ttfb == nil || hit.ttfb == nil || count64(s.TTFBMS) != fmt.Sprint(max(*origin.ttfb-*hit.ttfb, 0)) {
		t.Fatalf("saved time to first byte %s; the stored call %s ms, the hit %s ms", count64(s.TTFBMS), count64(origin.ttfb), count64(hit.ttfb))
	}
	// A hundred times the price: a hit that priced its saving when served
	// would now record 0.0005.
	editLiveConfig(f.s, func(c *config.Config) {
		for i := range c.PriceBook {
			c.PriceBook[i].InputPerMillion, c.PriceBook[i].OutputPerMillion = "100", "200"
		}
	})
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "savings-hit-2"), "")
	second := f.event(t, "savings-hit-2")
	assertHitSpentNothing(t, "second hit", second)
	if decimalOf(second.savedCost) != "0.000005" || second.saving == nil || !second.saving.PricedAt.Equal(*s.PricedAt) {
		t.Fatalf("after the price change the hit saved %s, priced at %v; want the stored call's 0.000005 priced at %v", decimalOf(second.savedCost), second.saving, s.PricedAt)
	}
	// Spend is the one provider call; the savings are apart from it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var spend, saved string
	var events int
	if err := f.conn.QueryRow(ctx, `SELECT count(*),trim_scale(sum(v.amount_usd) FILTER (WHERE v.state='known'))::text,trim_scale(sum(e.saved_cost_usd))::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id`).Scan(&events, &spend, &saved); err != nil || events != 3 || spend != "0.000005" || saved != "0.00001" {
		t.Fatalf("%d events, spend %s, saved %s (%v)", events, spend, saved, err)
	}
	if got := f.chats.Load(); got != 1 {
		t.Fatalf("provider calls %d", got)
	}
	// The counters: two hits, the stored call's tokens and cost twice, and
	// the spend counter holds the one provider call alone.
	metrics := metricsText(f.s)
	for _, line := range []string{
		`gateway_semantic_cache_saved_tokens_total{model="public",type="input"} 6`,
		`gateway_semantic_cache_saved_tokens_total{model="public",type="output"} 2`,
		`gateway_semantic_cache_saved_cost_usd_total{model="public"} 1e-05`,
		`gateway_semantic_cache_saved_latency_seconds_total{model="public"} ` + strconv.FormatFloat(float64(*hit.savedLatency+*second.savedLatency)/1000, 'g', -1, 64),
		`gateway_cost_usd_total{provider="a",model="public"} 5e-06`,
	} {
		if !strings.Contains(metrics, line+"\n") {
			t.Fatalf("metrics lack %q:\n%s", line, savingLines(metrics, "saved", "gateway_cost_usd_total"))
		}
	}
}

func savingLines(text string, words ...string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		for _, w := range words {
			if strings.Contains(line, w) {
				out = append(out, line)
				break
			}
		}
	}
	return strings.Join(out, "\n")
}

// With the flag off nothing changes: an answer is stored without a record
// of its call, a hit writes none of the saving columns and keeps the
// valuation it had. Such an answer is what an earlier release stored: once
// the flag is on, a hit on it saves an unknown amount, never an estimate.
func TestCacheHitSavingsOffAndAnswersStoredBeforePostgres(t *testing.T) {
	f := newCacheSavingsFixture(t, false)
	// Without exact_chat_cache a hit's cost is unknown, reason cache_hit.
	f.s.config.Load().Features["exact_chat_cache"] = false
	question := chatBody(user("stored before the flag"))
	f.record(t, question, "X-Request-Id", "before-origin")
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "before-hit-off"), "")
	off := f.event(t, "before-hit-off")
	if off.kind != "exact" || off.state != "unknown" || off.reason != "cache_hit" || off.amount != nil || off.input != nil || count64(off.avoidedIn) != "3" || count64(off.avoidedOut) != "1" {
		t.Fatalf("flag off, the hit: kind=%q valuation=%s/%s amount=%s input=%s avoided=%s/%s", off.kind, off.state, off.reason, decimalOf(off.amount), count64(off.input), count64(off.avoidedIn), count64(off.avoidedOut))
	}
	if off.savedCost != nil || off.savedLatency != nil || off.saving != nil {
		t.Fatalf("flag off, the hit recorded a saving: cost=%s latency=%s record=%+v", decimalOf(off.savedCost), count64(off.savedLatency), off.saving)
	}
	if metrics := metricsText(f.s); strings.Contains(metrics, "gateway_semantic_cache_saved_tokens_total{") || strings.Contains(metrics, "gateway_semantic_cache_saved_cost_usd_total{") {
		t.Fatalf("flag off, savings were counted:\n%s", savingLines(metrics, "saved"))
	}
	// The flag turned on: the answer stored before it has no record.
	editLiveConfig(f.s, func(c *config.Config) { c.Features[savingsFlag] = true })
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "before-hit-on"), "")
	on := f.event(t, "before-hit-on")
	if on.kind != "exact" || on.state != "unknown" || on.reason != "cache_hit" || count64(on.avoidedIn) != "3" || count64(on.avoidedOut) != "1" {
		t.Fatalf("flag on, the hit on an earlier answer: kind=%q valuation=%s/%s avoided=%s/%s", on.kind, on.state, on.reason, count64(on.avoidedIn), count64(on.avoidedOut))
	}
	if on.savedCost != nil || on.savedLatency != nil || on.saving != nil {
		t.Fatalf("an answer stored without a record saved cost=%s latency=%s record=%+v; want unknown", decimalOf(on.savedCost), count64(on.savedLatency), on.saving)
	}
	// Counted as a hit whose tokens are known and whose cost is not: no
	// cost series, not a zero.
	metrics := metricsText(f.s)
	if !strings.Contains(metrics, `gateway_semantic_cache_saved_tokens_total{model="public",type="input"} 3`+"\n") || strings.Contains(metrics, "gateway_semantic_cache_saved_cost_usd_total{") || strings.Contains(metrics, "gateway_semantic_cache_saved_latency_seconds_total{") {
		t.Fatalf("an unknown saving in the counters:\n%s", savingLines(metrics, "saved"))
	}
	// A new answer, stored with the flag on, does carry its record.
	fresh := chatBody(user("stored after the flag"))
	f.record(t, fresh, "X-Request-Id", "after-origin")
	hitIn(t, callWith(f.s, testToken, fresh, "X-Request-Id", "after-hit"), "")
	after, stored := f.event(t, "after-hit"), f.event(t, "after-origin")
	if stored.state != "known" || stored.amount == nil || decimalOf(after.savedCost) != decimalOf(stored.amount) {
		t.Fatalf("an answer stored with the flag on: the call cost %s (%s), the hit saved %s", decimalOf(stored.amount), stored.state, decimalOf(after.savedCost))
	}
}

// A stored call whose cost was not known (here: no price for its model)
// leaves the saved cost unknown; its tokens and latency were measured and
// are recorded.
func TestCacheHitSavingsUnknownWhenTheStoredCallWasUnpricedPostgres(t *testing.T) {
	f := newCacheSavingsFixture(t, true)
	f.s.config.Load().PriceBook = nil
	question := chatBody(user("an unpriced stored call"))
	f.record(t, question, "X-Request-Id", "unpriced-origin")
	origin := f.event(t, "unpriced-origin")
	if origin.state == "known" || origin.amount != nil {
		t.Fatalf("the stored call was priced: %s %s", origin.state, decimalOf(origin.amount))
	}
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "unpriced-hit"), "")
	hit := f.event(t, "unpriced-hit")
	assertHitSpentNothing(t, "hit", hit)
	if hit.savedCost != nil || hit.saving == nil || hit.saving.CostUSD != nil || hit.saving.Currency != "" || hit.saving.PricedAt != nil || hit.saving.PriceSource != "" {
		t.Fatalf("saved cost of an unpriced stored call: %s, record %+v; want unknown", decimalOf(hit.savedCost), hit.saving)
	}
	if count64(hit.savedLatency) != fmt.Sprint(spared(origin, hit)) || count64(hit.avoidedIn) != "3" || count64(hit.avoidedOut) != "1" {
		t.Fatalf("saved latency %s (the stored call took %d ms, the hit %d ms), tokens %s/%s", count64(hit.savedLatency), origin.duration, hit.duration, count64(hit.avoidedIn), count64(hit.avoidedOut))
	}
	if metrics := metricsText(f.s); strings.Contains(metrics, "gateway_semantic_cache_saved_cost_usd_total{") {
		t.Fatalf("an unknown saved cost was counted:\n%s", savingLines(metrics, "saved"))
	}
}

// A streamed answer is stored with the record of its stream, and a hit
// replayed as a stream, or as JSON, records it.
func TestCacheHitSavingsStreamsPostgres(t *testing.T) {
	f := newCacheSavingsFixture(t, true)
	// stream_usage is what reads a stream's reported usage.
	f.s.config.Load().Features["stream_usage"] = true
	stream := `{"model":"public","stream":true,"messages":[{"role":"user","content":"a streamed call"}]}`
	var before int
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if w := callWith(f.s, semOtherToken, stream, "X-Request-Id", "stream-origin"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("streamed recording: %d %v", w.Code, w.Header())
	}
	waitUntil(t, "the streamed answer to be stored", 10*time.Second, func() bool {
		rows := before
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows == before+1
	})
	origin := f.event(t, "stream-origin")
	// 3 input tokens at 1 USD and 4 output tokens at 2 USD per million.
	if origin.state != "known" || decimalOf(origin.amount) != "0.000011" || count64(origin.input) != "3" || count64(origin.output) != "4" {
		t.Fatalf("the streamed call: %s %s tokens %s/%s", origin.state, decimalOf(origin.amount), count64(origin.input), count64(origin.output))
	}
	replay := callWith(f.s, testToken, stream, "X-Request-Id", "stream-hit")
	if replay.Code != 200 || replay.Header().Get("X-Gateway-Cache") != "hit" || replay.Header().Get("Content-Type") != "text/event-stream" || !strings.HasSuffix(strings.TrimSpace(replay.Body.String()), "data: [DONE]") {
		t.Fatalf("stream replay: %d %v %s", replay.Code, replay.Header(), replay.Body)
	}
	hit := f.event(t, "stream-hit")
	assertHitSpentNothing(t, "stream hit", hit)
	if decimalOf(hit.savedCost) != "0.000011" || count64(hit.avoidedIn) != "3" || count64(hit.avoidedOut) != "4" || count64(hit.savedLatency) != fmt.Sprint(spared(origin, hit)) {
		t.Fatalf("stream hit saved cost=%s tokens=%s/%s latency=%s (the stream took %d ms, the hit %d ms)", decimalOf(hit.savedCost), count64(hit.avoidedIn), count64(hit.avoidedOut), count64(hit.savedLatency), origin.duration, hit.duration)
	}
	if origin.ttfb == nil || hit.ttfb == nil || hit.saving == nil || count64(hit.saving.TTFBMS) != fmt.Sprint(max(*origin.ttfb-*hit.ttfb, 0)) {
		t.Fatalf("saved time to first byte: record %+v; the stream %s ms, the hit %s ms", hit.saving, count64(origin.ttfb), count64(hit.ttfb))
	}
	// The same answer replayed as JSON.
	hitIn(t, callWith(f.s, testToken, chatBody(user("a streamed call")), "X-Request-Id", "stream-hit-json"), "")
	if asJSON := f.event(t, "stream-hit-json"); decimalOf(asJSON.savedCost) != "0.000011" || count64(asJSON.avoidedOut) != "4" {
		t.Fatalf("JSON replay of the stream saved %s, output %s", decimalOf(asJSON.savedCost), count64(asJSON.avoidedOut))
	}
	// A stream whose usage was not read (stream_usage off) was not
	// measured: its answer is stored, and a hit on it saves an unknown
	// cost, never an estimate from the tokens its stored answer names, and
	// the time the stream took.
	f.s.config.Load().Features["stream_usage"] = false
	unmeasured := `{"model":"public","stream":true,"messages":[{"role":"user","content":"an unmeasured stream"}]}`
	if w := callWith(f.s, semOtherToken, unmeasured, "X-Request-Id", "unmeasured-origin"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("unmeasured recording: %d %v", w.Code, w.Header())
	}
	waitUntil(t, "the unmeasured answer to be stored", 10*time.Second, func() bool {
		var rows int
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows == before+2
	})
	blind := f.event(t, "unmeasured-origin")
	if blind.state == "known" || blind.input != nil {
		t.Fatalf("the unmeasured stream was valued: %s, input %s", blind.state, count64(blind.input))
	}
	if w := callWith(f.s, testToken, unmeasured, "X-Request-Id", "unmeasured-hit"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("replay of the unmeasured stream: %d %v", w.Code, w.Header())
	}
	unknown := f.event(t, "unmeasured-hit")
	assertHitSpentNothing(t, "hit on the unmeasured stream", unknown)
	if unknown.savedCost != nil || count64(unknown.avoidedIn) != "3" || count64(unknown.avoidedOut) != "4" || unknown.saving == nil || unknown.saving.CostUSD != nil || count64(unknown.savedLatency) != fmt.Sprint(spared(blind, unknown)) {
		t.Fatalf("hit on the unmeasured stream saved cost=%s tokens=%s/%s latency=%s record=%+v", decimalOf(unknown.savedCost), count64(unknown.avoidedIn), count64(unknown.avoidedOut), count64(unknown.savedLatency), unknown.saving)
	}
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d", got)
	}
}

// A cache-only hit and a hit in a cache group record their savings like
// any other, and the group keeps them apart: a hit in one group saves what
// that group's own stored call cost.
func TestCacheHitSavingsCacheOnlyAndGroupsPostgres(t *testing.T) {
	f := newCacheSavingsFixture(t, true)
	f.s.config.Load().Features["cache_groups"] = true
	question := chatBody(user("recorded for the suite"))
	// Two recordings of the same question: the upstream's first answer has
	// 1 output token, its second 2.
	f.record(t, question, "X-Request-Id", "suite-a-origin", groupHeader, "suite-a")
	f.record(t, question, "X-Request-Id", "suite-b-origin", groupHeader, "suite-b")
	a, b := f.event(t, "suite-a-origin"), f.event(t, "suite-b-origin")
	if decimalOf(a.amount) != "0.000005" || decimalOf(b.amount) != "0.000007" {
		t.Fatalf("the two recordings cost %s and %s", decimalOf(a.amount), decimalOf(b.amount))
	}
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "suite-a-replay", groupHeader, "suite-a", "Cache-Control", cacheOnlyHeader), "suite-a")
	hitIn(t, callWith(f.s, testToken, question, "X-Request-Id", "suite-b-replay", groupHeader, "suite-b", "Cache-Control", cacheOnlyHeader), "suite-b")
	replayA, replayB := f.event(t, "suite-a-replay"), f.event(t, "suite-b-replay")
	assertHitSpentNothing(t, "replay in suite-a", replayA)
	assertHitSpentNothing(t, "replay in suite-b", replayB)
	if decimalOf(replayA.savedCost) != "0.000005" || count64(replayA.avoidedOut) != "1" || decimalOf(replayB.savedCost) != "0.000007" || count64(replayB.avoidedOut) != "2" {
		t.Fatalf("replays saved %s (output %s) and %s (output %s)", decimalOf(replayA.savedCost), count64(replayA.avoidedOut), decimalOf(replayB.savedCost), count64(replayB.avoidedOut))
	}
	// A cache-only miss saves nothing and records nothing.
	refused(t, callWith(f.s, testToken, question, "X-Request-Id", "suite-c-replay", groupHeader, "suite-c", "Cache-Control", cacheOnlyHeader), "public")
	if miss := f.event(t, "suite-c-replay"); miss.kind != "" || miss.savedCost != nil || miss.saving != nil {
		t.Fatalf("a cache-only miss: kind=%q saved=%s record=%+v", miss.kind, decimalOf(miss.savedCost), miss.saving)
	}
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d, want the two recordings", got)
	}
}

// The money path. On a customer with a budget allowance, under durable
// usage, the provider call is counted once and a hit moves no counter and
// leaves no reservation open, while it records a saving larger than zero:
// a saving never reaches a budget, a quota, an allowance or a charge.
func TestCacheHitSavingsNeverReachTheMoneyPathPostgres(t *testing.T) {
	f := newCustomerFixture(t, "usage_valuation", "manual_price_catalog", "semantic_cache", savingsFlag)
	editLiveConfig(f.s, func(cfg *liveConfig) {
		cfg.PriceBook = []config.ManualPrice{{ProviderID: "provider", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z"}}
		cfg.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	})
	if w := f.admin("PUT", "/trusted-keys/"+f.s.base.Keys[0].ID, `{}`); w.Code != 200 {
		t.Fatal("trust", w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme", `{"name":"Acme"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := f.admin("PUT", "/organizations/"+f.team+"/acme/members/alice", `{"model_allowances":[{"model":"public","budget_usd":"1","budget_period":"day","fallback_model":"cheap"}]}`); w.Code != 200 {
		t.Fatal("member", w.Code, w.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// money is what the ledger holds: open reservations, every counter's
	// units and the known spend.
	money := func() (open int, counters string, spend string) {
		t.Helper()
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state IN('reserved','unknown')) FROM gateway_quota_reservations`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if err := f.conn.QueryRow(ctx, `SELECT coalesce(string_agg(subject||'/'||dimension||'='||used, ',' ORDER BY subject,subject_id,dimension,window_start),'') FROM gateway_quota_counters`).Scan(&counters); err != nil {
			t.Fatal(err)
		}
		if err := f.conn.QueryRow(ctx, `SELECT coalesce(trim_scale(sum(amount_usd) FILTER (WHERE state='known'))::text,'') FROM gateway_usage_valuations`).Scan(&spend); err != nil {
			t.Fatal(err)
		}
		return
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":8}`
	paying := map[string]string{config.CustomerOrgHeader: "acme", config.CustomerMemberHeader: "alice"}
	if w := customerCall(f.s, testToken, request, paying); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" || f.calls.Load() != 1 {
		t.Fatal("the provider call", w.Code, w.Header(), w.Body.String())
	}
	waitUntil(t, "the answer to be stored", 10*time.Second, func() bool {
		var rows int
		if err := f.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_semantic_cache`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows == 1
	})
	var open int
	var counters, spend string
	waitUntil(t, "the provider call's reservation to settle", 10*time.Second, func() bool {
		open, counters, spend = money()
		return open == 0 && spend != ""
	})
	// 2 input tokens at 1 USD and 1 output token at 2 USD per million.
	if spend != "0.000004" || !strings.Contains(counters, "=") {
		t.Fatalf("the provider call: spend %s, counters %q", spend, counters)
	}
	for i := 1; i <= 3; i++ {
		if w := customerCall(f.s, testToken, request, paying); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "hit" {
			t.Fatal("hit", i, w.Code, w.Header(), w.Body.String())
		}
	}
	var hits int
	var saved string
	waitUntil(t, "the hits' usage events and reservations", 10*time.Second, func() bool {
		if err := f.conn.QueryRow(ctx, `SELECT count(*),coalesce(trim_scale(sum(saved_cost_usd))::text,'') FROM gateway_usage_events WHERE cache_kind IS NOT NULL`).Scan(&hits, &saved); err != nil {
			t.Fatal(err)
		}
		open, _, _ = money()
		return hits == 3 && open == 0
	})
	if saved != "0.000012" {
		t.Fatalf("three hits saved %s, want three times the call's 0.000004", saved)
	}
	if _, after, spent := money(); after != counters || spent != "0.000004" || f.calls.Load() != 1 {
		t.Fatalf("after three hits: counters %q, were %q; spend %s; provider calls %d", after, counters, spent, f.calls.Load())
	}
}

// What a hit saves is read by alias, team, key and organization through the
// usage query, and stays in its organization: Acme and Globex each ask the
// same question, each has its own stored answer, and neither's sessions
// see the other's hits or savings. The request journey shows the record to
// the request's own team alone.
func TestCacheSavingsAnalyticsStayInTheirOrganizationPostgres(t *testing.T) {
	l := newCostLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["semantic_cache"], c.Features[savingsFlag], c.Features["request_journey"], c.Features["request_logs"] = true, true, true, true
		c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h"}
	})
	stored := func(n int) {
		t.Helper()
		l.waitFor("the answer to be stored", func() bool { return l.count(`SELECT count(*) FROM gateway_semantic_cache`) == n })
	}
	// Acme's call answers 100 output tokens and is replayed twice; Globex's
	// answers 5000 and is replayed once.
	l.chat(testToken, "save-acme-origin", 100)
	stored(1)
	l.chat(testToken, "save-acme-hit-1", 100)
	l.chat(testToken, "save-acme-hit-2", 100)
	l.chat(globexToken, "save-globex-origin", 5000)
	stored(2)
	l.chat(globexToken, "save-globex-hit", 5000)
	l.waitFor("the hits' usage events", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE cache_kind IS NOT NULL AND saved_cost_usd IS NOT NULL`) == 3
	})
	const metrics = "cache_hits,saved_cost_usd,saved_cost_hits,saved_input_tokens,saved_output_tokens,saved_latency_ms,saved_latency_hits"
	type answer struct {
		Columns     []string `json:"columns"`
		Rows        [][]any  `json:"rows"`
		Currency    string   `json:"currency"`
		SavingsNote string   `json:"savings_note"`
		CostNote    string   `json:"cost_note"`
	}
	query := func(cookie, q string) answer {
		t.Helper()
		got := adminGet(l.s, "/api/v1/admin/analytics/query?"+q, cookie)
		if got.Code != 200 {
			t.Fatal(q, got.Code, got.Body.String())
		}
		var a answer
		if err := json.Unmarshal(got.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	// row renders one row as column=value, the saved cost without trailing
	// zeros and the latency left out (asserted on its own).
	row := func(a answer, i int) string {
		var cells []string
		for j, c := range a.Columns {
			if c == "saved_latency_ms" {
				continue
			}
			v := a.Rows[i][j]
			if c == "saved_cost_usd" {
				v = trimDecimal(v)
			}
			cells = append(cells, fmt.Sprintf("%s=%v", c, v))
		}
		return strings.Join(cells, " ")
	}
	twice := func(output int) string {
		cost, _ := new(big.Rat).SetString(requestCost(output))
		return strings.TrimRight(strings.TrimRight(cost.Add(cost, cost).FloatString(9), "0"), ".")
	}
	acmeRow := "cache_hits=2 saved_cost_usd=" + twice(100) + " saved_cost_hits=2 saved_input_tokens=20 saved_output_tokens=200 saved_latency_hits=2"
	globexRow := "cache_hits=1 saved_cost_usd=" + requestCost(5000) + " saved_cost_hits=1 saved_input_tokens=10 saved_output_tokens=5000 saved_latency_hits=1"
	// Each team administrator: its own team's savings, by alias, team and
	// key, and never the other organization's.
	for _, c := range []struct {
		name, cookie, team, key, want string
	}{{"Acme", l.acmeUser, l.acmeTeam, "test", acmeRow}, {"Globex", l.globexUser, l.globTeam, "globex", globexRow}} {
		for dimension, value := range map[string]string{"model": "public", "team": c.team, "key_id": c.key} {
			a := query(c.cookie, "group_by="+dimension+"&metrics="+metrics)
			if len(a.Rows) != 1 || row(a, 0) != dimension+"="+value+" "+c.want {
				t.Fatalf("%s by %s: %v %v, want %s=%s %s", c.name, dimension, a.Columns, a.Rows, dimension, value, c.want)
			}
			if a.Currency != "USD" || !strings.Contains(a.SavingsNote, "not spend") || a.CostNote != "" {
				t.Fatalf("%s by %s: currency %q, notes %q %q", c.name, dimension, a.Currency, a.SavingsNote, a.CostNote)
			}
		}
	}
	// Naming the other organization's team or key is refused or empty.
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?team="+l.globTeam+"&metrics="+metrics, l.acmeUser); got.Code != 403 {
		t.Fatalf("Acme naming Globex's team: %d %s", got.Code, got.Body)
	}
	if a := query(l.acmeUser, "group_by=key_id&key_id=globex&metrics="+metrics); len(a.Rows) != 0 {
		t.Fatalf("Acme filtering by Globex's key: %v", a.Rows)
	}
	// The organization admin of Acme sees Acme alone, by organization.
	if a := query(l.orgAdmin, "group_by=organization&metrics="+metrics); len(a.Rows) != 1 || row(a, 0) != "organization="+l.acme+" "+acmeRow {
		t.Fatalf("Acme's organization admin: %v %v", a.Columns, a.Rows)
	}
	// The global administrator sees both, each under its organization, and
	// over time: one day bucket holds every hit.
	a := query(l.admin, "group_by=organization&order_by=organization&order=asc&metrics="+metrics)
	want := map[string]string{l.acme: acmeRow, l.globex: globexRow}
	if len(a.Rows) != 2 {
		t.Fatalf("the global administrator: %v", a.Rows)
	}
	for i := range a.Rows {
		organization, _ := a.Rows[i][0].(string)
		if row(a, i) != "organization="+organization+" "+want[organization] {
			t.Fatalf("the global administrator, %s: %s, want %s", organization, row(a, i), want[organization])
		}
	}
	if daily := query(l.admin, "bucket=day&metrics=cache_hits,saved_cost_hits"); len(daily.Rows) != 1 || fmt.Sprint(daily.Rows[0][1:]) != "[3 3]" {
		t.Fatalf("by day: %v", daily.Rows)
	}
	// The saved latency of a row is the sum its hits recorded.
	total := query(l.admin, "metrics=saved_latency_ms")
	if recorded := l.count(`SELECT coalesce(sum(saved_latency_ms),0) FROM gateway_usage_events`); len(total.Rows) != 1 || fmt.Sprint(total.Rows[0][0]) != fmt.Sprint(recorded) {
		t.Fatalf("saved latency %v, the hits recorded %d", total.Rows, recorded)
	}
	// The request journey: the hit's record, to its own organization only.
	journey := func(cookie, id string) (int, *store.CacheSaving) {
		got := adminGet(l.s, "/api/v1/admin/requests/"+id+"/journey", cookie)
		var body struct {
			Event struct {
				CacheSaving *store.CacheSaving `json:"cache_saving"`
			} `json:"event"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &body)
		return got.Code, body.Event.CacheSaving
	}
	if code, saving := journey(l.acmeUser, "save-acme-hit-1"); code != 200 || saving == nil || saving.CostUSD == nil || trimDecimal(*saving.CostUSD) != requestCost(100) || saving.Currency != "USD" {
		t.Fatalf("Acme's journey of its hit: %d %+v", code, saving)
	}
	if code, saving := journey(l.acmeUser, "save-globex-hit"); code == 200 || saving != nil {
		t.Fatalf("Acme's journey of Globex's hit: %d %+v", code, saving)
	}
	// Flag off: the metrics are refused and the journey hides the record;
	// what was recorded stays recorded.
	editLiveConfig(l.s, func(c *config.Config) { c.Features[savingsFlag] = false })
	if got := adminGet(l.s, "/api/v1/admin/analytics/query?metrics=saved_cost_usd", l.admin); got.Code != 400 || !strings.Contains(got.Body.String(), savingsFlag) {
		t.Fatalf("a saving metric with the flag off: %d %s", got.Code, got.Body)
	}
	if code, saving := journey(l.acmeUser, "save-acme-hit-1"); code != 200 || saving != nil {
		t.Fatalf("the journey with the flag off: %d %+v", code, saving)
	}
	if kept := l.count(`SELECT count(*) FROM gateway_usage_events WHERE saved_cost_usd IS NOT NULL`); kept != 3 {
		t.Fatalf("%d recorded savings after the flag went off", kept)
	}
}

// An answer shared across organizations (chat_cache_cross_tenant with
// share: all) is replayed in another organization without what its call
// cost the first one: Globex's hit on Acme's answer saves an unknown
// amount, while Acme's own hit records the call.
func TestCacheSavingsOfAnotherOrganizationsCallStayUnknownPostgres(t *testing.T) {
	l := newCostLab(t)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, name := range []string{"semantic_cache", "exact_chat_cache", "chat_cache_cross_tenant", savingsFlag} {
			c.Features[name] = true
		}
		c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team", Share: "all"}
	})
	cache := func(token, id string) string {
		t.Helper()
		got := l.send(token, "POST", "/v1/chat/completions", id, `{"model":"public","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != 200 {
			t.Fatal(id, got.Code, got.Body.String())
		}
		return got.Header().Get("X-Gateway-Cache")
	}
	if got := cache(testToken, "shared-acme-origin"); got != "miss" {
		t.Fatal("Acme's call", got)
	}
	l.waitFor("the answer to be stored", func() bool { return l.count(`SELECT count(*) FROM gateway_semantic_cache`) == 1 })
	if got := cache(testToken, "shared-acme-hit"); got != "hit" {
		t.Fatal("Acme's own hit", got)
	}
	if got := cache(globexToken, "shared-globex-hit"); got != "hit" {
		t.Fatal("Globex on the shared answer", got)
	}
	l.waitFor("the hits' usage events", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE cache_kind IS NOT NULL`) == 2
	})
	if own := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='shared-acme-hit' AND trim_scale(saved_cost_usd)::text=$1 AND cache_saving IS NOT NULL`, requestCost(100)); own != 1 {
		t.Fatal("Acme's own hit did not record its call's cost")
	}
	if foreign := l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='shared-globex-hit' AND cache_kind='exact' AND saved_cost_usd IS NULL AND saved_latency_ms IS NULL AND cache_saving IS NULL`); foreign != 1 {
		t.Fatal("Globex's hit recorded what Acme's call cost")
	}
}

// The chat answer cache in the Redis backend: one replica stores the answer
// with the record of its call, another replays it and records the saving;
// an answer stored without a record (the flag off on the replica that
// stored it, as an earlier release would) saves an unknown amount.
func TestCacheHitSavingsSharedBackend(t *testing.T) {
	f := &semanticFixture{}
	url := f.semanticUpstream(t) + "/v1"
	kv := newSharedKV()
	replica := func(flag bool) (*Server, *valuationCapture) {
		s := fixture(t, url)
		enableSemanticCache(t, s, config.SemanticCachePolicy{Enabled: true, TTL: "1h", Scope: "team"})
		c := s.config.Load()
		for _, name := range []string{"usage_analytics", "usage_valuation", "manual_price_catalog"} {
			c.Features[name] = true
		}
		c.Features[savingsFlag] = flag
		c.Keys[0].Team, c.Keys[1].Team = "ci", "ci"
		c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z"}}
		capture := &valuationCapture{}
		s.SetUsageRepository(capture)
		useSharedSemantic(t, s, kv, sharedContentKey(0))
		return s, capture
	}
	writer, written := replica(true)
	reader, read := replica(true)
	earlier, _ := replica(false)
	if w := askShared(t, writer, semOtherToken, "kept in the shared backend"); w.Code != 200 || w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("the storing replica: %d %v %s", w.Code, w.Header(), w.Body)
	}
	_, cost := written.last(t)
	if cost.State != "known" || cost.AmountUSD == nil {
		t.Fatalf("the stored call's valuation: %+v", cost)
	}
	if w := askShared(t, reader, testToken, "kept in the shared backend"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("the replaying replica: %v %s", w.Header(), w.Body)
	}
	hit, spent := read.last(t)
	if hit.CacheKind != "exact" || hit.InputTokens != nil || spent.State != "unknown" || spent.Reason != "cache_hit" || spent.AmountUSD != nil {
		t.Fatalf("the hit itself: kind=%q input=%v valuation=%+v", hit.CacheKind, hit.InputTokens, spent)
	}
	saving := hit.CacheSaving
	if saving == nil || saving.CostUSD == nil || *saving.CostUSD != *cost.AmountUSD || saving.Currency != "USD" || saving.PricedAt == nil || saving.LatencyMS == nil || *saving.LatencyMS < 0 || count64(hit.AvoidedInputTokens) != "3" || count64(hit.AvoidedOutputTokens) != "1" {
		t.Fatalf("the hit saved %+v, tokens %s/%s; the stored call cost %s", saving, count64(hit.AvoidedInputTokens), count64(hit.AvoidedOutputTokens), *cost.AmountUSD)
	}
	// Stored without a record, replayed with the flag on.
	if w := askShared(t, earlier, semOtherToken, "stored by an earlier replica"); w.Header().Get("X-Gateway-Cache") != "miss" {
		t.Fatalf("the earlier replica: %v", w.Header())
	}
	read.mu.Lock()
	read.events, read.values = nil, nil
	read.mu.Unlock()
	if w := askShared(t, reader, testToken, "stored by an earlier replica"); w.Header().Get("X-Gateway-Cache") != "hit" {
		t.Fatalf("replaying the earlier replica's answer: %v %s", w.Header(), w.Body)
	}
	if old, _ := read.last(t); old.CacheKind != "exact" || old.CacheSaving != nil || count64(old.AvoidedInputTokens) != "3" {
		t.Fatalf("an answer stored without a record: kind=%q saving=%+v avoided input=%s", old.CacheKind, old.CacheSaving, count64(old.AvoidedInputTokens))
	}
	if got := f.chats.Load(); got != 2 {
		t.Fatalf("provider calls %d", got)
	}
}

// The record an entry keeps is read back as untrusted: one that does not
// parse, or carries a negative counter or an amount that is not a
// non-negative decimal, is no record. A hit slower than the call it
// replays saved no time, never a negative one.
func TestCachedCallRecordIsValidatedAndSavingsNeverNegative(t *testing.T) {
	valid := `{"at":"2026-12-01T10:00:00Z","in":3,"out":1,"cached":2,"reasoning":1,"cost":"0.000005","source":"price_book","ms":40,"ttfb":15}`
	call := decodeCachedCall([]byte(valid))
	if call == nil || call.CostUSD != "0.000005" || call.DurationMS != 40 || *call.TTFBMS != 15 || *call.InputTokens != 3 {
		t.Fatalf("a valid record: %+v", call)
	}
	for name, record := range map[string]string{
		"nothing":            ``,
		"not JSON":           `{"at":`,
		"no time":            `{"cost":"0.000005","ms":40}`,
		"a negative cost":    strings.Replace(valid, `"0.000005"`, `"-0.000005"`, 1),
		"a cost in words":    strings.Replace(valid, `"0.000005"`, `"five"`, 1),
		"a cost as a ratio":  strings.Replace(valid, `"0.000005"`, `"1/3"`, 1),
		"a cost in exponent": strings.Replace(valid, `"0.000005"`, `"1e400"`, 1),
		"a cost in hex":      strings.Replace(valid, `"0.000005"`, `"0x1p-2"`, 1),
		"a cost with a sign": strings.Replace(valid, `"0.000005"`, `"+0.000005"`, 1),
		"a year of latency":  strings.Replace(valid, `"ms":40`, `"ms":31536000000`, 1),
		"a year to a byte":   strings.Replace(valid, `"ttfb":15`, `"ttfb":31536000000`, 1),
		"tokens past bound":  strings.Replace(valid, `"out":1`, `"out":9223372036854775807`, 1),
		"negative tokens":    strings.Replace(valid, `"in":3`, `"in":-3`, 1),
		"a negative latency": strings.Replace(valid, `"ms":40`, `"ms":-40`, 1),
		"past its bound":     `{"at":"2026-12-01T10:00:00Z","ms":40,"source":"` + strings.Repeat("x", 1100) + `"}`,
	} {
		if got := decodeCachedCall([]byte(record)); got != nil {
			t.Fatalf("%s was read as a record: %+v", name, got)
		}
	}
	// The amount as the ledger prints it, at its full scale, is a record.
	if full := decodeCachedCall([]byte(strings.Replace(valid, `"0.000005"`, `"0.000005000000000000000000"`, 1))); full == nil {
		t.Fatal("a 24-decimal amount was refused")
	}
	// A record of a call made in another organization is not read: the hit
	// keeps the tokens of the stored answer and saves an unknown amount.
	bodyIn, bodyOut := int64(7), int64(9)
	record := strings.Replace(valid, `"ms":40`, `"org":"acme","ms":40`, 1)
	for organization, known := range map[string]bool{"acme": true, "globex": false, "": false} {
		u := &usageState{organization: organization, avoidedInput: &bodyIn, avoidedOutput: &bodyOut}
		u.noteCacheHit("alias", []byte(record))
		if (u.savings.hit.call != nil) != known || known && (*u.avoidedInput != 3 || *u.avoidedOutput != 1) || !known && (*u.avoidedInput != 7 || *u.avoidedOutput != 9) {
			t.Fatalf("a hit in %q on a call made in acme: record %+v, avoided %d/%d", organization, u.savings.hit.call, *u.avoidedInput, *u.avoidedOutput)
		}
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	slowFirst, fastFirst := int64(50), int64(2)
	faster := call.saving(&store.UsageEvent{DurationMS: 4, TTFBMS: &fastFirst})
	if *faster.LatencyMS != 36 || *faster.TTFBMS != 13 || *faster.CostUSD != "0.000005" || faster.Currency != "USD" || !faster.PricedAt.Equal(at) || faster.PriceSource != "price_book" || *faster.CachedInputTokens != 2 || *faster.ReasoningTokens != 1 {
		t.Fatalf("a faster hit: %+v", faster)
	}
	slower := call.saving(&store.UsageEvent{DurationMS: 90, TTFBMS: &slowFirst})
	if *slower.LatencyMS != 0 || *slower.TTFBMS != 0 || *slower.CostUSD != "0.000005" {
		t.Fatalf("a slower hit: latency %d, first byte %d", *slower.LatencyMS, *slower.TTFBMS)
	}
	if unmeasured := call.saving(&store.UsageEvent{DurationMS: 4}); unmeasured.TTFBMS != nil {
		t.Fatalf("a hit without a measured first byte saved %d ms of it", *unmeasured.TTFBMS)
	}
}
