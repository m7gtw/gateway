package gateway

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

func TestConfiguredTotalTimeoutCancelsAndAliasOverridesDefault(t *testing.T) {
	var canceled atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		select {
		case <-r.Context().Done():
			canceled.Add(1)
		case <-time.After(220 * time.Millisecond):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[]}`)
		}
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Network.RequestTimeout = "100ms" })
	body := `{"model":"public","messages":[{"role":"user","content":"bounded"}]}`
	got := call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 504 {
		t.Fatalf("global timeout status = %d", got.Code)
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].RequestTimeout = "500ms" })
	got = call(s, "POST", "/v1/chat/completions", testToken, body)
	if got.Code != 200 {
		t.Fatalf("alias override failed: %d %s", got.Code, got.Body.String())
	}
	if canceled.Load() != 1 {
		t.Fatalf("upstream not canceled: %d", canceled.Load())
	}
}

func TestUpstreamTLSRequiresTrustAndCustomCAIsVerified(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer upstream.Close()
	plain, err := upstreamClient(config.Network{})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.CloseIdleConnections()
	if _, err = plain.Get(upstream.URL); err == nil {
		t.Fatal("untrusted upstream accepted")
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw})
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_TEST_NETWORK_CA", path)
	client, err := upstreamClient(config.Network{CAFileEnv: "GATEWAY_TEST_NETWORK_CA", ForceIPv4: true})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	res, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatal(res.StatusCode)
	}
}

func TestProxyRoutingAndHeaderTimeout(t *testing.T) {
	var seen atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "provider.invalid" {
			t.Error("proxy did not receive destination")
		}
		seen.Add(1)
		w.WriteHeader(204)
	}))
	defer proxy.Close()
	t.Setenv("GATEWAY_TEST_PROXY", proxy.URL)
	client, err := upstreamClient(config.Network{ProxyURLEnv: "GATEWAY_TEST_PROXY"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	res, err := client.Get("http://provider.invalid/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if seen.Load() != 1 {
		t.Fatal("proxy ignored")
	}
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { testwait.Gone(t, r) }))
	defer stalled.Close()
	client, err = upstreamClient(config.Network{ResponseHeaderTimeout: "20ms"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, stalled.URL, nil)
	if _, err = client.Do(req); err == nil {
		t.Fatal("response header timeout ignored")
	}
}

// upstreamClient builds the transport for provider calls; http1 makes a
// client that never negotiates HTTP/2 (see config.Provider.UsesHTTP1).
func upstreamClient(n config.Network) (*http.Client, error) { return buildUpstreamClient(n, false) }

func buildUpstreamClient(n config.Network, http1 bool) (*http.Client, error) {
	client, _, err := constructUpstreamClient(n, http1)
	return client, err
}

func constructUpstreamClient(n config.Network, http1 bool) (*http.Client, config.NetworkApplied, error) {
	client, facts, _, e := constructUpstreamClientCaptured(n, http1)
	return client, facts, e
}
