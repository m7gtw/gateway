package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestInfrastructureReviewAllowlistOmitsEndpointAndTrustReferences(t *testing.T) {
	c := &config.Config{
		Features:     map[string]bool{"exact_cache": true, "distributed_exact_cache": false},
		Network:      config.Network{RequestTimeout: "90s", ProxyURLEnv: "PRIVATE_PROXY_URL", CAFileEnv: "PRIVATE_CA_PATH", ClientCertFileEnv: "PRIVATE_CERT_PATH", ClientKeyFileEnv: "PRIVATE_KEY_PATH"},
		Storage:      config.Storage{DatabaseURLEnv: "PRIVATE_DATABASE_URL", ProviderEncryptionKeyEnv: "PRIVATE_CIPHER_KEY", Database: config.DatabaseConfig{TLS: config.DatabaseTLS{Mode: "verify_full", RootCertFileEnv: "PRIVATE_PG_CA"}}},
		CacheBackend: config.CacheBackendConfig{Backend: "redis", URLEnv: "PRIVATE_REDIS_URL", KeyEnv: "PRIVATE_CACHE_ENCRYPTION", Addresses: []string{"internal.private.invalid:6379"}, TLS: config.CacheTLSConfig{CAFile: "/private/mounted/ca.pem", ServerName: "private.endpoint.invalid"}},
	}
	limits, err := c.Network.Admission(0, false)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(infrastructureView(c, limits))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PRIVATE_", "private.invalid", "/private/", "endpoint.invalid", "URLEnv", "RootCertFileEnv"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("infrastructure trust material exposed: %s", secret)
		}
	}
	var data struct {
		Network struct {
			RequestTimeout string `json:"request_timeout"`
			Proxy          bool   `json:"proxy_configured"`
			CA             bool   `json:"custom_ca_configured"`
			Client         bool   `json:"client_certificate_configured"`
			Inflight       int    `json:"max_inflight_requests"`
			BufferedMiB    int    `json:"max_buffered_request_mib"`
			Wait           string `json:"inflight_wait"`
		} `json:"network"`
		Cache struct {
			Backend string `json:"backend"`
			Shared  bool   `json:"shared"`
			Enabled bool   `json:"enabled"`
		} `json:"cache"`
		Database struct {
			Engine       string `json:"engine"`
			EngineSource string `json:"engine_source"`
			TLSMode      string `json:"tls_mode"`
		} `json:"database"`
	}
	if err = json.Unmarshal(encoded, &data); err != nil {
		t.Fatal(err)
	}
	if data.Network.RequestTimeout != "1m30s" || !data.Network.Proxy || !data.Network.CA || !data.Network.Client || data.Network.Inflight != 512 || data.Network.BufferedMiB != 256 || data.Network.Wait != "2s" {
		t.Fatal("safe effective infrastructure settings lost")
	}
	// The function names the block and the engine is a value.
	if data.Database.Engine != "postgres" || data.Database.EngineSource != "default" || data.Database.TLSMode != "verify_full" {
		t.Fatalf("database view %+v", data.Database)
	}
	if data.Cache.Backend != "redis" || !data.Cache.Shared || data.Cache.Enabled {
		t.Fatal("disabled distributed flag was presented as enabled")
	}
	c.Features["distributed_exact_cache"] = true
	cache := infrastructureView(c, limits)["cache"].(map[string]any)
	if cache["enabled"] != true {
		t.Fatal("both cache flags did not enable backend")
	}
	c.Features["exact_cache"] = false
	if infrastructureView(c, limits)["cache"].(map[string]any)["enabled"] != false {
		t.Fatal("global cache disabled flag bypassed")
	}
}

func TestInfrastructureAdmissionReportsOnlyAppliedBootSnapshot(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		c := &config.Config{Features: map[string]bool{"stream_admission": enabled}, Network: config.Network{MaxConnectionsPerHost: 2560, AdmissionMemoryPercent: 50, StreamReservationKiB: 80}}
		l, err := c.Network.Admission(384<<20, enabled)
		if err != nil {
			t.Fatal(err)
		}
		network := infrastructureView(c, l)["network"].(map[string]any)
		sources := network["admission_sources"].(map[string]string)
		if network["stream_admission_enabled"] != enabled || network["memory_limit_mib"] != int64(384) {
			t.Fatal("boot diagnostics lost")
		}
		if enabled {
			if network["max_relay_streams"] != 1228 || network["max_relay_buffer_mib"] != int64(96) || network["max_buffered_request_mib"] != int64(96) || network["over_memory_share"] != false {
				t.Fatal("applied values wrong")
			}
			if sources["admission_memory_percent"] != "yaml" || sources["stream_reservation_kib"] != "yaml" || sources["max_buffered_request_mib"] != "derived" {
				t.Fatal("explicit default provenance lost")
			}
		} else {
			for _, key := range []string{"max_relay_streams", "max_relay_buffer_mib", "admission_memory_percent", "stream_reservation_kib", "over_memory_share"} {
				if network[key] != nil {
					t.Fatalf("inactive %s advertised", key)
				}
			}
			if len(sources) != 1 || sources["max_buffered_request_mib"] != "default" || network["max_buffered_request_mib"] != int64(256) {
				t.Fatal("off legacy body/source changed")
			}
		}
	}
}

// The infrastructure view shows the step bounds the process applies: with
// admission_timeout raised to 10 s and admin_timeout left out, console
// steps get 10 s (derived), and the view says so. Before, it showed the
// 5 s default that Normalized writes for an omitted admin_timeout.
func TestInfrastructureShowsTheDerivedAdminTimeout(t *testing.T) {
	c := &config.Config{Storage: config.Storage{Database: config.DatabaseConfig{AdmissionTimeout: "10s", BackgroundTimeout: "1500ms"}}}
	limits, err := c.Network.Admission(0, false)
	if err != nil {
		t.Fatal(err)
	}
	database := infrastructureView(c, limits)["database"].(map[string]any)
	if database["admission_timeout"] != "10s" || database["admin_timeout"] != "10s" || database["background_timeout"] != "1.5s" {
		t.Fatal("step bounds shown", database["admission_timeout"], database["admin_timeout"], database["background_timeout"])
	}
}
