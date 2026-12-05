package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNetworkSettingsOriginsAndFrozenCapture(t *testing.T) {
	defaults := NetworkApplied{RequestTimeout: 2 * time.Minute, ResponseHeaderTimeout: 30 * time.Second, ConnectTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnectionTimeout: 90 * time.Second, MaxIdleConnections: 1024, MaxIdleConnectionsPerHost: 256, InflightWait: 2 * time.Second}
	for _, tc := range []struct {
		name, raw string
		explicit  bool
		wait      time.Duration
	}{
		{"omitted", "version: 1\n", false, 2 * time.Second},
		{"null", "network: {request_timeout: null, response_header_timeout: null, connect_timeout: null, tls_handshake_timeout: null, idle_connection_timeout: null, max_idle_connections: null, max_idle_connections_per_host: null, force_ipv4: null, inflight_wait: null}", false, 2 * time.Second},
		{"emptydurations", "network: {request_timeout: '', response_header_timeout: '', connect_timeout: '', tls_handshake_timeout: '', idle_connection_timeout: '', inflight_wait: ''}", false, 2 * time.Second},
		{"explicitdefaults", "network: {request_timeout: 120s, response_header_timeout: 30s, connect_timeout: 10s, tls_handshake_timeout: 10s, idle_connection_timeout: 90s, max_idle_connections: 1024, max_idle_connections_per_host: 256, force_ipv4: false, inflight_wait: 2s}", true, 2 * time.Second},
		{"explicitzeros", "network: {request_timeout: 2m, response_header_timeout: 30s, connect_timeout: 10s, tls_handshake_timeout: 10s, idle_connection_timeout: 1m30s, max_idle_connections: 0, max_idle_connections_per_host: 0, force_ipv4: false, inflight_wait: 0s}", true, 0},
		{"mergealias", "network:\n  <<: {request_timeout: &duration 10s, response_header_timeout: 30s, connect_timeout: *duration, tls_handshake_timeout: *duration, idle_connection_timeout: 90s, max_idle_connections: 1024, max_idle_connections_per_host: 256, force_ipv4: true, inflight_wait: 1s}\n  request_timeout: 2m\n  force_ipv4: false\n  inflight_wait: 2s\n", true, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := decodeConfig([]byte(tc.raw), true)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range c.Network.Settings() {
				if row.Value != nil || row.Source != nil {
					t.Fatal("decode invented application")
				}
			}
			actual := defaults
			actual.InflightWait = tc.wait
			c.Network, err = c.Network.CaptureSettings(actual)
			if err != nil {
				t.Fatal(err)
			}
			rows := c.Network.Settings()
			if len(rows) != 9 {
				t.Fatal("wrong bounded schema")
			}
			for _, row := range rows {
				source := "default"
				if tc.explicit {
					source = "yaml"
				}
				if row.Value == nil || row.Source == nil || *row.Source != source || row.Group != "network" || !row.RestartRequired {
					t.Fatalf("incorrect provenance: %+v", row)
				}
			}
			if *rows[0].Value != "2m" || *rows[5].Value != "1024" || *rows[6].Value != "256" || *rows[7].Value != "false" || (tc.wait == 0 && *rows[8].Value != "0s") {
				t.Fatal("normalization changed consumed values")
			}
			before := c.Network.Settings()
			c.Network.RequestTimeout = "1s"
			c.Network.ForceIPv4 = true
			c.Network.MaxIdleConnections = 2
			*rows[0].Value = "private-canary"
			*rows[1].Source = "tampered"
			if !reflect.DeepEqual(before, c.Network.Settings()) {
				t.Fatal("capture is mutable through raw configuration/DTO")
			}
			raw, _ := json.Marshal(c)
			if strings.Contains(string(raw), "originKnown") || strings.Contains(string(raw), "captured") || strings.Contains(string(raw), "private-canary") {
				t.Fatal("private facts leaked")
			}
		})
	}
	n, err := (Network{}).CaptureSettings(defaults)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range n.Settings() {
		if row.Value != nil || row.Source != nil {
			t.Fatal("factory invented YAML/default source")
		}
	}
	wrong := defaults
	wrong.ConnectTimeout = time.Second
	if _, err := (Network{}).CaptureSettings(wrong); err == nil {
		t.Fatal("mismatched consumer facts accepted")
	}
}

func TestNetworkSettingsProvenanceRetainsStrictDecode(t *testing.T) {
	for _, raw := range []string{"network: {max_idle_connections: 0.0}", "network: {max_idle_connections_per_host: '0'}", "network: {force_ipv4: private-canary}", "network: {private-canary: 10}", "network: {}\n---\n{}"} {
		if _, err := decodeConfig([]byte(raw), true); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("strict schema weakened or value leaked")
		}
	}
}

func TestNetworkRegistryProjectionUsesTypedDefinitions(t *testing.T) {
	c, err := decodeConfig([]byte("network: {max_idle_connections: 0, max_idle_connections_per_host: 0, force_ipv4: false, inflight_wait: 0s}"), true)
	if err != nil {
		t.Fatal(err)
	}
	actual := NetworkApplied{RequestTimeout: 2 * time.Minute, ResponseHeaderTimeout: 30 * time.Second, ConnectTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnectionTimeout: 90 * time.Second, MaxIdleConnections: 1024, MaxIdleConnectionsPerHost: 256}
	c.Network, err = c.Network.CaptureSettings(actual)
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range networkParameterDefinitions() {
		key, fallback := d.bootSpec()
		row := c.Network.Settings()[i]
		if row.Key != key || row.Default != fallback || row.Value == nil || row.Source == nil {
			t.Fatal("projection duplicated definition")
		}
	}
	for _, i := range []int{5, 6, 7, 8} {
		if *c.Network.Settings()[i].Source != "yaml" {
			t.Fatal("raw0/false lost explicit provenance")
		}
	}
}
