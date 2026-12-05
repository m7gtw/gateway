package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestNetworkBootSettingsUncaptured(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	view := infrastructureView(s.config.Load(), s.limits)
	raw, err := json.Marshal(view["network_settings"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []config.BootSetting
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 9 {
		t.Fatal("missing bounded nine-row network settings")
	}
	for _, row := range rows {
		if row.Value != nil || row.Source != nil || row.Group != "network" || !row.RestartRequired {
			t.Fatal("uncaptured factory invented application or source")
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = false })
	if _, exists := infrastructureView(s.config.Load(), s.limits)["network_settings"]; exists {
		t.Fatal("disabled visibility flag leaked new settings")
	}
}

func TestNetworkBootConstructionAndOwnership(t *testing.T) {
	n := config.Network{RequestTimeout: "7s", ResponseHeaderTimeout: "2s", ConnectTimeout: "3s", TLSHandshakeTimeout: "4s", IdleConnectionTimeout: "5s", MaxIdleConnections: 17, MaxIdleConnectionsPerHost: 7, ForceIPv4: true, InflightWait: "0s"}
	for _, h1 := range []bool{false, true} {
		client, facts, err := constructUpstreamClient(n, h1)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		transport := client.Transport.(*http.Transport)
		if client.Timeout != 0 || facts.ResponseHeaderTimeout != transport.ResponseHeaderTimeout || facts.ConnectTimeout != 3*time.Second || facts.TLSHandshakeTimeout != transport.TLSHandshakeTimeout || facts.IdleConnectionTimeout != transport.IdleConnTimeout || facts.MaxIdleConnections != 17 || facts.MaxIdleConnectionsPerHost != 7 || !facts.ForceIPv4 {
			t.Fatal("constructor facts do not match actual owned options")
		}
		if transport.ForceAttemptHTTP2 == h1 {
			t.Fatal("normal/HTTP1 protocol distinction changed")
		}
	}
	s := New(&config.Config{Network: n}, nil)
	defer s.CloseIdleConnections()
	facts, known := s.NetworkSettingsObservation()
	if !known || facts.RequestTimeout != 7*time.Second || facts.InflightWait != s.inference.wait || facts.InflightWait != 0 {
		t.Fatal("operation policy/admission constructor fact lost")
	}
	s.base.Network.RequestTimeout = "11s"
	s.base.Network.ConnectTimeout = "19s"
	if got, ok := s.NetworkSettingsObservation(); !ok || got != facts {
		t.Fatal("raw edit rewrote immutable constructor observation")
	}
	if _, ok := (*Server)(nil).NetworkSettingsObservation(); ok {
		t.Fatal("nil server invented capture")
	}
	for _, mutate := range []func(*Server){
		func(s *Server) { s.client = nil },
		func(s *Server) { s.clientHTTP1 = nil },
		func(s *Server) { s.client.Transport = failedNetworkTransport{} },
		func(s *Server) { s.client.Transport = (*http.Transport)(nil) },
		func(s *Server) { s.clientHTTP1.Transport = (*http.Transport)(nil) },
		func(s *Server) { s.client.Transport = &http.Transport{} },
		func(s *Server) { s.client.Timeout = time.Second },
		func(s *Server) { s.client.Transport.(*http.Transport).ResponseHeaderTimeout = time.Second },
		func(s *Server) { s.clientHTTP1.Transport.(*http.Transport).MaxIdleConns = 1 },
	} {
		s := New(&config.Config{}, nil)
		normal, forced := s.client.Transport.(*http.Transport), s.clientHTTP1.Transport.(*http.Transport)
		mutate(s)
		_, known := s.NetworkSettingsObservation()
		normal.CloseIdleConnections()
		forced.CloseIdleConnections()
		if known {
			t.Fatal("custom/nil/inconsistent transport invented capture")
		}
	}
	t.Setenv("NETWORK_BOOT_INVALID_CA", "/nonexistent-private-network-canary")
	failed := New(&config.Config{Network: config.Network{CAFileEnv: "NETWORK_BOOT_INVALID_CA"}}, nil)
	defer failed.CloseIdleConnections()
	if _, known := failed.NetworkSettingsObservation(); known {
		t.Fatal("failed constructor invented application")
	}
}

func TestNetworkBootOwnedIPv4DialAndHTTP(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, force := range []bool{false, true} {
		client, facts, err := constructUpstreamClient(config.Network{ForceIPv4: force}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		conn, err := client.Transport.(*http.Transport).DialContext(ctx, "tcp6", listener.Addr().String())
		if conn != nil {
			conn.Close()
		}
		if force && err != nil || !force && err == nil || facts.ForceIPv4 != force {
			t.Fatal("owned closure did not apply/record IPv4 choice")
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer upstream.Close()
	for _, h1 := range []bool{false, true} {
		client, _, err := constructUpstreamClient(config.Network{ForceIPv4: true, MaxIdleConnections: 3, MaxIdleConnectionsPerHost: 1}, h1)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Get(upstream.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		client.CloseIdleConnections()
		if response.StatusCode != 204 {
			t.Fatal("controlled real HTTP transport failed")
		}
	}
}

func TestNetworkBootPolicyDoesNotReplaceModelOrStreamClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &config.Config{Network: config.Network{RequestTimeout: "7s", StreamMaxDuration: "17m"}, Features: map[string]bool{"stream_timeouts": true}}
		s := New(c, nil)
		defer s.CloseIdleConnections()
		m := &config.Model{RequestTimeout: "11s"}
		for _, tc := range []struct {
			stream   bool
			duration time.Duration
		}{{false, 11 * time.Second}, {true, 17 * time.Minute}} {
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			_, ctx, cancel, ok := s.attemptContext(httptest.NewRecorder(), r, m, tc.stream)
			if !ok {
				t.Fatal("existing operation policy rejected")
			}
			deadline, known := ctx.Deadline()
			if !known || deadline.Sub(time.Now()) != tc.duration {
				cancel()
				t.Fatal("boot metadata replaced model or stream-clock deadline")
			}
			cancel()
		}
		if facts, known := s.NetworkSettingsObservation(); !known || facts.RequestTimeout != 7*time.Second {
			t.Fatal("per-operation overrides rewrote startup default")
		}
	})
}

func TestNetworkBootSettingsPostgresRefresh(t *testing.T) {
	db, dsn := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	loaded := poolLoadedFixture(t, 512)
	s, cookie := adminFixture(t)
	defer s.CloseIdleConnections()
	facts, known := s.NetworkSettingsObservation()
	if !known {
		t.Fatal("owned constructor unavailable")
	}
	n, err := loaded.Network.CaptureSettings(facts)
	if err != nil {
		t.Fatal(err)
	}
	s.base.Network = n
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	s.base.Storage.DatabaseURLEnv = "NETWORK_BOOT_TEST_DATABASE"
	t.Setenv("NETWORK_BOOT_TEST_DATABASE", dsn)
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	readRows := func() []config.BootSetting {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/admin/config", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var body struct {
			Infrastructure struct {
				Settings []config.BootSetting `json:"network_settings"`
			} `json:"infrastructure"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&body) != nil {
			t.Fatal("actual configuration read failed")
		}
		return body.Infrastructure.Settings
	}
	want := n.Settings()
	if !reflect.DeepEqual(readRows(), want) {
		t.Fatal("real HTTP lost captured settings")
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil || !reflect.DeepEqual(clone.Network.Settings(), want) {
		t.Fatal("whole snapshot clone lost private capture")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, method := range []string{"PUT", "DELETE"} {
		payload := fmt.Sprintf(`{"version":%d,"enabled":false}`, s.version.Load())
		if method == "DELETE" {
			payload = fmt.Sprintf(`{"version":%d}`, s.version.Load())
		}
		if got := adminProviderRequest(s, method, "/api/v1/admin/features/metrics_endpoint", cookie, csrf, payload); got.Code != 200 {
			t.Fatalf("managed refresh = %d", got.Code)
		}
		if !reflect.DeepEqual(readRows(), want) {
			t.Fatal("unrelated PostgreSQL control refresh rewrote startup capture")
		}
	}
}

func TestNetworkRegistryDefaultsReachOwnedTransportAndAdmission(t *testing.T) {
	s := New(&config.Config{}, nil)
	defer s.CloseIdleConnections()
	actual, known := s.NetworkSettingsObservation()
	if !known {
		t.Fatal("owned constructor defaults unknown")
	}
	want := config.NetworkApplied{RequestTimeout: 120 * time.Second, ResponseHeaderTimeout: 30 * time.Second, ConnectTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnectionTimeout: 90 * time.Second, MaxIdleConnections: 1024, MaxIdleConnectionsPerHost: 256, InflightWait: 2 * time.Second}
	if actual != want || s.client.Timeout != 0 || s.clientHTTP1.Timeout != 0 || s.inference.wait != 2*time.Second {
		t.Fatal("shared defaults differ from real constructed policies/options")
	}
	for _, client := range []*http.Client{s.client, s.clientHTTP1} {
		tr := client.Transport.(*http.Transport)
		if tr.ResponseHeaderTimeout != 30*time.Second || tr.TLSHandshakeTimeout != 10*time.Second || tr.IdleConnTimeout != 90*time.Second || tr.MaxIdleConns != 1024 || tr.MaxIdleConnsPerHost != 256 {
			t.Fatal("normal/H1 default options diverged")
		}
	}
}
