package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestApplicationRegistryReleasedVersionsAndTypedV8(t *testing.T) {
	// From V3 on these are the bytes after the in-place rename of
	// storage.postgres.* to storage.database.* (group database).
	catalogs := []any{ParameterDefinitions(), ParameterDefinitionsV2(), ParameterDefinitionsV3(), ParameterDefinitionsV4(), ParameterDefinitionsV5(), ParameterDefinitionsV6(), ParameterDefinitionsV7()}
	hashes := []string{"3b6dbf9c9200324e95e40ce64c74a848554dc20afb66378eff2393a6d86b8fde", "327a3f088c6688097cf87cc8f19d1063516a7423444a80c3eb5d0788e9e72c99", "92d13a746f2b3cba7777288765427296e7e8350c866a4421c9e08ddc8eeb4b4d", "edba13f9ed35214413b796e2c20ee47011b17af37fc0b65196bc87619d3ebe7f", "d116e4e241921e49861c41aca4a81dfa88582f56383228f004032106e3fd0e98", "6b87ec87c56f19bbbed656b37fb553d80673fdb63813409672290a61dff9b9a2", "f722e79bae29a8cf1dc39daf2376efa98e897b9432063d88b0feae650684a490"}
	for i, c := range catalogs {
		b, _ := json.Marshal(c)
		if fmt.Sprintf("%x", sha256.Sum256(b)) != hashes[i] {
			t.Fatalf("released V%d bytes changed", i+1)
		}
	}
	c := ParameterDefinitionsV8()
	if c.Version != 8 || len(c.Parameters) != 82 {
		t.Fatal("V8 count")
	}
	b, _ := json.Marshal(c)
	var w struct{ Parameters []map[string]any }
	json.Unmarshal(b, &w)
	want := [][4]string{{"logging.level", "info", "", ""}, {"metadata_retention.retain_days", "0", "7", "3650"}, {"metadata_retention.batch_size", "250", "1", "1000"}, {"metadata_retention.interval", "10m", "1m", "24h0m"}, {"realtime.max_session", "30m", "1m", "24h0m"}, {"realtime.max_sessions_per_key", "100", "1", "100000"}, {"realtime.default_max_output_tokens", "4096", "1", "100000"}, {"realtime.key_session_limits", "", "", ""}, {"vector_stores.max_stores_per_team", "20", "1", "1000"}, {"vector_stores.max_documents", "1000", "1", "100000"}, {"vector_stores.max_bytes", "52428800", "1", "1073741824"}, {"vector_stores.max_chunks", "5000", "1", "50000"}, {"vector_stores.chunk_chars", "1000", "200", "8000"}, {"vector_stores.chunk_overlap", "150", "1", "3999"}, {"secret_manager.refresh_seconds", "300", "10", "86400"}, {"log_destinations[].flush_seconds", "10", "1", "300"}, {"log_destinations[].max_batch", "500", "1", "5000"}}
	for i, v := range want {
		d := w.Parameters[65+i]
		if d["key"] != v[0] || d["yaml_requires_restart"] != true {
			t.Fatal("identity")
		}
		if v[1] == "" {
			if d["default"] != nil {
				t.Fatal("map default invented")
			}
		} else if d["default"] != v[1] {
			t.Fatal("fallback")
		}
		if v[2] != "" && (d["minimum"] != v[2] || d["maximum"] != v[3]) {
			t.Fatal("bounds")
		}
	}
	m := w.Parameters[72]
	if m["maximum_entries"] != float64(1024) || m["maximum_key_bytes"] != float64(256) || m["minimum_value"] != "1" || m["maximum_value"] != "100000" {
		t.Fatal("map schema")
	}
	for i := 73; i <= 78; i++ {
		d := w.Parameters[i]
		if d["validation_feature"] != "vector_stores" {
			t.Fatal("gate")
		}
		if i == 78 {
			if d["maximum_from"] != "vector_stores.chunk_chars" || d["maximum_divisor"] != float64(2) || d["maximum_exclusive"] != true {
				t.Fatal("joint")
			}
		} else if d["maximum_from"] != nil || d["maximum_divisor"] != nil || d["maximum_exclusive"] != nil {
			t.Fatal("fabricated joint")
		}
	}
	e := c.Parameters[65].(ManagedEnumParameterDefinition)
	e.Values[0] = "bad"
	e.Sources[0] = "bad"
	if !reflect.DeepEqual(ParameterDefinitionsV8().Parameters[65].(ManagedEnumParameterDefinition).Values, []string{"info", "warn", "error"}) {
		t.Fatal("enum alias")
	}
	v := c.Parameters[78].(VectorIntegerParameterDefinition)
	*v.MaximumDivisor = 7
	if *ParameterDefinitionsV8().Parameters[78].(VectorIntegerParameterDefinition).MaximumDivisor != 2 {
		t.Fatal("joint pointer alias")
	}
}
