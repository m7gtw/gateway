package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Analytics_store names the function and engine names what serves it;
// engine is required once the block is configured and clickhouse is the only
// value.
func TestAnalyticsStoreEngineRequiredOnceConfiguredAndOthersRefused(t *testing.T) {
	for _, raw := range []string{
		"analytics_store: {}",
		"analytics_store: {addresses: []}",
		"analytics_store: {engine: clickhouse}",
		"analytics_store: {engine: clickhouse, addresses: ['ch:9000'], copy: {max_lag: 1m}}",
	} {
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if err := c.ValidateAnalyticsStore(); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	c, err := decodeConfig([]byte("analytics_store: {addresses: ['ch:9000']}"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateAnalyticsStore(); err == nil || !strings.Contains(err.Error(), "analytics_store.engine is required") || !strings.Contains(err.Error(), "clickhouse") {
		t.Fatalf("configured block without engine: %v", err)
	}
	for _, engine := range []string{"duckdb", "ClickHouse", "postgres"} {
		_, err := decodeConfig([]byte("analytics_store: {engine: "+engine+", addresses: ['ch:9000']}"), true)
		if err == nil || !strings.Contains(err.Error(), "analytics_store.engine") || !strings.Contains(err.Error(), "clickhouse") {
			t.Fatalf("%s accepted or unclear: %v", engine, err)
		}
		if (&Config{AnalyticsStore: AnalyticsStoreConfig{Engine: AnalyticsStoreEngine(engine)}}).ValidateAnalyticsStore() == nil {
			t.Fatalf("%s accepted by Validate", engine)
		}
	}
	if (AnalyticsStoreConfig{Engine: AnalyticsStoreEngineClickHouse}).Settings()["engine"] != "clickhouse" {
		t.Fatal("view lacks the engine")
	}
}

// A retired clickhouse: block is refused, not aliased, and the refusal names
// the new key and the engine to add.
func TestRetiredClickHouseBlockIsRefusedWithTheNewName(t *testing.T) {
	for _, raw := range []string{
		"clickhouse: {addresses: ['ch:9000']}",
		"clickhouse: {}",
		"analytics_store: {engine: clickhouse}\nclickhouse: {database: x}",
	} {
		_, err := decodeConfig([]byte(raw), true)
		if err == nil || !strings.Contains(err.Error(), "clickhouse was renamed to analytics_store") || !strings.Contains(err.Error(), "engine: clickhouse") {
			t.Fatalf("%q: %v", raw, err)
		}
	}
	// clickhouse elsewhere is not the retired key.
	if retiredConfigKeyError(yamlDoc(t, "read_store: {clickhouse: 1}")) != nil {
		t.Fatal("unrelated clickhouse key reported as retired")
	}
}

// The retired credential variable names are refused at load in every mode
// (Compose, binary, NPX, Helm with an operator ConfigMap), naming the new
// variable, instead of reading an unset variable and failing on auth later.
func TestRetiredAnalyticsStoreVariablesAreRefusedWithTheNewName(t *testing.T) {
	for key, cases := range map[string][2]string{
		"username_env": {"GATEWAY_CLICKHOUSE_USER", "GATEWAY_ANALYTICS_STORE_USER"},
		"password_env": {"GATEWAY_CLICKHOUSE_PASSWORD", "GATEWAY_ANALYTICS_STORE_PASSWORD"},
	} {
		raw := "analytics_store: {engine: clickhouse, addresses: ['ch:9000'], " + key + ": " + cases[0] + "}"
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatal(err)
		}
		err = c.ValidateAnalyticsStore()
		if err == nil || !strings.Contains(err.Error(), "analytics_store."+key+" names "+cases[0]+", which was renamed to "+cases[1]) {
			t.Fatalf("%s: %v", key, err)
		}
		c, _ = decodeConfig([]byte(strings.Replace(raw, cases[0], cases[1], 1)), true)
		if err := c.ValidateAnalyticsStore(); err != nil {
			t.Fatalf("new name refused: %v", err)
		}
	}
}

// A key the selected engine does not support is refused with the key named.
func TestAnalyticsStoreEngineKeysRefuseUnsupportedOnes(t *testing.T) {
	engines := map[AnalyticsStoreEngine][]string{
		AnalyticsStoreEngineClickHouse: analyticsStoreEngines[AnalyticsStoreEngineClickHouse],
		"columnar":                     {"database", "tls", "tls.mode"},
	}
	for raw, key := range map[string]string{
		"analytics_store: {engine: columnar, copy: {max_lag: 1m}}":   "analytics_store.copy",
		"analytics_store: {engine: columnar, tls: {server_name: x}}": "analytics_store.tls.server_name",
		"analytics_store: {engine: columnar, addresses: ['a:1']}":    "analytics_store.addresses",
	} {
		err := checkAnalyticsStoreEngineKeys(yamlDoc(t, raw), engines)
		if err == nil || !strings.Contains(err.Error(), key+" is not supported by the analytics store engine columnar") {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"analytics_store: {engine: columnar, database: d, tls: {mode: disable}}",
		"analytics_store: {engine: clickhouse, copy: {max_lag: 1m}, tls: {server_name: x}}",
		"analytics_store: {addresses: ['a:1']}",
		"version: 1",
	} {
		if err := checkAnalyticsStoreEngineKeys(yamlDoc(t, raw), engines); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

// Every analytics_store key is classified in the engine table, so a new key
// cannot slip in without deciding which engines read it.
func TestAnalyticsStoreEngineTableCoversEveryKey(t *testing.T) {
	var keys []string
	var walk func(reflect.Type, string)
	walk = func(rt reflect.Type, prefix string) {
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if !f.IsExported() || tag == "" || tag == "engine" {
				continue
			}
			keys = append(keys, prefix+tag)
			if f.Type.Kind() == reflect.Struct {
				walk(f.Type, prefix+tag+".")
			}
		}
	}
	walk(reflect.TypeOf(AnalyticsStoreConfig{}), "")
	slices.Sort(keys)
	listed := slices.Clone(analyticsStoreEngines[AnalyticsStoreEngineClickHouse])
	slices.Sort(listed)
	if !slices.Equal(keys, listed) {
		t.Fatalf("engine table keys %v, configuration keys %v", listed, keys)
	}
}

// Renamed feature flags are refused, never aliased, with the new id named in
// the YAML features block (a GitOps source file), the edition manifest and
// the admin API; the old ids are unknown everywhere.
func TestRetiredFeatureIDsAreRefusedWithTheNewID(t *testing.T) {
	for old, renamed := range retiredFeatureIDs {
		if KnownFeature(old) || !RuntimeMutableFeature(renamed) {
			t.Fatalf("%s known or %s not runtime mutable", old, renamed)
		}
		c := &Config{Version: 1, Features: map[string]bool{old: true}}
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "feature "+old+" was renamed to "+renamed) {
			t.Fatalf("%s: %v", old, err)
		}
		_, err = ParseEditionManifest([]byte(`{"version":1,"defaults":{"` + old + `":true}}`))
		if err == nil || !strings.Contains(err.Error(), old+" was renamed to "+renamed) {
			t.Fatalf("edition %s: %v", old, err)
		}
		_, err = ParseEnterpriseCatalog([]byte(`{"version":1,"features":{"` + old + `":["usage:manage"]}}`))
		if err == nil || !strings.Contains(err.Error(), old+" was renamed to "+renamed) {
			t.Fatalf("enterprise catalog %s: %v", old, err)
		}
	}
	err := (&Config{Version: 1, Features: map[string]bool{"no_such_flag": true}}).Validate()
	if err == nil || strings.Contains(err.Error(), "renamed") {
		t.Fatalf("unrelated unknown flag: %v", err)
	}
}
