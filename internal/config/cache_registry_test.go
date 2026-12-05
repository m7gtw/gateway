package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCacheRegistryV7AndReleasedV6FixedContract(t *testing.T) {
	raw, _ := json.Marshal(ParameterDefinitionsV6())
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != "6b87ec87c56f19bbbed656b37fb553d80673fdb63813409672290a61dff9b9a2" {
		t.Fatal("V6 bytes changed")
	}
	c := ParameterDefinitionsV7()
	if c.Version != 7 || len(c.Parameters) != 65 {
		t.Fatal("V7 size")
	}
	raw, _ = json.Marshal(c)
	var wire struct{ Parameters []map[string]any }
	_ = json.Unmarshal(raw, &wire)
	want := [][4]string{{"cache_backend.timeout", "250ms", "10ms", "2s"}, {"cache_backend.max_entries", "256", "1", "256"}, {"cache_backend.max_bytes", "33554432", "2048", "33554432"}, {"cache_backend.max_response_bytes", "65536", "256", "65536"}, {"cache_backend.max_concurrency", "16", "1", "64"}, {"cache_backend.backend", "memory", "", ""}, {"models[].cache.ttl", "", "1s", "5m"}, {"models[].semantic_cache.ttl", "", "1s", "24h0m"}, {"models[].semantic_cache.max_input_chars", "2000", "1", "8000"}, {"models[].semantic_cache.threshold", "", "0.5", "1"}, {"models[].semantic_cache.scope", "key", "", ""}}
	for i, w := range want {
		d := wire.Parameters[i+54]
		if d["key"] != w[0] || d["restart_required"] != false || d["yaml_requires_restart"] != true {
			t.Fatal("policy identity")
		}
		if w[1] == "" {
			if d["default"] != nil {
				t.Fatal("fabricated default")
			}
		} else if d["default"] != w[1] {
			t.Fatal("default changed")
		}
		if w[2] != "" && (d["minimum"] != w[2] || d["maximum"] != w[3]) {
			t.Fatal("range changed")
		}
	}
	e := c.Parameters[59].(ManagedEnumParameterDefinition)
	e.Values[0] = "bad"
	e.Sources[0] = "bad"
	fresh := ParameterDefinitionsV7().Parameters[59].(ManagedEnumParameterDefinition)
	if fresh.Values[0] != "memory" || fresh.Sources[0] != "default" {
		t.Fatal("enum aliases authority")
	}
	for _, private := range []string{"key_env", "url_env", "ca_file", "server_name", "addresses", "namespace", "CERTIFICATE", "PRIVATE_CANARY"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private connection projected")
		}
	}
}
