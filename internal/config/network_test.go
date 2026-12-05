package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNetworkConfigurationBoundsAndSecretReferences(t *testing.T) {
	base := Config{}
	if err := base.ValidateNetwork(); err != nil {
		t.Fatal(err)
	}
	if base.RequestTimeout(nil) != 2*time.Minute {
		t.Fatal("legacy timeout changed")
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Network.RequestTimeout = "forever" }, func(c *Config) { c.Network.RequestTimeout = "0s" }, func(c *Config) { c.Network.ResponseHeaderTimeout = "6m" }, func(c *Config) { c.Network.MaxIdleConnections = -1 }, func(c *Config) { c.Network.MaxIdleConnectionsPerHost = 1025 }, func(c *Config) { c.Network.MaxConnectionsPerHost = 10001 }, func(c *Config) { c.Logging.Level = "debug" }, func(c *Config) { c.Models = []Model{{ID: "x", RequestTimeout: "1h"}} }, func(c *Config) { c.Network.ClientKeyFileEnv = "UNPAIRED" },
	} {
		c := base
		mutate(&c)
		if c.ValidateNetwork() == nil {
			t.Fatalf("accepted invalid network: %+v", c.Network)
		}
	}
	t.Setenv("TEST_GATEWAY_PROXY", "http://operator:private-password@127.0.0.1:8081")
	c := Config{Network: Network{ProxyURLEnv: "TEST_GATEWAY_PROXY", RequestTimeout: "10s"}, Logging: Logging{Level: "warn"}}
	if err := c.ValidateNetwork(); err != nil {
		t.Fatal(err)
	}
	if c.RequestTimeout(&Model{RequestTimeout: "5s"}) != 5*time.Second {
		t.Fatal("alias timeout was ignored")
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "TEST_GATEWAY_PROXY") || strings.Contains(string(b), "private-password") {
		t.Fatal("private trust serialized")
	}
	t.Setenv("TEST_GATEWAY_PROXY", "http://operator:private-password@host/path?token=sensitive")
	if err := c.ValidateNetwork(); err == nil || strings.Contains(err.Error(), "private-password") || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("invalid URL accepted or leaked: %v", err)
	}
}

func TestNetworkCertificateFilesAreBoundedAndErrorsSanitized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operator-private-path")
	if err := os.WriteFile(path, []byte("invalid certificate secret-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NETWORK_CA_FILE", path)
	c := Config{Network: Network{CAFileEnv: "NETWORK_CA_FILE"}}
	if err := c.ValidateNetwork(); err == nil || strings.Contains(err.Error(), "secret-marker") || strings.Contains(err.Error(), path) {
		t.Fatalf("bad CA accepted or leaked: %v", err)
	}
	if err := os.WriteFile(path, make([]byte, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if c.ValidateNetwork() == nil {
		t.Fatal("oversized file accepted")
	}
}

func TestNetworkRegistryRetainsRawAndNormalizedSemantics(t *testing.T) {
	for _, n := range []Network{{MaxIdleConnections: 0, MaxIdleConnectionsPerHost: 0}, {MaxIdleConnections: 10000, MaxIdleConnectionsPerHost: 10000}, {InflightWait: "0s"}, {RequestTimeout: "100ms", ResponseHeaderTimeout: "10ms", ConnectTimeout: "10ms", TLSHandshakeTimeout: "10ms", IdleConnectionTimeout: "1s"}} {
		if err := (&Config{Network: n}).ValidateNetwork(); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []Network{{MaxIdleConnections: 1, MaxIdleConnectionsPerHost: 0}, {MaxIdleConnections: 10000, MaxIdleConnectionsPerHost: 10001}, {InflightWait: "private-canary"}, {RequestTimeout: "99.999999ms"}, {ConnectTimeout: "1m1ns"}} {
		if err := (&Config{Network: n}).ValidateNetwork(); err == nil || strings.Contains(err.Error(), "private-canary") {
			t.Fatal("invalid network accepted/disclosed")
		}
	}
	if (Network{InflightWait: "private-canary"}).AdmissionWait() != 0 {
		t.Fatal("unvalidated getter silently changed existing invalid semantics")
	}
	if c := (&Config{Network: Network{RequestTimeout: "2m"}}); c.RequestTimeout(&Model{RequestTimeout: "7s"}) != 7*time.Second || c.RequestTimeout(nil) != 2*time.Minute {
		t.Fatal("model/global deadline distinction changed")
	}
}

func TestPoolRegistryPreservesHTTPRawZeroAndCeilingBounds(t *testing.T) {
	for _, count := range []int{0, 1, 512, 10000} {
		n := Network{MaxConnectionsPerHost: count}
		if (&Config{Network: n}).ValidateNetwork() != nil {
			t.Fatal("valid HTTP ceiling refused")
		}
		if _, err := n.CapturePoolCeiling(count); err != nil {
			t.Fatal("valid constructed ceiling refused", err)
		}
	}
	for _, count := range []int{-1, 10001} {
		n := Network{MaxConnectionsPerHost: count}
		if (&Config{Network: n}).ValidateNetwork() == nil {
			t.Fatal("outside HTTP ceiling accepted")
		}
		if _, err := n.CapturePoolCeiling(count); err == nil {
			t.Fatal("outside constructed ceiling accepted")
		}
	}
}

func TestAdmissionRegistryValidationPreservesRawZeroAndPositiveGaps(t *testing.T) {
	fields := []struct {
		set      func(*Network, int)
		min, max int
	}{
		{func(n *Network, v int) { n.MaxInflightRequests = v }, 1, 100000}, {func(n *Network, v int) { n.MaxBufferedRequestMiB = v }, 8, 65536},
		{func(n *Network, v int) { n.MaxRelayStreams = v }, 1, 100000}, {func(n *Network, v int) { n.MaxRelayBufferMiB = v }, 16, 65536},
		{func(n *Network, v int) { n.AdmissionMemoryPercent = v }, 1, 100}, {func(n *Network, v int) { n.StreamReservationKiB = v }, 80, 65536},
	}
	for _, f := range fields {
		for _, v := range []int{0, f.min, f.max} {
			var n Network
			f.set(&n, v)
			if (&Config{Network: n}).ValidateNetwork() != nil {
				t.Fatal("valid raw input refused")
			}
		}
		bad := []int{-1, f.max + 1}
		if f.min > 1 {
			bad = append(bad, f.min-1)
		}
		for _, v := range bad {
			var n Network
			f.set(&n, v)
			if (&Config{Network: n}).ValidateNetwork() == nil {
				t.Fatal("raw policy gap accepted")
			}
		}
	}
}

func TestModelRequestRegistryInheritsActualNetwork(t *testing.T) {
	c := Config{Network: Network{RequestTimeout: "7s"}}
	if c.RequestTimeout(&Model{}) != 7000000000 {
		t.Fatal("model empty request timeout lost network inheritance")
	}
	if !validManagedDuration(modelRequestPolicy, 100000000) || validManagedDuration(modelRequestPolicy, 99999999) {
		t.Fatal("request boundary")
	}
}

func TestApplicationLoggingValidationUsesEffectiveEnum(t *testing.T) {
	for _, v := range []string{"", "info", "warn", "error"} {
		c := Config{Logging: Logging{Level: v}}
		if c.ValidateNetwork() != nil {
			t.Fatal("valid logging")
		}
	}
	c := Config{Logging: Logging{Level: "INFO"}}
	if c.ValidateNetwork() == nil {
		t.Fatal("invalid enum")
	}
}
