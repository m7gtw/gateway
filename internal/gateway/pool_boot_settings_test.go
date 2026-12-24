package gateway

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestPoolSettingsUncapturedFactory(t *testing.T) {
	s, _ := adminFixture(t)
	c := s.config.Load()
	c.Features["boot_settings_view"] = true
	view := infrastructureView(c, s.limits)
	raw, err := json.Marshal(view["pool_settings"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []config.BootSetting
	if json.Unmarshal(raw, &rows) != nil || len(rows) != 3 {
		t.Fatal("missing separate three-row pool settings")
	}
	for _, row := range rows {
		if row.Value != nil || row.Source != nil || !row.RestartRequired {
			t.Fatal("uncaptured factory invented pool provenance")
		}
	}
}

func poolLoadedFixture(t *testing.T, ceiling int) *config.Config {
	t.Helper()
	t.Setenv("POOL_FIXTURE_PROVIDER", "synthetic")
	t.Setenv(config.DefaultDatabaseURLEnv, "postgres://127.0.0.1:1/gateway")
	raw := fmt.Sprintf(`version: 1
features: {chat_completions: true}
network: {max_connections_per_host: %d}
storage: {database: {max_connections: 10, min_connections: 1}}
keys: [{id: test, team: platform, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: POOL_FIXTURE_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, ceiling, strings.Repeat("c", 64))
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPoolTransportCeilingsAndHTTP1QueuedCancellation(t *testing.T) {
	for _, ceiling := range []int{0, 1, 512} {
		s := New(&config.Config{Network: config.Network{MaxConnectionsPerHost: ceiling}}, nil)
		actual, ok := s.TransportConnectionCeiling()
		if !ok || actual != ceiling || s.client.Transport == s.clientHTTP1.Transport {
			t.Fatal("raw ceiling changed or transports accidentally shared")
		}
		s.CloseIdleConnections()
	}
	if _, ok := (*Server)(nil).TransportConnectionCeiling(); ok {
		t.Fatal("unknown transport invented ceiling")
	}
	var calls atomic.Int64
	release := make(chan struct{})
	var once sync.Once
	unlock := func() { once.Do(func() { close(release) }) }
	defer unlock()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		if r.URL.Path == "/hold" {
			testwait.Hold(t, r, release, "release")
		}
		_, _ = io.WriteString(w, "last")
	}))
	defer server.Close()
	defer unlock()
	client, err := buildUpstreamClient(config.Network{MaxConnectionsPerHost: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	first, err := client.Get(server.URL + "/hold")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Body.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	trying := make(chan struct{})
	var traceOnce sync.Once
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) { traceOnce.Do(func() { close(trying) }) }})
	request, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/queued", nil)
	done := make(chan error, 1)
	go func() {
		response, err := client.Do(request)
		if response != nil {
			response.Body.Close()
		}
		done <- err
	}()
	<-trying
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || calls.Load() != 1 {
		t.Fatal("queued cancellation sent request or consumed another connection")
	}
	unlock()
	if _, err := io.ReadAll(first.Body); err != nil {
		t.Fatal(err)
	}
	first.Body.Close()
	last, err := client.Get(server.URL + "/after")
	if err != nil {
		t.Fatal("connection capacity leaked after cancellation")
	}
	last.Body.Close()
	if calls.Load() != 2 {
		t.Fatal("unexpected upstream send count")
	}
}

func TestPoolTransportTypedNilIsUnavailable(t *testing.T) {
	for _, s := range []*Server{
		{client: &http.Client{Transport: (*http.Transport)(nil)}, clientHTTP1: &http.Client{Transport: &http.Transport{}}},
		{client: &http.Client{Transport: &http.Transport{}}, clientHTTP1: &http.Client{Transport: (*http.Transport)(nil)}},
		{client: &http.Client{Transport: (*http.Transport)(nil)}, clientHTTP1: &http.Client{Transport: (*http.Transport)(nil)}},
	} {
		if ceiling, known := s.TransportConnectionCeiling(); known || ceiling != 0 {
			t.Fatal("typed-nil transport manufactured a connection ceiling")
		}
	}
}

func TestPoolHTTP2ConnectionCeilingIsNotStreamCeiling(t *testing.T) {
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	unlock := func() { once.Do(func() { close(release) }) }
	var connections atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			w.WriteHeader(505)
			return
		}
		arrived <- struct{}{}
		testwait.Hold(t, r, release, "release")
		w.WriteHeader(200)
	}))
	server.EnableHTTP2 = true
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	defer unlock()
	client, err := upstreamClient(config.Network{MaxConnectionsPerHost: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, "GET", server.URL, nil)
			res, err := client.Do(req)
			if res != nil {
				if res.StatusCode != 200 || res.ProtoMajor != 2 {
					err = errors.New("multiplexed request failed")
				}
				res.Body.Close()
			}
			done <- err
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-ctx.Done():
			t.Fatal("two streams could not share a single connection")
		}
	}
	unlock()
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if connections.Load() != 1 {
		t.Fatal("HTTP2 connection ceiling not preserved")
	}
}

func TestPoolCaptureCloneAndVersionedVisibilityPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, dsn := isolatedPostgresStore(t)
	loaded := poolLoadedFixture(t, 0)
	ceiling := New(loaded, nil)
	actual, known := ceiling.TransportConnectionCeiling()
	if !known {
		t.Fatal("actual transport unavailable")
	}
	ceiling.CloseIdleConnections()
	var err error
	loaded.Network, err = loaded.Network.CapturePoolCeiling(actual)
	if err != nil {
		t.Fatal(err)
	}
	maximum, minimum, known := db.PoolConnectionLimits()
	if !known {
		t.Fatal("actual opened pool unavailable")
	}
	loaded.Storage.Database, err = loaded.Storage.Database.CapturePoolLimits(maximum, minimum)
	if err != nil {
		t.Fatal(err)
	}
	s, cookie := adminFixture(t)
	t.Setenv("POOL_DATABASE_FIXTURE", dsn)
	s.base.Storage.DatabaseURLEnv = "POOL_DATABASE_FIXTURE"
	s.base.Storage.Database = loaded.Storage.Database
	s.base.Network = loaded.Network
	s.base.Features["boot_settings_view"], s.base.Features["feature_management"] = true, true
	s.SetStore(db, 0)
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	read := func(visible bool) {
		t.Helper()
		res := adminGet(s, "/api/v1/admin/config", cookie)
		if res.Code != 200 {
			t.Fatal("admin read failed")
		}
		var body struct {
			Infrastructure map[string]json.RawMessage `json:"infrastructure"`
		}
		if json.Unmarshal(res.Body.Bytes(), &body) != nil {
			t.Fatal("invalid admin JSON")
		}
		raw, present := body.Infrastructure["pool_settings"]
		if present != visible {
			t.Fatal("pool metadata visibility mismatch")
		}
		if present {
			var rows []config.BootSetting
			if json.Unmarshal(raw, &rows) != nil || !reflect.DeepEqual(rows, loaded.PoolSettings()) {
				t.Fatal("pool capture/source reset")
			}
			for _, secret := range []string{"POOL_DATABASE_FIXTURE", "POOL_FIXTURE_PROVIDER", "http://", "127.0.0.1"} {
				if strings.Contains(string(raw), secret) {
					t.Fatal("private pool input exposed")
				}
			}
		}
	}
	read(true)
	if adminGet(s, "/api/v1/admin/config", "").Code != 401 {
		t.Fatal("unauthorized pool read")
	}
	csrf := strings.Split(cookie, ".")[1]
	for _, visible := range []bool{false, true} {
		body, _ := json.Marshal(map[string]any{"version": s.version.Load(), "enabled": visible})
		if res := adminProviderRequest(s, "PUT", "/api/v1/admin/features/boot_settings_view", cookie, csrf, string(body)); res.Code != 200 {
			t.Fatal("versioned visibility update failed")
		}
		read(visible)
	}
	clone, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	before := s.config.Load().PoolSettings()
	clone.Network.MaxConnectionsPerHost = 1
	clone.Storage.Database.MaxConns = 1
	*clone.Storage.Database.MinConns = 0
	if *s.base.Storage.Database.MinConns != 1 || !reflect.DeepEqual(before, clone.PoolSettings()) || !reflect.DeepEqual(before, s.config.Load().PoolSettings()) {
		t.Fatal("raw clone edit aliases source or rewrites application snapshot")
	}
}
