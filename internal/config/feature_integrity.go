package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// Feature flags never distort data (AGENTS.md "Feature flags never
// distort data"). Every flag of the catalog has a data-integrity class,
// decided by a real test (scripts/flag-integrity-audit.py: the gateway binary
// on PostgreSQL with the flag on and off, the recorded rows compared with the
// usage the upstream reported), never by its description:
//
//   - free: on or off, the gateway records the same data for the same
//     traffic, or only labels whose meaning does not change.
//   - integrity_on: off, data the gateway should record is lost or unknown.
//     Its safe value, true, is the compiled default whatever the edition,
//     and config/gateway.yaml and the Helm copy ship it.
//   - integrity_off: on, data is lost or wrong (none today).
//   - integrity_after_use: safe off while unused; turned off after use, the
//     records it keeps understate what happened meanwhile.
//   - untested: kept only so the fast gate can name and refuse it; every
//     flag is exercised, with the services it needs run for real.
const (
	IntegrityFree     = "free"
	IntegrityOn       = "integrity_on"
	IntegrityOff      = "integrity_off"
	IntegrityAfterUse = "integrity_after_use"
	IntegrityUntested = "untested"
)

// FeatureIntegrity is one flag's class, the risk of changing it and the
// evidence the class rests on.
type FeatureIntegrity struct {
	Class    string `json:"class"`
	Risk     string `json:"risk,omitempty"`
	Evidence string `json:"evidence"`
	// NeedsDatabase: the flag records into PostgreSQL, so its safe value is
	// the default when a database is configured; a gateway without one has
	// nowhere to record and keeps it off (a supported mode, not a loss).
	NeedsDatabase bool `json:"needs_database,omitempty"`
}

// integrityFlags are the flags that keep data correct, with the risk the
// docs, the console and the load-time warning state.
var integrityFlags = map[string]FeatureIntegrity{
	"usage_analytics": {IntegrityOn,
		"Off, the gateway records no usage row for the requests it serves: no tokens, cost or request log entry, and budgets cannot settle them.",
		"integrity audit: off, a served chat request left no usage row; on, 11 input and 7 output tokens and US$0.000025 were recorded.", true},
	"usage_valuation": {IntegrityOn,
		"Off, no request gets a cost: the request log, analytics, experiments and the customer portal show no cost for the requests served meanwhile.",
		"integrity audit: off, no valuation row; on, US$0.000025 for 11 and 7 tokens at the price book's US$1 and US$2 per million.", true},
	"stream_usage": {IntegrityOn,
		"Off, the usage a provider reports inside a stream is discarded: streamed requests are recorded with unknown tokens and cost although the provider reported them.",
		"integrity audit: off, a chat stream whose upstream reported 11 and 7 tokens was recorded with unknown tokens and cost; the analytics API reported 1 of 3 requests with tokens and the valuation API 2 unknown costs.", false},
	"manual_price_catalog": {IntegrityOn,
		"Off, models priced only by price_book get an unknown cost.",
		"integrity audit: off, a chat request priced by price_book was recorded with an unknown cost; on, US$0.000025.", false},
	"durable_usage": {IntegrityOn,
		"Off, budgets and token limits cannot run (they require it), and with a budget the reservation and settlement of each request are not recorded.",
		"integrity audit: off with budget_limits, no reservation or settlement was recorded; on, the reservation settled US$0.000025. The crash path it also protects was not exercised by this audit.", true},
	"budget_limits": {IntegrityAfterUse,
		"Turned off while budgets are in use, no request is limited meanwhile. When it is on again the gateway charges those requests to their windows at their measured cost (quota_backfill_done); a request it cannot price, with no approved rate or a provider removed since, is not counted and is logged as quota_backfill_unpriced.",
		"integrity audit: on, off and on within one day, four requests valued US$0.000100 are counted US$0.000100 by the team's day budget, a fifth start changes nothing, and with a US$0.00534 day budget the backfilled spend refuses the next request that would otherwise fit.", false},
}

//go:embed feature_integrity_audit.json
var integrityAuditJSON []byte

var integrityAudit = func() map[string]FeatureIntegrity {
	out := map[string]FeatureIntegrity{}
	if err := json.Unmarshal(integrityAuditJSON, &out); err != nil {
		panic("feature_integrity_audit.json: " + err.Error())
	}
	return out
}()

// FeatureIntegrityOf returns a flag's class; ok is false for a flag no
// audit has classified, which the fast gate refuses.
func FeatureIntegrityOf(id string) (FeatureIntegrity, bool) {
	if v, ok := integrityFlags[id]; ok {
		return v, true
	}
	v, ok := integrityAudit[id]
	return v, ok
}

// IntegritySafeValue is the value an integrity flag must hold for correct
// data: true for integrity_on, false for integrity_off; ok is false for any
// other class.
func IntegritySafeValue(id string) (value, ok bool) {
	switch integrityFlags[id].Class {
	case IntegrityOn:
		return true, true
	case IntegrityOff:
		return false, true
	}
	return false, false
}

// IntegrityFlags lists the flags of the integrity classes, sorted.
func IntegrityFlags() []string {
	out := make([]string, 0, len(integrityFlags))
	for id := range integrityFlags {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// IntegrityWarnings names every integrity flag the configuration sets away
// from its safe value, with its risk: the gateway logs them when the
// configuration loads and when a flag is changed at run time.
func IntegrityWarnings(c *Config) []string {
	var out []string
	for _, id := range IntegrityFlags() {
		safe, ok := IntegritySafeValue(id)
		if !ok || c.FeatureOn(id) == safe || integrityFlags[id].NeedsDatabase && Secret(c.Storage.DatabaseURLEnv) == "" {
			continue
		}
		out = append(out, fmt.Sprintf("feature %s is %s, away from its data-integrity value: %s", id, onOff(!safe), integrityFlags[id].Risk))
	}
	return out
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// integrityDefaults are the compiled defaults the integrity classes impose,
// applied after the edition's own so no edition, plan or licence changes
// them (equal treatment). A flag that needs a database gets its safe value
// from applyIntegrityDatabaseDefaults instead, once the configuration knows
// whether it has one.
func integrityDefaults(out map[string]bool) map[string]bool {
	for id, f := range integrityFlags {
		if v, ok := IntegritySafeValue(id); ok && !f.NeedsDatabase {
			out[id] = v
		}
	}
	return out
}

// integrityDefault is the compiled default of an integrity flag that needs
// no database.
func integrityDefault(id string) (bool, bool) {
	if integrityFlags[id].NeedsDatabase {
		return false, false
	}
	return IntegritySafeValue(id)
}

// applyIntegrityDatabaseDefaults turns on, when a database is configured,
// every integrity flag that records into it and that the configuration
// omits. An explicit value always wins and is announced by
// IntegrityWarnings.
func applyIntegrityDatabaseDefaults(c *Config, declared map[string]bool, hasDatabase bool) {
	if !hasDatabase {
		return
	}
	for id, f := range integrityFlags {
		if v, ok := IntegritySafeValue(id); ok && f.NeedsDatabase && !declared[id] {
			c.Features[id] = v
		}
	}
}
