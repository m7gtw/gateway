package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/m7gtw/gateway/internal/config"
	"strings"
	"testing"
	"time"
)

// A baseline body captured before body version 2 re-marshals to the same
// bytes, so its fingerprint still verifies and it still loads.
const legacyOptimizationBody = `{"rows":[{"model":"public","provider":"provider","requests":60,"input_tokens":120000,"output_tokens":6000,"cached_input_tokens":0,"avoided_input_tokens":0,"avoided_output_tokens":0,"tokens_unknown":0,"avoided_unknown":0},{"model":"public","provider":"provider","cache_kind":"exact","requests":2,"input_tokens":0,"output_tokens":0,"cached_input_tokens":0,"avoided_input_tokens":10,"avoided_output_tokens":5,"tokens_unknown":0,"avoided_unknown":0}],"rates":{"public":{"provider_id":"provider","model":"upstream-model","connection":"` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `","input_usd_per_million":"1","output_usd_per_million":"2","cache_read_usd_per_million":"0.1","revision":"opt_v1"}},"truncated":false}`

func TestLegacyOptimizationBodyKeepsItsCanonicalForm(t *testing.T) {
	var body OptimizationBaselineBody
	if err := json.Unmarshal([]byte(legacyOptimizationBody), &body); err != nil {
		t.Fatal(err)
	}
	canonical, _ := json.Marshal(body)
	if string(canonical) != legacyOptimizationBody || body.Version != 0 {
		t.Fatal("an old body must re-marshal byte for byte", string(canonical))
	}
}

func splitEvent(at time.Time, model, tier string, input, output int64, tokens *config.QuotaTokens) UsageEvent {
	in, out := input, output
	e := UsageEvent{At: at, RequestID: "opt", TraceID: strings.Repeat("a", 32), Principal: "app", KeyID: "test", Team: "platform", Operation: "chat", Model: model, Provider: "provider", Status: 200, InputTokens: &in, OutputTokens: &out, ServiceTier: tier, Tokens: tokens}
	if tokens != nil {
		read := tokens.CacheRead
		e.CachedInputTokens = &read
	}
	return e
}

// Migration 149 adds four nullable columns with no default and a NOT VALID
// check; events record the valuation's split, NULL without one; the
// grouped read keeps each request in its price set (tier, threshold side,
// known or unknown split), with the threshold exclusive; and a baseline
// stored by the previous release still loads with its fingerprint.
func TestOptimizationTokenSplitAndGroupingPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	ctx = WithAuditActor(ctx, "bootstrap_admin")
	rows, err := s.pool.Query(ctx, `SELECT column_name,is_nullable,coalesce(column_default,'') FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='gateway_usage_events' AND column_name IN ('measured_input_tokens','cache_read_tokens','cache_write_tokens','cache_write_1h_tokens') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	columns := 0
	for rows.Next() {
		var name, nullable, def string
		if err = rows.Scan(&name, &nullable, &def); err != nil {
			t.Fatal(err)
		}
		if nullable != "YES" || def != "" {
			t.Fatal("nullable with no default", name, nullable, def)
		}
		columns++
	}
	rows.Close()
	var validated bool
	if err = s.pool.QueryRow(ctx, `SELECT convalidated FROM pg_constraint WHERE conname='gateway_usage_events_token_split_check' AND conrelid='gateway_usage_events'::regclass`).Scan(&validated); err != nil || columns != 4 || validated {
		t.Fatal("four columns and a NOT VALID check", columns, validated, err)
	}
	at := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	var id [16]byte
	record := func(e UsageEvent) {
		t.Helper()
		zero := "0"
		_, _ = rand.Read(id[:])
		if err := s.RecordValuedUsage(ctx, hex.EncodeToString(id[:]), e, UsageValuation{State: "known", Reason: "text_token_estimate", AmountUSD: &zero, InputAmountUSD: &zero, OutputAmountUSD: &zero}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(e UsageEvent, reason string) {
		t.Helper()
		_, _ = rand.Read(id[:])
		if err := s.RecordValuedUsage(ctx, hex.EncodeToString(id[:]), e, UsageValuation{State: "unknown", Reason: reason}); err != nil {
			t.Fatal(err)
		}
	}
	other := func(e UsageEvent) UsageEvent { e.Team = "other"; return e }
	// A measurement the valuation refused (the answer omitted a cache
	// counter) proves no zero: its split stays NULL.
	refused(other(splitEvent(at, "m", "", 900, 10, &config.QuotaTokens{Input: 900, Output: 10})), "cache_usage_unreported")
	// A tier asked for and not reported is never the standard tier.
	refused(other(splitEvent(at, "m", "", 10, 1, nil)), "service_tier_unreported")
	// No split, reported input below the threshold, input plus reads above:
	// the side is unknown.
	sideUnknown := other(splitEvent(at, "m", "", 900, 10, nil))
	reads := int64(200)
	sideUnknown.CachedInputTokens = &reads
	if err = s.Record(ctx, sideUnknown); err != nil {
		t.Fatal(err)
	}
	others, _, err := s.OptimizationRows(ctx, "other", at.Add(-time.Hour), at.Add(time.Hour), map[string]int64{"m": 1000})
	if err != nil || len(others) != 3 {
		t.Fatalf("%v %+v", err, others)
	}
	for _, r := range others {
		switch {
		case r.ServiceTier == UnreportedServiceTier:
		case r.LongContextUnknown:
			if r.InputTokens != 900 || r.CachedInput != 200 || r.LongContext {
				t.Fatalf("%+v", r)
			}
		default:
			if r.CacheWriteUnknown != 1 || r.InputTokens != 900 || r.LongContextUnknown {
				t.Fatalf("a refused measurement is an unknown split: %+v", r)
			}
		}
	}
	if others[0].ServiceTier != UnreportedServiceTier && others[1].ServiceTier != UnreportedServiceTier && others[2].ServiceTier != UnreportedServiceTier {
		t.Fatalf("unreported tier: %+v", others)
	}
	// At the threshold (1000) and just above, measured with writes.
	record(splitEvent(at, "m", "", 1000, 10, &config.QuotaTokens{Input: 1000, Output: 10, CacheRead: 600, CacheWrite: 100, CacheWrite1h: 50}))
	record(splitEvent(at, "m", "", 1001, 10, &config.QuotaTokens{Input: 1001, Output: 10, CacheRead: 1, CacheWrite: 2, CacheWrite1h: 3}))
	// Anthropic-style input_tokens without the cache: the measured input
	// (cache included) decides the side and is summed.
	record(splitEvent(at, "m", "", 400, 10, &config.QuotaTokens{Input: 1400, Output: 10, CacheRead: 1000}))
	record(splitEvent(at, "m", "priority", 10, 1, &config.QuotaTokens{Input: 10, Output: 1, ServiceTier: "priority"}))
	// No split proven: every counter stays NULL, unknown rather than zero.
	if err = s.Record(ctx, splitEvent(at, "m", "", 50, 5, nil)); err != nil {
		t.Fatal(err)
	}
	var nulls int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE measured_input_tokens IS NULL AND cache_read_tokens IS NULL AND cache_write_tokens IS NULL AND cache_write_1h_tokens IS NULL`).Scan(&nulls); err != nil || nulls != 4 {
		t.Fatal(nulls, err)
	}
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,measured_input_tokens,cache_read_tokens,cache_write_tokens,cache_write_1h_tokens) VALUES(now(),'x','x','x','x','x','x','m','p',200,1,10,11,0,0)`); err == nil || !strings.Contains(err.Error(), "token_split_check") {
		t.Fatal("cache tokens above the measured input must be refused")
	}
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_usage_events(occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,measured_input_tokens) VALUES(now(),'x','x','x','x','x','x','m','p',200,1,10)`); err == nil || !strings.Contains(err.Error(), "token_split_check") {
		t.Fatal("a partial split must be refused")
	}
	got, truncated, err := s.OptimizationRows(ctx, "platform", at.Add(-time.Hour), at.Add(time.Hour), map[string]int64{"m": 1000})
	if err != nil || truncated {
		t.Fatal(err)
	}
	key := func(r OptimizationRow) string {
		return r.ServiceTier + "/" + map[bool]string{true: "long", false: "base"}[r.LongContext] + "/" + map[bool]string{true: "unknown", false: "known"}[r.CacheWriteUnknown > 0]
	}
	byKey := map[string]OptimizationRow{}
	for _, r := range got {
		byKey[key(r)] = r
	}
	base, long, priority, unknown := byKey["/base/known"], byKey["/long/known"], byKey["priority/base/known"], byKey["/base/unknown"]
	if len(got) != 4 || base.Requests != 1 || base.InputTokens != 1000 || base.CachedInput != 600 || base.CacheWrite != 100 || base.CacheWrite1h != 50 {
		t.Fatalf("at the threshold stays in the base tier: %+v", got)
	}
	if long.Requests != 2 || long.InputTokens != 2401 || long.CachedInput != 1001 || long.CacheWrite != 2 || long.CacheWrite1h != 3 {
		t.Fatalf("above the threshold, by measured input: %+v", long)
	}
	if priority.Requests != 1 || unknown.Requests != 1 || unknown.CacheWriteUnknown != 1 || unknown.InputTokens != 50 {
		t.Fatalf("tier and unknown split apart: %+v %+v", priority, unknown)
	}
	// Without thresholds nothing is long.
	if got, _, err = s.OptimizationRows(ctx, "platform", at.Add(-time.Hour), at.Add(time.Hour), nil); err != nil || len(got) != 3 {
		t.Fatal(len(got), err)
	}
	// A baseline stored by the previous release, body without version.
	from, to := at.Add(-24*time.Hour), at
	sum := baselineFingerprint("legacy", "", from, to, []byte(legacyOptimizationBody))
	if _, err = s.pool.Exec(ctx, `INSERT INTO gateway_optimization_baselines(id,name,team,window_from,window_to,body,fingerprint,actor,request_id) VALUES($1,'legacy','',$2,$3,$4,$5,'bootstrap_admin','req')`, "ob_"+strings.Repeat("1", 24), from, to, legacyOptimizationBody, sum); err != nil {
		t.Fatal(err)
	}
	b, err := s.OptimizationBaseline(ctx, "ob_"+strings.Repeat("1", 24))
	if err != nil || b.Body.Version != 0 || len(b.Body.Rows) != 2 || b.Body.Rates["public"].Revision != "opt_v1" {
		t.Fatal("an old baseline loads and verifies", err, b.Body)
	}
	// A new baseline round-trips its version and the new row fields.
	created, err := s.CreateOptimizationBaseline(ctx, "new", "", from, to, OptimizationBaselineBody{Rows: got, Rates: map[string]config.QuotaRate{}, Version: OptimizationBodyVersion}, "req")
	if err != nil {
		t.Fatal(err)
	}
	if b, err = s.OptimizationBaseline(ctx, created.ID); err != nil || b.Body.Version != OptimizationBodyVersion || len(b.Body.Rows) != 3 {
		t.Fatal(err, b.Body)
	}
}
