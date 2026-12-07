package config

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// AnalyticsStoreEngine names what serves analytics_store. The block
// names the function and this value names the engine, so a second engine
// (DuckDB, say) adds a value and its row in analyticsStoreEngines, never a
// new block or key.
type AnalyticsStoreEngine string

// AnalyticsStoreEngineClickHouse is the only analytics store engine today.
const AnalyticsStoreEngineClickHouse AnalyticsStoreEngine = "clickhouse"

// Validate accepts an omitted engine (legal only while the block is not
// configured, see ValidateAnalyticsStore) or an engine with a row in
// analyticsStoreEngines.
func (e AnalyticsStoreEngine) Validate() error {
	if e == "" {
		return nil
	}
	if _, ok := analyticsStoreEngines[e]; ok {
		return nil
	}
	return fmt.Errorf("analytics_store.engine %q is not supported: the analytics store engines are %s", string(e), analyticsStoreEngineNames())
}

func analyticsStoreEngineNames() string {
	names := make([]string, 0, len(analyticsStoreEngines))
	for e := range analyticsStoreEngines {
		names = append(names, string(e))
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// analyticsStoreEngines is the engine → supported keys table, nested keys
// written with dots (copy.max_lag); engine itself is always accepted. A
// setting only one engine has stays under analytics_store and is listed only
// in that engine's row, so a configuration that selects another engine and
// still sets it is refused with the key named
// (checkAnalyticsStoreEngineKeys). With clickhouse alone every key is
// listed; these are the ClickHouse-only ones a future engine must leave out
// unless it implements them:
//   - copy.*: the background copy into a ClickHouse MergeTree table, with
//     its batch, pause, gap and lag bounds;
//   - addresses: host:port of the ClickHouse native protocol (9000, 9440);
//   - max_open_connections: the ClickHouse driver's pool.
//
// A test fails when an AnalyticsStoreConfig field is missing from the
// clickhouse row, so a new key is classified when it is added.
var analyticsStoreEngines = map[AnalyticsStoreEngine][]string{
	AnalyticsStoreEngineClickHouse: {
		"addresses", "database", "username_env", "password_env",
		"tls", "tls.mode", "tls.root_cert_file_env", "tls.server_name",
		"dial_timeout", "query_timeout", "max_open_connections",
		"copy", "copy.batch_size", "copy.interval", "copy.gap_grace", "copy.max_lag", "spans_retention_days",
	},
}

// checkAnalyticsStoreEngineKeys refuses a declared analytics_store key that
// the selected engine does not support. Without an engine there is nothing
// to check: ValidateAnalyticsStore then refuses a configured block, and an
// unconfigured one is off. The block is decoded into a map so merge keys and
// aliases count as declared.
func checkAnalyticsStoreEngineKeys(doc *yaml.Node, engines map[AnalyticsStoreEngine][]string) error {
	var selected struct {
		AnalyticsStore map[string]any `yaml:"analytics_store"`
	}
	if err := doc.Decode(&selected); err != nil {
		return fmt.Errorf("analytics_store is not a mapping")
	}
	raw, _ := selected.AnalyticsStore["engine"].(string)
	if raw == "" {
		return nil
	}
	engine := AnalyticsStoreEngine(raw)
	keys, ok := engines[engine]
	if !ok {
		return engine.Validate()
	}
	var declared []string
	for key, value := range selected.AnalyticsStore {
		if key == "engine" {
			continue
		}
		declared = append(declared, key)
		if nested, ok := value.(map[string]any); ok {
			for sub := range nested {
				declared = append(declared, key+"."+sub)
			}
		}
	}
	sort.Strings(declared)
	for _, key := range declared {
		if !slices.Contains(keys, key) {
			return fmt.Errorf("analytics_store.%s is not supported by the analytics store engine %s; remove it or select an engine that supports it", key, engine)
		}
	}
	return nil
}
