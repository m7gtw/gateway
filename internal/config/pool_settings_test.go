package config

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestPoolOriginsAndAppliedLimits(t *testing.T) {
	for _, tc := range []struct {
		name, raw      string
		http, max, min int
		source         [3]string
	}{
		{"omitted", "version: 1\n", 0, 10, 1, [3]string{"default", "default", "default"}},
		{"null", "network: {max_connections_per_host: null}\nstorage: {database: {max_connections: null, min_connections: null}}\n", 0, 10, 1, [3]string{"default", "default", "default"}},
		{"explicitzero", "network: {max_connections_per_host: 0}\nstorage: {database: {max_connections: 0, min_connections: 0}}\n", 0, 10, 0, [3]string{"yaml", "yaml", "yaml"}},
		{"explicitdefaults", "network: {max_connections_per_host: 0}\nstorage: {database: {max_connections: 10, min_connections: 1}}\n", 0, 10, 1, [3]string{"yaml", "yaml", "yaml"}},
		{"basevalues", "network: {max_connections_per_host: 512}\nstorage: {database: {max_connections: 10, min_connections: 1}}\n", 512, 10, 1, [3]string{"yaml", "yaml", "yaml"}},
		{"mergeoverride", "network:\n  <<: {max_connections_per_host: 5}\n  max_connections_per_host: 0\nstorage:\n  database:\n    <<: {max_connections: 3, min_connections: 1}\n    min_connections: 0\n", 0, 3, 0, [3]string{"yaml", "yaml", "yaml"}},
		{"alias", "network: {max_connections_per_host: &zero 0}\nstorage: {database: {max_connections: *zero, min_connections: *zero}}\n", 0, 10, 0, [3]string{"yaml", "yaml", "yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range c.PoolSettings() {
				if row.Value != nil || row.Source != nil {
					t.Fatal("decoded but unopened configuration invented application")
				}
			}
			c.Network, err = c.Network.CapturePoolCeiling(tc.http)
			if err != nil {
				t.Fatal(err)
			}
			c.Storage.Database, err = c.Storage.Database.CapturePoolLimits(int32(tc.max), int32(tc.min))
			if err != nil {
				t.Fatal(err)
			}
			rows := c.PoolSettings()
			want := []string{strconv.Itoa(tc.http), strconv.Itoa(tc.max), strconv.Itoa(tc.min)}
			for i, row := range rows {
				if row.Value == nil || *row.Value != want[i] || row.Source == nil || *row.Source != tc.source[i] || !row.RestartRequired {
					t.Fatal("applied value/default/explicit origin wrong")
				}
			}
			if rows[0].Default != "0" || rows[1].Default != "10" || rows[2].Default != "1" {
				t.Fatal("pool defaults changed")
			}
			before := c.PoolSettings()
			c.Network.MaxConnectionsPerHost = 1
			c.Storage.Database.MaxConns = 2
			if !reflect.DeepEqual(before, c.PoolSettings()) {
				t.Fatal("raw edit rewrote applied snapshot")
			}
			*rows[0].Value = "tampered"
			*rows[1].Source = "tampered"
			if !reflect.DeepEqual(before, c.PoolSettings()) {
				t.Fatal("DTO aliases private capture")
			}
			raw, _ := json.Marshal(c)
			if strings.Contains(string(raw), "originKnown") || strings.Contains(string(raw), "captured") {
				t.Fatal("private provenance serialized")
			}
		})
	}
}

func TestPoolProvenanceRetainsStrictDecodeAndFactoryUnknown(t *testing.T) {
	for _, raw := range []string{"network: {max_connections_per_host: 0.0}", "storage: {database: {max_connections: '0'}}", "storage: {database: {min_connections: false}}", "network: {private-unknown-canary: 0}", "storage: {database: {private-unknown-canary: 1}}", "network: {max_connections_per_host: 0}\n---\n{}"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-unknown-canary") {
			t.Fatal("strict schema weakened or disclosed input")
		}
	}
	c := Config{}
	var err error
	c.Network, err = c.Network.CapturePoolCeiling(0)
	if err != nil {
		t.Fatal(err)
	}
	c.Storage.Database, err = c.Storage.Database.CapturePoolLimits(10, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range c.PoolSettings() {
		if row.Value != nil || row.Source != nil {
			t.Fatal("programmatic factory manufactured YAML/default provenance")
		}
	}
	if _, err := (Network{}).CapturePoolCeiling(512); err == nil {
		t.Fatal("transport/config mismatch accepted")
	}
	if _, err := (DatabaseConfig{}).CapturePoolLimits(11, 1); err == nil {
		t.Fatal("PG/config mismatch accepted")
	}
}

func TestPoolRegistryDefaultsRemainSeparateFromUnknownApplication(t *testing.T) {
	rows := (&Config{}).PoolSettings()
	defs := poolParameterDefinitions()
	if len(rows) != 3 || len(defs) != 3 {
		t.Fatal("pool family drift")
	}
	for i, row := range rows {
		if row.Key != defs[i].Key || row.Group != defs[i].Group || row.Default != defs[i].Default || row.Value != nil || row.Source != nil {
			t.Fatal("definition metadata invented applied state")
		}
	}
	for _, pair := range [][2]int32{{0, 0}, {1, -1}, {1, 2}, {1001, 0}} {
		if _, err := (DatabaseConfig{}).CapturePoolLimits(pair[0], pair[1]); err == nil {
			t.Fatal("invalid or unconsumed pool capture accepted")
		}
	}
}
